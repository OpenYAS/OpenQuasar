package media

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenYAS/yass/pkg/hal"
	"openquasar/sdk/plugin"
)

func minimalWAVHeader(sampleRate, channels int) []byte {
	hdr := make([]byte, 44)
	copy(hdr[0:4], "RIFF")
	binary.LittleEndian.PutUint32(hdr[4:8], 0x7fffffff)
	copy(hdr[8:12], "WAVE")
	copy(hdr[12:16], "fmt ")
	binary.LittleEndian.PutUint32(hdr[16:20], 16)
	binary.LittleEndian.PutUint16(hdr[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(hdr[22:24], uint16(channels))
	binary.LittleEndian.PutUint32(hdr[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(hdr[28:32], uint32(sampleRate*channels*2))
	binary.LittleEndian.PutUint16(hdr[32:34], uint16(channels*2))
	binary.LittleEndian.PutUint16(hdr[34:36], 16)
	copy(hdr[36:40], "data")
	binary.LittleEndian.PutUint32(hdr[40:44], 0x7fffffff)
	return hdr
}

func TestPlugin_PlayCommandsSurviveHandleCommandReturn(t *testing.T) {
	mock := hal.NewMockStationHAL("dev-1", "station-lite", "Station Lite")
	defer mock.Close()

	var conns atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gotUA := r.Header.Get("User-Agent"); gotUA != "OpenQuasar/1.0" {
			t.Errorf("unexpected stream User-Agent %q", gotUA)
		}
		conns.Add(1)
		w.Header().Set("Content-Type", "audio/wav")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(minimalWAVHeader(48000, 2))
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		chunk := make([]byte, 1920)
		for {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(20 * time.Millisecond):
				if _, err := w.Write(chunk); err != nil {
					return
				}
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
			}
		}
	}))
	defer srv.Close()

	lg := log.New(io.Discard, "", 0)
	mp := quietPlayer()
	mp.SetPlayPCM(func(ctx context.Context, r io.Reader, _ int) error {
		buf := make([]byte, 1024)
		for {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if _, err := r.Read(buf); err != nil {
				return err
			}
		}
	})
	plug := NewPlugin(mp, filepath.Join(t.TempDir(), "radio_stations.json"))
	if err := plug.ApplySetting("allow_private_urls", json.RawMessage(`true`)); err != nil {
		t.Fatalf("ApplySetting: %v", err)
	}

	pm := plugin.NewManager(mock, lg)
	if err := pm.Register(plug); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := pm.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer pm.Stop()

	addPayload, _ := json.Marshal(map[string]any{
		"action": "add",
		"id":     "test_radio",
		"name":   "Test Radio",
		"url":    srv.URL + "/live.wav",
	})
	if _, handled, err := pm.HandleCommand(context.Background(), "media.stations", addPayload); !handled || err != nil {
		t.Fatalf("media.stations add: handled=%v err=%v", handled, err)
	}

	// plugin.Manager.HandleCommand cancels callCtx as soon as the handler returns;
	// background HTTP connect + streaming must survive handler completion.
	playPayload, _ := json.Marshal(map[string]any{"id": "test_radio"})
	if _, handled, err := pm.HandleCommand(context.Background(), "media.play_station", playPayload); !handled || err != nil {
		t.Fatalf("media.play_station: handled=%v err=%v", handled, err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if conns.Load() >= 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if conns.Load() < 1 {
		st, meta := mp.GetState()
		t.Fatalf("stream never connected after HandleCommand returned: conns=%d state=%s meta=%+v", conns.Load(), st, meta)
	}
	time.Sleep(100 * time.Millisecond)
	if st, meta := mp.GetState(); st != StatePlaying || meta.Title != "Test Radio" {
		t.Fatalf("expected StatePlaying after handler returned, got state=%s meta=%+v", st, meta)
	}

	// Verify media.play_url works identically across HandleCommand boundary.
	urlPayload, _ := json.Marshal(map[string]any{"url": srv.URL + "/direct.wav", "title": "Direct Stream"})
	if _, handled, err := pm.HandleCommand(context.Background(), "media.play_url", urlPayload); !handled || err != nil {
		t.Fatalf("media.play_url: handled=%v err=%v", handled, err)
	}
	time.Sleep(100 * time.Millisecond)
	if st, meta := mp.GetState(); st != StatePlaying || meta.Title != "Direct Stream" {
		t.Fatalf("expected StatePlaying for Direct Stream, got state=%s meta=%+v", st, meta)
	}

	// Stopping plugin must cleanly terminate background stream as well.
	if err := pm.Stop(); err != nil {
		t.Fatalf("pm.Stop: %v", err)
	}
	if st, _ := mp.GetState(); st != StateStopped {
		t.Fatalf("expected StateStopped after pm.Stop, got %s", st)
	}
}
