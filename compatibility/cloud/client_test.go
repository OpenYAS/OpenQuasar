package cloud

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestClientPing(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ping" {
			t.Errorf("expected /ping, got %s", r.URL.Path)
		}
		w.Header().Set("RS-Weight", "1")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("rs_weight=1\n"))
	}))
	defer ts.Close()

	client := NewClient(CloudConfig{BackendURL: ts.URL})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	val, err := client.Ping(ctx)
	if err != nil {
		t.Fatalf("Ping error: %v", err)
	}
	if val != "rs_weight=1" {
		t.Errorf("expected rs_weight=1, got %q", val)
	}
}

func TestClientGenerate204(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/generate_204" {
			t.Errorf("expected /generate_204, got %s", r.URL.Path)
		}
		w.Header().Set("X-Start-Time", "123456789")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer ts.Close()

	client := NewClient(CloudConfig{ScbhURL: ts.URL})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	latency, err := client.Generate204(ctx)
	if err != nil {
		t.Fatalf("Generate204 error: %v", err)
	}
	if latency < 0 {
		t.Errorf("unexpected negative latency: %v", latency)
	}
}

func TestClientCheckUpdates(t *testing.T) {
	var receivedQuery string
	var speakerHeader string

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/check_updates" {
			t.Errorf("expected /check_updates, got %s", r.URL.Path)
		}
		receivedQuery = r.URL.RawQuery
		speakerHeader = r.Header.Get("X-YaQuasarClientFeature-SpeakerDriver")

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"hasUpdate":true,"version":"0.369.1.50","downloadUrl":"https://cdn.example.com/ota.zip","critical":1}`))
	}))
	defer ts.Close()

	client := NewClient(CloudConfig{BackendURL: ts.URL})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	req := UpdateCheckRequest{
		DeviceID:        "dev-123",
		Platform:        "yandexmicro",
		Version:         "0.369.1.24",
		Revision:        "default",
		Locale:          "ru_RU",
		ForceAutoUpdate: true,
	}

	resp, err := client.CheckUpdates(ctx, req)
	if err != nil {
		t.Fatalf("CheckUpdates error: %v", err)
	}
	if !resp.HasUpdate {
		t.Errorf("expected HasUpdate=true")
	}
	if resp.Version != "0.369.1.50" {
		t.Errorf("expected version 0.369.1.50, got %s", resp.Version)
	}
	if resp.Critical != 1 {
		t.Errorf("expected critical=1, got %d", resp.Critical)
	}
	if !strings.Contains(receivedQuery, "device_id=dev-123") {
		t.Errorf("query missing device_id: %s", receivedQuery)
	}
	if speakerHeader != "true" {
		t.Errorf("missing SpeakerDriver header, got %q", speakerHeader)
	}
}

func TestClientSendMetrics(t *testing.T) {
	var receivedBody string

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/quasar_metrics/write/batch" {
			t.Errorf("expected /quasar_metrics/write/batch, got %s", r.URL.Path)
		}
		b, _ := io.ReadAll(r.Body)
		receivedBody = string(b)
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("\nOK"))
	}))
	defer ts.Close()

	client := NewClient(CloudConfig{MetricsURL: ts.URL})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	err := client.SendMetrics(ctx, []byte(`{"events":[{"name":"ping"}]}`))
	if err != nil {
		t.Fatalf("SendMetrics error: %v", err)
	}
	if !strings.Contains(receivedBody, "ping") {
		t.Errorf("expected body with ping, got: %s", receivedBody)
	}
}

func TestClientGetSyncInfo(t *testing.T) {
	var authHeader string

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/get_sync_info" {
			t.Errorf("expected /get_sync_info, got %s", r.URL.Path)
		}
		authHeader = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok","config":{"adbd":{"forceDisable":true}}}`))
	}))
	defer ts.Close()

	client := NewClient(CloudConfig{BackendURL: ts.URL})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	resp, err := client.GetSyncInfo(ctx, SyncInfoRequest{DeviceID: "dev-456"}, "test-oauth-token")
	if err != nil {
		t.Fatalf("GetSyncInfo error: %v", err)
	}
	if resp.Status != "ok" {
		t.Errorf("expected status ok, got %s", resp.Status)
	}
	if authHeader != "OAuth test-oauth-token" {
		t.Errorf("expected Authorization: OAuth test-oauth-token, got %q", authHeader)
	}
}

func TestClientExtendedEndpoints(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/glagol/v2.0/check_token":
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"status":"ok","owner":true,"guest":false}`))
		case "/update_device_state":
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"status":"ok"}`))
		case "/allow_update":
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"status":"ok","allow":true}`))
		case "/confirm_update":
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"status":"ok"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	client := NewClient(CloudConfig{BackendURL: ts.URL})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	// 1. CheckGlagolToken
	tokResp, err := client.CheckGlagolToken(ctx, CheckTokenRequest{Token: "test", DeviceID: "dev"})
	if err != nil || !tokResp.Owner {
		t.Fatalf("CheckGlagolToken failed: %v", err)
	}

	// 2. UpdateDeviceState
	err = client.UpdateDeviceState(ctx, DeviceStateRequest{DeviceID: "dev", State: map[string]interface{}{"vol": 50}}, "tok")
	if err != nil {
		t.Fatalf("UpdateDeviceState failed: %v", err)
	}

	// 3. AllowUpdate
	allowed, err := client.AllowUpdate(ctx, UpdateActionRequest{DeviceID: "dev", Version: "1.0"})
	if err != nil || !allowed {
		t.Fatalf("AllowUpdate failed: %v", err)
	}

	// 4. ConfirmUpdate
	err = client.ConfirmUpdate(ctx, UpdateActionRequest{DeviceID: "dev", Version: "1.0", Status: "ok"})
	if err != nil {
		t.Fatalf("ConfirmUpdate failed: %v", err)
	}
}

func TestProxyLocalAndHybridModes(t *testing.T) {
	client := NewClient(CloudConfig{BackendURL: "http://127.0.0.1:59999"}) // unreachable
	proxyLocal := NewProxy(client, ModeLocal, nil)

	reqPing := httptest.NewRequest(http.MethodGet, "/ping", nil)
	recPing := httptest.NewRecorder()
	proxyLocal.ServeHTTP(recPing, reqPing)
	if recPing.Code != http.StatusOK || !strings.Contains(recPing.Body.String(), "rs_weight=1") {
		t.Errorf("local ping failed: %d %s", recPing.Code, recPing.Body.String())
	}

	req204 := httptest.NewRequest(http.MethodGet, "/generate_204", nil)
	rec204 := httptest.NewRecorder()
	proxyLocal.ServeHTTP(rec204, req204)
	if rec204.Code != http.StatusNoContent {
		t.Errorf("local generate_204 failed: %d", rec204.Code)
	}

	reqUpdates := httptest.NewRequest(http.MethodGet, "/check_updates?device_id=test", nil)
	recUpdates := httptest.NewRecorder()
	proxyLocal.ServeHTTP(recUpdates, reqUpdates)
	if recUpdates.Code != http.StatusOK {
		t.Errorf("local check_updates status: %d", recUpdates.Code)
	}
	var updResp UpdateCheckResponse
	json.Unmarshal(recUpdates.Body.Bytes(), &updResp)
	if updResp.HasUpdate {
		t.Errorf("expected local hasUpdate=false")
	}

	// Test check_token on local proxy
	reqTok := httptest.NewRequest(http.MethodPost, "/glagol/v2.0/check_token", bytes.NewBufferString(`{"token":"valid"}`))
	recTok := httptest.NewRecorder()
	proxyLocal.ServeHTTP(recTok, reqTok)
	if recTok.Code != http.StatusOK {
		t.Errorf("local check_token status: %d", recTok.Code)
	}

	// Test update_device_state on local proxy
	reqState := httptest.NewRequest(http.MethodPost, "/update_device_state", bytes.NewBufferString(`{"volume":50}`))
	reqState.Header.Set("Authorization", "OAuth local-auth-token")
	recState := httptest.NewRecorder()
	proxyLocal.ServeHTTP(recState, reqState)
	if recState.Code != http.StatusOK {
		t.Errorf("local update_device_state status: %d", recState.Code)
	}

	// 2. ModeHybrid: upstream unreachable -> graceful fallback to local fixture
	proxyHybrid := NewProxy(client, ModeHybrid, nil)
	recHybrid := httptest.NewRecorder()
	proxyHybrid.ServeHTTP(recHybrid, reqUpdates)
	if recHybrid.Code != http.StatusOK {
		t.Errorf("hybrid check_updates expected 200 via fallback, got %d", recHybrid.Code)
	}
}
