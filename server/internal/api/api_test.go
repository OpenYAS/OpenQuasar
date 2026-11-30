package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"openquasar/pkg/wire"
	"openquasar/server/internal/bus"
	"openquasar/server/internal/commands"
	"openquasar/server/internal/config"
	"openquasar/server/internal/metrics"
	"openquasar/server/internal/registry"
	"openquasar/server/internal/speech"
	"openquasar/server/internal/storage"
)

// newStack поднимает полный серверный стек на in-memory SQLite и
// httptest-листенере.
func newStack(t *testing.T, recognition ...*speech.ASRService) (*httptest.Server, *config.Config) {
	t.Helper()
	cfg := config.Default()
	cfg.Auth.AdminKey = "test-admin-key"
	cfg.Auth.Devices["device-1"] = "device-token-1"
	cfg.Heartbeat.Interval = 1
	cfg.Heartbeat.Timeout = 3
	cfg.Command.DefaultTimeout = 2
	cfg.HelloTimeout = 3
	cfg.DatabasePath = ":memory:"

	store, err := storage.Open(cfg.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	met := metrics.New()
	b := bus.New(store, 64)
	reg, err := registry.New(cfg, store, b, met)
	if err != nil {
		t.Fatal(err)
	}
	router := commands.New(store, b, met, 128)
	deps := Deps{Cfg: cfg, Store: store, Bus: b, Reg: reg, Router: router, Met: met}
	if len(recognition) != 0 {
		deps.ASR = recognition[0]
	}
	srv := New(deps)
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	return hs, cfg
}

func adminGet(t *testing.T, hs *httptest.Server, path string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", hs.URL+path, nil)
	req.Header.Set("Authorization", "Bearer test-admin-key")
	resp, err := hs.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.String()
}

func adminPost(t *testing.T, hs *httptest.Server, path, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", hs.URL+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-admin-key")
	req.Header.Set("Content-Type", "application/json")
	resp, err := hs.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.String()
}

func TestHealthVersionAndAuth(t *testing.T) {
	hs, _ := newStack(t)
	code, body := adminGet(t, hs, "/api/v1/health")
	if code != 200 || !strings.Contains(body, `"ok"`) {
		t.Fatalf("health %d %s", code, body)
	}
	code, body = adminGet(t, hs, "/api/v1/version")
	if code != 200 || !strings.Contains(body, "openquasar.v1") {
		t.Fatalf("version %d %s", code, body)
	}
	resp, err := hs.Client().Get(hs.URL + "/api/v1/devices")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("unauth devices = %d", resp.StatusCode)
	}
	code, _ = adminGet(t, hs, "/api/v1/devices")
	if code != 200 {
		t.Fatalf("auth devices = %d", code)
	}

	// Проверка метрик Prometheus (OQ-A34)
	code, body = adminGet(t, hs, "/api/v1/metrics")
	if code != 200 {
		t.Fatalf("metrics status %d", code)
	}
	for _, expected := range []string{"openquasar_uptime_seconds", "go_goroutines", "go_mem_heap_alloc_bytes", "openquasar_commands_pending"} {
		if !strings.Contains(body, expected) {
			t.Errorf("metrics missing %q, got body:\n%s", expected, body)
		}
	}
}

// deviceWS — управляемый из теста WS-клиент устройства.
type deviceWS struct {
	writeMu sync.Mutex
	t       *testing.T
	conn    *websocket.Conn
	recv    chan *wire.Envelope
}

func dialDeviceWithCaps(t *testing.T, hs *httptest.Server, id, token string, caps map[string]bool) *deviceWS {
	t.Helper()
	u := "ws" + strings.TrimPrefix(hs.URL, "http") + "/api/v1/ws"
	conn, _, err := websocket.DefaultDialer.Dial(u, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	conn.SetReadLimit(1 << 20)
	t.Cleanup(func() { conn.Close() })
	d := &deviceWS{t: t, conn: conn, recv: make(chan *wire.Envelope, 32)}

	go func() {
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				close(d.recv)
				return
			}
			if env, err := wire.Decode(data); err == nil {
				d.recv <- env
			}
		}
	}()
	d.send(wire.Hello(wire.ProtocolVersion, wire.DeviceInfo{
		ID: id, Model: "test-model", Caps: caps,
	}, token))
	return d
}

func dialDevice(t *testing.T, hs *httptest.Server, id, token string) *deviceWS {
	return dialDeviceWithCaps(t, hs, id, token, map[string]bool{
		wire.CapAudioVolume: true, wire.CapAudioPlayback: true, wire.CapDeviceState: true,
	})
}

func (d *deviceWS) send(env *wire.Envelope) {
	d.t.Helper()
	b, err := env.Encode()
	if err != nil {
		d.t.Fatal(err)
	}
	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	d.conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	if err := d.conn.WriteMessage(websocket.TextMessage, b); err != nil {
		d.t.Fatalf("write: %v", err)
	}
}

func (d *deviceWS) expect(typ string, timeout time.Duration) *wire.Envelope {
	d.t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case env, ok := <-d.recv:
			if !ok {
				d.t.Fatalf("connection closed while waiting for %s", typ)
			}
			if env.Type == typ {
				return env
			}
		case <-deadline:
			d.t.Fatalf("timeout waiting for %s", typ)
		}
	}
}

func waitFor(t *testing.T, timeout time.Duration, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("condition not met in %s", timeout)
}

func TestDeviceLifecycleOverWS(t *testing.T) {
	hs, _ := newStack(t)
	d := dialDevice(t, hs, "device-1", "device-token-1")

	// welcome → state.request → полный state
	wel := d.expect(wire.TypeServerWelcome, 3*time.Second)
	if wel.SessionID == "" || wel.HeartbeatInterval <= 0 {
		t.Fatalf("welcome fields: %+v", wel)
	}
	req := d.expect(wire.TypeStateRequest, 3*time.Second)
	if req.RequestID == "" {
		t.Fatal("state.request without request_id")
	}
	v, p := 35, false
	d.send(wire.State(&wire.DeviceState{Volume: &v, Playing: &p}, true))

	waitFor(t, 3*time.Second, func() bool {
		code, body := adminGet(t, hs, "/api/v1/devices")
		return code == 200 && strings.Contains(body, "device-1") && strings.Contains(body, `"online": true`)
	})

	code, body := adminGet(t, hs, "/api/v1/devices/device-1/state")
	if code != 200 || !strings.Contains(body, `"volume": 35`) {
		t.Fatalf("state %d %s", code, body)
	}

	// Команда: REST → device.command → result → REST-ответ.
	go func() {
		cmd := d.expect(wire.TypeDeviceCommand, 5*time.Second)
		d.send(wire.CommandResultOK(cmd.RequestID, json.RawMessage(`{"volume":50}`)))
	}()
	code, body = adminPost(t, hs, "/api/v1/devices/device-1/commands",
		`{"request_id":"cmd-1","command":"volume.set","payload":{"volume":50}}`)
	if code != 200 || !strings.Contains(body, `"ok"`) {
		t.Fatalf("command %d %s", code, body)
	}

	// Идемпотентность: повтор с тем же request_id берётся из кэша.
	code, body = adminPost(t, hs, "/api/v1/devices/device-1/commands",
		`{"request_id":"cmd-1","command":"volume.set","payload":{"volume":50}}`)
	if code != 200 || !strings.Contains(body, `"ok"`) {
		t.Fatalf("replay %d %s", code, body)
	}
	select {
	case env := <-d.recv:
		if env.Type == wire.TypeDeviceCommand {
			t.Fatal("duplicate command delivered to device")
		}
	case <-time.After(300 * time.Millisecond):
	}

	// События записаны.
	code, body = adminGet(t, hs, "/api/v1/events?since=0&limit=100")
	if code != 200 || !strings.Contains(body, "device.online") || !strings.Contains(body, "command.completed") {
		t.Fatalf("events %d %s", code, body)
	}

	// Unsupported capability: устройство объявило led.rgb отсутствующим нет —
	// проверим на capability audio.volume, который объявлен true → команда
	// проходит; проверим 422 на команде, требующей необъявленной capability,
	// через второй стек не требуется: пропускаем (covered e2e).

	// Heartbeat принимается.
	d.send(wire.Heartbeat())
}

func TestBadAuthRejected(t *testing.T) {
	hs, _ := newStack(t)
	d := dialDevice(t, hs, "device-1", "WRONG")
	select {
	case env, ok := <-d.recv:
		if !ok {
			t.Fatal("connection closed without error message")
		}
		if env.Type != wire.TypeServerError || env.Code != wire.ErrUnauthorized {
			t.Fatalf("expected unauthorized, got %+v", env)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no rejection")
	}
}

func TestUnknownDeviceRejectedWhenNoOpenRegistration(t *testing.T) {
	hs, _ := newStack(t)
	d := dialDevice(t, hs, "stranger", "any-token")
	select {
	case env, ok := <-d.recv:
		if !ok {
			t.Fatal("connection closed without error message")
		}
		if env.Type != wire.TypeServerError || env.Code != wire.ErrUnauthorized {
			t.Fatalf("expected unauthorized, got %+v", env)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no rejection")
	}
}

func TestOfflineCommandConflict(t *testing.T) {
	hs, _ := newStack(t)
	_, err := http.Post(hs.URL+"/api/v1/devices/ghost/commands", "application/json",
		strings.NewReader(`{"command":"ping"}`))
	if err != nil {
		t.Fatal(err)
	}
	// без ключа — 401 раньше 404
	// (проверяем сам вызов лишь на отсутствие паники)
	code, _ := adminPost(t, hs, "/api/v1/devices/ghost/commands", `{"command":"ping"}`)
	if code != 404 {
		t.Fatalf("ghost command = %d, want 404", code)
	}
}

func TestCommandTimeout(t *testing.T) {
	hs, _ := newStack(t)
	d := dialDevice(t, hs, "device-1", "device-token-1")
	d.expect(wire.TypeServerWelcome, 3*time.Second)
	d.expect(wire.TypeStateRequest, 3*time.Second)
	v, p := 10, false
	d.send(wire.State(&wire.DeviceState{Volume: &v, Playing: &p}, true))
	waitFor(t, 3*time.Second, func() bool {
		_, body := adminGet(t, hs, "/api/v1/devices/device-1")
		return strings.Contains(body, `"online": true`)
	})
	// Устройство получает команду, но не отвечает.
	go func() { d.expect(wire.TypeDeviceCommand, 5*time.Second) }()
	code, body := adminPost(t, hs, "/api/v1/devices/device-1/commands",
		`{"request_id":"slow-1","command":"ping"}`)
	if code != 504 || !strings.Contains(body, "timeout") {
		t.Fatalf("timeout expected: %d %s", code, body)
	}
}

func TestObserverSequenceAndReplay(t *testing.T) {
	hs, _ := newStack(t)
	wsURL := "ws" + strings.TrimPrefix(hs.URL, "http") + "/api/v1/ws"

	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial observer: %v", err)
	}
	defer conn.Close()

	// 1. Handshake observe.hello
	hello := &wire.Envelope{
		Type: wire.TypeObserveHello,
		Auth: wire.AuthInfo{Token: "test-admin-key"},
	}
	b, _ := hello.Encode()
	if err := conn.WriteMessage(websocket.TextMessage, b); err != nil {
		t.Fatalf("write hello: %v", err)
	}

	// 2. Должен прийти TypeSnapshotMessage с полем Sequence
	_, msg, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	snap, err := wire.Decode(msg)
	if err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if snap.Type != wire.TypeSnapshotMessage {
		t.Fatalf("expected snapshot, got %s", snap.Type)
	}

	// 3. Подключаем устройство и генерируем событие
	d := dialDevice(t, hs, "device-1", "device-token-1")
	d.expect(wire.TypeServerWelcome, 3*time.Second)

	// 4. Наблюдатель должен получить event с Sequence > snap.Sequence
	_, eventMsg, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read live event: %v", err)
	}
	evEnv, err := wire.Decode(eventMsg)
	if err != nil {
		t.Fatalf("decode event: %v", err)
	}
	if evEnv.Type != wire.TypeEventMessage {
		t.Fatalf("expected event message, got %s", evEnv.Type)
	}
	if evEnv.Sequence <= snap.Sequence {
		t.Fatalf("expected ev.Sequence > snap.Sequence (%d <= %d)", evEnv.Sequence, snap.Sequence)
	}

	// 5. Проверяем replay: второй наблюдатель подключается с since = snap.Sequence
	conn2, _, err := websocket.DefaultDialer.Dial(wsURL+"?since=0", nil)
	if err != nil {
		t.Fatalf("dial observer 2: %v", err)
	}
	defer conn2.Close()

	hello2 := &wire.Envelope{
		Type:  wire.TypeObserveHello,
		Since: snap.Sequence,
		Auth:  wire.AuthInfo{Token: "test-admin-key"},
	}
	b2, _ := hello2.Encode()
	if err := conn2.WriteMessage(websocket.TextMessage, b2); err != nil {
		t.Fatalf("write hello 2: %v", err)
	}

	// Первый полученный пакет должен быть replay события с Sequence == evEnv.Sequence
	_, replayMsg, err := conn2.ReadMessage()
	if err != nil {
		t.Fatalf("read replay event: %v", err)
	}
	replayEnv, err := wire.Decode(replayMsg)
	if err != nil {
		t.Fatalf("decode replay event: %v", err)
	}
	if replayEnv.Sequence != evEnv.Sequence {
		t.Fatalf("expected replayed sequence %d, got %d", evEnv.Sequence, replayEnv.Sequence)
	}
}

func TestCapabilityGatingForLEDAndDisplayCommands(t *testing.T) {
	hs, _ := newStack(t)
	d := dialDeviceWithCaps(t, hs, "device-1", "device-token-1", map[string]bool{
		wire.CapDeviceState: true,
		wire.CapAudioVolume: true,
		wire.CapAudioMute:   false,
		wire.CapTimers:      false,
		wire.CapLED:         false,
		wire.CapDisplayText: false,
	})
	d.expect(wire.TypeServerWelcome, 3*time.Second)
	d.expect(wire.TypeStateRequest, 3*time.Second)

	v := 40
	d.send(wire.State(&wire.DeviceState{Volume: &v}, true))
	waitFor(t, 3*time.Second, func() bool {
		code, body := adminGet(t, hs, "/api/v1/devices")
		return code == 200 && strings.Contains(body, "device-1") && strings.Contains(body, `"online": true`)
	})

	for _, rejected := range []struct {
		cmd     string
		payload string
	}{
		{wire.CmdAudioSetMute, `{"muted":true}`},
		{wire.CmdLEDSetRGB, `{"r":255,"g":0,"b":0}`},
		{wire.CmdLEDSetState, `{"state":"listening"}`},
		{wire.CmdDisplaySetText, `{"text":"12:34"}`},
		{wire.CmdDisplayClear, `{}`},
		{wire.CmdTimersList, `{}`},
		{wire.CmdTimerSet, `{"duration_sec":60}`},
		{wire.CmdAlarmSet, `{"hours":7,"minutes":30}`},
		{wire.CmdTimerControl, `{"action":"cancel_all"}`},
	} {
		code, body := adminPost(t, hs, "/api/v1/devices/device-1/commands",
			`{"command":"`+rejected.cmd+`","payload":`+rejected.payload+`}`)
		if code != 422 {
			t.Fatalf("%s expected 422 unsupported capability, got %d (%s)", rejected.cmd, code, body)
		}
	}

	// Now reconnect with led.rgb=true and verify led.setRGB reaches the device.
	_ = d.conn.Close()
	d2 := dialDeviceWithCaps(t, hs, "device-1", "device-token-1", map[string]bool{
		wire.CapDeviceState: true,
		wire.CapLED:         true,
		wire.CapDisplayText: false,
	})
	d2.expect(wire.TypeServerWelcome, 3*time.Second)
	d2.expect(wire.TypeStateRequest, 3*time.Second)
	d2.send(wire.State(&wire.DeviceState{Volume: &v}, true))

	go func() {
		cmd := d2.expect(wire.TypeDeviceCommand, 5*time.Second)
		d2.send(wire.CommandResultOK(cmd.RequestID, json.RawMessage(`{"r":10,"g":20,"b":30}`)))
	}()
	code, body := adminPost(t, hs, "/api/v1/devices/device-1/commands",
		`{"request_id":"led-ok-1","command":"led.setRGB","payload":{"r":10,"g":20,"b":30}}`)
	if code != 200 || !strings.Contains(body, `"ok"`) {
		t.Fatalf("led.setRGB with CapLED=true: code=%d body=%s", code, body)
	}
}

func TestServerPropagatesErrBusyOverREST(t *testing.T) {
	hs, _ := newStack(t)
	d := dialDeviceWithCaps(t, hs, "device-1", "device-token-1", map[string]bool{
		wire.CapDeviceState: true,
		wire.CapAudioMute:   true,
		wire.CapLED:         true,
	})
	d.expect(wire.TypeServerWelcome, 3*time.Second)
	d.expect(wire.TypeStateRequest, 3*time.Second)

	v := 40
	d.send(wire.State(&wire.DeviceState{Volume: &v}, true))
	waitFor(t, 3*time.Second, func() bool {
		code, body := adminGet(t, hs, "/api/v1/devices")
		return code == 200 && strings.Contains(body, "device-1") && strings.Contains(body, `"online": true`)
	})

	go func() {
		cmd := d.expect(wire.TypeDeviceCommand, 5*time.Second)
		d.send(wire.CommandResultError(cmd.RequestID, wire.ErrBusy, "microphone is muted (hardware indicator active)"))
	}()
	code, body := adminPost(t, hs, "/api/v1/devices/device-1/commands",
		`{"request_id":"led-busy-1","command":"led.setRGB","payload":{"r":10,"g":20,"b":30}}`)
	if code != 200 {
		t.Fatalf("expected 200 wrapping device error result, got %d (%s)", code, body)
	}
	if !strings.Contains(body, `"status": "error"`) || !strings.Contains(body, `"error_code": "busy"`) {
		t.Fatalf("expected error_code busy propagated in REST response, got %s", body)
	}

	// Verify audio.setMute passes capability gating when CapAudioMute=true.
	go func() {
		cmd := d.expect(wire.TypeDeviceCommand, 5*time.Second)
		if cmd.Command != wire.CmdAudioSetMute {
			t.Errorf("expected command %q, got %q", wire.CmdAudioSetMute, cmd.Command)
		}
		d.send(wire.CommandResultOK(cmd.RequestID, json.RawMessage(`{"muted":true}`)))
	}()
	code, body = adminPost(t, hs, "/api/v1/devices/device-1/commands",
		`{"request_id":"mute-ok-1","command":"audio.setMute","payload":{"muted":true}}`)
	if code != 200 || !strings.Contains(body, `"status": "ok"`) || !strings.Contains(body, `"muted": true`) {
		t.Fatalf("audio.setMute over REST failed: code=%d body=%s", code, body)
	}
}

func TestTimersCommandsOverREST(t *testing.T) {
	hs, _ := newStack(t)
	d := dialDeviceWithCaps(t, hs, "device-1", "device-token-1", map[string]bool{
		wire.CapDeviceState: true,
		wire.CapTimers:      true,
	})
	d.expect(wire.TypeServerWelcome, 3*time.Second)
	d.expect(wire.TypeStateRequest, 3*time.Second)

	v := 30
	d.send(wire.State(&wire.DeviceState{Volume: &v}, true))
	waitFor(t, 3*time.Second, func() bool {
		code, body := adminGet(t, hs, "/api/v1/devices")
		return code == 200 && strings.Contains(body, "device-1") && strings.Contains(body, `"online": true`)
	})

	go func() {
		cmd := d.expect(wire.TypeDeviceCommand, 5*time.Second)
		if cmd.Command != wire.CmdTimerSet {
			t.Errorf("expected command %q, got %q", wire.CmdTimerSet, cmd.Command)
		}
		d.send(wire.CommandResultOK(cmd.RequestID, json.RawMessage(`{"id":"timer_1","duration_sec":60,"label":"Tea"}`)))
	}()
	code, body := adminPost(t, hs, "/api/v1/devices/device-1/commands",
		`{"request_id":"timer-set-1","command":"timers.set","payload":{"duration_sec":60,"label":"Tea"}}`)
	if code != 200 || !strings.Contains(body, `"status": "ok"`) || !strings.Contains(body, `"timer_1"`) {
		t.Fatalf("timers.set over REST failed: code=%d body=%s", code, body)
	}
}
