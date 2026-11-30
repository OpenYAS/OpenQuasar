package alice

import (
	"bufio"
	"net"
	"strings"
	"testing"
	"time"

	"openquasar/compatibility/ipc/asio"
)

func TestIPCServer_Broadcast(t *testing.T) {
	srv := NewIPCServer("127.0.0.1:0", nil)
	if err := srv.Start(); err != nil {
		t.Fatalf("failed to start IPC server: %v", err)
	}
	defer srv.Close()

	addr := srv.listener.Addr().String()

	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("failed to dial IPC server: %v", err)
	}
	defer conn.Close()

	time.Sleep(50 * time.Millisecond)

	msgText := "кикни вадима"
	srv.BroadcastText(msgText)

	// Чтение как строка через bufio (эмуляция netcat/sh)
	reader := bufio.NewReader(conn)
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("failed to read line: %v", err)
	}

	// Отсекаем непечатаемые символы (4 байта LE длины фрейма ASIO)
	cleanLine := strings.TrimSpace(strings.Map(func(r rune) rune {
		if r >= 32 || r == '\n' || r == '\t' {
			return r
		}
		return -1
	}, line))

	if cleanLine != msgText {
		t.Errorf("expected clean line %q, got %q", msgText, cleanLine)
	}

	// Проверяем декодирование как нативный ASIO фрейм
	fullBytes := []byte(line)
	frame, err := asio.DecodeFrame(fullBytes)
	if err == nil {
		expectedPayload := msgText + "\n"
		if string(frame.Payload) != expectedPayload {
			t.Errorf("expected ASIO payload %q, got %q", expectedPayload, string(frame.Payload))
		}
	}
}
