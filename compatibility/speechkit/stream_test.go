package speechkit_test

// Тесты потокового SynthesizeReader (задача 10: память TTS) — все на
// httptest-заглушках, без реальных серверов и звука.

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

	"openquasar/compatibility/speechkit"
)

func streamClient(t *testing.T, handler http.HandlerFunc) *speechkit.Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return speechkit.NewClient(speechkit.Config{
		APIKey:   "test-api-key",
		Endpoint: srv.URL,
		Client:   srv.Client(),
	})
}

// Небольшой ответ: стрим отдаёт ровно содержимое и закрывается.
func TestStream_SmallResponse(t *testing.T) {
	pcm := []byte{0x01, 0x02, 0x03}
	c := streamClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write(pcm)
	})

	body, err := c.SynthesizeReader(context.Background(), speechkit.SynthesizeRequest{Text: "тест"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	if err := body.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytesEqual(got, pcm) {
		t.Fatalf("stream content mismatch: % x vs % x", got, pcm)
	}
}

// Ответ больше лимита: чтение мягко останавливается на MaxResponseBytes
// (EOF лимит-ридера), память не растёт бесконечно.
func TestStream_OversizedResponseStopsAtLimit(t *testing.T) {
	c := streamClient(t, func(w http.ResponseWriter, r *http.Request) {
		// Отдаём сильно больше лимита.
		chunk := make([]byte, 64*1024)
		for i := 0; i < speechkit.MaxResponseBytes/(64*1024)+8; i++ {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	})

	body, err := c.SynthesizeReader(context.Background(), speechkit.SynthesizeRequest{Text: "тест"})
	if err != nil {
		t.Fatal(err)
	}
	total := int64(0)
	buf := make([]byte, 64*1024)
	for {
		n, err := body.Read(buf)
		total += int64(n)
		if err != nil {
			break // EOF лимит-ридера — штатная остановка
		}
	}
	if total > speechkit.MaxResponseBytes {
		t.Fatalf("stream exceeded the limit: %d", total)
	}
	if err := body.Close(); err != nil {
		t.Fatal(err)
	}
}

// Отмена контекста во время получения данных.
func TestStream_ContextCancel(t *testing.T) {
	c := streamClient(t, func(w http.ResponseWriter, r *http.Request) {
		flusher := w.(http.Flusher)
		w.Write([]byte{1})
		flusher.Flush()
		time.Sleep(5 * time.Second)
	})

	ctx, cancel := context.WithCancel(context.Background())
	body, err := c.SynthesizeReader(ctx, speechkit.SynthesizeRequest{Text: "тест"})
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	if _, err := body.Read(buf); err != nil {
		t.Fatalf("first read: %v", err)
	}

	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	readDone := make(chan error, 1)
	go func() {
		_, err := body.Read(buf)
		readDone <- err
	}()
	select {
	case err := <-readDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("read did not return after cancellation")
	}
	body.Close()
}

// Закрытие ReadCloser прекращает чтение (сетевой body закрыт).
func TestStream_CloseStopsReading(t *testing.T) {
	c := streamClient(t, func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 100; i++ {
			w.Write(make([]byte, 4096))
			time.Sleep(10 * time.Millisecond)
		}
	})

	body, err := c.SynthesizeReader(context.Background(), speechkit.SynthesizeRequest{Text: "тест"})
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	if _, err := body.Read(buf); err != nil {
		t.Fatalf("first read: %v", err)
	}
	if err := body.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := body.Read(buf); err == nil {
		t.Fatal("read after Close must fail")
	}
}

// Повторные запросы после ошибки работают (клиент не переходит в мёртвое состояние).
func TestStream_RepeatedRequestsAfterError(t *testing.T) {
	var failFirst atomic.Bool
	failFirst.Store(true) // первый запрос — ошибка сервера
	c := streamClient(t, func(w http.ResponseWriter, r *http.Request) {
		if failFirst.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Write([]byte{9, 9})
	})

	// Первый запрос падает (500).
	if _, err := c.SynthesizeReader(context.Background(), speechkit.SynthesizeRequest{Text: "тест"}); err == nil {
		t.Fatal("expected error on first request")
	}
	// После отключения сбоя — успешный стрим.
	failFirst.Store(false)
	body, err := c.SynthesizeReader(context.Background(), speechkit.SynthesizeRequest{Text: "тест"})
	if err != nil {
		t.Fatalf("second request: %v", err)
	}
	data, err := io.ReadAll(body)
	if err != nil || len(data) != 2 {
		t.Fatalf("second request content: %d bytes (%v)", len(data), err)
	}
	body.Close()
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

var _ = strings.TrimSpace // резерв импорта при изменении тестов
