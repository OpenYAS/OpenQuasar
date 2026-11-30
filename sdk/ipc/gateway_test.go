package ipc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/input"

	"openquasar/sdk/plugin"
)

func startTestGateway(t *testing.T) (*Gateway, string, func()) {
	h := hal.NewMockStationHAL("generic", "generic", "Generic Station")
	pm := plugin.NewManager(h, nil)

	// Регистрируем тестовый плагин
	_ = pm.Register(&testIPCPlugin{})
	_ = pm.Init(context.Background())
	_ = pm.Start(context.Background())

	hub := input.NewHub(context.Background(), h.Input())

	gw := NewGateway(GatewayConfig{ListenAddr: "127.0.0.1:0", Hub: hub}, h, pm)
	if err := gw.Start(); err != nil {
		t.Fatal(err)
	}

	url := fmt.Sprintf("http://%s", gw.Addr().String())
	cleanup := func() {
		_ = gw.Close()
		_ = pm.Stop()
		_ = hub.Close()
		_ = h.Close()
	}
	return gw, url, cleanup
}

func TestGatewayPluginInventory(t *testing.T) {
	_, base, cleanup := startTestGateway(t)
	defer cleanup()
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(base + "/api/v1/plugins")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got struct {
		Plugins  []plugin.PluginInfo `json:"plugins"`
		Commands []string            `json:"commands"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&got) != nil ||
		len(got.Plugins) != 1 || got.Plugins[0].ID != "echo_plug" || !got.Plugins[0].Active ||
		len(got.Commands) != 1 || got.Commands[0] != "echo" {
		t.Fatalf("unexpected plugin inventory: status=%d result=%+v", resp.StatusCode, got)
	}
}

type testIPCPlugin struct{}

func (testIPCPlugin) ID() string      { return "echo_plug" }
func (testIPCPlugin) Name() string    { return "Echo Plugin" }
func (testIPCPlugin) Version() string { return "1.0.0" }
func (testIPCPlugin) Init(ctx context.Context, env plugin.Environment) error {
	env.RegisterCommand("echo", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return params, nil
	})
	return nil
}
func (testIPCPlugin) Start(ctx context.Context) error { return nil }
func (testIPCPlugin) Stop() error                     { return nil }

func TestGateway_RESTEndpoints(t *testing.T) {
	gw, base, cleanup := startTestGateway(t)
	defer cleanup()

	client := &http.Client{Timeout: 3 * time.Second}

	// 1. System Info
	resp, err := client.Get(base + "/api/v1/system/info")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("system info: err=%v status=%d", err, resp.StatusCode)
	}
	var info hal.SystemInfo
	_ = json.NewDecoder(resp.Body).Decode(&info)
	resp.Body.Close()
	if info.ID != "generic" {
		t.Errorf("expected ID generic, got %s", info.ID)
	}

	// 2. Set Volume
	volReq := bytes.NewBufferString(`{"volume": 85}`)
	resp, err = client.Post(base+"/api/v1/audio/volume", "application/json", volReq)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("set volume: err=%v status=%d", err, resp.StatusCode)
	}
	resp.Body.Close()

	// 3. Get Volume & default speaker mute state
	resp, err = client.Get(base + "/api/v1/audio/volume")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("get volume: err=%v status=%d", err, resp.StatusCode)
	}
	var volRes map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&volRes)
	resp.Body.Close()
	if v, ok := volRes["volume"].(float64); !ok || int(v) != 85 {
		t.Errorf("expected volume 85, got %v", volRes["volume"])
	}
	if m, ok := volRes["muted"].(bool); !ok || m {
		t.Errorf("expected initial muted=false, got %v", volRes["muted"])
	}

	// 3b. Toggle speaker mute via /api/v1/audio/volume
	for _, wantMuted := range []bool{true, false} {
		body := bytes.NewBufferString(fmt.Sprintf(`{"muted": %t}`, wantMuted))
		resp, err = client.Post(base+"/api/v1/audio/volume", "application/json", body)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("set muted=%t: err=%v status=%d", wantMuted, err, resp.StatusCode)
		}
		resp.Body.Close()

		resp, err = client.Get(base + "/api/v1/audio/volume")
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("get muted=%t: err=%v status=%d", wantMuted, err, resp.StatusCode)
		}
		volRes = nil
		_ = json.NewDecoder(resp.Body).Decode(&volRes)
		resp.Body.Close()
		if m, ok := volRes["muted"].(bool); !ok || m != wantMuted {
			t.Errorf("expected muted=%t, got %v", wantMuted, volRes["muted"])
		}
		if gw.cfg.Hub.IsMicMuted() {
			t.Errorf("speaker muted=%t must not mute microphone", wantMuted)
		}
	}

	// 4. Set LED Color
	ledReq := bytes.NewBufferString(`{"r": 100, "g": 50, "b": 255}`)
	resp, err = client.Post(base+"/api/v1/led/color", "application/json", ledReq)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("set led color: err=%v status=%d", err, resp.StatusCode)
	}
	resp.Body.Close()

	// 5. Custom Plugin Command
	cmdReq := bytes.NewBufferString(`{"command": "echo", "params": {"msg": "hello-sdk"}}`)
	resp, err = client.Post(base+"/api/v1/command", "application/json", cmdReq)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("command echo: err=%v status=%d", err, resp.StatusCode)
	}
	var cmdRes map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&cmdRes)
	resp.Body.Close()
	if cmdRes["msg"] != "hello-sdk" {
		t.Errorf("unexpected echo reply: %+v", cmdRes)
	}
}

func TestGateway_SSEStreaming(t *testing.T) {
	_, base, cleanup := startTestGateway(t)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/input/events", nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected SSE status 200, got %d", resp.StatusCode)
	}

	reader := bufio.NewReader(resp.Body)
	// Читаем начальное событие 'event: connected'
	line, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(line, "connected") {
		t.Fatalf("expected connected event, got line=%q err=%v", line, err)
	}
}

// TestGateway_SecurityAndLimits verifies OQ-A18:
// Ограничения listen-адресов, CSRF/Origin защита и лимиты размера тела запросов.
func TestGateway_SecurityAndLimits(t *testing.T) {
	// 1. Небезопасный bind на 0.0.0.0 без auth_token
	insecureGW := NewGateway(GatewayConfig{
		ListenAddr: "0.0.0.0:9850",
	}, nil, nil)
	if err := insecureGW.Start(); err == nil {
		insecureGW.Close()
		t.Fatalf("expected error on 0.0.0.0 bind without allow_external and auth_token")
	}

	// 2. Проверка CSRF и Origin на мутирующих эндпоинтах
	gw, base, cleanup := startTestGateway(t)
	defer cleanup()
	_ = gw

	client := http.DefaultClient

	// Cross-site mutating call should be blocked (403)
	req, _ := http.NewRequest("POST", base+"/api/v1/audio/volume", strings.NewReader(`{"volume": 50}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site mutating call, got %d", resp.StatusCode)
	}

	// Evil Origin should be blocked (403)
	req2, _ := http.NewRequest("POST", base+"/api/v1/audio/volume", strings.NewReader(`{"volume": 50}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Origin", "http://evil-attacker.com")
	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for evil Origin, got %d", resp2.StatusCode)
	}

	// Exceeding 64KB body size limit should be rejected
	largeBody := strings.Repeat("A", 128*1024)
	req3, _ := http.NewRequest("POST", base+"/api/v1/display/text", strings.NewReader(`{"text":"`+largeBody+`"}`))
	req3.Header.Set("Content-Type", "application/json")
	resp3, err := client.Do(req3)
	if err == nil {
		resp3.Body.Close()
		if resp3.StatusCode == http.StatusOK {
			t.Fatalf("expected error on oversized body (>64KB)")
		}
	}
}

func TestGatewayRequiresLoopbackHostOrToken(t *testing.T) {
	for _, tc := range []struct {
		name, host, token string
		want              int
	}{
		{"unexpected host", "fixture.invalid", "", http.StatusForbidden},
		{"missing configured token", "127.0.0.1", "fixture-token", http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := hal.NewMockStationHAL("generic", "generic", "Fixture")
			g := NewGateway(GatewayConfig{AuthToken: tc.token}, h, nil)
			for _, endpoint := range []string{"/api/v1/audio/volume", "/api/v1/input/events", "/api/v1/command"} {
				req := httptest.NewRequest(http.MethodGet, "http://"+tc.host+endpoint, nil)
				resp := httptest.NewRecorder()
				g.server.Handler.ServeHTTP(resp, req)
				if resp.Code != tc.want {
					t.Errorf("%s: got %d, want %d", endpoint, resp.Code, tc.want)
				}
			}
		})
	}
}

type unsupportedMuteAndDisplayAudio struct{ hal.AudioController }

func (unsupportedMuteAndDisplayAudio) IsMuted() (bool, error) { return false, hal.ErrUnsupported }
func (unsupportedMuteAndDisplayAudio) SetMuted(bool) error    { return hal.ErrUnsupported }

type unsupportedDisplay struct{ hal.DisplayController }

func (unsupportedDisplay) SetText(string) error { return hal.ErrUnsupported }

type unsupportedMuteHAL struct {
	hal.StationHAL
	audio hal.AudioController
	disp  hal.DisplayController
}

func (u unsupportedMuteHAL) Audio() hal.AudioController     { return u.audio }
func (u unsupportedMuteHAL) Display() hal.DisplayController { return u.disp }

func TestGateway_UnsupportedOpsReturn501NotFakeSuccess(t *testing.T) {
	base := hal.NewMockStationHAL("generic", "generic", "Generic")
	defer base.Close()
	wrapped := unsupportedMuteHAL{
		StationHAL: base,
		audio:      unsupportedMuteAndDisplayAudio{base.Audio()},
		disp:       unsupportedDisplay{base.Display()},
	}
	g := NewGateway(GatewayConfig{}, wrapped, nil)

	// POST /api/v1/audio/volume {"muted": true} must return 501, not 200 OK.
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/v1/audio/volume", strings.NewReader(`{"muted":true}`))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	g.server.Handler.ServeHTTP(resp, req)
	if resp.Code != http.StatusNotImplemented {
		t.Fatalf("POST mute on unsupported HAL: got %d, want %d (%s)", resp.Code, http.StatusNotImplemented, resp.Body.String())
	}

	// GET /api/v1/audio/volume must report mute_supported=false.
	getReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/audio/volume", nil)
	getResp := httptest.NewRecorder()
	g.server.Handler.ServeHTTP(getResp, getReq)
	var volBody map[string]any
	_ = json.NewDecoder(getResp.Body).Decode(&volBody)
	if ms, ok := volBody["mute_supported"].(bool); !ok || ms {
		t.Fatalf("expected mute_supported=false, got %+v", volBody)
	}

	// POST /api/v1/display/text must return 501.
	dispReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/v1/display/text", strings.NewReader(`{"text":"1234"}`))
	dispReq.Header.Set("Content-Type", "application/json")
	dispResp := httptest.NewRecorder()
	g.server.Handler.ServeHTTP(dispResp, dispReq)
	if dispResp.Code != http.StatusNotImplemented {
		t.Fatalf("POST display/text on unsupported HAL: got %d, want %d", dispResp.Code, http.StatusNotImplemented)
	}
}
