package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"openquasar/pkg/wire"
	"openquasar/server/pkg/teststack"
)

func TestDaemonKeepsLocalSDKWithoutWire(t *testing.T) {
	if cfg := os.Getenv("OQ_TEST_DAEMON_CONFIG"); cfg != "" {
		runDaemon([]string{"-config", cfg, "-sdk-gateway", os.Getenv("OQ_TEST_DAEMON_SDK")})
		return
	}

	for _, name := range []string{"standalone", "managed", "rejected_wire_registration"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			settings := map[string]any{
				"mode": "mock", "device_id": "local-test", "timers_path": filepath.Join(dir, "timers.json"),
				"smart_home": map[string]string{"provider": "none"},
			}
			rejected := make(chan struct{}, 1)
			var managed *teststack.Stack
			switch name {
			case "managed":
				managed = teststack.Start(t, teststack.Options{
					AdminKey: "local-test-admin",
					Devices:  map[string]string{"local-test": "test-token"},
				})
				settings["server_url"] = managed.WSURL()
				settings["token"] = "test-token"
			case "rejected_wire_registration":
				upgrader := websocket.Upgrader{}
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					conn, err := upgrader.Upgrade(w, r, nil)
					if err != nil {
						return
					}
					defer conn.Close()
					if _, _, err := conn.ReadMessage(); err != nil {
						return
					}
					reply, _ := wire.ServerError(wire.ErrUnauthorized, "test rejection", "").Encode()
					if conn.WriteMessage(websocket.TextMessage, reply) == nil {
						rejected <- struct{}{}
					}
				}))
				defer srv.Close()
				settings["server_url"] = "ws" + strings.TrimPrefix(srv.URL, "http")
				settings["token"] = "test-token"
			}
			config := filepath.Join(dir, "client.yaml")
			data, _ := json.Marshal(settings)
			if err := os.WriteFile(config, data, 0o600); err != nil {
				t.Fatal(err)
			}
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			addr := listener.Addr().String()
			listener.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDaemonKeepsLocalSDKWithoutWire$")
			cmd.Env = append(os.Environ(), "OQ_TEST_DAEMON_CONFIG="+config, "OQ_TEST_DAEMON_SDK="+addr)
			var output bytes.Buffer
			cmd.Stderr = &output
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				cancel()
				_ = cmd.Wait()
				if t.Failed() {
					t.Log(output.String())
				}
			}()
			if name == "rejected_wire_registration" {
				select {
				case <-rejected:
				case <-ctx.Done():
					t.Fatal("Wire refusal was not observed")
				}
			}
			if managed != nil {
				for ctx.Err() == nil {
					resp, err := managed.AdminGet("/api/v1/devices/local-test")
					if err == nil {
						var device struct{ Online bool }
						decodeErr := json.NewDecoder(resp.Body).Decode(&device)
						resp.Body.Close()
						if resp.StatusCode == http.StatusOK && decodeErr == nil && device.Online {
							break
						}
					}
					time.Sleep(40 * time.Millisecond)
				}
				if ctx.Err() != nil {
					t.Fatal("Managed daemon did not register as online")
				}
			}
			client := &http.Client{Timeout: time.Second}
			for ctx.Err() == nil {
				resp, err := client.Get("http://" + addr + "/api/v1/system/info")
				if err == nil {
					resp.Body.Close()
					if resp.StatusCode == http.StatusOK {
						verifyLocalSettings(t, client, addr, config+".settings.json")
						return
					}
				}
				time.Sleep(40 * time.Millisecond)
			}
			t.Fatal("local SDK unavailable")
		})
	}
}

func verifyLocalSettings(t *testing.T, client *http.Client, addr, path string) {
	t.Helper()
	url := "http://" + addr + "/api/v1/settings"
	update := func(body string, expected int) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPut, url, strings.NewReader(body))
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
			data, _ := io.ReadAll(resp.Body)
			t.Fatalf("update status %d, expected %d: %s", resp.StatusCode, expected, data)
		}
	}
	update(`{"id":"audio.volume_step","value":0}`, http.StatusBadRequest)
	update(`{"id":"audio.volume_step","value":3}`, http.StatusOK)
	update(`{"id":"plugins.spotify.enabled","value":true}`, http.StatusOK)
	resp, err := client.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var snapshot struct {
		Settings []struct {
			ID      string
			Value   json.RawMessage
			Pending bool `json:"pending_restart"`
		} `json:"settings"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&snapshot); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, s := range snapshot.Settings {
		if s.ID == "audio.volume_step" && string(s.Value) == "3" && !s.Pending {
			seen[s.ID] = true
		}
		if s.ID == "plugins.spotify.enabled" && string(s.Value) == "true" && s.Pending {
			seen[s.ID] = true
		}
	}
	if len(seen) != 2 {
		t.Fatalf("unexpected settings snapshot: %+v", snapshot)
	}
	var disk map[string]json.RawMessage
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &disk); err != nil || string(disk["audio.volume_step"]) != "3" || string(disk["plugins.spotify.enabled"]) != "true" {
		t.Fatalf("settings were not persisted: %v", err)
	}
}
