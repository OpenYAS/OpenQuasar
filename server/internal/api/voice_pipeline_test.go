package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"openquasar/client/adapters"
	"openquasar/client/pkg/aigateway"
	"openquasar/client/pkg/alarms"
	"openquasar/client/pkg/alice"
	"openquasar/client/pkg/asr"
	"openquasar/client/pkg/spotter"
	"openquasar/server/internal/bus"
	"openquasar/server/internal/commands"
	"openquasar/server/internal/config"
	"openquasar/server/internal/metrics"
	"openquasar/server/internal/registry"
	"openquasar/server/internal/speech"
	"openquasar/server/internal/storage"
)

type fixtureMicrophone struct{}

func (fixtureMicrophone) SetSuppressed(bool) {}

func (fixtureMicrophone) SubscribeAudio() (<-chan []byte, func()) {
	ch := make(chan []byte, 1)
	ch <- make([]byte, 3200)
	close(ch)
	return ch, func() {}
}

type fixturePlayback struct {
	adapters.NoopAudioStream
	chunks    chan byte
	block     *atomic.Bool
	cancelled chan struct{}
}

func (f fixturePlayback) PlayReaderStream(ctx context.Context, r io.Reader, format string) error {
	raw, err := io.ReadAll(r)
	if err != nil || len(raw) != 4 || format != "audio/x-pcm;rate=22050;channels=1" {
		return fmt.Errorf("invalid playback sample: format=%q, bytes=%d, error=%v", format, len(raw), err)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case f.chunks <- raw[0]:
	}
	if f.block.Load() {
		<-ctx.Done()
		f.cancelled <- struct{}{}
		return ctx.Err()
	}
	return nil
}

func TestCoordinatorVoicePipelineWithRealServer(t *testing.T) {
	releaseLLM := make(chan struct{}, 1)
	secondStarted := make(chan struct{}, 1)
	secondCancelled := make(chan struct{}, 1)
	llmCancelled := make(chan struct{}, 1)
	var scenario atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/audio/transcriptions":
			if err := r.ParseMultipartForm(512 << 10); err != nil {
				w.WriteHeader(400)
				return
			}
			defer r.MultipartForm.RemoveAll()
			file, _, err := r.FormFile("file")
			if err != nil {
				w.WriteHeader(400)
				return
			}
			defer file.Close()
			if raw, _ := io.ReadAll(file); len(raw) != 3244 {
				t.Errorf("ASR received %d WAV bytes", len(raw))
				w.WriteHeader(400)
				return
			}
			_, _ = io.WriteString(w, `{"text":"расскажи о звёздах"}`)
		case "/v1/audio/speech":
			var body struct{ Input string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(400)
				return
			}
			wav := fixturePCM16WAV()
			switch body.Input {
			case "Первая фраза.":
				wav[44] = 1
			case "Вторая фраза":
				switch scenario.Load() {
				case 1:
					secondStarted <- struct{}{}
					<-r.Context().Done()
					secondCancelled <- struct{}{}
					return
				case 2:
					secondStarted <- struct{}{}
					w.WriteHeader(502)
					return
				}
				wav[44] = 2
			default:
				t.Errorf("unexpected TTS input %q", body.Input)
				w.WriteHeader(400)
				return
			}
			_, _ = w.Write(wav)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	devices, profiles := []string{"station-lite-01"}, []string{"fast"}
	recognition, err := speech.NewASR(speech.ASRConfig{Enabled: true, BaseURL: upstream.URL + "/v1", AllowLoopback: true,
		Model: "mock", AllowedDevices: devices, AllowedProfiles: profiles, DefaultProfile: "fast"})
	if err != nil {
		t.Fatal(err)
	}
	synth, err := speech.New(speech.Config{Enabled: true, BaseURL: upstream.URL + "/v1", AllowLoopback: true,
		Model: "mock", Voice: "fixture", AllowedDevices: devices, AllowedProfiles: profiles})
	if err != nil {
		t.Fatal(err)
	}
	hs, _, _ := setupVoiceTestStack(t, synth, recognition, func(w http.ResponseWriter, r *http.Request) {
		mode := scenario.Load()
		var body struct {
			Stream   bool
			Messages []struct{ Content string }
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || !body.Stream ||
			!slices.ContainsFunc(body.Messages, func(message struct{ Content string }) bool {
				return message.Content == "расскажи о звёздах"
			}) {
			t.Error("AI did not receive the ASR transcript")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Первая фраза. \"}}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-releaseLLM:
		case <-r.Context().Done():
			if mode == 3 || mode == 4 {
				llmCancelled <- struct{}{}
			}
			return
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Вторая фраза\"}}]}\n\ndata: [DONE]\n\n")
		w.(http.Flusher).Flush()
	})
	gateway, err := aigateway.New(aigateway.Config{BaseURL: hs.URL, DeviceID: devices[0], Token: "device-token-123"})
	if err != nil {
		t.Fatal(err)
	}
	var blockSink atomic.Bool
	sink := fixturePlayback{chunks: make(chan byte, 4), block: &blockSink, cancelled: make(chan struct{}, 1)}
	coord := alice.NewCoordinator(nil, nil, sink, nil, log.New(io.Discard, "", 0))
	defer coord.Close()
	coord.SetSpotter(fixtureMicrophone{})
	coord.SetASRProvider("openquasar-server")
	coord.SetASRClient(asr.NewServerProvider(asr.Config{URL: hs.URL + "/api/v1/asr/recognize", DeviceID: devices[0], Token: "device-token-123"}))
	coord.ConfigureAssistant(gateway, nil, nil)
	coord.SetAssistantPolicy(alice.AssistantPolicy{Mode: alice.CustomAI, Speak: true, Timeout: 4 * time.Second})
	awaitChunk := func(want byte) {
		t.Helper()
		select {
		case chunk := <-sink.chunks:
			if chunk != want {
				t.Fatalf("playback order: got %d want %d", chunk, want)
			}
		case <-time.After(4 * time.Second):
			t.Fatalf("playback chunk %d timed out", want)
		}
	}
	event := spotter.WakeWordEvent{Keyword: "alisa"}
	waitSignal := func(signal <-chan struct{}, label string) {
		t.Helper()
		select {
		case <-signal:
		case <-time.After(4 * time.Second):
			t.Fatalf("timed out waiting for %s", label)
		}
	}
	for _, mode := range []int32{0, 1, 2, 3, 4, 0} {
		scenario.Store(mode)
		blockSink.Store(mode == 4)
		coord.OnWakeWord(event)
		awaitChunk(1)
		switch mode {
		case 0:
			// Upstream cannot finish before the first audio reached the sink.
			releaseLLM <- struct{}{}
			awaitChunk(2)
		case 1:
			releaseLLM <- struct{}{}
			waitSignal(secondStarted, "second TTS")
			coord.SetMicMuted(true)
			waitSignal(secondCancelled, "TTS cancellation after mute")
			coord.SetMicMuted(false)
		case 2:
			releaseLLM <- struct{}{}
			waitSignal(secondStarted, "failing second TTS")
		case 3:
			scenario.Store(0)
			coord.OnWakeWord(event)
			waitSignal(llmCancelled, "barge-in to cancel the old LLM request")
			awaitChunk(1)
			releaseLLM <- struct{}{}
			awaitChunk(2)
		case 4:
			coord.SetMicMuted(true)
			waitSignal(sink.cancelled, "audio sink cancellation")
			waitSignal(llmCancelled, "SSE producer cancellation")
			coord.SetMicMuted(false)
		}
		wait, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := coord.WaitVoiceTurn(wait)
		cancel()
		if err != nil || len(sink.chunks) != 0 {
			t.Fatalf("voice session did not return cleanly to Idle: %v", err)
		}
	}
}

func TestASRTransportDoesNotTrustForwardedTLS(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "http://test/api/v1/asr/recognize", strings.NewReader(""))
	request.RemoteAddr = "192.0.2.1:1234"
	request.Header.Set("X-Forwarded-Proto", "https")
	response := httptest.NewRecorder()
	(&Server{}).asrRecognize(response, request)
	if response.Code != 403 {
		t.Fatalf("untrusted transport returned %d", response.Code)
	}
}

type localVoicePlaybackRecorder struct {
	adapters.NoopAudioStream
	mu      sync.Mutex
	formats []string
	bytes   [][]byte
	played  chan struct{}
}

func (p *localVoicePlaybackRecorder) PlayReaderStream(_ context.Context, r io.Reader, format string) error {
	raw, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.formats = append(p.formats, format)
	p.bytes = append(p.bytes, raw)
	p.mu.Unlock()
	select {
	case p.played <- struct{}{}:
	default:
	}
	return nil
}

// TestLocalVoicePipeline_NoLLM_WakewordToTTSPlayback verifies the full local
// voice loop (Wakeword -> PCM + PreRoll -> ASR -> Local Intent -> Timer ->
// Server TTS -> Playback) works end-to-end when ai.enabled=false (NO LLM).
func TestLocalVoicePipeline_NoLLM_WakewordToTTSPlayback(t *testing.T) {
	var ttsInputs []string
	var ttsMu sync.Mutex
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/audio/transcriptions":
			_, _ = io.Copy(io.Discard, r.Body)
			_, _ = io.WriteString(w, `{"text":"поставь таймер на 5 минут паста"}`)
		case "/v1/audio/speech":
			var body struct{ Input string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			ttsMu.Lock()
			ttsInputs = append(ttsInputs, body.Input)
			ttsMu.Unlock()
			_, _ = w.Write(fixturePCM16WAV())
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	devices, profiles := []string{"station-lite-01"}, []string{"local_ru"}
	recognition, err := speech.NewASR(speech.ASRConfig{
		Enabled: true, BaseURL: upstream.URL + "/v1", AllowLoopback: true,
		Model: "whisper-small", Language: "ru",
		AllowedDevices: devices, AllowedProfiles: profiles, DefaultProfile: "local_ru",
	})
	if err != nil {
		t.Fatal(err)
	}
	synth, err := speech.New(speech.Config{
		Enabled: true, BaseURL: upstream.URL + "/v1", AllowLoopback: true,
		Model: "piper", Voice: "irina",
		AllowedDevices: devices, AllowedProfiles: profiles, DefaultProfile: "local_ru",
	})
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Auth.AdminKey = "admin-test-key"
	cfg.Auth.Devices = map[string]string{"station-lite-01": "device-token-123"}
	cfg.DatabasePath = filepath.Join(t.TempDir(), "test.db")
	store, err := storage.Open(cfg.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	met := metrics.New()
	b := bus.New(store, 64)
	reg, err := registry.New(cfg, store, b, met)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(Deps{
		Cfg: cfg, Store: store, Bus: b, Reg: reg, Router: commands.New(store, b, met, 64),
		Met: met, Version: "test", AI: nil, TTS: synth, ASR: recognition,
	})
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	gateway, err := aigateway.New(aigateway.Config{BaseURL: hs.URL, DeviceID: devices[0], Token: "device-token-123"})
	if err != nil {
		t.Fatal(err)
	}
	caps, err := gateway.Discover(context.Background())
	if err != nil || caps.AI.Enabled || !caps.TTS.ServerConfigured || !caps.ASR.ServerConfigured {
		t.Fatalf("expected AI disabled and server ASR+TTS advertised, got %+v err=%v", caps, err)
	}

	sink := &localVoicePlaybackRecorder{played: make(chan struct{}, 2)}
	tm := alarms.NewTimerManager(nil, nil, nil, nil)
	defer tm.Close()
	coord := alice.NewCoordinator(nil, nil, sink, nil, log.New(io.Discard, "", 0))
	defer coord.Close()
	coord.SetTimerManager(tm)
	coord.SetSpotter(fixtureMicrophone{})
	coord.SetASRProvider("openquasar-server")
	coord.SetASRClient(asr.NewServerProvider(asr.Config{URL: hs.URL + "/api/v1/asr/recognize", DeviceID: devices[0], Token: "device-token-123"}))
	coord.SetTTSProvider("openquasar-server")
	coord.ConfigureAssistant(gateway, nil, nil)
	coord.SetAssistantPolicy(alice.AssistantPolicy{Mode: alice.LocalCommands, Timeout: 4 * time.Second})

	coord.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa"})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := coord.WaitVoiceTurn(ctx); err != nil {
		t.Fatalf("WaitVoiceTurn failed: %v", err)
	}

	items := tm.ActiveTimers()
	if len(items) != 1 || items[0].Label != "паста" || items[0].DurationSec != 300 {
		t.Fatalf("expected timer паста (300s), got %+v", items)
	}
	select {
	case <-sink.played:
	case <-time.After(2 * time.Second):
		t.Fatal("expected TTS playback to reach PlayReaderStream without LLM enabled")
	}

	ttsMu.Lock()
	gotInputs := slices.Clone(ttsInputs)
	ttsMu.Unlock()
	if len(gotInputs) != 1 || gotInputs[0] != "Таймер на пять минут установлен" {
		t.Fatalf("expected normalized RU TTS reply, got %+v", gotInputs)
	}
	if coord.LastReply() != "Таймер на 5 мин установлен" {
		t.Fatalf("unexpected LastReply: %q", coord.LastReply())
	}

	// Verify repeat command works in LocalCommands mode using stored LastReply.
	rep, err := coord.Ask(ctx, "повтори")
	if err != nil || rep != "Таймер на 5 мин установлен" {
		t.Fatalf("repeat in LocalCommands failed: %q err=%v", rep, err)
	}
}
