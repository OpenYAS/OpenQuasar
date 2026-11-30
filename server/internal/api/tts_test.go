package api

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"openquasar/client/pkg/aigateway"
	"openquasar/server/internal/speech"
)

func fixturePCM16WAV() []byte {
	wav := make([]byte, 48)
	copy(wav, "RIFF")
	copy(wav[8:], "WAVEfmt ")
	copy(wav[36:], "data")
	binary.LittleEndian.PutUint32(wav[4:], 40)
	binary.LittleEndian.PutUint32(wav[16:], 16)
	binary.LittleEndian.PutUint16(wav[20:], 1)
	binary.LittleEndian.PutUint16(wav[22:], 1)
	binary.LittleEndian.PutUint32(wav[24:], 22050)
	binary.LittleEndian.PutUint32(wav[28:], 44100)
	binary.LittleEndian.PutUint16(wav[32:], 2)
	binary.LittleEndian.PutUint16(wav[34:], 16)
	binary.LittleEndian.PutUint32(wav[40:], 4)
	return wav
}

func TestDeviceTextToWAVThroughConfiguredServer(t *testing.T) {
	t.Setenv("OQ_TTS_TEST_KEY", "tts-test-key")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/speech" || r.Header.Get("Authorization") != "Bearer tts-test-key" {
			t.Error("invalid TTS upstream request")
			w.WriteHeader(400)
			return
		}
		var input map[string]any
		if json.NewDecoder(r.Body).Decode(&input) != nil || input["model"] != "fixture-voice" || input["voice"] != "fixture" ||
			input["response_format"] != "wav" {
			t.Errorf("invalid synthesis fields: %v", input)
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "audio/wav")
		switch input["input"] {
		case "Ответ ИИ-шлюза":
			_, _ = w.Write(fixturePCM16WAV())
		case "malformed audio fixture":
			_, _ = w.Write(fixturePCM16WAV()[:47])
		default:
			t.Error("unexpected synthesis input")
			w.WriteHeader(400)
		}
	}))
	defer upstream.Close()

	synth, err := speech.New(speech.Config{
		Enabled: true, BaseURL: upstream.URL + "/v1", APIKeyEnv: "OQ_TTS_TEST_KEY", AllowLoopback: true,
		Model: "fixture-voice", Voice: "fixture", AllowedDevices: []string{"station-lite-01"}, AllowedProfiles: []string{"fast"},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv, _, _ := setupAITestStack(t, synth)
	dev, err := aigateway.New(aigateway.Config{BaseURL: srv.URL, DeviceID: "station-lite-01", Token: "device-token-123"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	caps, err := dev.Discover(ctx)
	if err != nil || !caps.TTS.ServerConfigured {
		t.Fatalf("capabilities: %v %v", caps, err)
	}
	var transcript strings.Builder
	_, err = dev.Stream(ctx, aigateway.Request{ProfileID: "fast", Messages: []aigateway.Message{{Role: "user", Content: "scripted fixture"}}},
		func(delta string) error { _, err := transcript.WriteString(delta); return err })
	if err != nil {
		t.Fatal(err)
	}
	audio, format, err := dev.Synthesize(ctx, "fast", transcript.String())
	if err != nil || len(audio) != 48 || format.SampleRate != 22050 || format.Channels != 1 {
		t.Fatalf("audio: %d bytes %+v %v", len(audio), format, err)
	}
	var failure *aigateway.HTTPError
	if _, _, err := dev.Synthesize(ctx, "fast", "malformed audio fixture"); !errors.As(err, &failure) || failure.Status != 502 {
		t.Fatalf("truncated WAV passed the Server: %v", err)
	}
	if _, _, err := dev.Synthesize(ctx, "unknown", transcript.String()); !errors.As(err, &failure) || failure.Status != 403 {
		t.Fatalf("wrong profile policy: %v", err)
	}
	response, err := srv.Client().Get(srv.URL + "/api/v1/tts/capabilities")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 401 {
		t.Fatalf("unauthenticated TTS returned HTTP %d", response.StatusCode)
	}
}

func TestDeviceTTSDisabledByDefault(t *testing.T) {
	server, _, _ := setupAITestStack(t)
	dev, err := aigateway.New(aigateway.Config{BaseURL: server.URL, DeviceID: "station-lite-01", Token: "device-token-123"})
	if err != nil {
		t.Fatal(err)
	}
	var failure *aigateway.HTTPError
	if _, _, err := dev.Synthesize(context.Background(), "fast", "test"); !errors.As(err, &failure) || failure.Status != 503 {
		t.Fatalf("TTS must reject synthesis by default: %v", err)
	}
}

func TestSpeechCancellationReleasesCapacity(t *testing.T) {
	started := make(chan struct{})
	upstreamCancelled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		if body.Input != "wait" {
			_, _ = w.Write(fixturePCM16WAV())
			return
		}
		close(started)
		<-r.Context().Done()
		close(upstreamCancelled)
	}))
	defer upstream.Close()
	synth, err := speech.New(speech.Config{
		Enabled: true, BaseURL: upstream.URL, AllowLoopback: true, MaxConcurrent: 1, TimeoutSec: 3,
		Model: "fixture", Voice: "fixture", AllowedDevices: []string{"device"}, AllowedProfiles: []string{"fast"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := synth.Synthesize(ctx, "wait"); result <- err }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("provider did not receive the request")
	}
	if _, err := synth.Synthesize(ctx, "next"); !errors.Is(err, speech.ErrBusy) {
		t.Errorf("second request should hit the concurrency limit: %v", err)
	}
	cancel()
	select {
	case <-upstreamCancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation did not reach the provider")
	}
	if err := <-result; !errors.Is(err, speech.ErrUpstream) {
		t.Errorf("cancelled request: %v", err)
	}
	if _, err := synth.Synthesize(context.Background(), "next"); err != nil {
		t.Fatalf("capacity was not released: %v", err)
	}
}
