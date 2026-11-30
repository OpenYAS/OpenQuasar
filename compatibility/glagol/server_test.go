package glagol

import (
	"crypto/tls"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type mockBackend struct {
	mu      sync.Mutex
	vol     float64
	playing bool
	texts   []string
}

func (m *mockBackend) SoftwareVersion() string { return "1.0.0-test" }
func (m *mockBackend) GetVolume() (float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.vol, nil
}
func (m *mockBackend) SetVolume(v float64) error {
	m.mu.Lock()
	m.vol = v
	m.mu.Unlock()
	return nil
}
func (m *mockBackend) Play() error {
	m.mu.Lock()
	m.playing = true
	m.mu.Unlock()
	return nil
}
func (m *mockBackend) Pause() error {
	m.mu.Lock()
	m.playing = false
	m.mu.Unlock()
	return nil
}
func (m *mockBackend) Stop() error {
	m.mu.Lock()
	m.playing = false
	m.mu.Unlock()
	return nil
}
func (m *mockBackend) Next() error { return nil }
func (m *mockBackend) Prev() error { return nil }
func (m *mockBackend) IsPlaying() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.playing
}
func (m *mockBackend) SendText(t string) error {
	m.mu.Lock()
	m.texts = append(m.texts, t)
	m.mu.Unlock()
	return nil
}

func getFreePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func TestGlagolServerLifecycleAndCommands(t *testing.T) {
	port := getFreePort(t)
	addr := "127.0.0.1:" + strconv.Itoa(port)
	mb := &mockBackend{vol: 0.4}

	srv := NewServer(ServerConfig{
		ListenAddr:     addr,
		UseTLS:         true,
		PermissiveAuth: true,
	}, mb, nil)

	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Close()

	time.Sleep(100 * time.Millisecond)

	// Подключаемся клиентом
	dialer := websocket.Dialer{
		TLSClientConfig:  &tls.Config{InsecureSkipVerify: true},
		HandshakeTimeout: 3 * time.Second,
	}
	conn, resp, err := dialer.Dial("wss://"+addr+"/", nil)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer conn.Close()

	if resp.Header.Get("Server") != "WebSocket++/0.8.2" {
		t.Fatalf("unexpected server header: %s", resp.Header.Get("Server"))
	}

	// 1. softwareVersion
	req := InboundMessage{
		ConversationToken: "any-token",
		ID:                "req-1",
		SentTime:          time.Now().UnixMilli(),
		Payload:           InboundPayload{Command: "softwareVersion"},
	}
	conn.WriteJSON(req)

	var reply OutboundReply
	if err := conn.ReadJSON(&reply); err != nil {
		t.Fatalf("read softwareVersion: %v", err)
	}
	if reply.Status != "SUCCESS" || reply.RequestID != "req-1" {
		t.Fatalf("unexpected reply: %+v", reply)
	}
	if reply.State == nil || reply.State.Volume == nil || *reply.State.Volume != 0.4 {
		t.Fatalf("state volume mismatch: %+v", reply.State)
	}

	// 2. setVolume 0.8
	vol := 0.8
	req = InboundMessage{
		ConversationToken: "any-token",
		ID:                "req-2",
		SentTime:          time.Now().UnixMilli(),
		Payload:           InboundPayload{Command: "setVolume", Volume: &vol},
	}
	conn.WriteJSON(req)

	if err := conn.ReadJSON(&reply); err != nil {
		t.Fatalf("read setVolume: %v", err)
	}
	if reply.Status != "SUCCESS" || reply.State == nil || *reply.State.Volume != 0.8 {
		t.Fatalf("setVolume failed: %+v", reply)
	}
	if mb.vol != 0.8 {
		t.Fatalf("backend volume not updated: %f", mb.vol)
	}

	// 3. play command
	req = InboundMessage{
		ConversationToken: "any-token",
		ID:                "req-3",
		SentTime:          time.Now().UnixMilli(),
		Payload:           InboundPayload{Command: "play"},
	}
	conn.WriteJSON(req)
	conn.ReadJSON(&reply)
	if !mb.playing || reply.State.PlayerState == nil || !*reply.State.PlayerState.Playing {
		t.Fatalf("play command failed: %+v", reply)
	}
}

func TestGlagolServerTokenRejection(t *testing.T) {
	port := getFreePort(t)
	addr := "127.0.0.1:" + strconv.Itoa(port)
	mb := &mockBackend{}

	srv := NewServer(ServerConfig{
		ListenAddr:     addr,
		UseTLS:         true,
		PermissiveAuth: false,
		ValidTokens:    map[string]bool{"valid-secret": true},
	}, mb, nil)

	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	time.Sleep(100 * time.Millisecond)

	dialer := websocket.Dialer{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}
	conn, _, err := dialer.Dial("wss://"+addr+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	// Отправляем с неверным токеном
	req := InboundMessage{
		ConversationToken: "WRONG",
		ID:                "req-bad",
		Payload:           InboundPayload{Command: "ping"},
	}
	conn.WriteJSON(req)

	_, _, err = conn.ReadMessage()
	if err == nil {
		t.Fatal("expected close error for wrong token")
	}
	if !websocket.IsCloseError(err, 4000) {
		t.Fatalf("expected close code 4000, got %v", err)
	}
}

func TestGlagolServerStateBroadcast(t *testing.T) {
	port := getFreePort(t)
	addr := "127.0.0.1:" + strconv.Itoa(port)
	mb := &mockBackend{vol: 0.3}

	srv := NewServer(ServerConfig{
		ListenAddr:     addr,
		UseTLS:         false,
		PermissiveAuth: true,
	}, mb, nil)

	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	time.Sleep(100 * time.Millisecond)

	conn, _, err := websocket.DefaultDialer.Dial("ws://"+addr+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	// Аутентифицируем соединение валидным токеном
	if err := conn.WriteJSON(InboundMessage{
		ConversationToken: "valid_token",
		Payload:           InboundPayload{Command: "ping"},
	}); err != nil {
		t.Fatal(err)
	}
	var ack OutboundReply
	if err := conn.ReadJSON(&ack); err != nil {
		t.Fatal(err)
	}

	// Вызываем широковещательное обновление состояния
	mb.vol = 0.55
	srv.BroadcastState()

	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var msg struct {
		State GlagolState `json:"state"`
	}
	if err := conn.ReadJSON(&msg); err != nil {
		t.Fatalf("read broadcast: %v", err)
	}
	if msg.State.Volume == nil || *msg.State.Volume != 0.55 {
		t.Fatalf("unexpected broadcast volume: %+v", msg.State)
	}
}

func TestValidateListener_PermissiveSecurityPolicy(t *testing.T) {
	// 1. Wildcard and non-loopback addresses must be rejected when permissive=true
	insecureAddresses := []string{
		"0.0.0.0:1961",
		":1961",
		"[::]:1961",
		"192.168.1.100:1961",
		"10.0.0.1:1961",
		"example.com:1961",
	}
	for _, addr := range insecureAddresses {
		if err := ValidateListener(addr, true); err == nil {
			t.Errorf("expected error for permissive=true on insecure address %s, got nil", addr)
		}
	}

	// 2. Loopback addresses must be accepted when permissive=true
	loopbackAddresses := []string{
		"127.0.0.1:1961",
		"[::1]:1961",
		"localhost:1961",
		"127.0.0.2:1961",
	}
	for _, addr := range loopbackAddresses {
		if err := ValidateListener(addr, true); err != nil {
			t.Errorf("expected success for permissive=true on loopback address %s, got %v", addr, err)
		}
	}

	// 3. Any valid TCP address (including wildcard) is allowed when permissive=false
	secureAddresses := []string{
		"0.0.0.0:1961",
		":1961",
		"[::]:1961",
		"192.168.1.50:1961",
		"127.0.0.1:1961",
	}
	for _, addr := range secureAddresses {
		if err := ValidateListener(addr, false); err != nil {
			t.Errorf("expected success for permissive=false on address %s, got %v", addr, err)
		}
	}

	// 4. Empty address without permissive means disabled (valid)
	if err := ValidateListener("", false); err != nil {
		t.Errorf("expected nil for empty address when permissive=false, got %v", err)
	}

	// 5. Empty address with permissive is invalid
	if err := ValidateListener("", true); err == nil {
		t.Error("expected error for empty address when permissive=true, got nil")
	}
}

func TestGlagolServer_StartRejectsInsecurePermissive(t *testing.T) {
	mb := &mockBackend{}
	srv := NewServer(ServerConfig{
		ListenAddr:     "0.0.0.0:1961",
		UseTLS:         true,
		PermissiveAuth: true,
	}, mb, nil)

	err := srv.Start()
	if err == nil {
		defer srv.Close()
		t.Fatal("expected srv.Start() to fail on 0.0.0.0:1961 with PermissiveAuth=true")
	}
}

func TestGlagolServer_FailClosedWithoutVerifier(t *testing.T) {
	mb := &mockBackend{}
	srv := NewServer(ServerConfig{
		ListenAddr:     "127.0.0.1:1961",
		PermissiveAuth: false,
		Verifier:       nil,
		ValidTokens:    nil,
	}, mb, nil)

	// validateTokenContext must return false (fail-closed) when no verifier or valid tokens are configured
	if srv.validateTokenContext(nil, "some-token") {
		t.Fatal("expected validateTokenContext to return false (fail-closed) when no verifier or tokens configured")
	}
}
