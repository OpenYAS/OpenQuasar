package nnet

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
)

const (
	oqmwMagic        = "OQMW"
	oqmwVersion      = 1
	oqmwDTypeQ8      = 1
	oqmwInBins       = 40
	oqmwStemTap      = 5
	maxOQMWFileBytes = 4 << 20 // 4 MiB hard cap against OOM on 244 MB RAM devices
	maxOQMWBlocks    = 32
	maxOQMWPoolWin   = 64
	maxOQMWKernel    = 33
	maxOQMWDilation  = 64
)

func checkedMul(a, b int) (int, bool) {
	if a < 0 || b < 0 {
		return 0, false
	}
	if a == 0 || b == 0 {
		return 0, true
	}
	if a > math.MaxInt/b {
		return 0, false
	}
	return a * b, true
}

func checkedAdd(a, b int) (int, bool) {
	if a < 0 || b < 0 || a > math.MaxInt-b {
		return 0, false
	}
	return a + b, true
}

type mixBranch struct {
	kernel   int
	channels int
	// weight stored in [tap][ch] order for contiguous vector multiply
	weight []float32
	bias   []float32
}

type mixBlock struct {
	dilation int
	bufLen   int
	branches []mixBranch
	pwWeight []float32 // [outCh][inCh]
	pwBias   []float32 // [outCh]

	ring []float32 // [bufLen * C]
	pos  int
}

// MixConvNet implements a zero-allocation causal streaming dilated MixConv
// wake-word classifier trained on OpenQuasar 40-bin Log-Mel features.
type MixConvNet struct {
	inBins   int
	channels int
	poolWin  int

	// stemWeight stored in [tap][outCh][inBin] order
	stemWeight []float32
	stemBias   []float32
	stemRing   []float32 // [5 * inBins]
	stemPos    int

	blocks []mixBlock

	poolRing []float32 // [poolWin * C]
	poolPos  int

	headWeight []float32 // [2 * C]
	headBias   float32

	// Reusable per-frame scratch buffers (zero heap allocations in Predict)
	inNorm []float32
	cur    []float32
	next   []float32
	dwOut  []float32
}

// ParseOQMW parses a folded BatchNorm OQMW v1 binary model and dequantizes its
// weights once at load time so streaming Predict runs in pure float32 with zero allocations.
func ParseOQMW(data []byte) (*MixConvNet, error) {
	if len(data) > maxOQMWFileBytes {
		return nil, fmt.Errorf("nnet: OQMW model size %d exceeds limit %d", len(data), maxOQMWFileBytes)
	}
	if len(data) < 17 || string(data[:4]) != oqmwMagic {
		return nil, errors.New("nnet: invalid OQMW magic header")
	}
	ver := binary.LittleEndian.Uint16(data[4:6])
	dtype := binary.LittleEndian.Uint16(data[6:8])
	inBins := int(binary.LittleEndian.Uint16(data[8:10]))
	channels := int(binary.LittleEndian.Uint16(data[10:12]))
	nBlocks := int(data[12])
	poolWin := int(data[13])
	k0, k1, k2 := int(data[14]), int(data[15]), int(data[16])
	if ver != oqmwVersion || dtype != oqmwDTypeQ8 {
		return nil, fmt.Errorf("nnet: unsupported OQMW format version=%d dtype=%d", ver, dtype)
	}
	if inBins != oqmwInBins || channels != 64 || nBlocks <= 0 || nBlocks > maxOQMWBlocks || poolWin <= 0 || poolWin > maxOQMWPoolWin {
		return nil, fmt.Errorf("nnet: unsupported OQMW shape in=%d ch=%d blk=%d pool=%d", inBins, channels, nBlocks, poolWin)
	}

	pos := 17
	if pos+nBlocks > len(data) {
		return nil, errors.New("nnet: truncated OQMW dilations")
	}
	dilations := make([]int, nBlocks)
	for i := 0; i < nBlocks; i++ {
		d := int(data[pos+i])
		if d <= 0 || d > maxOQMWDilation {
			return nil, fmt.Errorf("nnet: invalid dilation %d", d)
		}
		dilations[i] = d
	}
	pos += nBlocks

	readF32 := func(n int) ([]float32, error) {
		need, ok := checkedMul(n, 4)
		end, okEnd := checkedAdd(pos, need)
		if !ok || !okEnd || end > len(data) {
			return nil, errors.New("nnet: unexpected EOF reading float32 vector")
		}
		out := make([]float32, n)
		for i := 0; i < n; i++ {
			v := math.Float32frombits(binary.LittleEndian.Uint32(data[pos+i*4:]))
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				return nil, errors.New("nnet: non-finite float32 weight/bias in OQMW model")
			}
			out[i] = v
		}
		pos = end
		return out, nil
	}

	readQ8 := func(outCh, inner int) ([]float32, []byte, error) {
		scaleBytes, okS := checkedMul(outCh, 4)
		weightBytes, okW := checkedMul(outCh, inner)
		total, okT := checkedAdd(scaleBytes, weightBytes)
		end, okEnd := checkedAdd(pos, total)
		if !okS || !okW || !okT || !okEnd || end > len(data) {
			return nil, nil, errors.New("nnet: unexpected EOF reading int8 tensor")
		}
		scales := make([]float32, outCh)
		for c := 0; c < outCh; c++ {
			sc := math.Float32frombits(binary.LittleEndian.Uint32(data[pos+c*4:]))
			if math.IsNaN(float64(sc)) || math.IsInf(float64(sc), 0) || math.IsInf(float64(sc*128.0), 0) {
				return nil, nil, errors.New("nnet: non-finite quantization scale in OQMW model")
			}
			scales[c] = sc
		}
		pos += scaleBytes
		qRaw := data[pos : pos+weightBytes]
		pos += weightBytes
		return scales, qRaw, nil
	}

	// 1. Stem [C, inBins, 5] -> [5, C, inBins]
	stemScales, stemQ, err := readQ8(channels, inBins*oqmwStemTap)
	if err != nil {
		return nil, err
	}
	stemW := make([]float32, oqmwStemTap*channels*inBins)
	for oc := 0; oc < channels; oc++ {
		sc := stemScales[oc]
		for in := 0; in < inBins; in++ {
			for tap := 0; tap < oqmwStemTap; tap++ {
				q := int8(stemQ[(oc*inBins+in)*oqmwStemTap+tap])
				stemW[(tap*channels+oc)*inBins+in] = float32(q) * sc
			}
		}
	}
	stemB, err := readF32(channels)
	if err != nil {
		return nil, err
	}

	// 2. Causal Dilated MixConv blocks (branch channel split: 24, 24, 16)
	splits := [3]int{24, 24, 16}
	kernels := [3]int{k0, k1, k2}
	blocks := make([]mixBlock, nBlocks)
	for bi, d := range dilations {
		branches := make([]mixBranch, 3)
		maxK := 1
		for ri := 0; ri < 3; ri++ {
			sp := splits[ri]
			kk := kernels[ri]
			if kk <= 0 || kk > maxOQMWKernel {
				return nil, fmt.Errorf("nnet: invalid branch kernel %d", kk)
			}
			if kk > maxK {
				maxK = kk
			}
			bScales, bQ, err := readQ8(sp, kk)
			if err != nil {
				return nil, err
			}
			// Transpose [ch][tap] -> [tap][ch]
			bw := make([]float32, kk*sp)
			for c := 0; c < sp; c++ {
				sc := bScales[c]
				for tap := 0; tap < kk; tap++ {
					bw[tap*sp+c] = float32(int8(bQ[c*kk+tap])) * sc
				}
			}
			bb, err := readF32(sp)
			if err != nil {
				return nil, err
			}
			branches[ri] = mixBranch{
				kernel:   kk,
				channels: sp,
				weight:   bw,
				bias:     bb,
			}
		}
		pwScales, pwQ, err := readQ8(channels, channels)
		if err != nil {
			return nil, err
		}
		pwW := make([]float32, channels*channels)
		for oc := 0; oc < channels; oc++ {
			sc := pwScales[oc]
			rowOff := oc * channels
			for ic := 0; ic < channels; ic++ {
				pwW[rowOff+ic] = float32(int8(pwQ[rowOff+ic])) * sc
			}
		}
		pwB, err := readF32(channels)
		if err != nil {
			return nil, err
		}
		bufLen := (maxK-1)*d + 1
		blocks[bi] = mixBlock{
			dilation: d,
			bufLen:   bufLen,
			branches: branches,
			pwWeight: pwW,
			pwBias:   pwB,
			ring:     make([]float32, bufLen*channels),
		}
	}

	// 3. Linear head
	headW, err := readF32(channels * 2)
	if err != nil {
		return nil, err
	}
	headBSlice, err := readF32(1)
	if err != nil {
		return nil, err
	}
	if pos != len(data) {
		return nil, fmt.Errorf("nnet: trailing bytes in OQMW model (%d != %d)", pos, len(data))
	}

	return &MixConvNet{
		inBins:     inBins,
		channels:   channels,
		poolWin:    poolWin,
		stemWeight: stemW,
		stemBias:   stemB,
		stemRing:   make([]float32, oqmwStemTap*inBins),
		blocks:     blocks,
		poolRing:   make([]float32, poolWin*channels),
		headWeight: headW,
		headBias:   headBSlice[0],
		inNorm:     make([]float32, inBins),
		cur:        make([]float32, channels),
		next:       make([]float32, channels),
		dwOut:      make([]float32, channels),
	}, nil
}

// Reset clears all streaming ring buffers without allocating memory.
func (m *MixConvNet) Reset() {
	clear(m.stemRing)
	m.stemPos = 0
	for i := range m.blocks {
		clear(m.blocks[i].ring)
		m.blocks[i].pos = 0
	}
	clear(m.poolRing)
	m.poolPos = 0
	clear(m.cur)
	clear(m.next)
	clear(m.dwOut)
}

// Predict processes one 40-bin raw Log-Mel frame causally and returns posterior probability in [0..1].
// Zero heap allocations.
func (m *MixConvNet) Predict(rawLogMel []float32) float32 {
	if len(rawLogMel) < m.inBins {
		return 0
	}
	const inBins = 40
	const ch = 64

	// Input clamp and normalization matching PyTorch training pipeline.
	// Using !(v >= 4.0) also guards against NaN/-Inf poisoning ring buffers.
	norm := m.inNorm[:inBins]
	for i := 0; i < inBins; i++ {
		v := rawLogMel[i]
		if !(v >= 4.0) {
			v = 4.0
		} else if v > 26.0 {
			v = 26.0
		}
		norm[i] = (v - 14.5) * 0.25
	}

	// Copy newest frame into stem circular ring buffer
	copy(m.stemRing[m.stemPos*inBins:], norm)

	cur := m.cur[:ch]
	copy(cur, m.stemBias[:ch])
	for tap := 0; tap < oqmwStemTap; tap++ {
		ridx := (m.stemPos - (oqmwStemTap - 1 - tap) + oqmwStemTap) % oqmwStemTap
		frame := m.stemRing[ridx*inBins : ridx*inBins+inBins]
		tapBase := tap * ch * inBins
		for oc := 0; oc < ch; oc++ {
			w := m.stemWeight[tapBase+oc*inBins : tapBase+oc*inBins+inBins]
			var sum float32
			for i := 0; i < inBins; i++ {
				sum += w[i] * frame[i]
			}
			cur[oc] += sum
		}
	}
	for oc := 0; oc < ch; oc++ {
		if cur[oc] < 0 {
			cur[oc] = 0
		}
	}
	m.stemPos = (m.stemPos + 1) % oqmwStemTap

	// Residual causal dilated MixConv blocks
	dwOut := m.dwOut[:ch]
	next := m.next[:ch]
	for bi := range m.blocks {
		blk := &m.blocks[bi]
		bufLen := blk.bufLen
		bPos := blk.pos
		copy(blk.ring[bPos*ch:], cur)

		chOff := 0
		for ri := range blk.branches {
			br := &blk.branches[ri]
			sp := br.channels
			kk := br.kernel
			d := blk.dilation
			dst := dwOut[chOff : chOff+sp]
			copy(dst, br.bias[:sp])
			for tap := 0; tap < kk; tap++ {
				lag := (kk - 1 - tap) * d
				ridx := (bPos - lag + bufLen) % bufLen
				src := blk.ring[ridx*ch+chOff : ridx*ch+chOff+sp]
				wTap := br.weight[tap*sp : tap*sp+sp]
				for c := 0; c < sp; c++ {
					dst[c] += wTap[c] * src[c]
				}
			}
			for c := 0; c < sp; c++ {
				if dst[c] < 0 {
					dst[c] = 0
				}
			}
			chOff += sp
		}
		blk.pos = (bPos + 1) % bufLen

		for oc := 0; oc < ch; oc++ {
			wRow := blk.pwWeight[oc*ch : oc*ch+ch]
			var sum float32
			for ic := 0; ic < ch; ic++ {
				sum += wRow[ic] * dwOut[ic]
			}
			v := cur[oc] + blk.pwBias[oc] + sum
			if v < 0 {
				v = 0
			}
			next[oc] = v
		}
		copy(cur, next)
	}

	// Causal boxcar pool (recomputed directly over poolWin=6 to guarantee zero drift over 24/7 uptime)
	copy(m.poolRing[m.poolPos*ch:], cur)
	m.poolPos = (m.poolPos + 1) % m.poolWin
	invPool := float32(1.0) / float32(m.poolWin)

	logit := m.headBias
	hw := m.headWeight[:2*ch]
	for c := 0; c < ch; c++ {
		var pSum float32
		for p := 0; p < m.poolWin; p++ {
			pSum += m.poolRing[p*ch+c]
		}
		logit += hw[c]*cur[c] + hw[ch+c]*(pSum*invPool)
	}

	if logit > 30.0 {
		logit = 30.0
	} else if logit < -30.0 {
		logit = -30.0
	}
	return float32(1.0 / (1.0 + math.Exp(-float64(logit))))
}

// LoadOQMWModel reads an OQMW neural spotter file from disk safely with size bounds
// and wraps it in AcousticModel.
func LoadOQMWModel(path string, meta ModelMetadata) (*AcousticModel, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("nnet: OQMW path %q is a directory", path)
	}
	if info.Size() > maxOQMWFileBytes {
		return nil, fmt.Errorf("nnet: OQMW file %q size %d exceeds limit %d", path, info.Size(), maxOQMWFileBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxOQMWFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxOQMWFileBytes {
		return nil, fmt.Errorf("nnet: OQMW file %q exceeds limit %d", path, maxOQMWFileBytes)
	}
	return NewMixConvAcousticModel(data, meta)
}

// NewMixConvAcousticModel constructs a trained MixConvNet AcousticModel from OQMW bytes.
func NewMixConvAcousticModel(oqmwBytes []byte, meta ModelMetadata) (*AcousticModel, error) {
	mix, err := ParseOQMW(oqmwBytes)
	if err != nil {
		return nil, err
	}
	return &AcousticModel{
		metadata: meta,
		mix:      mix,
	}, nil
}
