package asr

// Unit-тесты транспортного адаптера ASR. Все серверы — httptest-заглушки;
// реальных серверов и распознающих движков не существует и не требуется.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testProvider(url string, client *http.Client) *Provider {
	return NewServerProvider(Config{
		URL:      url,
		DeviceID: "device-1",
		Token:    "device-token-1",
		Client:   client,
	})
}

var samplePCM = make([]byte, 3200) // 100 мс тишины

// Успешное распознавание + проверка контракта: метод, путь, заголовки формата
// и авторизации, сырое PCM-тело (не WAV).
func TestServerProvider_Success(t *testing.T) {
	var gotMethod, gotPath, gotCT, gotFormat, gotAuth, gotDevice string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		gotCT = r.Header.Get("Content-Type")
		gotFormat = r.Header.Get("X-ASR-Format")
		gotAuth = r.Header.Get("Authorization")
		gotDevice = r.Header.Get("X-Device-ID")
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"сделай громче"}`))
	}))
	defer srv.Close()

	p := testProvider(srv.URL+"/api/v1/asr/recognize", srv.Client())
	text, err := p.Recognize(context.Background(), samplePCM)
	if err != nil {
		t.Fatalf("Recognize: %v", err)
	}
	if text != "сделай громче" {
		t.Fatalf("expected recognized text, got %q", text)
	}
	if gotMethod != http.MethodPost || gotPath != "/api/v1/asr/recognize" {
		t.Fatalf("unexpected request: %s %s", gotMethod, gotPath)
	}
	if gotCT != "application/octet-stream" {
		t.Fatalf("audio must be raw octet-stream, got %q", gotCT)
	}
	if gotFormat != FormatPCM16kMono {
		t.Fatalf("expected format header %q, got %q", FormatPCM16kMono, gotFormat)
	}
	if gotAuth != "Bearer device-token-1" || gotDevice != "device-1" {
		t.Fatalf("unexpected credentials: auth=%q device=%q", gotAuth, gotDevice)
	}
	if len(gotBody) != len(samplePCM) {
		t.Fatalf("expected %d body bytes, got %d", len(samplePCM), len(gotBody))
	}
	if strings.HasPrefix(gotFormat, "audio/") || strings.Contains(gotCT, "wav") {
		t.Fatal("PCM must not be wrapped or labeled as WAV")
	}
}

// Пустой текст — валидный результат без ошибки (пайплайн решает, что с ним делать).
func TestServerProvider_EmptyText(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"text":"  "}`))
	}))
	defer srv.Close()

	text, err := testProvider(srv.URL, srv.Client()).Recognize(context.Background(), samplePCM)
	if err != nil {
		t.Fatalf("empty text must not be an error, got %v", err)
	}
	if text != "" {
		t.Fatalf("expected trimmed empty text, got %q", text)
	}
}

// Ошибка сервера: диагностируема, повторов нет (ровно один запрос).
func TestServerProvider_ServerErrorNoRetry(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "boom")
	}))
	defer srv.Close()

	_, err := testProvider(srv.URL, srv.Client()).Recognize(context.Background(), samplePCM)
	if err == nil {
		t.Fatal("expected server error")
	}
	if !strings.Contains(err.Error(), "status 500") {
		t.Fatalf("error must name the status, got %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("exactly one request expected (no retries), got %d", calls.Load())
	}
}

// Ошибка сети — диагностируема.
func TestServerProvider_NetworkError(t *testing.T) {
	// Порт 1 на loopback — соединение отклоняется.
	p := testProvider("http://127.0.0.1:1/api/v1/asr/recognize", &http.Client{Timeout: time.Second})
	_, err := p.Recognize(context.Background(), samplePCM)
	if err == nil {
		t.Fatal("expected network error")
	}
	if !strings.Contains(err.Error(), "unreachable") {
		t.Fatalf("expected reachability diagnostic, got %v", err)
	}
}

// Неверная авторизация — диагностируемая ошибка без раскрытия токена.
func TestServerProvider_AuthRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":"invalid device credentials"}`)
	}))
	defer srv.Close()

	_, err := testProvider(srv.URL, srv.Client()).Recognize(context.Background(), samplePCM)
	if err == nil {
		t.Fatal("expected auth error")
	}
	if !strings.Contains(err.Error(), "credentials") || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected credentials diagnostic, got %v", err)
	}
	if strings.Contains(err.Error(), "device-token-1") {
		t.Fatal("token must never appear in errors")
	}
}

// Сервер вернул контрактный 501 (backend не настроен) — отдельная диагностика.
func TestServerProvider_Server501Contract(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotImplemented)
		_, _ = io.WriteString(w, `{"error":"ASR_BACKEND_NOT_CONFIGURED"}`)
	}))
	defer srv.Close()

	_, err := testProvider(srv.URL, srv.Client()).Recognize(context.Background(), samplePCM)
	if err == nil {
		t.Fatal("expected 501 diagnostic error")
	}
	if !strings.Contains(err.Error(), "no speech recognition backend") {
		t.Fatalf("expected explicit no-backend diagnostic, got %v", err)
	}
}

// Таймаут: медленный сервер + короткий бюджет → ошибка без зависания.
func TestServerProvider_Timeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
	}))
	defer srv.Close()

	client := srv.Client()
	client.Timeout = 0 // бюджет контролирует контекст провайдера
	p := NewServerProvider(Config{URL: srv.URL, DeviceID: "d", Token: "t", Timeout: 100 * time.Millisecond, Client: client})

	start := time.Now()
	_, err := p.Recognize(context.Background(), samplePCM)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if elapsed > time.Second {
		t.Fatalf("timeout must bound the request, took %v", elapsed)
	}
}

// Отмена контекста пользователем пробрасывается как context.Canceled.
func TestServerProvider_ContextCancelled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	_, err := testProvider(srv.URL, srv.Client()).Recognize(ctx, samplePCM)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

// Слишком большой запрос отвергается клиентом ДО отправки.
func TestServerProvider_OversizedRequestRejectedLocally(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()

	p := NewServerProvider(Config{URL: srv.URL, DeviceID: "d", Token: "t", Client: srv.Client()})
	big := make([]byte, DefaultMaxRequestBytes+1)
	_, err := p.Recognize(context.Background(), big)
	if err == nil {
		t.Fatal("expected local size rejection")
	}
	if hits.Load() != 0 {
		t.Fatal("oversized audio must not leave the client")
	}
}

// Слишком большой ответ отвергается клиентом.
func TestServerProvider_OversizedResponseRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(make([]byte, DefaultMaxResponseBytes+1024))
	}))
	defer srv.Close()

	_, err := testProvider(srv.URL, srv.Client()).Recognize(context.Background(), samplePCM)
	if err == nil {
		t.Fatal("expected oversized response rejection")
	}
	if !strings.Contains(err.Error(), "response exceeds") {
		t.Fatalf("expected response limit diagnostic, got %v", err)
	}
}

// Пустое аудио — ошибка без сетевого запроса.
func TestServerProvider_EmptyAudio(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()

	_, err := testProvider(srv.URL, srv.Client()).Recognize(context.Background(), nil)
	if err == nil {
		t.Fatal("expected empty-audio error")
	}
	if hits.Load() != 0 {
		t.Fatal("empty audio must not trigger a request")
	}
}

func TestServerProvider_RecognizeStreamPartialsAndFinal(t *testing.T) {
	var gotPath, gotAccept, gotFormat string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAccept = r.Header.Get("Accept")
		gotFormat = r.Header.Get("X-ASR-Format")
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/x-ndjson")
		fl, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, `{"type":"partial","text":"поставь"}`+"\n")
		if fl != nil {
			fl.Flush()
		}
		_, _ = io.WriteString(w, `{"type":"final","text":" поставь таймер "}`+"\n")
	}))
	defer srv.Close()

	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write(samplePCM[:1600])
		_, _ = pw.Write(samplePCM[1600:])
		_ = pw.Close()
	}()

	var partials []string
	p := testProvider(srv.URL+"/api/v1/asr/recognize", srv.Client())
	got, err := p.RecognizeStream(t.Context(), pr, func(txt string) {
		partials = append(partials, txt)
	})
	if err != nil || got != "поставь таймер" {
		t.Fatalf("RecognizeStream = (%q, %v)", got, err)
	}
	if gotPath != "/api/v1/asr/recognize/stream" || gotAccept != "application/x-ndjson" || gotFormat != FormatPCM16kMono {
		t.Fatalf("unexpected stream request metadata: path=%q accept=%q format=%q", gotPath, gotAccept, gotFormat)
	}
	if len(gotBody) != len(samplePCM) {
		t.Fatalf("expected %d PCM bytes, got %d", len(samplePCM), len(gotBody))
	}
	if len(partials) != 1 || partials[0] != "поставь" {
		t.Fatalf("expected [поставь], got %v", partials)
	}
}

func TestServerProvider_RecognizeStreamLimitsAndCancel(t *testing.T) {
	var partialReceived atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		fl, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, `{"type":"partial","text":"включи"}`+"\n")
		if fl != nil {
			fl.Flush()
		}
		partialReceived.Store(true)
		<-r.Context().Done()
	}))
	defer srv.Close()

	p := NewServerProvider(Config{
		URL:             srv.URL + "/api/v1/asr/recognize",
		DeviceID:        "d",
		Token:           "t",
		MaxRequestBytes: 640,
		Client:          srv.Client(),
	})

	// Cancellation aborts active stream cleanly without retries.
	pr, pw := io.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := p.RecognizeStream(ctx, pr, nil)
		done <- err
	}()
	_, _ = pw.Write(make([]byte, 320))
	for deadline := time.Now().Add(2 * time.Second); !partialReceived.Load() && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	_ = pw.CloseWithError(context.Canceled)
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RecognizeStream did not abort after cancel")
	}

	// Exceeding MaxRequestBytes aborts stream locally with limit error.
	pr2, pw2 := io.Pipe()
	go func() {
		_, _ = pw2.Write(make([]byte, 642))
		_ = pw2.Close()
	}()
	if _, err := p.RecognizeStream(t.Context(), pr2, nil); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected size limit error, got %v", err)
	}
}
