package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"openquasar/server/internal/speech"
)

func TestSpeechHealthEndpoint(t *testing.T) {
	upHealthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer upHealthy.Close()

	upDown := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer upDown.Close()

	asrSvc, err := speech.NewASR(speech.ASRConfig{
		Enabled: true, Backend: "vosk_local", BaseURL: upHealthy.URL, AllowLoopback: true,
		Model: "vosk-model-small-ru-0.22", Language: "ru", AllowedDevices: []string{"station-lite-01"}, AllowedProfiles: []string{"local"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ttsSvc, err := speech.New(speech.Config{
		Enabled: true, BaseURL: upDown.URL + "/v1", AllowLoopback: true,
		Model: "piper", Voice: "ru_RU-dmitri-medium", AllowedDevices: []string{"other-device"}, AllowedProfiles: []string{"local"},
	})
	if err != nil {
		t.Fatal(err)
	}

	ts, _, _ := setupVoiceTestStack(t, ttsSvc, asrSvc, nil)

	// Unauthenticated request rejected.
	resp, err := ts.Client().Get(ts.URL + "/api/v1/speech/health")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated /api/v1/speech/health, got %d", resp.StatusCode)
	}

	// Admin request sees live ASR available and TTS unavailable.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/speech/health", nil)
	req.Header.Set("Authorization", "Bearer test-admin-key")
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for admin /api/v1/speech/health, got %d", resp.StatusCode)
	}
	var payload struct {
		ASR speech.HealthStatus `json:"asr"`
		TTS speech.HealthStatus `json:"tts"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if !payload.ASR.Available || payload.ASR.Status != "available" || !payload.ASR.StreamingPartials {
		t.Fatalf("expected available streaming ASR, got %+v", payload.ASR)
	}
	if !payload.TTS.Configured || payload.TTS.Available || payload.TTS.Status != "unavailable" {
		t.Fatalf("expected unavailable TTS, got %+v", payload.TTS)
	}

	// Registered device sees allowed ASR and forbidden status for unauthorized TTS.
	devReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/speech/health", nil)
	devReq.Header.Set("Authorization", "Bearer device-token-123")
	devReq.Header.Set("X-Device-ID", "station-lite-01")
	devResp, err := ts.Client().Do(devReq)
	if err != nil {
		t.Fatal(err)
	}
	defer devResp.Body.Close()
	if devResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 sanitized response for station-lite-01, got %d", devResp.StatusCode)
	}
	var devPayload struct {
		ASR speech.HealthStatus `json:"asr"`
		TTS speech.HealthStatus `json:"tts"`
	}
	if err := json.NewDecoder(devResp.Body).Decode(&devPayload); err != nil {
		t.Fatal(err)
	}
	if !devPayload.ASR.Available || devPayload.TTS.Status != "forbidden" {
		t.Fatalf("expected allowed ASR and forbidden TTS, got %+v", devPayload)
	}
}
