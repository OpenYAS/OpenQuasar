package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"openquasar/pkg/wire"
	"openquasar/server/internal/config"
)

func TestGroups_CapabilityFilteringPruneVolumeStopAndHAMQTT(t *testing.T) {
	hs, cfg := newStack(t)
	cfg.Auth.Devices["vol-dev"] = "tok-v"
	cfg.Auth.Devices["led-dev"] = "tok-l"
	cfg.Auth.Devices["offline-dev"] = "tok-o"

	connectMockWSDevice(t, hs, "vol-dev", "tok-v", map[string]bool{
		wire.CapAudioVolume:   true,
		wire.CapAudioPlayback: true,
	})
	connectMockWSDevice(t, hs, "led-dev", "tok-l", map[string]bool{
		wire.CapLED: true,
	})

	for i := 0; i < 40; i++ {
		_, b1 := adminGet(t, hs, "/api/v1/devices/vol-dev")
		_, b2 := adminGet(t, hs, "/api/v1/devices/led-dev")
		if strings.Contains(b1, `"online":true`) && strings.Contains(b2, `"online":true`) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	code, body := adminPost(t, hs, "/api/v1/groups", `{"id":"home-speakers","name":"Дом","device_ids":["vol-dev","led-dev","offline-dev"]}`)
	if code != http.StatusCreated {
		t.Fatalf("create group failed (%d): %s", code, body)
	}

	// Volume command should succeed on vol-dev, skip led-dev (unsupported), skip offline-dev (offline).
	code, body = adminPost(t, hs, "/api/v1/groups/home-speakers/volume", `{"volume":45}`)
	if code != http.StatusOK {
		t.Fatalf("group volume failed (%d): %s", code, body)
	}
	var volOut struct {
		Summary struct {
			Succeeded          int  `json:"succeeded"`
			SkippedOffline     int  `json:"skipped_offline"`
			SkippedUnsupported int  `json:"skipped_unsupported"`
			PartialFailure     bool `json:"partial_failure"`
		} `json:"summary"`
	}
	if err := json.Unmarshal([]byte(body), &volOut); err != nil {
		t.Fatalf("parse group volume output: %v (%s)", err, body)
	}
	if volOut.Summary.Succeeded != 1 || volOut.Summary.SkippedOffline != 1 || volOut.Summary.SkippedUnsupported != 1 || !volOut.Summary.PartialFailure {
		t.Fatalf("unexpected capability/offline filtering summary: %+v", volOut.Summary)
	}

	// Prune offline members removes offline-dev and keeps vol-dev + led-dev.
	code, body = adminPost(t, hs, "/api/v1/groups/home-speakers/prune-offline", `{}`)
	if code != http.StatusOK || !strings.Contains(body, `"offline-dev"`) || !strings.Contains(body, `"member_count": 2`) {
		t.Fatalf("prune-offline unexpected (%d): %s", code, body)
	}

	// Group stop hits vol-dev cleanly.
	code, body = adminPost(t, hs, "/api/v1/groups/home-speakers/stop", `{}`)
	if code != http.StatusOK || !strings.Contains(body, `"succeeded": 1`) {
		t.Fatalf("group stop unexpected (%d): %s", code, body)
	}

	// HA MQTT discovery generates capability-gated config payloads without credentials.
	code, body = adminGet(t, hs, "/api/v1/integrations/homeassistant/mqtt")
	if code != http.StatusOK || !strings.Contains(body, `"discovery_topic": "homeassistant/number/openquasar_vol_dev_volume/config"`) ||
		strings.Contains(body, "openquasar_led_dev_volume") {
		t.Fatalf("HA MQTT discovery unexpected (%d): %s", code, body)
	}

	// HA Services translates service -> capability-gated command.
	code, body = adminPost(t, hs, "/api/v1/integrations/homeassistant/services", `{"group_id":"home-speakers","service":"volume_set","data":{"volume":50}}`)
	if code != http.StatusOK || !strings.Contains(body, `"succeeded": 1`) {
		t.Fatalf("HA service group call unexpected (%d): %s", code, body)
	}
}

func TestSmartHome_AuthorizedAllowlistAndSecurityExclusion(t *testing.T) {
	var calledService string
	var calledEntity string
	haSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ha-test-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/api/states" {
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"entity_id": "light.kitchen", "state": "off", "attributes": map[string]any{"friendly_name": "Свет на кухне"}},
				{"entity_id": "lock.front_door", "state": "locked", "attributes": map[string]any{"friendly_name": "Замок двери"}},
				{"entity_id": "alarm_control_panel.home", "state": "armed_away", "attributes": map[string]any{"friendly_name": "Охрана дома"}},
			})
			return
		}
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/services/") {
			calledService = strings.TrimPrefix(r.URL.Path, "/api/services/")
			var p map[string]any
			_ = json.NewDecoder(r.Body).Decode(&p)
			calledEntity, _ = p["entity_id"].(string)
			_ = json.NewEncoder(w).Encode([]any{})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer haSrv.Close()

	hs, cfg := newStack(t)
	cfg.SmartHome.Enabled = true
	cfg.SmartHome.Provider = "homeassistant"
	cfg.SmartHome.BaseURL = haSrv.URL
	cfg.SmartHome.Token = "ha-test-secret"
	cfg.SmartHome.AllowSecurityDevices = false
	cfg.SmartHome.AllowPrivateIPs = true
	cfg.SmartHome.AllowedDomains = []string{"light", "switch", "climate", "script"}
	cfg.SmartHome.Aliases = map[string]string{"вечер": "script.evening"}
	cfg.SmartHome.DevicePermissions = map[string]config.SmartHomeDevicePermission{
		"device-1": {Entities: []string{"light.kitchen", "script.evening"}, Actions: []string{"turn_on"}},
	}

	// 1. Unauthenticated request blocked 401.
	reqUnauth, _ := http.NewRequest(http.MethodPost, hs.URL+"/api/v1/smarthome/voice", strings.NewReader(`{"text":"включи свет на кухне"}`))
	resp, err := hs.Client().Do(reqUnauth)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth, got %d", resp.StatusCode)
	}

	// 2. Registered device Bearer token can list allowed non-security entities ONLY (no HA secret leak!).
	reqEnt, _ := http.NewRequest(http.MethodGet, hs.URL+"/api/v1/smarthome/entities", nil)
	reqEnt.Header.Set("X-Device-ID", "device-1")
	reqEnt.Header.Set("Authorization", "Bearer device-token-1")
	entResp, err := hs.Client().Do(reqEnt)
	if err != nil || entResp.StatusCode != http.StatusOK {
		t.Fatalf("device entities list failed: err=%v resp=%v", err, entResp)
	}
	var entPayload struct {
		Entities []haEntityState `json:"entities"`
	}
	_ = json.NewDecoder(entResp.Body).Decode(&entPayload)
	entResp.Body.Close()
	if len(entPayload.Entities) != 1 || entPayload.Entities[0].EntityID != "light.kitchen" {
		t.Fatalf("expected only safe allowlisted light.kitchen, got %+v", entPayload.Entities)
	}

	// 3. Security command ("открой замок входной двери") is explicitly denied 403.
	reqLock, _ := http.NewRequest(http.MethodPost, hs.URL+"/api/v1/smarthome/voice", strings.NewReader(`{"text":"открой замок двери"}`))
	reqLock.Header.Set("X-Device-ID", "device-1")
	reqLock.Header.Set("Authorization", "Bearer device-token-1")
	reqLock.Header.Set("Content-Type", "application/json")
	lockResp, err := hs.Client().Do(reqLock)
	if err != nil {
		t.Fatal(err)
	}
	lockResp.Body.Close()
	if lockResp.StatusCode != http.StatusForbidden || calledService != "" {
		t.Fatalf("expected 403 security denial with zero HA calls, got status=%d called=%q", lockResp.StatusCode, calledService)
	}
	reqScript, _ := http.NewRequest(http.MethodPost, hs.URL+"/api/v1/smarthome/voice", strings.NewReader(`{"text":"запусти вечер"}`))
	reqScript.Header.Set("X-Device-ID", "device-1")
	reqScript.Header.Set("Authorization", "Bearer device-token-1")
	scriptResp, err := hs.Client().Do(reqScript)
	if err != nil {
		t.Fatal(err)
	}
	scriptResp.Body.Close()
	if scriptResp.StatusCode != http.StatusForbidden || calledService != "" {
		t.Fatalf("expected 403 for indirect action, got status=%d called=%q", scriptResp.StatusCode, calledService)
	}

	// 4. Safe voice command triggers HA light/turn_on via authorized server bridge.
	reqLight, _ := http.NewRequest(http.MethodPost, hs.URL+"/api/v1/smarthome/voice", strings.NewReader(`{"text":"включи свет на кухне"}`))
	reqLight.Header.Set("X-Device-ID", "device-1")
	reqLight.Header.Set("Authorization", "Bearer device-token-1")
	reqLight.Header.Set("Content-Type", "application/json")
	lightResp, err := hs.Client().Do(reqLight)
	if err != nil || lightResp.StatusCode != http.StatusOK {
		t.Fatalf("light command failed: err=%v resp=%v", err, lightResp)
	}
	lightResp.Body.Close()
	if calledService != "light/turn_on" || calledEntity != "light.kitchen" {
		t.Fatalf("unexpected HA call: service=%q entity=%q", calledService, calledEntity)
	}
}

func TestSmartHomeDeviceGrantsAndQuota(t *testing.T) {
	ha := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/states" {
			t.Errorf("unexpected upstream call: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`[{"entity_id":"light.kitchen"},{"entity_id":"light.bedroom"}]`))
	}))
	defer ha.Close()
	stack, cfg := newStack(t)
	cfg.Auth.Devices["device-2"] = "device-token-2"
	cfg.Auth.Devices["device-3"] = "device-token-3"
	cfg.SmartHome.Enabled = true
	cfg.SmartHome.BaseURL = ha.URL
	cfg.SmartHome.AllowPrivateIPs = true
	cfg.SmartHome.Token = "test-upstream-token"
	cfg.SmartHome.RequestsPerMinute = 1
	cfg.SmartHome.DevicePermissions = map[string]config.SmartHomeDevicePermission{
		"device-1": {Entities: []string{"light.kitchen"}, Actions: []string{"turn_on"}},
		"device-2": {Entities: []string{"light.bedroom"}, Actions: []string{"turn_off"}},
	}
	request := func(method, path, id, token, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, stack.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Device-ID", id)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := stack.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	const entities = "/api/v1/smarthome/entities"
	const voice = "/api/v1/smarthome/voice"
	if resp := request("GET", entities, "device-3", "device-token-3", ""); resp.StatusCode != 403 {
		t.Fatalf("missing or revoked grant: HTTP %d", resp.StatusCode)
	}
	if resp := request("GET", entities, "device-2", "device-token-1", ""); resp.StatusCode != 401 {
		t.Fatalf("mismatched bearer and device: HTTP %d", resp.StatusCode)
	}
	if resp := request("POST", voice, "device-1", "device-token-1", `{"text":"выключи свет"}`); resp.StatusCode != 403 {
		t.Fatalf("ungranted action: HTTP %d", resp.StatusCode)
	}
	denied := request("GET", entities, "device-1", "device-token-1", "")
	if denied.StatusCode == 200 { // One request can straddle the UTC minute boundary.
		denied = request("GET", entities, "device-1", "device-token-1", "")
	}
	if denied.StatusCode != 429 || denied.Header.Get("Retry-After") == "" {
		t.Fatalf("errors must count against quota: HTTP %d, headers %v", denied.StatusCode, denied.Header)
	}
	resp := request("GET", entities, "device-2", "device-token-2", "")
	var listed struct{ Entities []haEntityState }
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&listed) != nil ||
		len(listed.Entities) != 1 || listed.Entities[0].EntityID != "light.bedroom" {
		t.Fatalf("other device quota and entity grants: HTTP %d, entities %+v", resp.StatusCode, listed.Entities)
	}
	resp = request("GET", entities, "device-2", "device-token-2", "")
	if resp.StatusCode == 200 {
		resp = request("GET", entities, "device-2", "device-token-2", "")
	}
	if resp.StatusCode != 429 {
		t.Fatalf("successful requests must count against quota, got HTTP %d", resp.StatusCode)
	}
}
