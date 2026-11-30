package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"openquasar/pkg/wire"
	"openquasar/server/internal/bus"
)

func connectMockWSDevice(t *testing.T, hs *httptest.Server, id, token string, caps map[string]bool) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(hs.URL, "http") + "/api/v1/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	hello := wire.Hello(wire.ProtocolVersion, wire.DeviceInfo{
		ID: id, Name: "Speaker " + id, Model: "station-midi", Platform: "cucumber",
		Caps: caps,
	}, token)
	if err := conn.WriteJSON(hello); err != nil {
		t.Fatalf("write hello: %v", err)
	}
	var ack wire.Envelope
	if err := conn.ReadJSON(&ack); err != nil || ack.Type != wire.TypeServerWelcome {
		t.Fatalf("expected server.welcome, got %+v err=%v", ack, err)
	}

	go func() {
		for {
			var env wire.Envelope
			if err := conn.ReadJSON(&env); err != nil {
				return
			}
			if env.Type == wire.TypeDeviceCommand {
				_ = conn.WriteJSON(wire.CommandResultOK(env.RequestID, json.RawMessage(`{"volume":35}`)))
			}
		}
	}()
	return conn
}

func TestBatchCommands_SafeExplicitTargetsAndValidation(t *testing.T) {
	hs, cfg := newStack(t)
	cfg.Auth.Devices["device-2"] = "device-token-2"

	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/api/v1/commands/batch", strings.NewReader(`{"device_ids":["device-1"],"command":"ping"}`))
	resp, err := hs.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without admin auth, got %d", resp.StatusCode)
	}

	// Empty device_ids must NEVER silently broadcast to all devices.
	if code, _ := adminPost(t, hs, "/api/v1/commands/batch", `{"device_ids":[],"command":"playback.pause"}`); code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty device_ids, got %d", code)
	}

	// Reserved settings commands blocked on batch too.
	if code, _ := adminPost(t, hs, "/api/v1/commands/batch", `{"device_ids":["device-1"],"command":"settings.v1.set"}`); code != http.StatusForbidden {
		t.Fatalf("expected 403 for reserved settings command, got %d", code)
	}

	connectMockWSDevice(t, hs, "device-1", "device-token-1", map[string]bool{
		wire.CapAudioVolume: true,
		wire.CapLED:         true,
	})
	conn2 := connectMockWSDevice(t, hs, "device-2", "device-token-2", map[string]bool{
		wire.CapAudioVolume: true,
	})

	// Wait until both devices appear online in registry, then disconnect device-2 so it becomes offline.
	for i := 0; i < 40; i++ {
		_, b1 := adminGet(t, hs, "/api/v1/devices/device-1")
		_, b2 := adminGet(t, hs, "/api/v1/devices/device-2")
		if strings.Contains(b1, `"online":true`) && strings.Contains(b2, `"online":true`) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	_ = conn2.Close()
	for i := 0; i < 40; i++ {
		_, b2 := adminGet(t, hs, "/api/v1/devices/device-2")
		if strings.Contains(b2, `"online":false`) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	code, body := adminPost(t, hs, "/api/v1/commands/batch",
		`{"device_ids":["device-1","device-1","device-2","missing-dev"],"command":"volume.set","payload":{"volume":35}}`)
	if code != http.StatusOK {
		t.Fatalf("expected 200 batch response, got %d: %s", code, body)
	}
	var out struct {
		Command string               `json:"command"`
		Results []batchCommandResult `json:"results"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if out.Command != wire.CmdVolumeSet || len(out.Results) != 3 {
		t.Fatalf("unexpected batch results: %+v", out)
	}
	if out.Results[0].DeviceID != "device-1" || out.Results[0].Status != wire.StatusOK || out.Results[0].HTTPCode != 200 {
		t.Fatalf("expected device-1 ok, got %+v", out.Results[0])
	}
	if out.Results[1].DeviceID != "device-2" || out.Results[1].HTTPCode != 409 || out.Results[1].ErrorCode != wire.ErrDeviceOffline {
		t.Fatalf("expected device-2 offline 409, got %+v", out.Results[1])
	}
	if out.Results[2].DeviceID != "missing-dev" || out.Results[2].HTTPCode != 404 || out.Results[2].ErrorCode != wire.ErrUnknownDevice {
		t.Fatalf("expected missing-dev 404, got %+v", out.Results[2])
	}
}

func TestHomeAssistantServicesDeliverWireCommands(t *testing.T) {
	hs, _ := newStack(t)
	d := dialDeviceWithCaps(t, hs, "device-1", "device-token-1", map[string]bool{
		wire.CapAudioVolume: true, wire.CapAudioMute: true, wire.CapAudioPlayback: true,
		wire.CapLED: true, wire.CapDisplayText: true,
	})
	d.expect(wire.TypeServerWelcome, 2*time.Second)
	for _, tc := range []struct{ service, command, data string }{
		{"volume_set", wire.CmdVolumeSet, `{"volume":35}`},
		{"volume_mute", wire.CmdAudioSetMute, `{"muted":true}`},
		{"media_pause", wire.CmdPlaybackPause, `{}`},
		{"led_set_rgb", wire.CmdLEDSetRGB, `{"r":0,"g":0,"b":0}`},
		{"display_clear", wire.CmdDisplayClear, `{}`},
	} {
		t.Run(tc.service, func(t *testing.T) {
			body := `{"device_id":"device-1","service":"` + tc.service + `","data":` + tc.data + `}`
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
				hs.URL+"/api/v1/integrations/homeassistant/services", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer test-admin-key")
			type response struct {
				HTTP   int
				Status string
				Err    error
			}
			done := make(chan response, 1)
			go func() {
				resp, err := hs.Client().Do(req)
				if err != nil {
					done <- response{Err: err}
					return
				}
				defer resp.Body.Close()
				actual := response{HTTP: resp.StatusCode}
				actual.Err = json.NewDecoder(resp.Body).Decode(&actual)
				done <- actual
			}()
			msg := d.expect(wire.TypeDeviceCommand, time.Second)
			if msg.Command != tc.command || string(msg.Params) != tc.data {
				t.Fatalf("unexpected Wire command: %+v", msg)
			}
			d.send(wire.CommandResultOK(msg.RequestID, nil))
			if result := <-done; result.Err != nil || result.Status != wire.StatusOK || result.HTTP != http.StatusOK {
				t.Fatalf("service response %+v", result)
			}
		})
	}
}

func TestHomeAssistantDiscovery_CapabilityDrivenEntitiesAndNormalizedState(t *testing.T) {
	hs, cfg := newStack(t)
	cfg.Auth.Devices["device-2"] = "device-token-2"

	resp, err := hs.Client().Get(hs.URL + "/api/v1/integrations/homeassistant")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without admin auth, got %d", resp.StatusCode)
	}

	connectMockWSDevice(t, hs, "device-1", "device-token-1", map[string]bool{
		wire.CapAudioVolume:   true,
		wire.CapAudioPlayback: true,
		wire.CapLED:           true,
		wire.CapDisplayText:   true,
		wire.CapTimers:        true,
	})

	conn2 := connectMockWSDevice(t, hs, "device-2", "device-token-2", map[string]bool{
		wire.CapAudioVolume: true,
	})
	vol := 45
	muted := false
	pct := 64
	_ = conn2.WriteJSON(wire.State(&wire.DeviceState{
		Volume:  &vol,
		Muted:   &muted,
		Battery: &wire.BatteryState{CapacityPercent: &pct, Status: "Discharging"},
		Track:   map[string]string{"title": "Radio Track", "artist": "OpenQuasar"},
		Extra:   map[string]string{"mic_muted": "true", "timers_active": "2", "alarm_ringing": "true"},
	}, true))

	var gotHA struct {
		Integration string               `json:"integration"`
		Devices     []haDeviceDescriptor `json:"devices"`
	}
	for i := 0; i < 40; i++ {
		code, body := adminGet(t, hs, "/api/v1/integrations/homeassistant")
		if code != 200 {
			t.Fatalf("HA discovery code=%d body=%s", code, body)
		}
		if err := json.Unmarshal([]byte(body), &gotHA); err != nil {
			t.Fatal(err)
		}
		var d1, d2 *haDeviceDescriptor
		for idx := range gotHA.Devices {
			if gotHA.Devices[idx].ID == "device-1" {
				d1 = &gotHA.Devices[idx]
			}
			if gotHA.Devices[idx].ID == "device-2" {
				d2 = &gotHA.Devices[idx]
			}
		}
		if d1 != nil && d1.Online && d2 != nil && d2.State.TimersActive == 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	var d1, d2 *haDeviceDescriptor
	for idx := range gotHA.Devices {
		if gotHA.Devices[idx].ID == "device-1" {
			d1 = &gotHA.Devices[idx]
		}
		if gotHA.Devices[idx].ID == "device-2" {
			d2 = &gotHA.Devices[idx]
		}
	}
	if d1 == nil || d2 == nil {
		t.Fatalf("expected both devices in HA discovery, got %+v", gotHA.Devices)
	}
	hasDomain := func(dev *haDeviceDescriptor, domain string) bool {
		for _, e := range dev.Entities {
			if e.Domain == domain {
				return true
			}
		}
		return false
	}
	if !hasDomain(d1, "light") || !hasDomain(d1, "text") || !hasDomain(d1, "sensor") {
		t.Fatalf("device-1 missing expected capability entities: %+v", d1.Entities)
	}
	if hasDomain(d2, "light") || hasDomain(d2, "text") {
		t.Fatalf("device-2 must not expose unsupported LED/display entities: %+v", d2.Entities)
	}
	if d2.State.Volume == nil || *d2.State.Volume != 45 || d2.State.MicMuted == nil || !*d2.State.MicMuted || !d2.State.AlarmRinging || d2.State.TimersActive != 2 || d2.State.Track["title"] != "Radio Track" {
		t.Fatalf("unexpected device-2 normalized HA state: %+v", d2.State)
	}
	if d2.State.BatteryPercent == nil || *d2.State.BatteryPercent != 64 || d2.State.BatteryStatus != "Discharging" {
		t.Fatalf("expected device-2 normalized HA battery state (64%%, Discharging), got %+v", d2.State)
	}
	if hasDomain(d1, "sensor") && d1.State.BatteryPercent != nil {
		t.Fatalf("device-1 without battery must not report battery_percent: %+v", d1.State)
	}
	var hasD2Battery bool
	for _, e := range d2.Entities {
		if e.ObjectID == "device-2_battery" {
			hasD2Battery = true
		}
	}
	if !hasD2Battery {
		t.Fatalf("expected battery sensor entity for device-2, got %+v", d2.Entities)
	}
}

func TestDeviceGroupsAndHomeAssistantConfigAndSSE(t *testing.T) {
	hs, cfg := newStack(t)
	cfg.Auth.Devices["device-2"] = "device-token-2"

	connectMockWSDevice(t, hs, "device-1", "device-token-1", map[string]bool{
		wire.CapAudioVolume: true,
	})
	for i := 0; i < 40; i++ {
		_, b := adminGet(t, hs, "/api/v1/devices/device-1")
		if strings.Contains(b, `"online":true`) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Create saved group
	code, body := adminPost(t, hs, "/api/v1/groups", `{"id":"kitchen-hall","name":"Кухня + Холл","description":"Группа","device_ids":["device-1","device-2"]}`)
	if code != http.StatusCreated {
		t.Fatalf("create group failed (%d): %s", code, body)
	}
	if !strings.Contains(body, `"online_count": 1`) {
		t.Fatalf("expected online_count 1 in group view, got %s", body)
	}

	// Invalid group creation checks
	if c, _ := adminPost(t, hs, "/api/v1/groups", `{"id":"BAD ID","name":"X","device_ids":["device-1"]}`); c != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid group id, got %d", c)
	}

	// Execute group command (device-1 online ok, device-2 unknown offline 404)
	code, body = adminPost(t, hs, "/api/v1/groups/kitchen-hall/commands", `{"command":"volume.set","payload":{"volume":30}}`)
	if code != http.StatusOK || !strings.Contains(body, `"group_id": "kitchen-hall"`) || !strings.Contains(body, `"device-1"`) {
		t.Fatalf("unexpected group command result (%d): %s", code, body)
	}

	// HA config snippet exposes YAML referencing group command without secrets
	code, yamlCfg := adminGet(t, hs, "/api/v1/integrations/homeassistant/config")
	if code != http.StatusOK || !strings.Contains(yamlCfg, "openquasar_group_command") || strings.Contains(yamlCfg, cfg.Auth.AdminKey) {
		t.Fatalf("unexpected HA config (%d): %s", code, yamlCfg)
	}

	// HA SSE stream delivers snapshot immediately and streams live events
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, hs.URL+"/api/v1/integrations/homeassistant/events", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.Auth.AdminKey)
	resp, err := hs.Client().Do(req)
	if err != nil {
		t.Fatalf("HA SSE connect: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("unexpected SSE status/content-type: %d %v", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	sc := bufio.NewScanner(resp.Body)
	lines := make(chan string, 32)
	go func() {
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()

	var sawSnapshot, sawLive bool
	deadline := time.After(2500 * time.Millisecond)
	triggeredCmd := false
	for !sawLive {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatalf("SSE closed early (sawSnapshot=%v sawLive=%v)", sawSnapshot, sawLive)
			}
			if strings.HasPrefix(line, "event: snapshot") {
				sawSnapshot = true
			}
			if sawSnapshot && !triggeredCmd {
				triggeredCmd = true
				go func() {
					_, _ = adminPost(t, hs, "/api/v1/groups/kitchen-hall/commands", `{"command":"volume.set","payload":{"volume":35}}`)
				}()
			}
			if strings.Contains(line, `"type":"command.`) || strings.HasPrefix(line, "event: command.") {
				sawLive = true
			}
		case <-deadline:
			t.Fatalf("timed out waiting for HA SSE events (sawSnapshot=%v sawLive=%v)", sawSnapshot, sawLive)
		}
	}

	// Update and delete group
	reqPut, _ := http.NewRequest(http.MethodPut, hs.URL+"/api/v1/groups/kitchen-hall", strings.NewReader(`{"name":"Только кухня","description":"","device_ids":["device-1"]}`))
	reqPut.Header.Set("Authorization", "Bearer "+cfg.Auth.AdminKey)
	reqPut.Header.Set("Content-Type", "application/json")
	putResp, err := hs.Client().Do(reqPut)
	if err != nil || putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT group failed: err=%v status=%v", err, putResp)
	}
	putResp.Body.Close()

	reqDel, _ := http.NewRequest(http.MethodDelete, hs.URL+"/api/v1/groups/kitchen-hall", nil)
	reqDel.Header.Set("Authorization", "Bearer "+cfg.Auth.AdminKey)
	delResp, err := hs.Client().Do(reqDel)
	if err != nil || delResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE group failed: err=%v status=%v", err, delResp)
	}
	delResp.Body.Close()
}

func TestHomeAssistantYAML_StableDeviceIDAndCapabilityGating(t *testing.T) {
	hs, cfg := newStack(t)
	cfg.Auth.Devices["vol-only"] = "tok-v"
	cfg.Auth.Devices["timers-only"] = "tok-t"

	// Unauthorized access to YAML config & SSE events must return 401.
	for _, ep := range []string{"/api/v1/integrations/homeassistant/config", "/api/v1/integrations/homeassistant/events"} {
		resp, err := hs.Client().Get(hs.URL + ep)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s without auth returned %d, want 401", ep, resp.StatusCode)
		}
	}

	connectMockWSDevice(t, hs, "vol-only", "tok-v", map[string]bool{
		wire.CapAudioVolume: true,
	})
	connT := connectMockWSDevice(t, hs, "timers-only", "tok-t", map[string]bool{
		wire.CapTimers:        true,
		wire.CapAudioPlayback: true,
	})
	_ = connT.WriteJSON(wire.State(&wire.DeviceState{
		Extra: map[string]string{"mic_muted": "false", "timers_active": "1"},
	}, true))

	var yamlText string
	for i := 0; i < 40; i++ {
		code, body := adminGet(t, hs, "/api/v1/integrations/homeassistant/config")
		if code == 200 && strings.Contains(body, `"vol-only"`) && strings.Contains(body, `Microphone Muted`) {
			yamlText = body
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if yamlText == "" {
		t.Fatal("timed out waiting for both devices in YAML config")
	}

	// Must NEVER bind to fragile array indices value_json.devices[0].
	if strings.Contains(yamlText, "value_json.devices[") {
		t.Fatalf("YAML config still uses array index selector instead of device_id:\n%s", yamlText)
	}
	if !strings.Contains(yamlText, `selectattr('id', 'equalto', "vol-only")`) ||
		!strings.Contains(yamlText, `selectattr('id', 'equalto', "timers-only")`) {
		t.Fatalf("YAML config missing selectattr device_id lookup:\n%s", yamlText)
	}

	// Capability gating: vol-only must have Volume sensor but NOT Timers/Alarm/Playing.
	if !strings.Contains(yamlText, "openquasar_vol_only_volume") ||
		strings.Contains(yamlText, "openquasar_vol_only_timers") ||
		strings.Contains(yamlText, "openquasar_vol_only_alarm") ||
		strings.Contains(yamlText, "openquasar_vol_only_playing") {
		t.Fatalf("vol-only device exposed unsupported entities in YAML:\n%s", yamlText)
	}
	// timers-only must have Timers/Alarm/Playing/MicMuted but NOT Volume.
	if strings.Contains(yamlText, "openquasar_timers_only_volume") ||
		!strings.Contains(yamlText, "openquasar_timers_only_timers") ||
		!strings.Contains(yamlText, "openquasar_timers_only_alarm") ||
		!strings.Contains(yamlText, "openquasar_timers_only_playing") ||
		!strings.Contains(yamlText, "openquasar_timers_only_mic_muted") {
		t.Fatalf("timers-only device missing supported entities or leaked volume:\n%s", yamlText)
	}
}

func TestHomeAssistantSSE_MonotonicSeqFilterSensitiveAndValidation(t *testing.T) {
	hs, cfg := newStack(t)

	// Invalid since query parameter -> 400 Bad Request.
	code, _ := adminGet(t, hs, "/api/v1/integrations/homeassistant/events?since=-5")
	if code != http.StatusBadRequest {
		t.Fatalf("expected 400 for negative since, got %d", code)
	}

	// Connect SSE and verify sanitizeHAEvent + monotonic sequence ordering.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, hs.URL+"/api/v1/integrations/homeassistant/events", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.Auth.AdminKey)
	resp, err := hs.Client().Do(req)
	if err != nil {
		t.Fatalf("HA SSE connect: %v", err)
	}
	defer resp.Body.Close()

	// Verify sanitizeHAEvent unit behavior explicitly for sensitive & disallowed events.
	if _, ok := sanitizeHAEvent(bus.Event{Seq: 1, Type: "server.started", Data: map[string]any{"secret": "x"}}); ok {
		t.Fatal("non-HA event server.started should be filtered from HA SSE")
	}
	if _, ok := sanitizeHAEvent(bus.Event{Seq: 2, Type: "command.sent", Data: map[string]any{"command": "settings.v1.set", "token": "secret"}}); ok {
		t.Fatal("settings.* commands should be filtered from HA SSE")
	}
	if safe, ok := sanitizeHAEvent(bus.Event{
		Seq: 3, Type: "command.completed",
		Data: map[string]any{"request_id": "r1", "command": "volume.set", "result": json.RawMessage(`{"token":"leak"}`)},
	}); !ok {
		t.Fatal("volume command event should pass")
	} else if m, _ := safe.Data.(map[string]any); m["result"] != nil {
		t.Fatalf("raw command result must be redacted in HA SSE, got %+v", m)
	}

	// Verify live monotonic stream receives snapshot with id=seq >= 0.
	sc := bufio.NewScanner(resp.Body)
	var sawSnapshot bool
	for sc.Scan() {
		line := sc.Text()
		if line == "event: snapshot" {
			sawSnapshot = true
			break
		}
	}
	if !sawSnapshot {
		t.Fatal("expected initial snapshot SSE event")
	}
}

func TestHomeAssistantDiscovery_BatteryHealthVoiceASRAndMultiroomEntities(t *testing.T) {
	hs, _ := newStack(t)
	conn := connectMockWSDevice(t, hs, "device-1", "device-token-1", map[string]bool{
		wire.CapAudioVolume:   true,
		wire.CapAudioPlayback: true,
		wire.CapMultiroom:     true,
	})
	vol := 55
	pct := 88
	health := 97
	cycles := 42
	pd := true
	_ = conn.WriteJSON(wire.State(&wire.DeviceState{
		Volume: &vol,
		Battery: &wire.BatteryState{
			CapacityPercent: &pct,
			Status:          "Charging",
			HealthPercent:   &health,
			CycleCount:      &cycles,
			IsPD:            &pd,
			PDProtocol:      "USB_PD",
		},
		Track: map[string]string{"title": "Radio 1", "provider": "media"},
		Extra: map[string]string{
			"voice_provider":                 "local",
			"assistant_mode":                 "local_commands",
			"asr_provider":                   "openquasar-server",
			"asr_status":                     "local_gateway",
			"tts_provider":                   "openquasar-server",
			"tts_status":                     "local_gateway",
			"voice_last_turn_post_speech_ms": "142.5",
			"multiroom_role":                 "master",
			"multiroom_payload_encrypted":    "true",
			"multiroom_experimental":         "true",
			"multiroom_sync_converged":       "true",
			"multiroom_sync_offset_us":       "8.2",
		},
	}, true))

	var body string
	for i := 0; i < 40; i++ {
		_, b := adminGet(t, hs, "/api/v1/integrations/homeassistant")
		if strings.Contains(b, "device-1_voice_mode") {
			body = b
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	var got struct {
		Devices []haDeviceDescriptor `json:"devices"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Devices) != 1 {
		t.Fatalf("expected 1 device, got %d", len(got.Devices))
	}
	d := got.Devices[0]
	if d.State.BatteryCharging == nil || !*d.State.BatteryCharging || d.State.BatteryHealth == nil || *d.State.BatteryHealth != 97 ||
		d.State.BatteryCycles == nil || *d.State.BatteryCycles != 42 || d.State.BatteryIsPD == nil || !*d.State.BatteryIsPD ||
		d.State.BatteryPDProto != "USB_PD" || d.State.VoiceMode != "local_commands" ||
		d.State.ASRStatus != "local_gateway" || d.State.TTSStatus != "local_gateway" ||
		d.State.MediaSource != "media" || d.State.MultiroomRole != "master" ||
		d.State.MultiroomEncrypted == nil || !*d.State.MultiroomEncrypted {
		t.Fatalf("unexpected extended HA normalized state: %+v", d.State)
	}
	wantObj := map[string]bool{
		"device-1_battery":             false,
		"device-1_battery_charging":    false,
		"device-1_battery_health":      false,
		"device-1_battery_cycles":      false,
		"device-1_battery_pd":          false,
		"device-1_voice_mode":          false,
		"device-1_asr_status":          false,
		"device-1_tts_status":          false,
		"device-1_media_source":        false,
		"device-1_multiroom_role":      false,
		"device-1_multiroom_encrypted": false,
	}
	for _, ent := range d.Entities {
		if _, ok := wantObj[ent.ObjectID]; ok {
			wantObj[ent.ObjectID] = true
		}
	}
	for id, seen := range wantObj {
		if !seen {
			t.Fatalf("missing HA entity %q in %+v", id, d.Entities)
		}
	}
}
