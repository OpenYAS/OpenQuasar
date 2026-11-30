package spotify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

func TestSpotifyClientCommandsAndEvents(t *testing.T) {
	var mu sync.Mutex
	var receivedCommands []CommandRequest

	// Поднимаем mock WebSocket сервер Soloist
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Logf("upgrade error: %v", err)
			return
		}
		defer conn.Close()

		// При подключении отправляем снимок состояния
		initEvent := Event{
			Type:   "playback_state",
			Status: "idle",
			Volume: intPtr(50),
		}
		data, _ := json.Marshal(initEvent)
		_ = conn.WriteMessage(websocket.TextMessage, data)

		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var cmd CommandRequest
			if err := json.Unmarshal(msg, &cmd); err == nil {
				mu.Lock()
				receivedCommands = append(receivedCommands, cmd)
				mu.Unlock()

				// Если пришла команда play с URI — имитируем события track_changed и playback_changed
				if cmd.Command == "play" {
					trackEv := Event{
						Type:   "track_changed",
						Status: "playing",
						Item: &TrackItem{
							URI:        cmd.URI,
							EntityType: "track",
						},
					}
					trackEv.Item.Decorations.Identity.Name = "Bohemian Rhapsody"
					trackEv.Item.Decorations.Creators = []struct {
						Name string `json:"name"`
					}{{Name: "Queen"}}
					tData, _ := json.Marshal(trackEv)
					_ = conn.WriteMessage(websocket.TextMessage, tData)
				} else if cmd.Command == "pause" {
					pauseEv := Event{
						Type:   "playback_changed",
						Status: "paused",
					}
					pData, _ := json.Marshal(pauseEv)
					_ = conn.WriteMessage(websocket.TextMessage, pData)
				} else if cmd.Command == "set_volume" && cmd.Volume != nil {
					volEv := Event{
						Type:   "volume_changed",
						Volume: cmd.Volume,
					}
					vData, _ := json.Marshal(volEv)
					_ = conn.WriteMessage(websocket.TextMessage, vData)
				}
			}
		}
	}))
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
	client := NewClient(wsURL, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if err := client.Connect(ctx); err != nil {
		t.Fatalf("failed to connect: %v", err)
	}
	defer client.Close()

	if !client.IsConnected() {
		t.Fatalf("expected client to be connected")
	}

	// 1. Тест Play с URI
	if err := client.Play(ctx, "spotify:track:12345"); err != nil {
		t.Errorf("Play error: %v", err)
	}

	time.Sleep(100 * time.Millisecond)
	st := client.State()
	if st.Status != "playing" || st.Title != "Bohemian Rhapsody" || st.Artist != "Queen" {
		t.Errorf("unexpected state after play: %+v", st)
	}

	// 2. Тест Pause
	if err := client.Pause(ctx); err != nil {
		t.Errorf("Pause error: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if client.State().Status != "paused" {
		t.Errorf("expected status paused, got %q", client.State().Status)
	}

	// 3. Тест SetVolume
	if err := client.SetVolume(ctx, 35); err != nil {
		t.Errorf("SetVolume error: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if client.State().Volume != 35 {
		t.Errorf("expected volume 35, got %d", client.State().Volume)
	}

	// 4. Проверяем записанные команды
	mu.Lock()
	defer mu.Unlock()
	foundPlay := false
	foundPause := false
	for _, c := range receivedCommands {
		if c.Command == "play" && c.URI == "spotify:track:12345" {
			foundPlay = true
		}
		if c.Command == "pause" {
			foundPause = true
		}
	}
	if !foundPlay || !foundPause {
		t.Errorf("missing commands in server log: %+v", receivedCommands)
	}
}

func TestSpotifyClientDiscardsStateFromDisconnectedTransport(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		loggedIn := true
		if err := conn.WriteJSON(Event{Status: "playing", LoggedIn: &loggedIn}); err != nil {
			return
		}
		for range 2 {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
		_ = conn.WriteMessage(websocket.TextMessage, make([]byte, (256<<10)+1))
	}))
	defer server.Close()
	client := NewClient("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	defer client.Close()
	playing := make(chan struct{}, 1)
	client.OnStateChange(func(state PlaybackState) {
		if state.Status == "playing" && state.LoggedIn {
			playing <- struct{}{}
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := client.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-playing:
	case <-ctx.Done():
		t.Fatalf("did not receive initial playing state: %v", ctx.Err())
	}
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for client.IsConnected() {
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("oversized frame did not disconnect transport: %v", ctx.Err())
		}
	}
	if state := client.State(); state.Status != "idle" || state.IsConnected || state.LoggedIn {
		t.Fatalf("stale playback state after disconnect: %+v", state)
	}
}

func intPtr(i int) *int {
	return &i
}
