package asio

import (
	"encoding/hex"
	"testing"
)

func FuzzAsioFraming(f *testing.F) {
	seeds := [][]byte{
		{0x00, 0x00, 0x00, 0x00},
		{0x05, 0x00, 0x00, 0x00, 'h', 'e', 'l', 'l', 'o'},
		{0x00, 0x00, 0xa0, 0x00},       // Exact limit 10 MiB
		{0x01, 0x00, 0xa0, 0x00},       // Exceeds limit
		{0xff, 0xff, 0xff, 0xff},       // Max uint32
		{0x02, 0x00, 0x00, 0x00, 0x42}, // Incomplete
	}

	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		// 1. DecodeFrame
		_, _ = DecodeFrame(data)

		// 2. Tokenizer feed
		var tk Tokenizer
		_, _ = tk.Feed(data)
	})
}

func FuzzQuasarMessageUnmarshal(f *testing.F) {
	observedHex := "e20f0b420931302e302e322e3135e80f52"
	obsBytes, _ := hex.DecodeString(observedHex)

	seeds := [][]byte{
		obsBytes,
		{0x08, 0x01},       // Field 1 = 1
		{0xe8, 0x0f, 0x52}, // Field 253 = 82
		{0x00},
		{0xff, 0xff},
		{},
	}

	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		msg, err := Unmarshal(data)
		if err == nil && msg != nil {
			// Roundtrip marshal test
			_, _ = msg.Marshal()
		}
	})
}
