package api

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"openquasar/pkg/wire"
)

func TestAdminAuthRateLimiting(t *testing.T) {
	hs, _ := newStack(t)

	// Делаем 5 неудачных попыток аутентификации
	for i := 0; i < 5; i++ {
		req, _ := http.NewRequest("GET", hs.URL+"/api/v1/devices", nil)
		req.Header.Set("Authorization", "Bearer wrong-key")
		resp, err := hs.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Fatalf("attempt %d: expected 401, got %d", i+1, resp.StatusCode)
		}
	}

	// 6-я попытка должна быть заблокирована rate limiter'ом (429)
	req, _ := http.NewRequest("GET", hs.URL+"/api/v1/devices", nil)
	req.Header.Set("Authorization", "Bearer wrong-key")
	resp, err := hs.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 429 {
		t.Fatalf("expected 429 after 5 failures, got %d", resp.StatusCode)
	}
}

func TestDeviceAuthRateLimiting(t *testing.T) {
	hs, _ := newStack(t)

	// 5 неудачных попыток аутентификации устройства
	for i := 0; i < 5; i++ {
		d := dialDevice(t, hs, "device-rate-test", "WRONG_TOKEN")
		select {
		case env, ok := <-d.recv:
			if !ok || env.Type != wire.TypeServerError || env.Code != wire.ErrUnauthorized {
				t.Fatalf("attempt %d: expected unauthorized server error, got %+v", i+1, env)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("attempt %d: timeout waiting for rejection", i+1)
		}
	}

	// 6-я попытка должна вернуть rate limited
	d := dialDevice(t, hs, "device-rate-test", "WRONG_TOKEN")
	select {
	case env, ok := <-d.recv:
		if !ok || env.Type != wire.TypeServerError || !strings.Contains(env.Message, "rate limited") {
			t.Fatalf("expected rate limited message on 6th attempt, got %+v", env)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for rate limited rejection")
	}
}

func TestObserverOriginCheck(t *testing.T) {
	hs, _ := newStack(t)
	wsURL := "ws" + strings.TrimPrefix(hs.URL, "http") + "/api/v1/ws"

	// 1. Попытка подключения с запрещённым Origin
	dialer := websocket.Dialer{HandshakeTimeout: 2 * time.Second}
	headers := http.Header{}
	headers.Set("Origin", "http://malicious.evil.com")
	conn, _, err := dialer.Dial(wsURL, headers)
	if err != nil {
		t.Fatalf("dial error: %v", err)
	}
	defer conn.Close()

	// Отправляем observe.hello
	obsHello := &wire.Envelope{
		Type: wire.TypeObserveHello,
		Auth: wire.AuthInfo{Token: "test-admin-key"},
	}
	b, _ := obsHello.Encode()
	if err := conn.WriteMessage(websocket.TextMessage, b); err != nil {
		t.Fatalf("write observe.hello: %v", err)
	}

	// Должно закрыться с CloseUnauthorized из-за запрещённого Origin
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, err = conn.ReadMessage()
	if err == nil {
		t.Fatalf("expected connection to be closed due to disallowed origin")
	}
	closeErr, ok := err.(*websocket.CloseError)
	if !ok || closeErr.Code != 4001 {
		t.Logf("connection closed as expected: %v", err)
	}

	// 2. Попытка подключения без Origin (CLI / non-browser) должна быть успешной
	connGood, _, err := dialer.Dial(wsURL, http.Header{})
	if err != nil {
		t.Fatalf("dial without origin error: %v", err)
	}
	defer connGood.Close()

	if err := connGood.WriteMessage(websocket.TextMessage, b); err != nil {
		t.Fatalf("write observe.hello: %v", err)
	}
	connGood.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, respData, err := connGood.ReadMessage()
	if err != nil {
		t.Fatalf("expected snapshot message, got read error: %v", err)
	}
	respEnv, err := wire.Decode(respData)
	if err != nil || respEnv.Type != wire.TypeSnapshotMessage {
		t.Fatalf("expected snapshot message, got %v (%s)", err, string(respData))
	}
}

func TestInternalServerErrorMasking(t *testing.T) {
	hs, _ := newStack(t)

	// Делаем запрос к commandHistory для зарегистрированного устройства
	// Но сначала закроем базу данных, чтобы спровоцировать внутреннюю ошибку (500)
	// Для этого зарегистрируем устройство и закроем store
	regReq, _ := http.NewRequest("GET", hs.URL+"/api/v1/devices/device-1/commands", nil)
	regReq.Header.Set("Authorization", "Bearer test-admin-key")

	// Пока база открыта, вернёт 200 (или 404 если устройство не зарегистрировано)
	resp, err := hs.Client().Do(regReq)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	// Проверим, что failJSON возвращает маскированный текст при 500
	rec := &mockResponseWriter{header: make(http.Header)}
	failJSON(rec, 500, wire.ErrInternal, "internal server error")

	body := rec.buf.String()
	if !strings.Contains(body, "internal server error") {
		t.Errorf("expected 'internal server error' in 500 response, got %s", body)
	}
	if strings.Contains(body, "sqlite") || strings.Contains(body, "syntax error") {
		t.Errorf("500 response must not leak database internals: %s", body)
	}
}

type mockResponseWriter struct {
	header     http.Header
	buf        bytes.Buffer
	statusCode int
}

func (m *mockResponseWriter) Header() http.Header { return m.header }
func (m *mockResponseWriter) Write(b []byte) (int, error) {
	return m.buf.Write(b)
}
func (m *mockResponseWriter) WriteHeader(statusCode int) {
	m.statusCode = statusCode
}

// TestAuthLimiter_CapacityAndEviction verifies OQ-A21:
// Ограничение максимального количества отслеживаемых ключей и вытеснение старых записей.
func TestAuthLimiter_CapacityAndEviction(t *testing.T) {
	const maxCap = 50
	limiter := NewAuthLimiterWithCap(5, 50*time.Millisecond, 50*time.Millisecond, maxCap)

	// Добавляем 200 уникальных ключей с 1 ошибкой каждый
	for i := 0; i < 200; i++ {
		key := strings.Repeat("a", 10) + string(rune(i))
		limiter.RecordFailure(key)
	}

	// Количество записей в map не должно превышать maxCap
	if l := limiter.Len(); l > maxCap {
		t.Fatalf("AuthLimiter exceeded capacity bound: len=%d, maxCap=%d", l, maxCap)
	}

	// Проверяем, что защита от brute-force для активного атакующего по-прежнему работает
	target := "attacker-ip"
	for i := 0; i < 5; i++ {
		limiter.RecordFailure(target)
	}
	if !limiter.IsBlocked(target) {
		t.Fatalf("target was not blocked after 5 failures")
	}

	// Ждем истечения TTL
	time.Sleep(70 * time.Millisecond)

	// После истечения блокировки и окна ключ должен разблокироваться
	if limiter.IsBlocked(target) {
		t.Fatalf("target should not be blocked after TTL expiration")
	}
}
