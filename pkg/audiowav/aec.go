package audiowav

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"math/cmplx"
	"sync"
)

const (
	aecBlockSamples   = 128 // 8 ms @ 16 kHz
	aecFFTSize        = 256 // 50% overlap-save
	aecNumBins        = aecFFTSize/2 + 1
	aecPartitions     = 20 // 20 * 8 ms = 160 ms causal echo window @ 16 kHz
	aecFIRLen48       = 27 // 27-tap linear-phase anti-aliasing FIR @ 48 kHz (>55 dB stopband >=9 kHz)
	aecFIRLen96       = 53 // 53-tap linear-phase anti-aliasing FIR @ 96 kHz (>59 dB stopband >=9 kHz, matches 48 kHz delay)
	aecIdleHoldBlocks = 32 // ~256 ms hangover after speaker goes silent
)

// buildAAFIR populates a symmetric Hamming-windowed sinc low-pass FIR (fc = 5800 Hz, sum = 1).
func buildAAFIR(dst []float32, sampleRate int) {
	fc := 5800.0 / float64(sampleRate)
	n := len(dst)
	mid := (n - 1) / 2
	var sum float64
	for i := 0; i < n; i++ {
		k := float64(i - mid)
		var h float64
		if k == 0 {
			h = 2 * fc
		} else {
			h = math.Sin(2*math.Pi*fc*k) / (math.Pi * k)
		}
		w := 0.54 - 0.46*math.Cos(2*math.Pi*float64(i)/float64(n-1))
		v := h * w
		dst[i] = float32(v)
		sum += v
	}
	inv := float32(1.0 / sum)
	for i := range dst {
		dst[i] *= inv
	}
}

var (
	aecAATaps48 = func() (taps [aecFIRLen48]float32) { buildAAFIR(taps[:], 48000); return }()
	aecAATaps96 = func() (taps [aecFIRLen96]float32) { buildAAFIR(taps[:], 96000); return }()
)

// aecFFT256 computes 256-point real FFT and inverse real FFT without heap allocations.
type aecFFT256 struct {
	bitRev  [128]uint8
	scratch [128]complex64
}

var aecTwiddles256 = func() (table [256]complex64) {
	for i := range table {
		s, c := math.Sincos(-2 * math.Pi * float64(i) / float64(aecFFTSize))
		table[i] = complex(float32(c), float32(s))
	}
	return
}()

func newAECFFT256() aecFFT256 {
	var f aecFFT256
	for i := 0; i < 128; i++ {
		var rev uint8
		v := uint8(i)
		for b := 0; b < 7; b++ {
			rev = (rev << 1) | (v & 1)
			v >>= 1
		}
		f.bitRev[i] = rev
	}
	return f
}

func (f *aecFFT256) complex128FFT(inv bool) {
	for step := 1; step < 128; step <<= 1 {
		jump := step << 1
		delta := 128 / jump
		for group := 0; group < step; group++ {
			k := group * delta
			w := aecTwiddles256[2*k]
			if inv {
				w = complex(real(w), -imag(w))
			}
			for i := group; i < 128; i += jump {
				j := i + step
				t := f.scratch[j] * w
				f.scratch[j] = f.scratch[i] - t
				f.scratch[i] = f.scratch[i] + t
			}
		}
	}
}

// forward writes 129 complex bins from 256 real time samples.
func (f *aecFFT256) forward(in *[aecFFTSize]float32, out *[aecNumBins]complex64) {
	for i := 0; i < 128; i++ {
		idx := f.bitRev[i]
		f.scratch[i] = complex(in[int(idx)*2], in[int(idx)*2+1])
	}
	f.complex128FFT(false)

	dc := real(f.scratch[0]) + imag(f.scratch[0])
	nyq := real(f.scratch[0]) - imag(f.scratch[0])
	out[0] = complex(dc, 0)
	out[128] = complex(nyq, 0)

	for k := 1; k < 128; k++ {
		z1 := f.scratch[k]
		z2 := complex(real(f.scratch[128-k]), -imag(f.scratch[128-k]))
		fEven := (z1 + z2) * 0.5
		fOdd := (z1 - z2) * complex(0, -0.5)
		out[k] = fEven + aecTwiddles256[k]*fOdd
	}
}

// inverse transforms 129 conjugate-symmetric complex bins back into 256 real time samples.
func (f *aecFFT256) inverse(in *[aecNumBins]complex64, out *[aecFFTSize]float32) {
	x0 := real(in[0])
	xN := real(in[128])
	c0 := complex(0.5*(x0+xN), 0.5*(x0-xN))
	f.scratch[f.bitRev[0]] = c0

	for k := 1; k < 128; k++ {
		xk := in[k]
		xnk := complex(real(in[128-k]), -imag(in[128-k]))
		fEven := (xk + xnk) * 0.5
		tw := complex(real(aecTwiddles256[k]), -imag(aecTwiddles256[k]))
		fOdd := ((xk - xnk) * 0.5) * complex(0, 1) * tw
		f.scratch[f.bitRev[k]] = fEven + fOdd
	}
	f.complex128FFT(true)

	const invM = float32(1.0 / 128.0)
	for i := 0; i < 128; i++ {
		out[i*2] = real(f.scratch[i]) * invM
		out[i*2+1] = imag(f.scratch[i]) * invM
	}
}

// AECProcessor performs two-path Partitioned Frequency-Domain Adaptive Filter (PFDAF)
// echo cancellation at 16 kHz mono. Steady-state processing performs zero heap allocations.
type AECProcessor struct {
	fft aecFFT256

	refOverlap [aecBlockSamples]float32
	refFFTIn   [aecFFTSize]float32
	errFFTIn   [aecFFTSize]float32
	yTime      [aecFFTSize]float32
	constrTime [aecFFTSize]float32

	xHist [aecPartitions][aecNumBins]complex64
	xHead int

	wBg [aecPartitions][aecNumBins]complex64
	wFg [aecPartitions][aecNumBins]complex64

	ySpec  [aecNumBins]complex64
	eSpec  [aecNumBins]complex64
	pRef   [aecNumBins]float32
	conIdx int

	pMicSmooth  float64
	pBgSmooth   float64
	pFgSmooth   float64
	pRefSmooth  float64
	blend       float32
	idleHold    int
	activeClean bool
}

// NewAECProcessor creates a 16 kHz 2-path PFDAF acoustic echo canceller covering 160 ms of echo tail.
func NewAECProcessor() *AECProcessor {
	return &AECProcessor{fft: newAECFFT256()}
}

// Reset clears adaptive weights and buffered echo history.
func (a *AECProcessor) Reset() {
	a.refOverlap = [aecBlockSamples]float32{}
	a.xHist = [aecPartitions][aecNumBins]complex64{}
	a.xHead = 0
	a.wBg = [aecPartitions][aecNumBins]complex64{}
	a.wFg = [aecPartitions][aecNumBins]complex64{}
	a.pRef = [aecNumBins]float32{}
	a.conIdx = 0
	a.pMicSmooth = 0
	a.pBgSmooth = 0
	a.pFgSmooth = 0
	a.pRefSmooth = 0
	a.blend = 0
	a.idleHold = 0
	a.activeClean = false
}

// ProcessBlock processes one 128-sample (8 ms @ 16 kHz) block of mic and loopback reference into out.
// All three slices must have length >= 128. Zero allocations.
func (a *AECProcessor) ProcessBlock(mic, ref, out []float32) {
	if len(mic) < aecBlockSamples || len(ref) < aecBlockSamples || len(out) < aecBlockSamples {
		return
	}

	var refSq, micSq float64
	for i := 0; i < aecBlockSamples; i++ {
		r := float64(ref[i])
		m := float64(mic[i])
		refSq += r * r
		micSq += m * m
	}
	refRMS := math.Sqrt(refSq / aecBlockSamples)
	if refRMS >= 15.0 {
		a.idleHold = aecIdleHoldBlocks
	} else if a.idleHold > 0 {
		a.idleHold--
	}

	// Build 50%-overlap reference FFT block [prev128, cur128] even during tail hangover so
	// trailing room decay remains aligned when speaker stops briefly.
	copy(a.refFFTIn[:aecBlockSamples], a.refOverlap[:])
	copy(a.refFFTIn[aecBlockSamples:], ref[:aecBlockSamples])
	copy(a.refOverlap[:], ref[:aecBlockSamples])

	a.xHead = (a.xHead - 1 + aecPartitions) % aecPartitions
	a.fft.forward(&a.refFFTIn, &a.xHist[a.xHead])

	if a.idleHold == 0 {
		a.blend *= 0.75
		if a.blend < 0.005 {
			a.blend = 0
		}
		a.activeClean = false
		copy(out[:aecBlockSamples], mic[:aecBlockSamples])
		return
	}

	// 1. Background filter output y_bg.
	for k := 0; k < aecNumBins; k++ {
		var acc complex64
		for p := 0; p < aecPartitions; p++ {
			idx := (a.xHead + p) % aecPartitions
			acc += a.wBg[p][k] * a.xHist[idx][k]
		}
		a.ySpec[k] = acc
	}
	a.fft.inverse(&a.ySpec, &a.yTime)

	var bgSq float64
	var eBg [aecBlockSamples]float32
	for i := 0; i < aecBlockSamples; i++ {
		e := mic[i] - a.yTime[aecBlockSamples+i]
		eBg[i] = e
		bgSq += float64(e) * float64(e)
	}

	// 2. Foreground filter output y_fg.
	for k := 0; k < aecNumBins; k++ {
		var acc complex64
		for p := 0; p < aecPartitions; p++ {
			idx := (a.xHead + p) % aecPartitions
			acc += a.wFg[p][k] * a.xHist[idx][k]
		}
		a.ySpec[k] = acc
	}
	a.fft.inverse(&a.ySpec, &a.yTime)

	var fgSq float64
	var eFg [aecBlockSamples]float32
	for i := 0; i < aecBlockSamples; i++ {
		e := mic[i] - a.yTime[aecBlockSamples+i]
		eFg[i] = e
		fgSq += float64(e) * float64(e)
	}

	if a.pMicSmooth == 0 {
		a.pMicSmooth = micSq
		a.pBgSmooth = bgSq
		a.pFgSmooth = fgSq
		a.pRefSmooth = refSq
	} else {
		a.pMicSmooth = 0.85*a.pMicSmooth + 0.15*micSq
		a.pBgSmooth = 0.85*a.pBgSmooth + 0.15*bgSq
		a.pFgSmooth = 0.85*a.pFgSmooth + 0.15*fgSq
		a.pRefSmooth = 0.85*a.pRefSmooth + 0.15*refSq
	}

	// 3. Background NLMS frequency-domain update.
	copy(a.errFFTIn[aecBlockSamples:], eBg[:])
	// Top half zeros remain zero because errFFTIn[:aecBlockSamples] is never overwritten.
	a.fft.forward(&a.errFFTIn, &a.eSpec)

	// Double-talk slowdown: only trigger when foreground residual spikes without a matching
	// far-end playback volume step.
	mu := float32(0.55)
	refSteppedUp := refSq > 2.0*a.pRefSmooth
	doubleTalk := !refSteppedUp && fgSq > 2.2*a.pFgSmooth+1e5 && a.pFgSmooth < 0.65*a.pMicSmooth
	if a.pBgSmooth > a.pMicSmooth*1.02 || doubleTalk {
		mu = 0.04
	} else if bgSq > 0.70*micSq && micSq > 4*refSq {
		mu = 0.12
	}

	for k := 0; k < aecNumBins; k++ {
		var pSum float32
		for p := 0; p < aecPartitions; p++ {
			xk := a.xHist[p][k]
			pSum += real(xk)*real(xk) + imag(xk)*imag(xk)
		}
		if a.pRef[k] == 0 {
			a.pRef[k] = pSum
		} else {
			a.pRef[k] = 0.80*a.pRef[k] + 0.20*pSum
		}
		norm := a.pRef[k] + 2e5
		step := mu / norm
		ek := a.eSpec[k]
		for p := 0; p < aecPartitions; p++ {
			idx := (a.xHead + p) % aecPartitions
			xk := a.xHist[idx][k]
			conjX := complex(real(xk), -imag(xk))
			upd := conjX * ek * complex(step, 0)
			w := a.wBg[p][k]*0.9998 + upd
			if mag := float32(cmplx.Abs(complex128(w))); mag > 8.0 {
				w *= complex(8.0/mag, 0)
			}
			a.wBg[p][k] = w
		}
	}

	// Constrain one background partition per block to zero upper-half circular wrap-around.
	cp := a.conIdx
	a.fft.inverse(&a.wBg[cp], &a.constrTime)
	for i := aecBlockSamples; i < aecFFTSize; i++ {
		a.constrTime[i] = 0
	}
	a.fft.forward(&a.constrTime, &a.wBg[cp])
	a.conIdx = (cp + 1) % aecPartitions

	// 4. Divergence rescue and foreground promotion (strictly skip promotion on double-talk).
	if a.pBgSmooth > 1.8*a.pMicSmooth+2e6 {
		a.wBg = a.wFg
		a.pBgSmooth = a.pFgSmooth
	} else if !doubleTalk && a.pBgSmooth < 0.88*a.pMicSmooth && (a.pBgSmooth < 0.90*a.pFgSmooth || a.pFgSmooth > 0.92*a.pMicSmooth) {
		a.wFg = a.wBg
		a.pFgSmooth = a.pBgSmooth
		for i := 0; i < aecBlockSamples; i++ {
			eFg[i] = eBg[i]
		}
		fgSq = bgSq
	}

	targetBlend := float32(0)
	if a.pFgSmooth < 0.94*a.pMicSmooth {
		targetBlend = 1
		a.activeClean = true
	} else {
		a.activeClean = false
	}
	a.blend = 0.75*a.blend + 0.25*targetBlend

	for i := 0; i < aecBlockSamples; i++ {
		v := mic[i] - a.blend*a.yTime[aecBlockSamples+i]
		if v > 32767 {
			v = 32767
		} else if v < -32768 {
			v = -32768
		}
		out[i] = v
	}
}

// Active reports whether foreground echo subtraction reduced residual energy on recent blocks.
func (a *AECProcessor) Active() bool {
	return a.activeClean
}

const (
	aecMaxMicCh = 8
	aecMaxRefCh = 8
)

// AECReader adapts a synchronized multichannel capture stream (e.g., 48 kHz 6ch
// or 96 kHz 13ch) into clean, echo-cancelled 16 kHz mono S16_LE PCM.
type AECReader struct {
	src        io.ReadCloser
	srcRate    int
	channels   int
	frameBytes int
	micCh      [aecMaxMicCh]int
	micCount   int
	refCh      [aecMaxRefCh]int
	refCount   int

	inBuf [4096]byte
	raw   [64]byte
	rawN  int

	// Linear-phase anti-aliasing FIR filter state at source rate (48 kHz or 96 kHz -> 16 kHz).
	taps   []float32
	factor int
	micBuf [aecFIRLen96]float32
	refBuf [aecFIRLen96]float32
	bufPos int // initialized to len(taps)-factor so each group of factor frames yields 1 sample

	prevDCX float32
	prevDCY float32

	micBlock [aecBlockSamples]float32
	refBlock [aecBlockSamples]float32
	outBlock [aecBlockSamples]float32
	blkPos   int

	proc *AECProcessor

	outBuf   [2048]byte
	outStart int
	outEnd   int

	err       error
	eof       bool
	closeOnce sync.Once
	closeErr  error
}

// NewAECReader wraps a 48 kHz or 96 kHz multichannel S16_LE stream (e.g. 6ch
// 48 kHz or 13ch 96 kHz) and emits echo-cancelled 16 kHz mono S16_LE PCM.
func NewAECReader(src io.ReadCloser, srcRate, srcChannels int, micCh, refCh []int) (*AECReader, error) {
	if src == nil {
		return nil, errors.New("audiowav: nil AEC source reader")
	}
	if (srcRate != 48000 && srcRate != 96000) || srcChannels < 2 || srcChannels > 32 {
		return nil, errors.New("audiowav: AECReader requires 48000 or 96000 Hz 2..32ch input")
	}
	if len(micCh) == 0 || len(micCh) > aecMaxMicCh || len(refCh) == 0 || len(refCh) > aecMaxRefCh {
		return nil, errors.New("audiowav: AECReader requires 1..8 mic channels and 1..8 ref channels")
	}
	taps := aecAATaps48[:]
	factor := 3
	if srcRate == 96000 {
		taps = aecAATaps96[:]
		factor = 6
	}
	r := &AECReader{
		src:        src,
		srcRate:    srcRate,
		channels:   srcChannels,
		frameBytes: srcChannels * 2,
		micCount:   len(micCh),
		refCount:   len(refCh),
		taps:       taps,
		factor:     factor,
		bufPos:     len(taps) - factor,
		proc:       NewAECProcessor(),
	}
	for i, c := range micCh {
		if c < 0 || c >= srcChannels {
			return nil, errors.New("audiowav: invalid mic channel index")
		}
		r.micCh[i] = c
	}
	for i, c := range refCh {
		if c < 0 || c >= srcChannels {
			return nil, errors.New("audiowav: invalid ref channel index")
		}
		r.refCh[i] = c
	}
	return r, nil
}

func (r *AECReader) pushFrame(frame []byte) {
	var micSum, refSum float32
	for i := 0; i < r.micCount; i++ {
		off := r.micCh[i] * 2
		micSum += float32(int16(binary.LittleEndian.Uint16(frame[off:])))
	}
	for i := 0; i < r.refCount; i++ {
		off := r.refCh[i] * 2
		refSum += float32(int16(binary.LittleEndian.Uint16(frame[off:])))
	}
	micSample := micSum / float32(r.micCount)
	refSample := refSum / float32(r.refCount)

	r.micBuf[r.bufPos] = micSample
	r.refBuf[r.bufPos] = refSample
	r.bufPos++
	nTaps := len(r.taps)
	if r.bufPos < nTaps {
		return
	}

	var dm, dr float32
	for t := 0; t < nTaps; t++ {
		tap := r.taps[t]
		dm += tap * r.micBuf[t]
		dr += tap * r.refBuf[t]
	}
	// Shift FIR window by decimation factor (keep last nTaps-factor samples).
	copy(r.micBuf[:], r.micBuf[r.factor:nTaps])
	copy(r.refBuf[:], r.refBuf[r.factor:nTaps])
	r.bufPos = nTaps - r.factor

	// DC-blocker on raw PDM microphone array signal.
	dcOut := (dm - r.prevDCX) + 0.995*r.prevDCY
	r.prevDCX = dm
	r.prevDCY = dcOut

	r.micBlock[r.blkPos] = dcOut
	r.refBlock[r.blkPos] = dr
	r.blkPos++
	if r.blkPos == aecBlockSamples {
		r.proc.ProcessBlock(r.micBlock[:], r.refBlock[:], r.outBlock[:])
		for i := 0; i < aecBlockSamples; i++ {
			v := r.outBlock[i]
			if v > 32767 {
				v = 32767
			} else if v < -32768 {
				v = -32768
			}
			binary.LittleEndian.PutUint16(r.outBuf[r.outEnd+i*2:], uint16(int16(v)))
		}
		r.outEnd += aecBlockSamples * 2
		r.blkPos = 0
	}
}

func (r *AECReader) consumeInput(data []byte) {
	fb := r.frameBytes
	if r.rawN > 0 {
		take := min(fb-r.rawN, len(data))
		copy(r.raw[r.rawN:], data[:take])
		r.rawN += take
		data = data[take:]
		if r.rawN == fb {
			r.pushFrame(r.raw[:fb])
			r.rawN = 0
		}
	}
	for len(data) >= fb {
		r.pushFrame(data[:fb])
		data = data[fb:]
	}
	if len(data) > 0 {
		copy(r.raw[:], data)
		r.rawN = len(data)
	}
}

// Read returns echo-cancelled 16 kHz mono S16_LE PCM bytes.
func (r *AECReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	n := 0
	for n < len(p) {
		if r.outStart < r.outEnd {
			k := copy(p[n:], r.outBuf[r.outStart:r.outEnd])
			n += k
			r.outStart += k
			if r.outStart == r.outEnd {
				r.outStart, r.outEnd = 0, 0
			}
			continue
		}
		if r.eof {
			if n > 0 {
				return n, nil
			}
			return 0, r.err
		}
		// Read from src until a 128-sample AEC block completes or EOF/error hits.
		for r.outEnd == 0 && !r.eof {
			rn, err := r.src.Read(r.inBuf[:])
			if rn > 0 {
				r.consumeInput(r.inBuf[:rn])
			}
			if err != nil {
				r.eof = true
				r.err = err
				if errors.Is(err, io.EOF) && r.rawN > 0 {
					r.err = io.ErrUnexpectedEOF
				}
				break
			}
			if rn == 0 {
				r.eof = true
				r.err = io.ErrNoProgress
				break
			}
		}
	}
	return n, nil
}

// Close closes the underlying capture stream once.
func (r *AECReader) Close() error {
	r.closeOnce.Do(func() {
		r.closeErr = r.src.Close()
	})
	return r.closeErr
}
