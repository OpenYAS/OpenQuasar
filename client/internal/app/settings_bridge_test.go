package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"openquasar/client/internal/app"
	"openquasar/client/pkg/clientconf"
	"openquasar/client/pkg/session"
	"openquasar/pkg/settingsapi"
	"openquasar/pkg/wire"
	"openquasar/sdk/plugin"
	"openquasar/server/pkg/teststack"
)

func TestSettingsRESTAcrossWireReconnect(t *testing.T) {
	dir := t.TempDir()
	server := teststack.Start(t, teststack.Options{DatabasePath: filepath.Join(dir, "server.db"), Devices: map[string]string{"bridge-test": "fixture-token"}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := clientconf.Default()
	cfg.Mode, cfg.DeviceID, cfg.Token, cfg.ServerURL = "mock", "bridge-test", "fixture-token", server.WSURL()
	cfg.Reconnect.MinBackoffSec = 0.2
	cfg.SmartHome.Provider = "none"
	cfg.TimersPath = filepath.Join(dir, "timers.json")
	newApp := func() *app.Runtime {
		t.Helper()
		rt, err := app.Build(context.Background(), app.Options{
			Config: cfg, SettingsPath: filepath.Join(dir, "settings.json"), SDKGatewayAddr: "127.0.0.1:0",
			Plugins: []plugin.Plugin{&settingsTestPlugin{id: "fixture"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = rt.Close() })
		return rt
	}
	rt := newApp()
	s := session.New(cfg, rt.WireHandler(cfg.ServerURL, true), nil)
	done := make(chan struct{})
	go func() { defer close(done); _ = s.Run(ctx) }()
	defer func() { cancel(); <-done }()
	senderID := func() string {
		if sender, ok := server.Reg.Sender(cfg.DeviceID); ok {
			return sender.SessionID()
		}
		return ""
	}
	waitOnline := func(previous string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if now := senderID(); now != "" && now != previous {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("client did not register")
	}
	waitOnline("")
	const settingsPath = "/api/v1/devices/bridge-test/settings"
	request := func(method, path string, payload any, token string, expected int) json.RawMessage {
		t.Helper()
		body, _ := json.Marshal(payload)
		req, err := http.NewRequest(method, server.HS.URL+path, strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := server.HS.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != expected {
			t.Fatalf("%s %s status %d: %s", method, path, resp.StatusCode, data)
		}
		if strings.Contains(string(data), "synthetic-local-secret") {
			t.Fatal("secret found in HTTP response")
		}
		return data
	}
	apply := func(payload any, status int, code string) json.RawMessage {
		t.Helper()
		data := request(http.MethodPut, settingsPath, payload, server.Cfg.Auth.AdminKey, status)
		if code != "" {
			var reply settingsapi.Error
			if err := json.Unmarshal(data, &reply); err != nil || reply.Code != code {
				t.Fatalf("bad error: %s", data)
			}
		}
		return data
	}
	request(http.MethodGet, settingsPath, nil, "", http.StatusUnauthorized)
	request(http.MethodGet, settingsPath, nil, "fixture-token", http.StatusUnauthorized)
	request(http.MethodPut, settingsPath, map[string]any{"value": "synthetic-local-secret"}, "fixture-token", http.StatusUnauthorized)
	request(http.MethodPost, "/api/v1/devices/bridge-test/commands", map[string]any{
		"command": wire.CmdSettingsApply, "payload": map[string]any{"id": "plugins.spotify.user_refresh_token", "value": "synthetic-local-secret"},
	}, server.Cfg.Auth.AdminKey, http.StatusForbidden)

	get := func() settingsapi.Snapshot {
		t.Helper()
		raw := request(http.MethodGet, settingsPath, nil, server.Cfg.Auth.AdminKey, http.StatusOK)
		var snapshot settingsapi.Snapshot
		if err := json.Unmarshal(raw, &snapshot); err != nil || snapshot.Version != 1 || snapshot.Revision == "" {
			t.Fatalf("bad snapshot: %s %v", raw, err)
		}
		return snapshot
	}
	localWrite := func(r *app.Runtime, jsonBody string, expected int) {
		t.Helper()
		client := &http.Client{Timeout: time.Second}
		req, err := http.NewRequest(http.MethodPut, "http://"+r.SDKGateway.Addr().String()+"/api/v1/settings", strings.NewReader(jsonBody))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != expected {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("local write HTTP %d: %s", resp.StatusCode, b)
		}
	}
	localWrite(rt, `{"id":"plugins.spotify.user_refresh_token","value":"synthetic-local-secret"}`, 200)
	first := get()
	raw, _ := json.Marshal(first)
	if strings.Contains(string(raw), "synthetic-local-secret") {
		t.Fatal("secret leaked")
	}
	var secret, fixture bool
	for _, e := range first.Settings {
		if e.ID == "plugins.spotify.user_refresh_token" {
			secret = e.WriteOnly && !e.Writable && len(e.Value) == 0 && len(e.Effective) == 0 && e.Default == nil
		}
		if e.ID == "plugins.fixture.count" {
			fixture = e.PluginID == "fixture" && e.Writable && string(e.Effective) == "1"
		}
	}
	if !secret || !fixture {
		t.Fatalf("wrong policy for secret or fixture")
	}
	apply(map[string]any{"id": "audio.volume_step", "value": 3}, 400, settingsapi.InvalidRequest)
	apply(map[string]any{"id": "audio.volume_step", "value": 0, "if_revision": first.Revision}, 400, settingsapi.InvalidValue)
	apply(map[string]any{"id": "plugins.spotify.user_refresh_token", "value": "synthetic-local-secret", "if_revision": first.Revision}, 403, settingsapi.ReadOnly)
	localWrite(rt, `{"id":"audio.volume_step","value":4}`, 200)
	apply(map[string]any{"id": "audio.volume_step", "value": 3, "if_revision": first.Revision}, 409, settingsapi.RevisionConflict)
	second := get()
	var applied settingsapi.ApplyResult
	payload := map[string]any{"id": "plugins.fixture.count", "value": 3, "if_revision": second.Revision}
	if err := json.Unmarshal(apply(payload, 200, ""), &applied); err != nil || !applied.Changed || applied.Revision == second.Revision || applied.PendingRestart {
		t.Fatalf("bad apply result: %+v %v", applied, err)
	}
	if result, _, err := rt.PluginMgr.HandleCommand(ctx, "fixture.status", nil); err != nil || string(result) != "3" {
		t.Fatalf("plugin effective value: %s %v", result, err)
	}
	localWrite(rt, fmt.Sprintf(`{"id":"audio.volume_step","value":5,"if_revision":%q}`, second.Revision), http.StatusConflict)
	previous := senderID()
	s.TestDrop()
	waitOnline(previous)
	after := get()
	var fixtureCommands int
	for _, p := range after.Plugins {
		if p.ID == "fixture" {
			fixtureCommands = len(p.Commands)
		}
	}
	if after.Revision != applied.Revision || len(after.Plugins) != len(first.Plugins) || fixtureCommands != 1 {
		t.Fatalf("reconnect changed revision or duplicated commands: %+v", after)
	}
	apply(payload, 409, settingsapi.RevisionConflict)
	prevRevision := after.Revision
	cancel()
	<-done
	deadline := time.Now().Add(3 * time.Second)
	for senderID() != "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	request(http.MethodGet, settingsPath, nil, server.Cfg.Auth.AdminKey, http.StatusConflict)
	history, historyErr := server.Store.CommandHistory(cfg.DeviceID, 100)
	if historyErr != nil || len(history) != 0 {
		t.Fatalf("settings persisted in command history: %v, %v", history, historyErr)
	}
	events, eventErr := server.Store.Events(0, 100)
	eventBytes, _ := json.Marshal(events)
	if eventErr != nil || strings.Contains(string(eventBytes), "synthetic-local-secret") || strings.Contains(string(eventBytes), "settings.v1.") && strings.Contains(string(eventBytes), "command.sent") {
		t.Fatal("settings data persisted in events")
	}
	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}

	// A fresh process (new service) has a different revision even though its persisted settings remain.
	cfg.ServerURL = ""
	rt2 := newApp()
	h := rt2.WireHandler("ws://127.0.0.1:8080", true)
	result, _, err := h.HandleCommand(context.Background(), wire.CmdSettingsGet, nil)
	if err != nil {
		t.Fatal(err)
	}
	var reloaded settingsapi.Snapshot
	if json.Unmarshal(result, &reloaded) != nil || reloaded.Revision == prevRevision {
		t.Fatal("restart must change revision")
	}
	res, _, pluginErr := rt2.PluginMgr.HandleCommand(context.Background(), "fixture.status", nil)
	if pluginErr != nil || string(res) != "3" {
		t.Fatalf("persisted plugin setting: %s %v", res, pluginErr)
	}
}
