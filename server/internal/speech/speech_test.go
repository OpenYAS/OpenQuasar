package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func testWAV48() []byte {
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

func TestNormalizeTextRU(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"Будильник на 07:30", "Будильник на семь часов тридцать минут"},
		{"Сегодня 29.11.2026 года", "Сегодня двадцать девятое ноября две тысячи двадцать шесть года"},
		{"На улице -12°C, ветер 5 м/с, влажность 60%", "На улице минус двенадцать градусов Цельсия, ветер пять метров в секунду, влажность шестьдесят процентов"},
		{"Баланс 101 руб. и скидка 15,5%", "Баланс сто один рубль и скидка пятнадцать целых пять десятых процента"},
		{"Сервер http://127.0.0.1:8080/api/v1 работает", "Сервер http://127.0.0.1:8080/api/v1 работает"},
		{"Версии v1.2 и 1.26.3-rc.2, адрес 192.168.1.20", "Версии v1.2 и 1.26.3-rc.2, адрес 192.168.1.20"},
	}
	for _, tc := range cases {
		got := NormalizeTextRU(tc.in)
		if got != tc.want {
			t.Errorf("NormalizeTextRU(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestTTS_DefaultProfileAndNormalization(t *testing.T) {
	var seenInput string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Input string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		seenInput = body.Input
		_, _ = w.Write(testWAV48())
	}))
	defer up.Close()

	// Invalid default profile not in AllowedProfiles must fail config validation.
	if _, err := New(Config{
		Enabled: true, BaseURL: up.URL, AllowLoopback: true, Model: "piper", Voice: "irina",
		AllowedDevices: []string{"d1"}, AllowedProfiles: []string{"local"}, DefaultProfile: "bad",
	}); err == nil {
		t.Fatal("expected error when default_profile not in allowed_profiles")
	}

	svc, err := New(Config{
		Enabled: true, BaseURL: up.URL, AllowLoopback: true, Model: "piper", Voice: "irina",
		AllowedDevices: []string{"d1"}, AllowedProfiles: []string{"local"}, DefaultProfile: "local",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !svc.AllowsProfile("") || !svc.AllowsProfile("local") || svc.AllowsProfile("other") {
		t.Fatalf("unexpected AllowsProfile policy for default_profile=local")
	}
	if _, err := svc.Synthesize(context.Background(), "Таймер 5 мин"); err != nil {
		t.Fatal(err)
	}
	if seenInput != "Таймер пять минут" {
		t.Fatalf("expected normalized RU TTS input, got %q", seenInput)
	}
}

func TestASR_WhisperCppBackend(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/inference" {
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			w.WriteHeader(400)
			return
		}
		defer r.MultipartForm.RemoveAll()
		if r.FormValue("language") != "ru" || r.FormValue("response_format") != "json" {
			t.Errorf("unexpected form values: lang=%q fmt=%q", r.FormValue("language"), r.FormValue("response_format"))
			w.WriteHeader(400)
			return
		}
		f, hdr, err := r.FormFile("file")
		if err != nil || hdr.Filename != "utterance.wav" {
			w.WriteHeader(400)
			return
		}
		defer f.Close()
		raw, _ := io.ReadAll(f)
		if !strings.HasPrefix(string(raw), "RIFF") {
			w.WriteHeader(400)
			return
		}
		_, _ = io.WriteString(w, `{"text":" поставь таймер на пять минут "}`)
	}))
	defer up.Close()

	svc, err := NewASR(ASRConfig{
		Enabled: true, Backend: "whisper_cpp", BaseURL: up.URL, AllowLoopback: true,
		Language: "ru", AllowedDevices: []string{"d1"}, AllowedProfiles: []string{"local"}, DefaultProfile: "local",
	})
	if err != nil {
		t.Fatal(err)
	}
	if svc.Backend() != "whisper_cpp" {
		t.Fatalf("expected backend whisper_cpp, got %q", svc.Backend())
	}
	txt, err := svc.Recognize(context.Background(), make([]byte, 3200))
	if err != nil || txt != "поставь таймер на пять минут" {
		t.Fatalf("Recognize returned (%q, %v)", txt, err)
	}
}

func TestASR_VoskLocalBackend(t *testing.T) {
	pcm := bytes.Repeat([]byte{1, 2}, 320)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.Path != "/recognize" ||
			r.Header.Get("Content-Type") != "application/octet-stream" || r.ContentLength != int64(len(pcm)) ||
			r.Header.Get("Authorization") != "" || err != nil || !bytes.Equal(body, pcm) {
			t.Error("expected one bounded raw PCM request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"text":" который час "}`)
	}))
	defer up.Close()

	cfg := ASRConfig{
		Enabled: true, Backend: "vosk_local", BaseURL: up.URL, AllowLoopback: true,
		Model: "vosk-model-small-ru-0.22", Language: "ru", AllowedDevices: []string{"d1"}, AllowedProfiles: []string{"local"},
	}
	svc, err := NewASR(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := svc.Recognize(t.Context(), pcm); got != "который час" || err != nil {
		t.Fatalf("Recognize returned (%q, %v)", got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := svc.Recognize(ctx, pcm); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	cfg.BaseURL = strings.Replace(up.URL, "127.0.0.1", "localhost", 1)
	if _, err := NewASR(cfg); err == nil {
		t.Fatal("expected Vosk to reject a non-literal loopback endpoint")
	}
}

func TestASR_VoskLocalStreamAndPartials(t *testing.T) {
	pcm := bytes.Repeat([]byte{3, 4}, 640) // 1280 bytes (40ms @ 16kHz mono)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(http.StatusOK)
		case "/recognize/stream":
			if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/octet-stream" {
				w.WriteHeader(http.StatusUnsupportedMediaType)
				return
			}
			w.Header().Set("Content-Type", "application/x-ndjson")
			fl, _ := w.(http.Flusher)
			body, err := io.ReadAll(r.Body)
			if err != nil || !bytes.Equal(body, pcm) {
				_, _ = io.WriteString(w, "{\"type\":\"error\",\"error\":\"bad body\"}\n")
				if fl != nil {
					fl.Flush()
				}
				return
			}
			_, _ = io.WriteString(w, "{\"type\":\"partial\",\"text\":\"включи\"}\n")
			if fl != nil {
				fl.Flush()
			}
			_, _ = io.WriteString(w, "{\"type\":\"partial\",\"text\":\"включи\"}\n")
			_, _ = io.WriteString(w, "{\"type\":\"partial\",\"text\":\"включи свет\"}\n")
			_, _ = io.WriteString(w, "{\"type\":\"final\",\"text\":\" включи свет в кухне \"}\n")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer up.Close()

	svc, err := NewASR(ASRConfig{
		Enabled: true, Backend: "vosk_local", BaseURL: up.URL, AllowLoopback: true,
		Model: "vosk-model-small-ru-0.22", Language: "ru", AllowedDevices: []string{"d1"}, AllowedProfiles: []string{"local"},
		MaxDurationSec: 1, TimeoutSec: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !svc.SupportsStreaming() || !svc.SupportsStreamingPartials() {
		t.Fatalf("expected vosk_local streaming+partials support")
	}
	if err := svc.Warmup(t.Context()); err != nil {
		t.Fatalf("Warmup failed: %v", err)
	}

	var partials []string
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write(pcm[:640])
		_, _ = pw.Write(pcm[640:])
		_ = pw.Close()
	}()
	got, err := svc.RecognizeStream(t.Context(), pr, func(p string) {
		partials = append(partials, p)
	})
	if err != nil || got != "включи свет в кухне" {
		t.Fatalf("RecognizeStream = (%q, %v)", got, err)
	}
	if len(partials) != 2 || partials[0] != "включи" || partials[1] != "включи свет" {
		t.Fatalf("expected deduplicated partials [включи, включи свет], got %v", partials)
	}

	// Odd byte count fails closed as ErrInvalidAudio.
	if _, err := svc.RecognizeStream(t.Context(), bytes.NewReader([]byte{1, 2, 3}), nil); !errors.Is(err, ErrInvalidAudio) {
		t.Fatalf("expected ErrInvalidAudio for odd PCM stream, got %v", err)
	}
}

func TestASR_WhisperStreamFallbackAndWarmup(t *testing.T) {
	var seenWarmup bool
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/inference" || r.ParseMultipartForm(1<<20) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer r.MultipartForm.RemoveAll()
		f, _, err := r.FormFile("file")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer f.Close()
		raw, _ := io.ReadAll(f)
		if len(raw) == 44+ASRBytesPerSecond/2 {
			seenWarmup = true
			_, _ = io.WriteString(w, `{"text":""}`)
			return
		}
		_, _ = io.WriteString(w, `{"text":"таймер пять минут"}`)
	}))
	defer up.Close()

	svc, err := NewASR(ASRConfig{
		Enabled: true, Backend: "whisper_cpp", BaseURL: up.URL, AllowLoopback: true,
		Language: "ru", AllowedDevices: []string{"d1"}, AllowedProfiles: []string{"local"},
		MaxDurationSec: 1, TimeoutSec: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !svc.SupportsStreaming() || svc.SupportsStreamingPartials() {
		t.Fatalf("expected streaming upload without partials for whisper_cpp")
	}
	if err := svc.Warmup(t.Context()); err != nil || !seenWarmup {
		t.Fatalf("expected whisper_cpp Warmup request, seen=%v err=%v", seenWarmup, err)
	}
	got, err := svc.RecognizeStream(t.Context(), bytes.NewReader(make([]byte, 1600)), nil)
	if err != nil || got != "таймер пять минут" {
		t.Fatalf("RecognizeStream(whisper_cpp) = (%q, %v)", got, err)
	}
	tel, ok := svc.Telemetry()
	if !ok || tel.Requests != 1 || tel.Errors != 0 || tel.LastLatency == nil || tel.AvgLatency == nil || tel.WarmedUp == nil || !*tel.WarmedUp || tel.LastMode != "stream_buffered" {
		t.Fatalf("unexpected ASR telemetry: ok=%v tel=%+v", ok, tel)
	}
}

func TestCheckHealth_ASRAndTTS(t *testing.T) {
	var nilASR *ASRService
	var nilTTS *Service
	if st := nilASR.CheckHealth(t.Context()); st.Configured || st.Available || st.Status != "not_configured" {
		t.Fatalf("unexpected nil ASR health: %+v", st)
	}
	if st := nilTTS.CheckHealth(t.Context()); st.Configured || st.Available || st.Status != "not_configured" {
		t.Fatalf("unexpected nil TTS health: %+v", st)
	}

	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer healthy.Close()

	voskSvc, err := NewASR(ASRConfig{
		Enabled: true, Backend: "vosk_local", BaseURL: healthy.URL, AllowLoopback: true,
		Model: "vosk-model-small-ru-0.22", Language: "ru", AllowedDevices: []string{"d1"}, AllowedProfiles: []string{"local"},
	})
	if err != nil {
		t.Fatal(err)
	}
	st := voskSvc.CheckHealth(t.Context())
	if !st.Configured || !st.Available || st.Status != "available" || !st.Streaming || !st.StreamingPartials {
		t.Fatalf("unexpected healthy vosk health: %+v", st)
	}

	whisperSvc, err := NewASR(ASRConfig{
		Enabled: true, Backend: "whisper_cpp", BaseURL: healthy.URL, AllowLoopback: true,
		Language: "ru", AllowedDevices: []string{"d1"}, AllowedProfiles: []string{"local"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if st := whisperSvc.CheckHealth(t.Context()); !st.Configured || !st.Available || st.Status != "available" {
		t.Fatalf("unexpected healthy whisper health: %+v", st)
	}

	piperTTS, err := New(Config{
		Enabled: true, BaseURL: healthy.URL + "/v1", AllowLoopback: true,
		Model: "piper", Voice: "ru_RU-dmitri-medium", AllowedDevices: []string{"d1"}, AllowedProfiles: []string{"local"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if st := piperTTS.CheckHealth(t.Context()); !st.Configured || !st.Available || st.Status != "available" {
		t.Fatalf("unexpected healthy Piper TTS health: %+v", st)
	}

	unhealthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer unhealthy.Close()
	downASR, err := NewASR(ASRConfig{
		Enabled: true, Backend: "whisper_cpp", BaseURL: unhealthy.URL, AllowLoopback: true,
		Language: "ru", AllowedDevices: []string{"d1"}, AllowedProfiles: []string{"local"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if st := downASR.CheckHealth(t.Context()); !st.Configured || st.Available || st.Status != "unavailable" {
		t.Fatalf("unexpected unhealthy ASR status: %+v", st)
	}
}
