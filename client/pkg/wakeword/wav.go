package wakeword

import (
	"encoding/binary"
	"fmt"
	"os"
)

// writeWav пишет PCM16 LE моно WAV-файл (16 кГц).
func writeWav(path string, samples []int16, sampleRate int) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	dataLen := len(samples) * 2
	write := func(b []byte) {
		_, _ = f.Write(b)
	}
	// RIFF header
	write([]byte("RIFF"))
	var u32 [4]byte
	binary.LittleEndian.PutUint32(u32[:], uint32(36+dataLen))
	write(u32[:])
	write([]byte("WAVEfmt "))
	binary.LittleEndian.PutUint32(u32[:], 16) // PCM fmt chunk size
	write(u32[:])
	fmtHdr := make([]byte, 16)
	binary.LittleEndian.PutUint16(fmtHdr[0:], 1) // PCM
	binary.LittleEndian.PutUint16(fmtHdr[2:], 1) // mono
	binary.LittleEndian.PutUint32(fmtHdr[4:], uint32(sampleRate))
	binary.LittleEndian.PutUint32(fmtHdr[8:], uint32(sampleRate*2))
	binary.LittleEndian.PutUint16(fmtHdr[12:], 2) // block align
	binary.LittleEndian.PutUint16(fmtHdr[14:], 16)
	write(fmtHdr)
	write([]byte("data"))
	binary.LittleEndian.PutUint32(u32[:], uint32(dataLen))
	write(u32[:])

	pcm := make([]byte, dataLen)
	for i, v := range samples {
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(v))
	}
	write(pcm)
	return f.Close()
}

// readWav читает PCM16 моно WAV и возвращает сэмплы и частоту дискретизации.
func readWav(path string) ([]int16, int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, err
	}
	if len(b) < 44 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, 0, fmt.Errorf("wav: not a RIFF/WAVE file: %s", path)
	}
	sampleRate := 16000
	pos := 12
	var pcm []byte
	for pos+8 <= len(b) {
		id := string(b[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(b[pos+4 : pos+8]))
		body := pos + 8
		if body+size > len(b) {
			return nil, 0, fmt.Errorf("wav: truncated chunk %s", id)
		}
		switch id {
		case "fmt ":
			audioFormat := binary.LittleEndian.Uint16(b[body:])
			channels := binary.LittleEndian.Uint16(b[body+2:])
			sampleRate = int(binary.LittleEndian.Uint32(b[body+4:]))
			bits := binary.LittleEndian.Uint16(b[body+14:])
			if audioFormat != 1 || channels != 1 || bits != 16 {
				return nil, 0, fmt.Errorf("wav: expected PCM16 mono, got fmt=%d ch=%d bits=%d", audioFormat, channels, bits)
			}
		case "data":
			pcm = b[body : body+size]
		}
		pos = body + size
		if size%2 == 1 {
			pos++
		}
	}
	if len(pcm) == 0 {
		return nil, 0, fmt.Errorf("wav: no data chunk: %s", path)
	}
	out := make([]int16, len(pcm)/2)
	for i := range out {
		out[i] = int16(binary.LittleEndian.Uint16(pcm[i*2:]))
	}
	return out, sampleRate, nil
}
