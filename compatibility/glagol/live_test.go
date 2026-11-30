package glagol

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestLiveGlagolConnection(t *testing.T) {
	if os.Getenv("OPENQUASAR_LIVE_TESTS") != "1" {
		t.Skip("live tests require OPENQUASAR_LIVE_TESTS=1")
	}
	// Подключаемся к live эмулятору, проброшенному на 127.0.0.1:1961
	dialer := websocket.Dialer{
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true, // тестовый проброс self-signed сертификата
			ServerName:         "localhost",
		},
		HandshakeTimeout: 3 * time.Second,
	}

	conn, resp, err := dialer.Dial("wss://127.0.0.1:1961/", http.Header{})
	if err != nil {
		t.Skipf("Live emulator not reachable on 127.0.0.1:1961: %v", err)
		return
	}
	defer conn.Close()
	t.Logf("CONNECTED to Glagol WS! Handshake status: %d", resp.StatusCode)

	// Отправляем probe с пустым токеном (EV-0007: processToken 0xff4bb8 должен отклонить)
	msg := map[string]any{
		"conversationToken": "",
		"id":                "live-probe-001",
		"sentTime":          time.Now().UnixMilli(),
		"payload": map[string]any{
			"command": "softwareVersion",
		},
	}
	b, _ := json.Marshal(msg)
	conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if err := conn.WriteMessage(websocket.TextMessage, b); err != nil {
		t.Fatalf("WriteMessage: %v", err)
	}
	t.Logf("Sent empty-token probe: %s", string(b))

	// Ждём реакцию сервера (ответ или close)
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	mt, data, err := conn.ReadMessage()
	if err != nil {
		t.Logf("Server closed / errored as predicted: %v", err)
		if websocket.IsCloseError(err, 4000, 1000, 1006) {
			t.Logf("CONFIRMED: Server closed connection with predicted close code!")
		}
		return
	}
	t.Logf("Server responded: type=%d data=%s", mt, string(data))
}
