// Package e2e — сквозной интеграционный тест Quasar Server ↔ Quasar Client
// по 13-шаговому сценарию из постановки задачи (ЧАСТЬ XVIII Integration):
//
//  1. Server starts.
//  2. Client connects.
//  3. Authentication completes.
//  4. Client registers.
//  5. Capabilities are announced.
//  6. Server requests state.
//  7. Client responds.
//  8. Server sends command.
//  9. Client executes command.
//
// 10. Client acknowledges.
// 11. Connection drops.
// 12. Client reconnects.
// 13. State synchronizes again.
package e2e

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"openquasar/client/pkg/clientconf"
	"openquasar/client/pkg/mock"
	"openquasar/client/pkg/session"
	"openquasar/server/pkg/teststack"
)

func newClientConfig(wsURL string, fast bool) *clientconf.Config {
	cfg := clientconf.Default()
	cfg.ServerURL = wsURL
	cfg.DeviceID = "test-speaker-001"
	cfg.Token = "device-token-1"
	cfg.Device.Name = "E2E Speaker"
	cfg.Mock.InitialVolume = 35
	if fast {
		cfg.Reconnect.MinBackoffSec = 0.2
		cfg.Reconnect.MaxBackoffSec = 1
		cfg.Reconnect.StableAfterSec = 1
		cfg.HeartbeatIntervalSec = 1
		cfg.HelloTimeoutSec = 3
	}
	return cfg
}

// waitFor — общий поллинг-хелпер.
func waitFor(t *testing.T, timeout time.Duration, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for: %s", what)
}

// TestFullScenarioE2E — полный 13-шаговый сценарий.
func TestFullScenarioE2E(t *testing.T) {
	// 1. Server starts.
	st := teststack.Start(t, teststack.Options{
		AdminKey: "e2e-admin-key",
		Devices:  map[string]string{"test-speaker-001": "device-token-1"},
	})
	lg := log.New(io.Discard, "", 0)

	cfg := newClientConfig(st.WSURL(), true)
	mockDev := mock.New(cfg, lg)
	sess := session.New(cfg, mockDev, lg)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { sess.Run(ctx) }()

	// 2-3. Client connects + authentication completes (welcome получен).
	waitFor(t, 5*time.Second, "client online", func() bool {
		return sess.State() == "online"
	})

	// 4. Client registers.
	waitFor(t, 5*time.Second, "device registered", func() bool {
		resp, err := st.AdminGet("/api/v1/devices")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return strings.Contains(string(b), "test-speaker-001")
	})

	// 5. Capabilities are announced.
	{
		resp, err := st.AdminGet("/api/v1/devices/test-speaker-001/capabilities")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var got struct {
			Capabilities map[string]bool `json:"capabilities"`
		}
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatalf("caps json: %v (%s)", err, b)
		}
		if !got.Capabilities["audio.volume"] || !got.Capabilities["audio.playback"] || !got.Capabilities["device.state"] {
			t.Fatalf("capabilities not announced: %s", b)
		}
	}

	// 6-7. Server requests state → client responds (полная синхронизация).
	waitFor(t, 5*time.Second, "initial state synced (volume=35)", func() bool {
		code, body, err := st.AdminPostJSON("/api/v1/devices/test-speaker-001/commands",
			`{"command":"device.getState"}`)
		if err != nil || code != 200 {
			return false
		}
		return strings.Contains(body, `"volume": 35`)
	})

	// 8-10. Server sends command → client executes → acknowledges.
	{
		code, body, err := st.AdminPostJSON("/api/v1/devices/test-speaker-001/commands",
			`{"request_id":"e2e-vol","command":"volume.set","payload":{"volume":50}}`)
		if err != nil || code != 200 {
			t.Fatalf("volume.set: code=%d err=%v", code, err)
		}
		if !strings.Contains(body, `"ok"`) || !strings.Contains(body, `"volume": 50`) {
			t.Fatalf("volume.set ack: %s", body)
		}
	}

	// Состояние обновилось через автопосылку state после команды.
	waitFor(t, 5*time.Second, "state reports volume=50", func() bool {
		resp, err := st.AdminGet("/api/v1/devices/test-speaker-001/state")
		if err != nil {
			return false
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return strings.Contains(string(b), `"volume": 50`)
	})

	// 11. Connection drops (жёсткий обрыв).
	before := sess.Stats()
	sessDrop(t, sess)

	// Устройство перешло в offline.
	waitFor(t, 5*time.Second, "device offline after drop", func() bool {
		resp, err := st.AdminGet("/api/v1/devices/test-speaker-001")
		if err != nil {
			return false
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return strings.Contains(string(b), `"online": false`)
	})

	// 12. Client reconnects.
	waitFor(t, 10*time.Second, "client reconnected", func() bool {
		return sess.State() == "online" && sess.Stats().Reconnects > before.Reconnects
	})

	// 13. State synchronizes again.
	waitFor(t, 5*time.Second, "state resynced after reconnect", func() bool {
		resp, err := st.AdminGet("/api/v1/devices/test-speaker-001/state")
		if err != nil {
			return false
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return strings.Contains(string(b), `"volume": 50`) && strings.Contains(string(b), `"online": true`)
	})

	// Событийный след сценария.
	{
		resp, err := st.AdminGet("/api/v1/events?since=0&limit=1000")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		hist := string(b)
		for _, want := range []string{"device.online", "state.updated", "command.sent", "command.completed", "device.offline"} {
			if !strings.Contains(hist, want) {
				t.Fatalf("event %q missing in history: %s", want, hist)
			}
		}
	}
}

// sessDrop имитирует обрыв соединения, доступный и в рантайме устройства
// (device.Link.Drop; в mock-режиме это же делает chaos-петля).
func sessDrop(t *testing.T, s *session.Session) {
	t.Helper()
	s.TestDrop()
}

// TestCommandFailsWhenDeviceOffline — сервер не принимает команды offline.
func TestCommandFailsWhenDeviceOffline(t *testing.T) {
	st := teststack.Start(t, teststack.Options{
		AdminKey: "e2e-admin-key",
		Devices:  map[string]string{"ghost-speaker": "token"},
	})
	code, _, err := st.AdminPostJSON("/api/v1/devices/ghost-speaker/commands", `{"command":"ping"}`)
	if err != nil {
		t.Fatal(err)
	}
	if code != 404 && code != 409 {
		t.Fatalf("offline command code=%d, want 404/409", code)
	}
}

// TestProtocolVersionMismatch — клиент с чужой версией протокола получает
// protocol_unsupported и fatal (без бесконечного реконнекта).
func TestProtocolVersionMismatch(t *testing.T) {
	st := teststack.Start(t, teststack.Options{
		AdminKey: "e2e-admin-key",
		Devices:  map[string]string{"test-speaker-001": "device-token-1"},
	})
	lg := log.New(io.Discard, "", 0)
	cfg := newClientConfig(st.WSURL(), true)
	sess := session.New(cfg, mock.New(cfg, lg), lg)
	sess.ProtocolVersionOverride = 99
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- sess.Run(ctx) }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "protocol") {
			t.Fatalf("expected protocol fatal, got %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("client did not stop on protocol mismatch")
	}
}
