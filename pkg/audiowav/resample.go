package audiowav

import (
	"encoding/binary"
	"io"
)

// Resampler linearly interpolates S16_LE PCM frames (mono or stereo).
// Source read boundaries and destination buffer sizes do not alter output values.
// Unconsumed frames remain in frames[head:] and phase stays re-based to [0, avail)
// so multi-day streams cannot overflow 32-bit counters or lose fractional precision.
type Resampler struct {
	src      io.Reader
	channels int
	frameB   int
	ratio    float64
	phase    float64
	frames   [][2]int16
	head     int
	inBuf    [8192]byte
	raw      [4]byte
	rawLen   int
	pending  []byte
	out      [4]byte
	err      error
	ended    bool
}

// NewResampler returns a streaming S16_LE stereo resampler from srcRate to dstRate.
// When srcRate == dstRate or either rate is non-positive, src is returned unchanged.
func NewResampler(src io.Reader, srcRate, dstRate int) io.Reader {
	return NewChannelResampler(src, srcRate, dstRate, 2)
}

// NewChannelResampler returns a streaming S16_LE resampler for 1 (mono) or 2 (stereo) channels.
func NewChannelResampler(src io.Reader, srcRate, dstRate, channels int) io.Reader {
	if srcRate == dstRate || srcRate <= 0 || dstRate <= 0 || (channels != 1 && channels != 2) {
		return src
	}
	return &Resampler{
		src:      src,
		channels: channels,
		frameB:   channels * 2,
		ratio:    float64(srcRate) / float64(dstRate),
		frames:   make([][2]int16, 0, 2064),
	}
}

// Reset clears buffered PCM and fractional phase to reuse the resampler on a new stream.
func (r *Resampler) Reset(src io.Reader) {
	r.src = src
	r.phase = 0
	r.frames = r.frames[:0]
	r.head = 0
	r.rawLen = 0
	r.pending = nil
	r.err = nil
	r.ended = false
}

func (r *Resampler) appendBytes(data []byte) {
	fb := r.frameB
	if r.rawLen > 0 {
		take := min(fb-r.rawLen, len(data))
		copy(r.raw[r.rawLen:], data[:take])
		r.rawLen += take
		data = data[take:]
		if r.rawLen == fb {
			r.decodeFrame(r.raw[:fb])
			r.rawLen = 0
		}
	}
	if r.channels == 2 {
		for len(data) >= 4 {
			r.frames = append(r.frames, [2]int16{
				int16(binary.LittleEndian.Uint16(data[:2])),
				int16(binary.LittleEndian.Uint16(data[2:4])),
			})
			data = data[4:]
		}
	} else {
		for len(data) >= 2 {
			v := int16(binary.LittleEndian.Uint16(data[:2]))
			r.frames = append(r.frames, [2]int16{v, v})
			data = data[2:]
		}
	}
	if len(data) > 0 {
		copy(r.raw[:], data)
		r.rawLen = len(data)
	}
}

func (r *Resampler) decodeFrame(b []byte) {
	v0 := int16(binary.LittleEndian.Uint16(b[:2]))
	if r.channels == 1 {
		r.frames = append(r.frames, [2]int16{v0, v0})
		return
	}
	v1 := int16(binary.LittleEndian.Uint16(b[2:4]))
	r.frames = append(r.frames, [2]int16{v0, v1})
}

func (r *Resampler) fill(needIdx int) {
	for len(r.frames)-r.head <= needIdx && !r.ended {
		if r.head > 0 {
			rem := copy(r.frames, r.frames[r.head:])
			r.frames = r.frames[:rem]
			r.head = 0
		}
		n, err := r.src.Read(r.inBuf[:])
		if n > 0 {
			r.appendBytes(r.inBuf[:n])
		}
		if err != nil {
			r.ended = true
			r.err = err
			if err == io.EOF && r.rawLen != 0 {
				r.err = io.ErrUnexpectedEOF
			}
		} else if n == 0 {
			r.ended = true
			r.err = io.ErrNoProgress
		}
	}
}

func (r *Resampler) nextInto(dst []byte) bool {
	i := int(r.phase)
	if len(r.frames)-r.head <= i+1 && !r.ended {
		r.fill(i + 1)
	}
	avail := len(r.frames) - r.head
	if i >= avail {
		return false
	}
	a := r.frames[r.head+i]
	b := a
	if i+1 < avail {
		b = r.frames[r.head+i+1]
	}
	frac := r.phase - float64(i)
	l := int16(float64(a[0])*(1-frac) + float64(b[0])*frac)
	binary.LittleEndian.PutUint16(dst[0:2], uint16(l))
	if r.channels == 2 {
		rv := int16(float64(a[1])*(1-frac) + float64(b[1])*frac)
		binary.LittleEndian.PutUint16(dst[2:4], uint16(rv))
	}

	r.phase += r.ratio
	drop := min(int(r.phase), avail)
	if drop > 0 {
		r.head += drop
		r.phase -= float64(drop)
		if r.head == len(r.frames) {
			r.head = 0
			r.frames = r.frames[:0]
		}
	}
	return true
}

// Read writes resampled S16_LE frames into p.
func (r *Resampler) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	fb := r.frameB
	n := 0
	if len(r.pending) > 0 {
		k := copy(p, r.pending)
		r.pending = r.pending[k:]
		n += k
	}
	for len(p)-n >= fb {
		if !r.nextInto(p[n : n+fb]) {
			if n > 0 {
				return n, nil
			}
			if r.err != nil {
				return 0, r.err
			}
			return 0, io.EOF
		}
		n += fb
	}
	for n < len(p) {
		if !r.nextInto(r.out[:fb]) {
			if n > 0 {
				return n, nil
			}
			if r.err != nil {
				return 0, r.err
			}
			return 0, io.EOF
		}
		k := copy(p[n:], r.out[:fb])
		r.pending = r.out[k:fb]
		n += k
	}
	return n, nil
}
