package uniproxy

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestFraming_ControlFrame(t *testing.T) {
	payload := []byte(`{"event":{"header":{"name":"Test"}}}`)
	encoded := EncodeControlFrame(payload)

	if len(encoded) != 4+len(payload) {
		t.Fatalf("expected len %d, got %d", 4+len(payload), len(encoded))
	}
	if !bytes.Equal(encoded[:4], []byte("AAPI")) {
		t.Fatalf("expected AAPI prefix, got %q", string(encoded[:4]))
	}

	frame, err := DecodeFrame(encoded)
	if err != nil {
		t.Fatalf("DecodeFrame error: %v", err)
	}
	if !frame.IsControl {
		t.Errorf("expected IsControl=true")
	}
	if !bytes.Equal(frame.Payload, payload) {
		t.Errorf("payload mismatch: got %s, want %s", string(frame.Payload), string(payload))
	}
}

func TestFraming_AudioFrame(t *testing.T) {
	audioChunk := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06}
	streamID := uint32(1042)

	encoded := EncodeAudioFrame(streamID, audioChunk)
	if len(encoded) != 4+len(audioChunk) {
		t.Fatalf("expected len %d, got %d", 4+len(audioChunk), len(encoded))
	}

	gotID := binary.BigEndian.Uint32(encoded[:4])
	if gotID != streamID {
		t.Fatalf("expected streamID %d, got %d", streamID, gotID)
	}

	frame, err := DecodeFrame(encoded)
	if err != nil {
		t.Fatalf("DecodeFrame error: %v", err)
	}
	if frame.IsControl {
		t.Errorf("expected IsControl=false for audio frame")
	}
	if frame.StreamID != streamID {
		t.Errorf("expected streamID %d, got %d", streamID, frame.StreamID)
	}
	if !bytes.Equal(frame.Payload, audioChunk) {
		t.Errorf("audio payload mismatch")
	}
}

func TestFraming_ShortFrame(t *testing.T) {
	shortData := []byte{0x41, 0x41} // 2 bytes
	_, err := DecodeFrame(shortData)
	if err == nil {
		t.Fatalf("expected error for frame < 4 bytes")
	}
}

func TestSanitizeUTF8_YoAndEncodings(t *testing.T) {
	// 1. Валидный UTF-8 должен возвращаться без изменений
	valid := "Привет, Ёлка и ёжик!"
	if got := SanitizeUTF8(valid); got != valid {
		t.Errorf("SanitizeUTF8(valid) = %q, want %q", got, valid)
	}

	// 2. Windows-1251 с буквами Ё (0xA8) и ё (0xB8)
	// "Ёлка": 0xA8, 0xEB, 0xEA, 0xE0
	cp1251Yo := string([]byte{0xA8, 0xEB, 0xEA, 0xE0})
	if got := SanitizeUTF8(cp1251Yo); got != "Ёлка" {
		t.Errorf("CP1251 'Ёлка' = %q, want 'Ёлка'", got)
	}

	// 3. CP866 с буквами Ё (0xF0) и ё (0xF1)
	// "Ёж": 0xF0, 0xA6
	cp866Yo := string([]byte{0xF0, 0xA6})
	if got := SanitizeUTF8(cp866Yo); got != "Ёж" {
		t.Errorf("CP866 'Ёж' = %q, want 'Ёж'", got)
	}
}
