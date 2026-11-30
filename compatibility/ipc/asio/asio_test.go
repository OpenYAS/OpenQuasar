package asio

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	f, err := EncodeFrame([]byte("hello quasar"))
	if err != nil {
		t.Fatal(err)
	}
	if len(f) != 4+12 {
		t.Fatalf("frame size %d", len(f))
	}
	if binary.LittleEndian.Uint32(f[:4]) != 12 {
		t.Fatalf("LE length wrong: %d", binary.LittleEndian.Uint32(f[:4]))
	}
	got, err := DecodeFrame(f)
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Payload) != "hello quasar" || got.Consumed != 16 {
		t.Fatalf("decode mismatch: %+v", got)
	}
}

func TestTwoFramesOneBuffer(t *testing.T) {
	a, _ := EncodeFrame([]byte("first"))
	b, _ := EncodeFrame([]byte("second-longer"))
	buf := append(append([]byte{}, a...), b...)
	f1, err := DecodeFrame(buf)
	if err != nil {
		t.Fatal(err)
	}
	f2, err := DecodeFrame(buf[f1.Consumed:])
	if err != nil {
		t.Fatal(err)
	}
	if string(f1.Payload) != "first" || string(f2.Payload) != "second-longer" {
		t.Fatalf("frames: %q %q", f1.Payload, f2.Payload)
	}
}

func TestIncomplete(t *testing.T) {
	f, _ := EncodeFrame(make([]byte, 100))
	if _, err := DecodeFrame(f[:50]); err != ErrNeedMore {
		t.Fatalf("want ErrNeedMore, got %v", err)
	}
	if _, err := DecodeFrame(f[:3]); err != ErrNeedMore {
		t.Fatalf("header incomplete: %v", err)
	}
}

func TestLimitMatchesOriginal(t *testing.T) {
	if MaxPayload != 0x00A00000 {
		t.Fatalf("limit drifted from original tokenizer")
	}
	hdr := make([]byte, 4)
	binary.LittleEndian.PutUint32(hdr, MaxPayload+1)
	if _, err := DecodeFrame(hdr); err != ErrTooLarge {
		t.Fatalf("want ErrTooLarge, got %v", err)
	}
	if _, err := EncodeFrame(make([]byte, MaxPayload+1)); err == nil {
		t.Fatal("encode allowed oversized payload")
	}
}

func TestTokenizerChunks(t *testing.T) {
	var tk Tokenizer
	a, _ := EncodeFrame([]byte("alpha"))
	b, _ := EncodeFrame(bytes.Repeat([]byte{0xAB}, 5000))
	stream := append(append([]byte{}, a...), b...)
	var frames []Frame
	for i := 0; i < len(stream); i += 7 { // неудачный размер чанка
		end := i + 7
		if end > len(stream) {
			end = len(stream)
		}
		fs, err := tk.Feed(stream[i:end])
		if err != nil {
			t.Fatal(err)
		}
		frames = append(frames, fs...)
	}
	if len(frames) != 2 {
		t.Fatalf("frames=%d pending=%d", len(frames), tk.Pending())
	}
	if string(frames[0].Payload) != "alpha" || len(frames[1].Payload) != 5000 {
		t.Fatal("payload mismatch")
	}
	if tk.Pending() != 0 {
		t.Fatalf("pending=%d", tk.Pending())
	}
}

func TestFramingGoldenVectorsWithRustClient(t *testing.T) {
	// Точный золотой вектор из ../CLIENT/rust/tests/protocol.rs:
	// b"\x03\x00\x00\x00abc\x02\x00\x00\x00de\x00\x00\x00\x00"
	golden := []byte("\x03\x00\x00\x00abc\x02\x00\x00\x00de\x00\x00\x00\x00")

	var tk Tokenizer
	frames, err := tk.Feed(golden)
	if err != nil {
		t.Fatalf("Feed error: %v", err)
	}
	if len(frames) != 3 {
		t.Fatalf("expected 3 frames, got %d", len(frames))
	}
	if string(frames[0].Payload) != "abc" {
		t.Errorf("frame 0: expected 'abc', got %q", frames[0].Payload)
	}
	if string(frames[1].Payload) != "de" {
		t.Errorf("frame 1: expected 'de', got %q", frames[1].Payload)
	}
	if len(frames[2].Payload) != 0 {
		t.Errorf("frame 2: expected empty payload, got %d bytes", len(frames[2].Payload))
	}

	// Сверка кодирования с Rust
	encoded, err := EncodeFrame([]byte("abc"))
	if err != nil {
		t.Fatalf("EncodeFrame error: %v", err)
	}
	expected := []byte("\x03\x00\x00\x00abc")
	if !bytes.Equal(encoded, expected) {
		t.Errorf("encoded frame mismatch: %x != %x", encoded, expected)
	}
}
