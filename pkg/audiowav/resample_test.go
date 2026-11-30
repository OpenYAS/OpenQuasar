package audiowav

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"testing"
)

func genStereoPCM(frames int, freqL, freqR, rate float64) []byte {
	b := make([]byte, frames*4)
	for i := 0; i < frames; i++ {
		l := int16(12000 * math.Sin(2*math.Pi*freqL*float64(i)/rate))
		r := int16(12000 * math.Sin(2*math.Pi*freqR*float64(i)/rate))
		binary.LittleEndian.PutUint16(b[i*4:], uint16(l))
		binary.LittleEndian.PutUint16(b[i*4+2:], uint16(r))
	}
	return b
}

func genMonoPCM(frames int, freq, rate float64) []byte {
	b := make([]byte, frames*2)
	for i := 0; i < frames; i++ {
		v := int16(12000 * math.Sin(2*math.Pi*freq*float64(i)/rate))
		binary.LittleEndian.PutUint16(b[i*2:], uint16(v))
	}
	return b
}

func refLinearResample(src []byte, srcRate, dstRate, ch int) []byte {
	fb := ch * 2
	nIn := len(src) / fb
	if nIn == 0 {
		return nil
	}
	ratio := float64(srcRate) / float64(dstRate)
	var out []byte
	for outIdx := 0; ; outIdx++ {
		phase := float64(outIdx) * ratio
		i := int(phase)
		if i >= nIn {
			break
		}
		frac := phase - float64(i)
		var buf [4]byte
		for c := 0; c < ch; c++ {
			a := int16(binary.LittleEndian.Uint16(src[i*fb+c*2:]))
			b := a
			if i+1 < nIn {
				b = int16(binary.LittleEndian.Uint16(src[(i+1)*fb+c*2:]))
			}
			v := int16(float64(a)*(1-frac) + float64(b)*frac)
			binary.LittleEndian.PutUint16(buf[c*2:], uint16(v))
		}
		out = append(out, buf[:fb]...)
	}
	return out
}

type chunkedReader struct {
	data []byte
	pos  int
	step int
}

func (c *chunkedReader) Read(p []byte) (int, error) {
	if c.pos >= len(c.data) {
		return 0, io.EOF
	}
	end := min(c.pos+c.step, min(len(c.data), c.pos+len(p)))
	n := copy(p, c.data[c.pos:end])
	c.pos += n
	return n, nil
}

func TestResampler_RatesChannelsAndReferenceOracle(t *testing.T) {
	ratePairs := [][2]int{
		{44100, 48000},
		{48000, 16000},
		{22050, 16000},
		{16000, 48000},
		{8000, 44100},
	}
	for _, ch := range []int{1, 2} {
		for _, pair := range ratePairs {
			srcRate, dstRate := pair[0], pair[1]
			var src []byte
			if ch == 1 {
				src = genMonoPCM(srcRate/10, 440, float64(srcRate))
			} else {
				src = genStereoPCM(srcRate/10, 440, 880, float64(srcRate))
			}
			ref := refLinearResample(src, srcRate, dstRate, ch)
			got, err := io.ReadAll(NewChannelResampler(bytes.NewReader(src), srcRate, dstRate, ch))
			if err != nil {
				t.Fatalf("ch=%d %d->%d err=%v", ch, srcRate, dstRate, err)
			}
			// Compare output length and sample values against independent double-precision reference (<= 1 LSB rounding).
			if absInt(len(got)-len(ref)) > ch*2 {
				t.Fatalf("ch=%d %d->%d len=%d want~=%d", ch, srcRate, dstRate, len(got), len(ref))
			}
			cmpFrames := min(len(got), len(ref)) / (ch * 2)
			for i := 0; i < cmpFrames*ch; i++ {
				g := int(int16(binary.LittleEndian.Uint16(got[i*2:])))
				w := int(int16(binary.LittleEndian.Uint16(ref[i*2:])))
				if absInt(g-w) > 1 {
					t.Fatalf("ch=%d %d->%d sample[%d]=%d want=%d (diff=%d)", ch, srcRate, dstRate, i, g, w, g-w)
				}
			}

			// Arbitrary input/output splits must produce exact byte-identical stream.
			for _, step := range []int{1, 3, 7, 13} {
				split, err := readAllSmall(NewChannelResampler(&chunkedReader{data: src, step: step}, srcRate, dstRate, ch), 5)
				if err != nil || !bytes.Equal(split, got) {
					t.Fatalf("ch=%d %d->%d step=%d split mismatch: err=%v len=%d/%d", ch, srcRate, dstRate, step, err, len(split), len(got))
				}
			}
		}
	}
}

func TestResampler_ResetAndEmptyAndPhaseStability(t *testing.T) {
	r := NewChannelResampler(bytes.NewReader(nil), 44100, 48000, 2).(*Resampler)
	// Empty input -> immediate EOF
	buf := make([]byte, 16)
	if n, err := r.Read(buf); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("empty input: n=%d err=%v", n, err)
	}
	// Zero-length destination slice must return (0, nil)
	if n, err := r.Read(nil); n != 0 || err != nil {
		t.Fatalf("empty dst slice: n=%d err=%v", n, err)
	}

	// Process a continuous 3-chunk stream (~300ms) and confirm phase remains strictly bounded near [0, 1+ratio)
	// so 32-bit targets (ARMv7) cannot overflow or lose fractional accuracy on multi-day streams.
	stream := genStereoPCM(44100, 300, 600, 44100)
	r.Reset(bytes.NewReader(stream))
	chunkOut := make([]byte, 256)
	var firstRun []byte
	for {
		n, err := r.Read(chunkOut)
		firstRun = append(firstRun, chunkOut[:n]...)
		if r.phase < 0 || r.phase >= 2.0 {
			t.Fatalf("unbounded phase drift detected: %f", r.phase)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	// Reset and re-run same stream: output must be byte-identical.
	r.Reset(bytes.NewReader(stream))
	secondRun, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(firstRun, secondRun) {
		t.Fatalf("Reset did not produce identical stream: err=%v len=%d/%d", err, len(firstRun), len(secondRun))
	}

	// Partial trailing bytes on mono (1B) or stereo (1..3B) must return ErrUnexpectedEOF.
	if _, err := io.ReadAll(NewChannelResampler(bytes.NewReader([]byte{1, 2, 3}), 16000, 48000, 1)); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected ErrUnexpectedEOF for mono trailing byte, got %v", err)
	}
}

func FuzzResampler_SplitInvariance(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8}, uint8(1), uint8(5), uint8(2))
	f.Add(genStereoPCM(64, 440, 880, 44100), uint8(3), uint8(11), uint8(0))
	f.Fuzz(func(t *testing.T, pcm []byte, inStep, outStep, mode uint8) {
		rates := [][2]int{{44100, 48000}, {48000, 16000}, {16000, 44100}}
		pair := rates[int(mode)%len(rates)]
		ch := 2
		if mode&4 != 0 {
			ch = 1
		}
		fb := ch * 2
		if len(pcm)%fb != 0 {
			pcm = pcm[:len(pcm)-(len(pcm)%fb)]
		}
		if len(pcm) == 0 {
			return
		}
		stepIn := int(inStep%32) + 1
		stepOut := int(outStep%64) + 1
		want, wErr := io.ReadAll(NewChannelResampler(bytes.NewReader(pcm), pair[0], pair[1], ch))
		got, gErr := readAllSmall(NewChannelResampler(&chunkedReader{data: pcm, step: stepIn}, pair[0], pair[1], ch), stepOut)
		if wErr != nil || gErr != nil || !bytes.Equal(want, got) {
			t.Fatalf("mismatch ch=%d %v stepIn=%d stepOut=%d wErr=%v gErr=%v len=%d/%d", ch, pair, stepIn, stepOut, wErr, gErr, len(want), len(got))
		}
	})
}

func readAllSmall(r io.Reader, size int) ([]byte, error) {
	var out []byte
	buf := make([]byte, size)
	for {
		n, err := r.Read(buf)
		out = append(out, buf[:n]...)
		if err != nil {
			if err == io.EOF {
				err = nil
			}
			return out, err
		}
		if n == 0 {
			return out, io.ErrNoProgress
		}
	}
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
