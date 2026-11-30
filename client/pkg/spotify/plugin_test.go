package spotify

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"openquasar/sdk/plugin"
)

func TestStandalonePluginPlayURIAndRuntimeStatus(t *testing.T) {
	const uri = "spotify:track:6rqhFgbbKwnb9MLmUQDhG6"
	played := make(chan CommandRequest, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		if err := conn.WriteJSON(map[string]any{"type": "auth_state", "logged_in": true}); err != nil {
			t.Error(err)
			return
		}
		for {
			var request CommandRequest
			if conn.ReadJSON(&request) != nil {
				return
			}
			if request.Command == "play" {
				played <- request
			}
		}
	}))
	defer upstream.Close()
	_, port, err := net.SplitHostPort(strings.TrimPrefix(upstream.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	wsPort, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(Config{WSPort: wsPort, APIKey: "fixture-secret"}, nil)
	pm := plugin.NewManager(nil, nil)
	if err := pm.RegisterOptional(NewPlugin(m, NewAdapter(m.Client(), m.Resolver(), nil)), true); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := pm.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer pm.Stop()
	for {
		raw, handled, err := pm.HandleCommand(ctx, "spotify.status", nil)
		if !handled || err != nil || strings.Contains(string(raw), "fixture-secret") {
			t.Fatalf("bad status: %s, %v, %v", raw, handled, err)
		}
		var status struct {
			Connected bool
			LoggedIn  bool `json:"logged_in"`
			Runtime   RuntimeStatus
		}
		if err := json.Unmarshal(raw, &status); err != nil || status.Runtime.State != "external" {
			t.Fatalf("unexpected status: %s, %v", raw, err)
		}
		if status.Connected && status.LoggedIn {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("test Soloist did not connect")
		case <-time.After(10 * time.Millisecond):
		}
	}
	for _, payload := range []string{`{"uri":"https://example.org"}`, `{"uri":"` + uri + `","query":"fixture"}`, `{"uri":12}`} {
		if _, handled, err := pm.HandleCommand(ctx, "spotify.play", json.RawMessage(payload)); !handled || err == nil {
			t.Fatalf("invalid command accepted: %s", payload)
		}
	}
	if _, handled, err := pm.HandleCommand(ctx, "spotify.play", json.RawMessage(`{"uri":"`+uri+`"}`)); !handled || err != nil {
		t.Fatalf("play URI: %v, %v", handled, err)
	}
	select {
	case request := <-played:
		if request.URI != uri {
			t.Fatalf("want explicit Spotify URI, got %+v", request)
		}
	case <-ctx.Done():
		t.Fatal("no play command received")
	}
}

func TestPluginStatus_PlaybackVerification(t *testing.T) {
	client := NewClient("127.0.0.1:0", nil)
	adapter := NewAdapter(client, nil, nil)
	mgr := NewManager(Config{Enabled: true, AutoStart: false}, nil)
	p := NewPlugin(mgr, adapter)
	pm := plugin.NewManager(nil, nil)
	if err := pm.RegisterOptional(p, true); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if err := pm.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer pm.Stop()

	// 1. Idle state, PCM running (e.g. system sound/TTS)
	// Must NOT be verified as Spotify playback!
	adapter.SetPCMProbe(func() (string, error) {
		return "running", nil
	})
	raw, handled, err := pm.HandleCommand(ctx, "spotify.status", nil)
	if !handled || err != nil {
		t.Fatal(err)
	}
	var resp struct {
		PlaybackVerified bool   `json:"playback_verified"`
		PCMWarning       string `json:"pcm_warning"`
		PCMState         string `json:"pcm_state"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.PlaybackVerified {
		t.Fatalf("idle state with running PCM must NOT be verified as Spotify playback")
	}
	if resp.PCMWarning != "hardware_pcm_occupied_by_other_source" {
		t.Fatalf("expected hardware_pcm_occupied_by_other_source warning, got %q", resp.PCMWarning)
	}

	// 2. Playing + Active + PCM running -> PlaybackVerified: true
	isActive := true
	client.handleEvent(nil, Event{
		Type:     "playback_state",
		Status:   "playing",
		IsActive: &isActive,
		Item:     &TrackItem{URI: "spotify:track:123"},
	})
	raw, _, err = pm.HandleCommand(ctx, "spotify.status", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp = struct {
		PlaybackVerified bool   `json:"playback_verified"`
		PCMWarning       string `json:"pcm_warning"`
		PCMState         string `json:"pcm_state"`
	}{}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.PlaybackVerified {
		t.Fatalf("playing + active + running PCM must be verified as true")
	}
	if resp.PCMWarning != "" {
		t.Fatalf("expected empty warning when verified, got %q", resp.PCMWarning)
	}

	// 3. Playing + Active + PCM closed -> YSE #148886 stalled PCM detection
	adapter.SetPCMProbe(func() (string, error) {
		return "closed", nil
	})
	raw, _, err = pm.HandleCommand(ctx, "spotify.status", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp = struct {
		PlaybackVerified bool   `json:"playback_verified"`
		PCMWarning       string `json:"pcm_warning"`
		PCMState         string `json:"pcm_state"`
	}{}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.PlaybackVerified {
		t.Fatalf("playing + closed PCM must NOT be verified")
	}
	if !strings.Contains(resp.PCMWarning, "stalled_pcm") {
		t.Fatalf("expected stalled_pcm warning, got %q", resp.PCMWarning)
	}
}
