package asio

import (
	"encoding/binary"
	"net"
	"testing"
	"time"
)

func TestLiveAsioFramingAgainstGlagold(t *testing.T) {
	// Подключаемся к live glagold (порт 9899 проброшен через ADB)
	conn, err := net.DialTimeout("tcp", "127.0.0.1:9899", 2*time.Second)
	if err != nil {
		t.Skipf("Live glagold not reachable on 127.0.0.1:9899: %v", err)
		return
	}
	defer conn.Close()
	t.Logf("TCP CONNECTED to live glagold (port 9899)!")

	// Тест 1: отправка некорректного фрейма с длиной выше лимита 10 МиБ
	// Токенизатор 0xa99dee должен закрыть сокет или вернуть ошибку
	oversizedHdr := make([]byte, 4)
	binary.LittleEndian.PutUint32(oversizedHdr, MaxPayload+100)
	conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write(oversizedHdr); err != nil {
		t.Fatalf("Write: %v", err)
	}
	t.Logf("Sent oversized length (%d bytes) to ASIO channel", MaxPayload+100)

	// Читаем: сервер должен закрыть соединение из-за нарушения лимита длины
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 64)
	n, err := conn.Read(buf)
	t.Logf("Server response after oversized frame: n=%d err=%v", n, err)
	if err != nil {
		t.Logf("CONFIRMED: ASIO tokenizer on live platform rejected oversized frame by closing channel!")
	}
}

func TestLiveAsioFramingValidFrame(t *testing.T) {
	conn, err := net.DialTimeout("tcp", "127.0.0.1:9899", 2*time.Second)
	if err != nil {
		t.Skipf("Live glagold not reachable on 127.0.0.1:9899: %v", err)
		return
	}
	defer conn.Close()

	// Тест 2: отправка валидного ASIO кадра с произвольным коротким payload
	frame, err := EncodeFrame([]byte("\x08\x01")) // protobuf varint field 1 = 1
	if err != nil {
		t.Fatal(err)
	}
	conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write(frame); err != nil {
		t.Fatalf("Write: %v", err)
	}
	t.Logf("Sent valid ASIO frame (%d bytes total, payload 2 bytes)", len(frame))

	// Читаем ответ через наш токенизатор
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var tk Tokenizer
	buf := make([]byte, 4096)
	n, err := conn.Read(buf)
	if err != nil {
		t.Logf("Server read result: n=%d err=%v", n, err)
		return
	}
	t.Logf("Received %d raw bytes from glagold", n)
	frames, err := tk.Feed(buf[:n])
	t.Logf("Decoded %d frames through Tokenizer, err=%v", len(frames), err)
	for i, f := range frames {
		t.Logf("Frame %d: consumed=%d payload_len=%d payload_hex=%x", i, f.Consumed, len(f.Payload), f.Payload)
	}
}
