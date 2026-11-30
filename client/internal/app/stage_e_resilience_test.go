package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"openquasar/client/internal/app"
	"openquasar/client/pkg/clientconf"
	"openquasar/client/pkg/session"
	"openquasar/pkg/settingsapi"
	"openquasar/server/pkg/teststack"
)

func TestOfflineResilience_StandaloneOperationAndNonDestructiveReconnect(t *testing.T) {
	dir := t.TempDir()
	localMediaRoot := filepath.Join(dir, "media")
	if err := os.MkdirAll(localMediaRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	// Part 1: Pure offline / standalone operation without any server URL works completely cleanly.
	cfg := clientconf.Default()
	cfg.Mode = "mock"
	cfg.DeviceID = "offline-station"
	cfg.Token = "offline-token"
	cfg.ServerURL = "" // explicitly offline
	cfg.Voice.Enabled = true
	cfg.Voice.Provider = "local"
	cfg.Voice.ASRProvider = "none"
	cfg.Voice.TTSProvider = "none"
	cfg.SmartHome.Provider = "none"
	cfg.TimersPath = filepath.Join(dir, "timers.json")

	rt, err := app.Build(context.Background(), app.Options{
		Config:         cfg,
		SettingsPath:   filepath.Join(dir, "settings.json"),
		SDKGatewayAddr: "127.0.0.1:0",
	})
	if err != nil {
		t.Fatalf("offline Build failed: %v", err)
	}

	// Verify local voice commands, timers, alarms, skills & local media settings operate with zero internet.
	ctx := context.Background()
	if reply, err := rt.AliceCoord.Ask(ctx, "поставь таймер на 5 минут"); err != nil || !strings.Contains(reply, "Таймер") {
		t.Fatalf("offline timer command failed: reply=%q err=%v", reply, err)
	}
	if reply, err := rt.AliceCoord.Ask(ctx, "посчитай 7 умножить на 8"); err != nil || reply != "Получится 56" {
		t.Fatalf("offline calc skill failed: reply=%q err=%v", reply, err)
	}
	if reply, err := rt.AliceCoord.Ask(ctx, "добавь кофе в список покупок"); err != nil || !strings.Contains(reply, "кофе") {
		t.Fatalf("offline shopping skill failed: reply=%q err=%v", reply, err)
	}

	// Update local setting offline through local SDK Gateway HTTP API.
	reqLocal, _ := http.NewRequest(http.MethodPut, "http://"+rt.SDKGateway.Addr().String()+"/api/v1/settings",
		strings.NewReader(`{"id":"audio.volume_step","value":7}`))
	reqLocal.Header.Set("Content-Type", "application/json")
	respLocal, err := (&http.Client{Timeout: time.Second}).Do(reqLocal)
	if err != nil || respLocal.StatusCode != http.StatusOK {
		t.Fatalf("offline local setting update failed: err=%v resp=%v", err, respLocal)
	}
	respLocal.Body.Close()

	if err := rt.Close(); err != nil {
		t.Fatalf("offline rt.Close: %v", err)
	}

	// Part 2: Switch to Managed mode connecting to server with the SAME persisted settings.json.
	// Server MUST observe the fresher local settings without overwriting them on reconnect!
	server := teststack.Start(t, teststack.Options{
		DatabasePath: filepath.Join(dir, "server.db"),
		Devices:      map[string]string{"offline-station": "offline-token"},
	})
	managedCfg := clientconf.Default()
	managedCfg.Mode = "mock"
	managedCfg.DeviceID = "offline-station"
	managedCfg.Token = "offline-token"
	managedCfg.ServerURL = server.WSURL()
	managedCfg.Reconnect.MinBackoffSec = 0.2
	managedCfg.SmartHome.Provider = "none"
	managedCfg.TimersPath = cfg.TimersPath

	rtManaged, err := app.Build(context.Background(), app.Options{
		Config:       managedCfg,
		SettingsPath: filepath.Join(dir, "settings.json"),
	})
	if err != nil {
		t.Fatalf("managed Build failed: %v", err)
	}
	defer rtManaged.Close()

	runCtx, runCancel := context.WithCancel(context.Background())
	sess := session.New(managedCfg, rtManaged.WireHandler(managedCfg.ServerURL, true), nil)
	done := make(chan struct{})
	go func() { defer close(done); _ = sess.Run(runCtx) }()
	defer func() { runCancel(); <-done }()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := server.Reg.Sender("offline-station"); ok {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	reqGet, _ := http.NewRequest(http.MethodGet, server.HS.URL+"/api/v1/devices/offline-station/settings", nil)
	reqGet.Header.Set("Authorization", "Bearer "+server.Cfg.Auth.AdminKey)
	getResp, err := server.HS.Client().Do(reqGet)
	if err != nil || getResp.StatusCode != http.StatusOK {
		t.Fatalf("managed settings fetch failed: err=%v resp=%v", err, getResp)
	}
	var snap settingsapi.Snapshot
	_ = json.NewDecoder(getResp.Body).Decode(&snap)
	getResp.Body.Close()

	var volStep string
	var hasSkills bool
	for _, s := range snap.Settings {
		if s.ID == "audio.volume_step" {
			volStep = string(s.Effective)
		}
	}
	for _, p := range snap.Plugins {
		if p.ID == "skills" {
			hasSkills = true
		}
	}
	if volStep != "7" || !hasSkills {
		t.Fatalf("expected reconnect to preserve offline setting volume_step=7 and register skills plugin, got step=%q skills=%v", volStep, hasSkills)
	}
}
