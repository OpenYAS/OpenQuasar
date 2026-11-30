package api

// Тесты контрактного ASR-эндпоинта: авторизация устройства, формат, лимиты
// и честный 501 (распознающий backend на сервере отсутствует).

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"openquasar/client/pkg/asr"
	"openquasar/pkg/audiowav"
	"openquasar/server/internal/speech"
)

// asrPost — POST /api/v1/asr/recognize с заданными кредами и телом.
func asrPost(t *testing.T, hsURL, deviceID, token, format, contentType string, body []byte) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, hsURL+"/api/v1/asr/recognize", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if deviceID != "" {
		req.Header.Set("X-Device-ID", deviceID)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if format != "" {
		req.Header.Set("X-ASR-Format", format)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var sb strings.Builder
	buf := make([]byte, 1024)
	for {
		n, readErr := resp.Body.Read(buf)
		sb.Write(buf[:n])
		if readErr != nil {
			break
		}
	}
	return resp, sb.String()
}

// Контракт: валидные креды устройства, правильный формат, тело в лимите —
// сервер отвечает 501 ASR_BACKEND_NOT_CONFIGURED (распознающего backend нет).
func TestASRRecognize_Contract501NoBackend(t *testing.T) {
	hs, _ := newStack(t)
	resp, body := asrPost(t, hs.URL, "device-1", "device-token-1", asrFormatPCM16kMono,
		"application/octet-stream", make([]byte, 3200))
	if resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("expected 501 (no ASR backend), got %d: %s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "ASR_BACKEND_NOT_CONFIGURED") {
		t.Fatalf("expected explicit no-backend code, got %s", body)
	}
}

// Неверный device-токен — 401 fail-closed.
func TestASRRecognize_Unauthorized(t *testing.T) {
	hs, _ := newStack(t)

	cases := []struct {
		name            string
		deviceID, token string
	}{
		{"wrong token", "device-1", "not-the-token"},
		{"unknown device", "device-999", "device-token-1"},
		{"no credentials", "", ""},
	}
	for _, tc := range cases {
		resp, body := asrPost(t, hs.URL, tc.deviceID, tc.token, asrFormatPCM16kMono,
			"application/octet-stream", make([]byte, 32))
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s: expected 401, got %d: %s", tc.name, resp.StatusCode, body)
		}
	}
}

// Неверный формат аудио — 415 до чтения тела.
func TestASRRecognize_UnsupportedFormat(t *testing.T) {
	hs, _ := newStack(t)

	// PCM, замаскированный под WAV, отвергается контрактом.
	resp, body := asrPost(t, hs.URL, "device-1", "device-token-1", "audio/wav",
		"application/octet-stream", make([]byte, 44))
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for WAV format, got %d: %s", resp.StatusCode, body)
	}

	resp, _ = asrPost(t, hs.URL, "device-1", "device-token-1", asrFormatPCM16kMono,
		"audio/wav", make([]byte, 32))
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for wrong Content-Type, got %d", resp.StatusCode)
	}
}

// Превышение лимита тела — 413.
func TestASRRecognize_RequestTooLarge(t *testing.T) {
	hs, _ := newStack(t)
	resp, body := asrPost(t, hs.URL, "device-1", "device-token-1", asrFormatPCM16kMono,
		"application/octet-stream", make([]byte, 512*1024+1))
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d: %s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "REQUEST_TOO_LARGE") {
		t.Fatalf("expected size limit code, got %s", body)
	}
}

func TestASRRecognize_OpenAIContract(t *testing.T) {
	const input = "sample audio"
	var calls atomic.Int32
	t.Setenv("OQ_ASR_TEST_KEY", "fixture-token")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/audio/transcriptions" || r.Header.Get("Authorization") != "Bearer fixture-token" ||
			r.ParseMultipartForm(1<<20) != nil || r.FormValue("model") != "whisper-mock" ||
			r.FormValue("language") != "ru" || r.FormValue("response_format") != "json" {
			t.Error("bad upstream contract")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer r.MultipartForm.RemoveAll()
		file, header, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer file.Close()
		wav, _ := io.ReadAll(file)
		format, err := audiowav.Parse(wav)
		if err != nil || len(wav) < 44 || format.SampleRate != 16000 || format.Channels != 1 || header.Filename != "utterance.wav" {
			t.Errorf("invalid WAV: %+v %v", format, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch string(wav[44:]) {
		case input:
			_, _ = io.WriteString(w, `{"text":"синтетический запрос"}`)
		case "fail":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "private upstream body")
		case "slow":
			<-r.Context().Done()
		default:
			t.Error("unexpected PCM")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer upstream.Close()
	service, err := speech.NewASR(speech.ASRConfig{Enabled: true, BaseURL: upstream.URL + "/v1", Model: "whisper-mock",
		Language: "ru", AllowLoopback: true, APIKeyEnv: "OQ_ASR_TEST_KEY", TimeoutSec: 1, MaxDurationSec: 1,
		AllowedProfiles: []string{"voice"}, DefaultProfile: "voice", AllowedDevices: []string{"device-1"}})
	if err != nil {
		t.Fatal(err)
	}
	hs, _ := newStack(t, service)
	provider := asr.NewServerProvider(asr.Config{URL: hs.URL + "/api/v1/asr/recognize", DeviceID: "device-1", Token: "device-token-1", Profile: "voice"})
	text, err := provider.Recognize(context.Background(), append([]byte(input), 0))
	if err == nil || calls.Load() != 0 {
		t.Fatalf("odd-length PCM was accepted: %q %v", text, err)
	}
	text, err = provider.Recognize(context.Background(), []byte(input))
	if err != nil || text != "синтетический запрос" {
		t.Fatalf("recognition: %q %v", text, err)
	}
	for _, tc := range []struct {
		audio  string
		status int
	}{{"fail", 502}, {"slow", 504}} {
		resp, body := asrPost(t, hs.URL, "device-1", "device-token-1", asrFormatPCM16kMono, "application/octet-stream", []byte(tc.audio))
		if resp.StatusCode != tc.status || strings.Contains(body, "private upstream body") {
			t.Fatalf("%s: HTTP %d, %s", tc.audio, resp.StatusCode, body)
		}
	}
	badProfile := asr.NewServerProvider(asr.Config{URL: hs.URL + "/api/v1/asr/recognize", DeviceID: "device-1", Token: "device-token-1", Profile: "unknown"})
	if _, err := badProfile.Recognize(context.Background(), []byte(input)); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("profile policy: %v", err)
	}
	resp, _ := asrPost(t, hs.URL, "device-1", "device-token-1", asrFormatPCM16kMono, "application/octet-stream", make([]byte, 32002))
	if resp.StatusCode != http.StatusRequestEntityTooLarge || calls.Load() != 3 {
		t.Fatalf("duration limit: HTTP %d, %d upstream calls", resp.StatusCode, calls.Load())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := provider.Recognize(ctx, []byte("slow")); err == nil {
		t.Fatal("cancelled request succeeded")
	}

	// Loopback HTTP without APIKeyEnv + metadata exposed in capabilities
	noKeySvc, err := speech.NewASR(speech.ASRConfig{
		Enabled: true, BaseURL: upstream.URL + "/v1", Model: "whisper-local", Language: "ru",
		AllowLoopback: true, AllowedProfiles: []string{"voice"}, DefaultProfile: "voice", AllowedDevices: []string{"device-1"},
	})
	if err != nil {
		t.Fatalf("loopback ASR without APIKeyEnv should succeed: %v", err)
	}
	hsNoKey, _ := newStack(t, noKeySvc)
	capCode, capBody := adminGet(t, hsNoKey, "/api/v1/asr/capabilities")
	if capCode != http.StatusOK {
		t.Fatalf("expected 200 capabilities, got %d: %s", capCode, capBody)
	}
	var capData struct {
		Model             string `json:"model"`
		Language          string `json:"language"`
		Streaming         bool   `json:"streaming"`
		StreamingPartials bool   `json:"streaming_partials"`
	}
	if err := json.Unmarshal([]byte(capBody), &capData); err != nil || capData.Model != "whisper-local" || capData.Language != "ru" || !capData.Streaming || capData.StreamingPartials {
		t.Fatalf("expected model/language/streaming metadata in capabilities, got: %s (err=%v)", capBody, err)
	}
}

func TestASRRecognizeStream_VoskNDJSONContract(t *testing.T) {
	pcm := bytes.Repeat([]byte{5, 6}, 320)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/recognize/stream" || r.Header.Get("Content-Type") != "application/octet-stream" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		gotBody, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(gotBody, pcm) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		fl, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "{\"type\":\"partial\",\"text\":\"включи\"}\n")
		if fl != nil {
			fl.Flush()
		}
		_, _ = io.WriteString(w, "{\"type\":\"final\",\"text\":\"включи свет\"}\n")
	}))
	defer up.Close()

	svc, err := speech.NewASR(speech.ASRConfig{
		Enabled: true, Backend: "vosk_local", BaseURL: up.URL, AllowLoopback: true,
		Model: "vosk-model-small-ru-0.22", Language: "ru", MaxDurationSec: 1, TimeoutSec: 2,
		AllowedProfiles: []string{"local"}, DefaultProfile: "local", AllowedDevices: []string{"device-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	hs, _ := newStack(t, svc)

	capCode, capBody := adminGet(t, hs, "/api/v1/asr/capabilities")
	var streamCaps struct {
		Streaming         bool `json:"streaming"`
		StreamingPartials bool `json:"streaming_partials"`
	}
	if capCode != http.StatusOK || json.Unmarshal([]byte(capBody), &streamCaps) != nil || !streamCaps.Streaming || !streamCaps.StreamingPartials {
		t.Fatalf("expected streaming+partials capabilities, got %d: %s", capCode, capBody)
	}

	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/api/v1/asr/recognize/stream", bytes.NewReader(pcm))
	req.Header.Set("X-Device-ID", "device-1")
	req.Header.Set("Authorization", "Bearer device-token-1")
	req.Header.Set("X-ASR-Format", asrFormatPCM16kMono)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "application/x-ndjson") {
		t.Fatalf("unexpected stream status/content-type: %d %q %s", resp.StatusCode, resp.Header.Get("Content-Type"), string(raw))
	}
	var events []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var ev struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("invalid NDJSON line %q: %v", line, err)
		}
		events = append(events, ev)
	}
	if len(events) != 2 || events[0].Type != "partial" || events[0].Text != "включи" ||
		events[1].Type != "final" || events[1].Text != "включи свет" {
		t.Fatalf("unexpected NDJSON stream events: %+v (%s)", events, string(raw))
	}

	// End-to-end client asr.Provider -> HTTP chunked -> api.asrRecognizeStream -> mock vosk_local.
	provider := asr.NewServerProvider(asr.Config{URL: hs.URL + "/api/v1/asr/recognize", DeviceID: "device-1", Token: "device-token-1", Profile: "local"})
	var clientPartials []string
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write(pcm[:320])
		_, _ = pw.Write(pcm[320:])
		_ = pw.Close()
	}()
	finalTxt, err := provider.RecognizeStream(t.Context(), pr, func(p string) {
		clientPartials = append(clientPartials, p)
	})
	if err != nil || finalTxt != "включи свет" || len(clientPartials) != 1 || clientPartials[0] != "включи" {
		t.Fatalf("client RecognizeStream e2e = (%q, partials=%v, err=%v)", finalTxt, clientPartials, err)
	}

	capCode2, capBody2 := adminGet(t, hs, "/api/v1/asr/capabilities")
	var withTel struct {
		Telemetry struct {
			Requests     uint64   `json:"requests"`
			Errors       uint64   `json:"errors"`
			LastLatency  *float64 `json:"last_latency_ms"`
			LastMode     string   `json:"last_mode"`
			LastPartials *uint64  `json:"last_stream_partials"`
		} `json:"telemetry"`
	}
	if capCode2 != http.StatusOK || json.Unmarshal([]byte(capBody2), &withTel) != nil ||
		withTel.Telemetry.Requests != 2 || withTel.Telemetry.Errors != 0 ||
		withTel.Telemetry.LastLatency == nil || withTel.Telemetry.LastMode != "stream" ||
		withTel.Telemetry.LastPartials == nil || *withTel.Telemetry.LastPartials != 1 {
		t.Fatalf("expected live ASR telemetry after streaming calls, got %d: %s", capCode2, capBody2)
	}

	// Oversized stream returns 413 cleanly.
	bigReq, _ := http.NewRequest(http.MethodPost, hs.URL+"/api/v1/asr/recognize/stream", bytes.NewReader(make([]byte, 32002)))
	bigReq.Header.Set("X-Device-ID", "device-1")
	bigReq.Header.Set("Authorization", "Bearer device-token-1")
	bigReq.Header.Set("X-ASR-Format", asrFormatPCM16kMono)
	bigReq.Header.Set("Content-Type", "application/octet-stream")
	bigResp, err := http.DefaultClient.Do(bigReq)
	if err != nil {
		t.Fatal(err)
	}
	bigResp.Body.Close()
	if bigResp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized stream, got %d", bigResp.StatusCode)
	}
}

func TestASRRecognizeStream_NoBackend501(t *testing.T) {
	hs, _ := newStack(t)
	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/api/v1/asr/recognize/stream", bytes.NewReader(make([]byte, 640)))
	req.Header.Set("X-Device-ID", "device-1")
	req.Header.Set("Authorization", "Bearer device-token-1")
	req.Header.Set("X-ASR-Format", asrFormatPCM16kMono)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotImplemented || !strings.Contains(string(raw), "ASR_BACKEND_NOT_CONFIGURED") {
		t.Fatalf("expected 501 ASR_BACKEND_NOT_CONFIGURED, got %d: %s", resp.StatusCode, string(raw))
	}
}
