package cloudsync

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"openquasar/compatibility/cloud"
)

type mockCloud struct {
	pingResp      string
	pingErr       error
	gen204Dur     time.Duration
	gen204Err     error
	updateResp    *cloud.UpdateCheckResponse
	updateErr     error
	metricsErr    error
	syncResp      *cloud.SyncInfoResponse
	syncErr       error
	metricsCalled bool
}

func (m *mockCloud) Ping(ctx context.Context) (string, error) {
	return m.pingResp, m.pingErr
}

func (m *mockCloud) Generate204(ctx context.Context) (time.Duration, error) {
	return m.gen204Dur, m.gen204Err
}

func (m *mockCloud) CheckUpdates(ctx context.Context, req cloud.UpdateCheckRequest) (*cloud.UpdateCheckResponse, error) {
	return m.updateResp, m.updateErr
}

func (m *mockCloud) SendMetrics(ctx context.Context, batch []byte) error {
	m.metricsCalled = true
	return m.metricsErr
}

func (m *mockCloud) GetSyncInfo(ctx context.Context, req cloud.SyncInfoRequest, authToken string) (*cloud.SyncInfoResponse, error) {
	return m.syncResp, m.syncErr
}

func (m *mockCloud) CheckGlagolToken(ctx context.Context, req cloud.CheckTokenRequest) (*cloud.CheckTokenResponse, error) {
	return &cloud.CheckTokenResponse{Status: "ok", Owner: true}, nil
}

func (m *mockCloud) UpdateDeviceState(ctx context.Context, req cloud.DeviceStateRequest, authToken string) error {
	return nil
}

func (m *mockCloud) AllowUpdate(ctx context.Context, req cloud.UpdateActionRequest) (bool, error) {
	return true, nil
}

func (m *mockCloud) ConfirmUpdate(ctx context.Context, req cloud.UpdateActionRequest) error {
	return nil
}

func TestManager_FullCycle(t *testing.T) {
	tmpDir := t.TempDir()
	cacheFile := filepath.Join(tmpDir, "user_config.dat")

	mock := &mockCloud{
		pingResp:   "rs_weight=1",
		gen204Dur:  5 * time.Millisecond,
		updateResp: &cloud.UpdateCheckResponse{HasUpdate: true, Version: "9.9.9", DownloadURL: "https://quasar.yandex.net/ota/9.9.9.bin"},
		syncResp: &cloud.SyncInfoResponse{
			Status:  "ok",
			RawJSON: []byte(`{"status":"ok","system_config":{"ok":true}}`),
		},
	}

	cfg := DefaultConfig()
	cfg.DeviceID = "test-station-1"
	cfg.UserConfigCachePath = cacheFile

	mgr := New(cfg, mock, nil)

	var receivedConfig *cloud.SyncInfoResponse
	mgr.SetOnConfigSync(func(resp *cloud.SyncInfoResponse) {
		receivedConfig = resp
	})

	var receivedOTA *cloud.UpdateCheckResponse
	mgr.SetOnOTAUpdate(func(resp *cloud.UpdateCheckResponse) {
		receivedOTA = resp
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := mgr.SyncOnce(ctx)
	if err != nil {
		t.Fatalf("SyncOnce error: %v", err)
	}

	st := mgr.Status()
	if !st.PingOK {
		t.Errorf("expected PingOK=true")
	}
	if !st.SyncOK {
		t.Errorf("expected SyncOK=true")
	}
	if !st.HasUpdate || st.UpdateVersion != "9.9.9" {
		t.Errorf("expected update 9.9.9, got %v", st)
	}
	if !st.MetricsOK {
		t.Errorf("expected MetricsOK=true")
	}
	if !mock.metricsCalled {
		t.Errorf("expected SendMetrics to be called")
	}

	if receivedConfig == nil || receivedConfig.Status != "ok" {
		t.Errorf("config callback not called or status not ok")
	}
	if receivedOTA == nil || receivedOTA.Version != "9.9.9" {
		t.Errorf("ota callback not called or version mismatch")
	}

	// Проверяем запись в кэш-файл
	b, err := os.ReadFile(cacheFile)
	if err != nil {
		t.Fatalf("read cache file: %v", err)
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal(b, &parsed); err != nil {
		t.Fatalf("unmarshal cached json: %v", err)
	}
}

func TestManager_ErrorResponseDoesNotReplaceCache(t *testing.T) {
	tmpDir := t.TempDir()
	cacheFile := filepath.Join(tmpDir, "user_config.dat")

	goodContent := []byte(`{"good":"config"}`)
	if err := os.WriteFile(cacheFile, goodContent, 0644); err != nil {
		t.Fatal(err)
	}

	mock := &mockCloud{
		syncResp: &cloud.SyncInfoResponse{
			Status:  "error",
			RawJSON: []byte(`{"status":"error"}`),
		},
	}

	cfg := DefaultConfig()
	cfg.DeviceID = "test-station-1"
	cfg.UserConfigCachePath = cacheFile
	mgr := New(cfg, mock, nil)

	_, err := mgr.SyncConfig(context.Background())
	if err == nil {
		t.Fatal("expected error on status=error sync response")
	}

	if mgr.Status().SyncOK {
		t.Fatal("expected SyncOK=false on failed sync")
	}

	// Good cache file must remain intact
	cached, err := os.ReadFile(cacheFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(cached) != string(goodContent) {
		t.Fatalf("good cache was overwritten: %s", string(cached))
	}
}

func TestManager_AutoUpdateRequiresExplicitScript(t *testing.T) {
	mock := &mockCloud{
		updateResp: &cloud.UpdateCheckResponse{HasUpdate: true, Version: "2.0.0", DownloadURL: "https://quasar.yandex.net/ota/2.0.0.bin"},
	}
	cfg := DefaultConfig()
	cfg.AutoUpdate = true
	cfg.OTAScriptPath = "" // missing script
	mgr := New(cfg, mock, nil)

	_, err := mgr.CheckOTA(context.Background())
	if err == nil {
		t.Fatal("expected error when AutoUpdate is enabled without explicit script path")
	}
}

func TestManager_DefaultPlatformIsModelAgnostic(t *testing.T) {
	def := DefaultConfig()
	if def.Platform != "" {
		t.Fatalf("DefaultConfig().Platform = %q, want empty (resolved from HAL/identity)", def.Platform)
	}

	mgr := New(Config{Platform: "bergamot"}, &mockCloud{}, nil)
	if mgr.cfg.Platform != "bergamot" {
		t.Fatalf("expected explicit platform bergamot to be preserved, got %q", mgr.cfg.Platform)
	}

	emptyMgr := New(Config{}, &mockCloud{}, nil)
	if emptyMgr.cfg.Platform != "" {
		t.Fatalf("expected empty platform without forced station-lite default, got %q", emptyMgr.cfg.Platform)
	}
}
