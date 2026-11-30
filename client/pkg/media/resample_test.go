package media

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
)

func stereoRamp(frames int) []byte {
	b := make([]byte, frames*4)
	for i := 0; i < frames; i++ {
		binary.LittleEndian.PutUint16(b[i*4:], uint16(i*100))
		binary.LittleEndian.PutUint16(b[i*4+2:], uint16(int16(-i*100)))
	}
	return b
}

type shortReader struct {
	io.Reader
	size int
}

func (r shortReader) Read(p []byte) (int, error) {
	if len(p) > r.size {
		p = p[:r.size]
	}
	return r.Reader.Read(p)
}
func readSmall(r io.Reader, size int) ([]byte, error) {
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
func TestResamplerReadBoundaryInvariant(t *testing.T) {
	for _, rates := range [][2]int{{44100, 48000}, {48000, 16000}} {
		src := stereoRamp(100)
		want, err := io.ReadAll(NewResampler(bytes.NewReader(src), rates[0], rates[1]))
		if err != nil {
			t.Fatal(err)
		}
		for _, inSize := range []int{1, 2, 3, 4, 8, 17} {
			for _, outSize := range []int{1, 2, 3, 4, 7, 512} {
				got, err := readSmall(NewResampler(shortReader{bytes.NewReader(src), inSize}, rates[0], rates[1]), outSize)
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("rates=%v in=%d out=%d: %v got=%x want=%x", rates, inSize, outSize, err, got, want)
				}
			}
		}
	}
}
func TestResamplerSampleValues(t *testing.T) {
	out, err := io.ReadAll(NewResampler(bytes.NewReader(stereoRamp(6)), 48000, 16000))
	if err != nil {
		t.Fatal(err)
	}
	want := append(stereoRamp(1), stereoRamp(4)[12:16]...)
	if !bytes.Equal(out, want) {
		t.Fatalf("got %x want %x", out, want)
	}
}

var sourceFailure = errors.New("source failure")

type failedReader struct{ done bool }

func (r *failedReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, sourceFailure
	}
	r.done = true
	return copy(p, stereoRamp(2)), sourceFailure
}
func TestResamplerPreservesSourceError(t *testing.T) {
	out, err := io.ReadAll(NewResampler(&failedReader{}, 44100, 48000))
	if !errors.Is(err, sourceFailure) || len(out) == 0 {
		t.Fatalf("out=%d err=%v", len(out), err)
	}
}
func TestResamplerRejectsPartialFrame(t *testing.T) {
	_, err := io.ReadAll(NewResampler(bytes.NewReader([]byte{1, 2, 3}), 44100, 48000))
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
}
func TestResampler44kTo48kLength(t *testing.T) {
	out, err := io.ReadAll(NewResampler(bytes.NewReader(stereoRamp(100)), 44100, 48000))
	if err != nil {
		t.Fatal(err)
	}
	if len(out)/4 != 109 {
		t.Fatalf("got %d frames", len(out)/4)
	}
}

func BenchmarkResampler44kTo48k(b *testing.B) {
	src := stereoRamp(44100) // 1s of 44.1kHz stereo
	out := make([]byte, 4096)
	b.SetBytes(int64(len(src)))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		r := NewResampler(bytes.NewReader(src), 44100, 48000)
		for {
			_, err := r.Read(out)
			if err != nil {
				break
			}
		}
	}
}

func BenchmarkResampler48kTo16k(b *testing.B) {
	src := stereoRamp(48000) // 1s of 48kHz stereo
	out := make([]byte, 4096)
	b.SetBytes(int64(len(src)))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		r := NewResampler(bytes.NewReader(src), 48000, 16000)
		for {
			_, err := r.Read(out)
			if err != nil {
				break
			}
		}
	}
}
