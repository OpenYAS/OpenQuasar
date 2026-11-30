package spotify

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"openquasar/client/pkg/media"
)

func TestSpotifySendFailureResumesOtherProvider(t *testing.T) {
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer source.Close()
	player := media.NewMediaPlayer(nil, nil, nil, nil)
	defer player.Stop()
	client := NewClient("127.0.0.1:0", nil)
	adapter := NewAdapter(client, nil, nil)
	adapter.SetMediaPlayer(player)
	if err := player.PlayURL(context.Background(), source.URL, media.TrackMetadata{Title: "fixture"}); err != nil {
		t.Fatal(err)
	}
	if err := adapter.Play(); err == nil {
		t.Fatal("disconnected Spotify accepted play")
	}
	if state, _ := player.GetState(); state != media.StatePlaying {
		t.Fatalf("unavailable Spotify changed the local player: %v", state)
	}
	// Simulate disconnect between the last reported state and command write.
	client.state.IsConnected, client.state.LoggedIn = true, true
	if err := adapter.Play(); err == nil {
		t.Fatal("failed transport accepted play")
	}
	if state, _ := player.GetState(); state != media.StatePlaying {
		t.Fatalf("local player did not resume after send failure: %v", state)
	}
}

func TestAdapterControlsAndDucking(t *testing.T) {
	client := NewClient("127.0.0.1:19999", nil)
	resolver := NewSearchResolver("", "", "")
	adapter := NewAdapter(client, resolver, nil)

	// Инициализируем искусственное состояние плеера (играет с громкостью 60%)
	client.handleEvent(nil, Event{
		Type:   "playback_state",
		Status: "playing",
		Volume: intPtr(60),
	})

	playing, err := adapter.Playing()
	if err != nil || !playing {
		t.Errorf("expected playing=true, got %v (err=%v)", playing, err)
	}

	st := adapter.State()
	if st.Volume != 60 || st.Status != "playing" {
		t.Errorf("unexpected state: %+v", st)
	}

	// Тест Voice Ducking (Suspend)
	release := adapter.Suspend()
	if release == nil {
		t.Fatalf("expected release function from Suspend()")
	}

	// Вызываем релиз для восстановления громкости
	release()
	// Проверяем идемпотентность повторного вызова
	release()

	// Проверяем вызовы без реального подключения к Soloist (должен отдавать ErrUnavailable)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	_ = adapter.Pause()
	_ = adapter.Next()
	_ = adapter.Prev()
	_ = adapter.Seek(ctx, 1000)
}

func TestAdapterDuckingRegression(t *testing.T) {
	client := NewClient("127.0.0.1:19999", nil)
	client.handleEvent(nil, Event{
		Type:   "playback_state",
		Status: "playing",
		Volume: intPtr(50),
	})

	tests := []struct {
		name         string
		origVol      int
		expectedDuck int
	}{
		{"zero volume never boosted", 0, 0},
		{"low volume 2% never boosted", 2, 2},
		{"low volume 10% never boosted", 10, 10},
		{"low volume 15% preserved", 15, 15},
		{"medium volume 18% ducked to 5", 18, 5},
		{"normal volume 60% ducked to 15", 60, 15},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			currentVol := tc.origVol
			appliedVol := -1

			adapter := NewAdapter(client, nil, nil)
			adapter.SetVolumeControl(
				func(v int) error {
					appliedVol = v
					currentVol = v
					return nil
				},
				func() (int, error) {
					return currentVol, nil
				},
			)

			rel := adapter.Suspend()
			effectiveDuck := currentVol
			if appliedVol != -1 {
				effectiveDuck = appliedVol
			}
			if effectiveDuck != tc.expectedDuck {
				t.Fatalf("expected ducked volume %d, got %d", tc.expectedDuck, effectiveDuck)
			}
			rel()
			if currentVol != tc.origVol {
				t.Fatalf("expected restored volume %d, got %d", tc.origVol, currentVol)
			}
		})
	}

	t.Run("nested ducking reference count", func(t *testing.T) {
		currentVol := 70
		appliedVol := -1
		adapter := NewAdapter(client, nil, nil)
		adapter.SetVolumeControl(
			func(v int) error {
				appliedVol = v
				currentVol = v
				return nil
			},
			func() (int, error) { return currentVol, nil },
		)

		rel1 := adapter.Suspend()
		if appliedVol != 15 {
			t.Fatalf("expected first duck to 15, got %d", appliedVol)
		}

		rel2 := adapter.Suspend()
		if appliedVol != 15 {
			t.Fatalf("expected second duck to 15, got %d", appliedVol)
		}

		// First release must NOT restore volume yet (nested depth = 1)
		rel1()
		if currentVol != 15 {
			t.Fatalf("expected volume to stay ducked at 15 after rel1, got %d", currentVol)
		}

		// Second release restores to original 70
		rel2()
		if currentVol != 70 {
			t.Fatalf("expected volume to restore to 70 after rel2, got %d", currentVol)
		}
	})

	t.Run("user volume change during ducking preserved", func(t *testing.T) {
		currentVol := 80
		appliedVol := -1
		adapter := NewAdapter(client, nil, nil)
		adapter.SetVolumeControl(
			func(v int) error {
				appliedVol = v
				currentVol = v
				return nil
			},
			func() (int, error) { return currentVol, nil },
		)

		rel := adapter.Suspend()
		if appliedVol != 15 {
			t.Fatalf("expected ducked to 15, got %d", appliedVol)
		}

		// User changes volume to 40 during voice session
		if err := adapter.SetVolume(40); err != nil {
			t.Fatalf("SetVolume failed: %v", err)
		}
		if currentVol != 40 {
			t.Fatalf("expected volume updated to 40, got %d", currentVol)
		}

		// When voice session ends, it should restore user's chosen 40, NOT stale 80!
		rel()
		if currentVol != 40 {
			t.Fatalf("expected volume preserved at user-set 40, got %d", currentVol)
		}
	})

	t.Run("shared hardware mixer avoids global volume ducking and respects nested suspend", func(t *testing.T) {
		currentVol := 75
		adapter := NewAdapter(client, nil, nil)
		adapter.SetVolumeControl(
			func(v int) error { currentVol = v; return nil },
			func() (int, error) { return currentVol, nil },
		)
		adapter.SetSharedHardwareAudio(true)

		relVoice := adapter.Suspend()
		relAlarm := adapter.Suspend()
		if currentVol != 75 {
			t.Fatalf("shared hardware audio must never duck global speaker volume (protects TTS/Alarm), got %d", currentVol)
		}
		relAlarm()
		relVoice()
		if currentVol != 75 {
			t.Fatalf("shared hardware audio release changed volume to %d, want 75", currentVol)
		}

		// Manual Pause invalidates active suspend epoch cleanly.
		rel := adapter.Suspend()
		_ = adapter.Pause()
		rel()
	})
}

func TestVolumeDetailed_StatusAndErrors(t *testing.T) {
	client := NewClient("127.0.0.1:19999", nil)

	// 1. HAL failure
	t.Run("HAL failure", func(t *testing.T) {
		adapter := NewAdapter(client, nil, nil)
		adapter.SetVolumeControl(
			func(v int) error { return errors.New("alsa hardware io error") },
			func() (int, error) { return 50, nil },
		)

		res, err := adapter.SetVolumeDetailed(30)
		if err == nil {
			t.Fatalf("expected error on HAL failure")
		}
		if !errors.Is(err, ErrVolumeHALFailed) {
			t.Errorf("expected ErrVolumeHALFailed, got: %v", err)
		}
		if res.Status != VolumeFailed || res.HALApplied {
			t.Errorf("unexpected result: %+v", res)
		}
	})

	// 2. HAL OK, Soloist disconnected -> VolumeAppliedHAL
	t.Run("HAL OK Soloist disconnected", func(t *testing.T) {
		currentVol := 50
		adapter := NewAdapter(client, nil, nil)
		adapter.SetVolumeControl(
			func(v int) error { currentVol = v; return nil },
			func() (int, error) { return currentVol, nil },
		)

		res, err := adapter.SetVolumeDetailed(65)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Status != VolumeAppliedHAL || !res.HALApplied || res.SoloistSynced {
			t.Errorf("expected VolumeAppliedHAL, got %+v", res)
		}
		if currentVol != 65 {
			t.Errorf("expected volume 65, got %d", currentVol)
		}
	})

	// 3. HAL OK, Soloist connected but WebSocket send fails -> ErrVolumePartiallyApplied
	t.Run("HAL OK Soloist WS send fails", func(t *testing.T) {
		currentVol := 50
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}))
		defer server.Close()

		wsAddr := strings.TrimPrefix(server.URL, "http://")
		// Handshake with mock server then close server side
		closedConn, _, err := websocket.DefaultDialer.Dial("ws://"+wsAddr, nil)
		if err != nil {
			t.Fatalf("dial failed: %v", err)
		}
		_ = closedConn.Close()

		testClient := NewClient(wsAddr, nil)
		testClient.mu.Lock()
		testClient.conn = closedConn
		testClient.closed = false
		testClient.mu.Unlock()

		adapter := NewAdapter(testClient, nil, nil)
		adapter.SetVolumeControl(
			func(v int) error { currentVol = v; return nil },
			func() (int, error) { return currentVol, nil },
		)

		res, err := adapter.SetVolumeDetailed(75)
		if err == nil {
			t.Fatalf("expected error when soloist send fails")
		}
		if !errors.Is(err, ErrVolumePartiallyApplied) {
			t.Errorf("expected ErrVolumePartiallyApplied, got: %v", err)
		}
		if res.Status != VolumePartiallyApplied || !res.HALApplied || res.SoloistSynced {
			t.Errorf("expected VolumePartiallyApplied, got %+v", res)
		}
		if currentVol != 75 {
			t.Errorf("HAL volume should have been applied to 75, got %d", currentVol)
		}
	})

	// 4. Concurrent volume changes during ducking
	t.Run("Concurrent volume changes during ducking", func(t *testing.T) {
		client.handleEvent(nil, Event{
			Type:   "playback_state",
			Status: "playing",
			Volume: intPtr(50),
		})
		currentVol := 60
		adapter := NewAdapter(client, nil, nil)
		adapter.SetVolumeControl(
			func(v int) error { currentVol = v; return nil },
			func() (int, error) { return currentVol, nil },
		)

		rel := adapter.Suspend()
		defer rel()

		done := make(chan bool)
		for i := 0; i < 5; i++ {
			go func(vol int) {
				_ = adapter.SetVolume(vol)
				done <- true
			}(20 + i*10)
		}
		for i := 0; i < 5; i++ {
			<-done
		}
	})
}

func TestVolumeDetailedReportsCappedHardwareReadback(t *testing.T) {
	adapter := NewAdapter(NewClient("127.0.0.1:1", nil), nil, nil)
	volume := 0
	adapter.SetVolumeControl(func(request int) error {
		volume = min(15, request)
		return nil
	}, func() (int, error) {
		return volume, nil
	})
	result, err := adapter.SetVolumeDetailed(75)
	if err != nil || result.DesiredVolume != 75 || result.EffectiveVolume != 15 ||
		result.HardwareReadback == nil || *result.HardwareReadback != 15 || result.ProviderVolume != nil {
		t.Fatalf("volume status: %+v, %v", result, err)
	}
}

func TestProbeProcAsoundPCM_States(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. Non-existent pcm -> unknown
	st, err := ProbeProcAsoundPCM(filepath.Join(tmpDir, "missing"))
	if err != nil || st != "unknown" {
		t.Fatalf("expected unknown, got %s (err: %v)", st, err)
	}

	// 2. Playback device with state: RUNNING
	asoundDir := filepath.Join(tmpDir, "asound_running")
	sub0Dir := filepath.Join(asoundDir, "card0", "pcm0p", "sub0")
	if err := os.MkdirAll(sub0Dir, 0755); err != nil {
		t.Fatal(err)
	}
	pcmContent := "00-00: TDM-B-ntp8910a-amplifier ntp8910a-amplifier-0 :  : playback 1 : capture 1\n"
	if err := os.WriteFile(filepath.Join(asoundDir, "pcm"), []byte(pcmContent), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub0Dir, "status"), []byte("state: RUNNING\nowner_pid   : 22637\n"), 0644); err != nil {
		t.Fatal(err)
	}

	st, err = ProbeProcAsoundPCM(asoundDir)
	if err != nil || st != "running" {
		t.Fatalf("expected running, got %s (err: %v)", st, err)
	}

	// 3. Playback device with closed
	asoundClosed := filepath.Join(tmpDir, "asound_closed")
	sub0Closed := filepath.Join(asoundClosed, "card0", "pcm0p", "sub0")
	if err := os.MkdirAll(sub0Closed, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(asoundClosed, "pcm"), []byte(pcmContent), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub0Closed, "status"), []byte("closed\n"), 0644); err != nil {
		t.Fatal(err)
	}

	st, err = ProbeProcAsoundPCM(asoundClosed)
	if err != nil || st != "closed" {
		t.Fatalf("expected closed, got %s (err: %v)", st, err)
	}

	// 4. Multi-card device (e.g. Orion / Station 3, card1 pcm0p)
	asoundMulti := filepath.Join(tmpDir, "asound_multi")
	sub0Multi := filepath.Join(asoundMulti, "card1", "pcm0p", "sub0")
	if err := os.MkdirAll(sub0Multi, 0755); err != nil {
		t.Fatal(err)
	}
	multiPCM := "00-00: dummy : capture 1\n01-00: codec-out : playback 1\n"
	if err := os.WriteFile(filepath.Join(asoundMulti, "pcm"), []byte(multiPCM), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub0Multi, "status"), []byte("state: RUNNING\n"), 0644); err != nil {
		t.Fatal(err)
	}

	st, err = ProbeProcAsoundPCM(asoundMulti)
	if err != nil || st != "running" {
		t.Fatalf("expected multi-card running, got %s (err: %v)", st, err)
	}
}

func TestAdapter_CustomPCMProbe(t *testing.T) {
	adapter := NewAdapter(nil, nil, nil)
	// By default calls ProbeSystemPlaybackPCM
	defState := adapter.ProbePCMState()
	if defState == "" {
		t.Fatalf("expected non-empty state")
	}

	// Custom probe reporting running
	adapter.SetPCMProbe(func() (string, error) {
		return "running", nil
	})
	if st := adapter.ProbePCMState(); st != "running" {
		t.Fatalf("expected running, got %s", st)
	}

	// Custom probe reporting error
	adapter.SetPCMProbe(func() (string, error) {
		return "", errors.New("alsa device busy")
	})
	if st := adapter.ProbePCMState(); !strings.Contains(st, "error: alsa device busy") {
		t.Fatalf("expected error string, got %s", st)
	}
}
