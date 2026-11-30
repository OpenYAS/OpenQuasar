package glagol

// Regression tests for the two independent trust mechanisms of the Glagol
// server: offline local tokens (ValidTokens) and the cloud Verifier.
// All tests run in-memory — no real cloud services are contacted.

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"log"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// fakeVerifier is a controllable TokenVerifier: it can accept, deny, fail
// with an error (simulating cloud unavailability) or hang (simulating a
// timeout). It counts every call.
type fakeVerifier struct {
	valid bool
	err   error
	delay time.Duration
	calls int
}

func (f *fakeVerifier) VerifyToken(ctx context.Context, token, deviceID string) (bool, error) {
	f.calls++
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	if f.err != nil {
		return false, f.err
	}
	return f.valid, nil
}

func authServer(cfg ServerConfig) *Server {
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "127.0.0.1:1961"
	}
	return NewServer(cfg, &mockBackend{}, nil)
}

// 1. Корректный локальный токен при отсутствии verifier.
func TestAuth_LocalTokenWithoutVerifier(t *testing.T) {
	s := authServer(ServerConfig{ValidTokens: map[string]bool{"local-secret": true}})
	if !s.validateTokenContext(context.Background(), "local-secret") {
		t.Fatal("valid local token must be accepted without any verifier")
	}
}

// 2. Корректный локальный токен при наличии verifier: принимается,
// причём verifier не вызывается вовсе (локальное доверие первично).
func TestAuth_LocalTokenWithVerifier(t *testing.T) {
	v := &fakeVerifier{valid: false} // облако сказало бы «нет» — неважно
	s := authServer(ServerConfig{
		ValidTokens: map[string]bool{"local-secret": true},
		Verifier:    v,
	})
	if !s.validateTokenContext(context.Background(), "local-secret") {
		t.Fatal("valid local token must be accepted even when a verifier is configured")
	}
	if v.calls != 0 {
		t.Fatalf("cloud verifier must not be consulted for a local token, calls=%d", v.calls)
	}
}

// 3. Корректный локальный токен при недоступном облаке (ошибка сети).
func TestAuth_LocalTokenWhenCloudUnavailable(t *testing.T) {
	v := &fakeVerifier{err: errors.New("dial: network is unreachable")}
	s := authServer(ServerConfig{
		ValidTokens: map[string]bool{"local-secret": true},
		Verifier:    v,
	})
	if !s.validateTokenContext(context.Background(), "local-secret") {
		t.Fatal("valid local token must work while the cloud is unreachable")
	}
}

// 4. Корректный локальный токен при отказе облачного verifier.
func TestAuth_LocalTokenWhenCloudDenies(t *testing.T) {
	v := &fakeVerifier{valid: false}
	s := authServer(ServerConfig{
		ValidTokens: map[string]bool{"local-secret": true},
		Verifier:    v,
	})
	if !s.validateTokenContext(context.Background(), "local-secret") {
		t.Fatal("valid local token must work when the cloud verifier denies other tokens")
	}
}

// 5. Корректный облачный токен принимается после успешной проверки.
func TestAuth_CloudTokenAccepted(t *testing.T) {
	v := &fakeVerifier{valid: true}
	s := authServer(ServerConfig{
		ValidTokens: map[string]bool{"other-local": true},
		Verifier:    v,
		DeviceID:    "dev-1",
	})
	if !s.validateTokenContext(context.Background(), "cloud-issued-token") {
		t.Fatal("token accepted by the cloud verifier must be allowed")
	}
	if v.calls != 1 {
		t.Fatalf("expected exactly one verifier call, got %d", v.calls)
	}
}

// 6. Некорректный облачный токен отклоняется.
func TestAuth_CloudTokenRejected(t *testing.T) {
	v := &fakeVerifier{valid: false}
	s := authServer(ServerConfig{
		ValidTokens: map[string]bool{"other-local": true},
		Verifier:    v,
		DeviceID:    "dev-1",
	})
	if s.validateTokenContext(context.Background(), "revoked-token") {
		t.Fatal("token denied by the cloud verifier must not be allowed")
	}
}

// 7. Полностью неизвестный токен: ни локальный, ни признанный облаком — DENY
// при любом исходе verifier (и отказе, и ошибке).
func TestAuth_UnknownTokenAlwaysDenied(t *testing.T) {
	for name, v := range map[string]*fakeVerifier{
		"cloud-denies":      {valid: false},
		"cloud-unavailable": {err: errors.New("timeout")},
	} {
		s := authServer(ServerConfig{ValidTokens: map[string]bool{"local-secret": true}, Verifier: v})
		if s.validateTokenContext(context.Background(), "totally-unknown") {
			t.Fatalf("%s: unknown token must be denied", name)
		}
	}
}

// 8. Пустой токен всегда DENY.
func TestAuth_EmptyTokenDenied(t *testing.T) {
	s := authServer(ServerConfig{
		ValidTokens: map[string]bool{"local-secret": true},
		Verifier:    &fakeVerifier{valid: true},
	})
	if s.validateTokenContext(context.Background(), "") {
		t.Fatal("empty token must be denied")
	}
}

// 9. Нет ни локальных токенов, ни verifier — fail-closed DENY.
func TestAuth_FailClosedWithoutAnyMechanism(t *testing.T) {
	s := authServer(ServerConfig{})
	if s.validateTokenContext(context.Background(), "any-token") {
		t.Fatal("without ValidTokens and without a verifier every token must be denied")
	}
}

// 10. Таймаут облачного verifier: DENY за ограниченное время, без зависания.
func TestAuth_VerifierTimeoutDeniedPromptly(t *testing.T) {
	v := &fakeVerifier{delay: 5 * time.Second} // дольше внутреннего таймаута
	s := authServer(ServerConfig{
		ValidTokens: map[string]bool{"local-secret": true},
		Verifier:    v,
		DeviceID:    "dev-1",
	})
	start := time.Now()
	ok := s.validateTokenContext(context.Background(), "cloud-token")
	elapsed := time.Since(start)
	if ok {
		t.Fatal("hung verifier must not authorize a token")
	}
	if elapsed > 4*time.Second {
		t.Fatalf("verifier timeout must bound the check (~3s), took %v", elapsed)
	}
}

// 11. Токены не попадают в диагностические сообщения: ни облачный секретный,
// ни неверный, ни значения из списка локальных.
func TestAuth_NoTokenLeakageInLogs(t *testing.T) {
	var buf bytes.Buffer
	s := NewServer(ServerConfig{
		ListenAddr:  "127.0.0.1:1961",
		ValidTokens: map[string]bool{"local-list-secret": true},
		Verifier:    &fakeVerifier{err: errors.New("dial tcp 1.2.3.4:443: i/o timeout")},
	}, &mockBackend{}, log.New(&buf, "", 0))

	cloudSecret := "super-secret-cloud-token" // не в ValidTokens → путь verifier
	if s.validateTokenContext(context.Background(), cloudSecret) {
		t.Fatal("precondition: cloud token must be denied while the cloud is offline")
	}
	if s.validateTokenContext(context.Background(), "wrong-token") {
		t.Fatal("precondition: wrong token must be denied")
	}
	if !s.validateTokenContext(context.Background(), "local-list-secret") {
		t.Fatal("precondition: local token must still be accepted")
	}
	for _, secret := range []string{cloudSecret, "wrong-token", "local-list-secret"} {
		if strings.Contains(buf.String(), secret) {
			t.Fatalf("logs must not contain tokens, got: %q", buf.String())
		}
	}
}

// 12. Permissive на wildcard-адресе отклоняется на уровне проверки токена
// (защита в глубину), даже если идентификатор непустой.
func TestAuth_PermissiveWildcardDenied(t *testing.T) {
	s := authServer(ServerConfig{
		ListenAddr:     "0.0.0.0:1961",
		PermissiveAuth: true,
		ValidTokens:    map[string]bool{"local-secret": true},
	})
	if s.validateTokenContext(context.Background(), "any-token") {
		t.Fatal("permissive auth on 0.0.0.0:1961 must be denied")
	}
}

// Интеграция: живой сервер с обоими механизмами; облако недоступно, но
// локальный токен проходит полный WebSocket-цикл (ping → SUCCESS).
func TestAuth_LocalTokenFullRoundTripWithCloudOffline(t *testing.T) {
	port := getFreePort(t)
	addr := "127.0.0.1:" + strconv.Itoa(port)
	mb := &mockBackend{vol: 0.4}

	srv := NewServer(ServerConfig{
		ListenAddr:  addr,
		UseTLS:      true,
		ValidTokens: map[string]bool{"local-ha-token": true},
		Verifier:    &fakeVerifier{err: errors.New("dial: no route to host")},
	}, mb, nil)
	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Close()
	time.Sleep(100 * time.Millisecond)

	dialer := websocket.Dialer{
		TLSClientConfig:  &tls.Config{InsecureSkipVerify: true},
		HandshakeTimeout: 3 * time.Second,
	}
	conn, _, err := dialer.Dial("wss://"+addr+"/", nil)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer conn.Close()

	req := InboundMessage{
		ConversationToken: "local-ha-token",
		ID:                "req-local-1",
		SentTime:          time.Now().UnixMilli(),
		Payload:           InboundPayload{Command: "ping"},
	}
	if err := conn.WriteJSON(req); err != nil {
		t.Fatalf("write: %v", err)
	}
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var reply OutboundReply
	if err := conn.ReadJSON(&reply); err != nil {
		t.Fatalf("read reply: %v", err)
	}
	if reply.Status != "SUCCESS" {
		t.Fatalf("expected SUCCESS for local token with cloud offline, got %+v", reply)
	}
}

// Интеграция: неверный токен на сервере с обоими механизмами закрывает
// соединение с кодом 4000.
func TestAuth_UnknownTokenConnectionClosed(t *testing.T) {
	port := getFreePort(t)
	addr := "127.0.0.1:" + strconv.Itoa(port)

	srv := NewServer(ServerConfig{
		ListenAddr:  addr,
		UseTLS:      true,
		ValidTokens: map[string]bool{"local-ha-token": true},
		Verifier:    &fakeVerifier{valid: false},
	}, &mockBackend{}, nil)
	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Close()
	time.Sleep(100 * time.Millisecond)

	dialer := websocket.Dialer{
		TLSClientConfig:  &tls.Config{InsecureSkipVerify: true},
		HandshakeTimeout: 3 * time.Second,
	}
	conn, _, err := dialer.Dial("wss://"+addr+"/", nil)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer conn.Close()

	if err := conn.WriteJSON(InboundMessage{
		ConversationToken: "not-in-any-list",
		ID:                "req-bad",
		Payload:           InboundPayload{Command: "ping"},
	}); err != nil {
		t.Fatalf("write: %v", err)
	}
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, payload, err := conn.ReadMessage()
	if err == nil {
		t.Fatalf("expected connection close for unknown token, got message: %s", payload)
	}
	closeErr, ok := err.(*websocket.CloseError)
	if !ok || closeErr.Code != 4000 {
		t.Fatalf("expected close code 4000, got %v", err)
	}
}
