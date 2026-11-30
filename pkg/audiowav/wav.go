// Package audiowav validates the bounded PCM format used by the speech bridge.
package audiowav

import (
	"encoding/binary"
	"errors"
)

const MaxBytes = 4 << 20

var ErrInvalid = errors.New("invalid PCM16 WAV")

type Format struct {
	SampleRate int
	Channels   int
}

func Parse(data []byte) (Format, error) {
	format, _, err := PCM16(data)
	return format, err
}

// PCM16 returns the format and a view into the validated sample data.
func PCM16(data []byte) (Format, []byte, error) {
	if len(data) < 44 || len(data) > MaxBytes || string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" ||
		uint64(binary.LittleEndian.Uint32(data[4:8]))+8 != uint64(len(data)) {
		return Format{}, nil, ErrInvalid
	}
	var format Format
	var samples []byte
	for offset := 12; offset < len(data); {
		if offset+8 > len(data) {
			return Format{}, nil, ErrInvalid
		}
		size := int(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		if size < 0 || size > len(data)-offset-8 {
			return Format{}, nil, ErrInvalid
		}
		chunk := data[offset+8 : offset+8+size]
		switch string(data[offset : offset+4]) {
		case "fmt ":
			if len(chunk) < 16 || format.SampleRate != 0 || binary.LittleEndian.Uint16(chunk[:2]) != 1 ||
				binary.LittleEndian.Uint16(chunk[14:16]) != 16 {
				return Format{}, nil, ErrInvalid
			}
			format = Format{Channels: int(binary.LittleEndian.Uint16(chunk[2:4])), SampleRate: int(binary.LittleEndian.Uint32(chunk[4:8]))}
			block := format.Channels * 2
			if format.Channels < 1 || format.Channels > 2 || format.SampleRate < 8000 || format.SampleRate > 192000 ||
				int(binary.LittleEndian.Uint16(chunk[12:14])) != block ||
				int(binary.LittleEndian.Uint32(chunk[8:12])) != format.SampleRate*block {
				return Format{}, nil, ErrInvalid
			}
		case "data":
			if size == 0 || samples != nil {
				return Format{}, nil, ErrInvalid
			}
			samples = chunk
		}
		offset += 8 + size + (size & 1)
		if offset > len(data) {
			return Format{}, nil, ErrInvalid
		}
	}
	if format.Channels == 0 || len(samples) == 0 || len(samples)%(format.Channels*2) != 0 {
		return Format{}, nil, ErrInvalid
	}
	return format, samples, nil
}
