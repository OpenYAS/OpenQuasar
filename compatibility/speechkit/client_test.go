package speechkit_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"openquasar/compatibility/speechkit"
)

func TestSpeechKit_SynthesizeSuccess(t *testing.T) {
	expectedPCM := []byte{0x00, 0x10, 0x20, 0x30, 0x40, 0x50}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Fatalf("expected POST, got %s", r.Method)
		}
		if r.Header.Get("Authorization") != "Api-Key test-api-key" {
			t.Fatalf("expected Api-Key header, got %s", r.Header.Get("Authorization"))
		}
		if err := r.ParseForm(); err != nil {
			t.Fatalf("parse form: %v", err)
		}
		if r.FormValue("text") != "Привет, мир" {
			t.Fatalf("expected text 'Привет, мир', got %s", r.FormValue("text"))
		}
		if r.FormValue("voice") != "shitova" {
			t.Fatalf("expected voice 'shitova', got %s", r.FormValue("voice"))
		}
		if r.FormValue("format") != "lpcm" {
			t.Fatalf("expected format 'lpcm', got %s", r.FormValue("format"))
		}
		if r.FormValue("sampleRateHertz") != "48000" {
			t.Fatalf("expected 48000, got %s", r.FormValue("sampleRateHertz"))
		}
		if r.FormValue("folderId") != "test-folder-id" {
			t.Fatalf("expected test-folder-id, got %s", r.FormValue("folderId"))
		}

		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(expectedPCM)
	}))
	defer srv.Close()

	client := speechkit.NewClient(speechkit.Config{
		APIKey:   "test-api-key",
		FolderID: "test-folder-id",
		Endpoint: srv.URL,
		Client:   srv.Client(),
	})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	pcm, err := client.Synthesize(ctx, speechkit.SynthesizeRequest{
		Text: "Привет, мир",
	})
	if err != nil {
		t.Fatalf("Synthesize failed: %v", err)
	}
	if !bytes.Equal(pcm, expectedPCM) {
		t.Fatalf("expected %v, got %v", expectedPCM, pcm)
	}
}

func TestSpeechKit_IAMTokenAuth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-iam-token" {
			t.Fatalf("expected Bearer token, got %s", r.Header.Get("Authorization"))
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte{1, 2})
	}))
	defer srv.Close()

	client := speechkit.NewClient(speechkit.Config{
		IAMToken: "test-iam-token",
		Endpoint: srv.URL,
		Client:   srv.Client(),
	})

	pcm, err := client.Synthesize(context.Background(), speechkit.SynthesizeRequest{
		Text: "Тест",
	})
	if err != nil {
		t.Fatalf("Synthesize failed: %v", err)
	}
	if len(pcm) != 2 {
		t.Fatalf("expected 2 bytes, got %d", len(pcm))
	}
}

func TestSpeechKit_ErrorResponses(t *testing.T) {
	// Protocol tests using local mock HTTP server (not real SpeechKit endpoint)
	// 1. 401 Unauthorized
	srv401 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error_code":"UNAUTHORIZED","error_message":"bad api key"}`)
	}))
	defer srv401.Close()

	client401 := speechkit.NewClient(speechkit.Config{
		APIKey:   "invalid-key",
		Endpoint: srv401.URL,
		Client:   srv401.Client(),
	})
	if _, err := client401.Synthesize(context.Background(), speechkit.SynthesizeRequest{Text: "Test"}); err == nil {
		t.Fatal("expected error on 401 Unauthorized, got nil")
	}

	// 2. 429 Too Many Requests
	srv429 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error_code":"TOO_MANY_REQUESTS","error_message":"rate limit exceeded"}`)
	}))
	defer srv429.Close()

	client429 := speechkit.NewClient(speechkit.Config{
		APIKey:   "key",
		Endpoint: srv429.URL,
		Client:   srv429.Client(),
	})
	if _, err := client429.Synthesize(context.Background(), speechkit.SynthesizeRequest{Text: "Test"}); err == nil {
		t.Fatal("expected error on 429 Too Many Requests, got nil")
	}

	// 3. 500 Internal Server Error
	srv500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error_code":"INTERNAL_SERVER_ERROR","error_message":"backend unavailable"}`)
	}))
	defer srv500.Close()

	client500 := speechkit.NewClient(speechkit.Config{
		APIKey:   "key",
		Endpoint: srv500.URL,
		Client:   srv500.Client(),
	})
	if _, err := client500.Synthesize(context.Background(), speechkit.SynthesizeRequest{Text: "Test"}); err == nil {
		t.Fatal("expected error on 500 Internal Server Error, got nil")
	}

	// 4. Empty text error test
	if _, err := client401.Synthesize(context.Background(), speechkit.SynthesizeRequest{Text: "   "}); err == nil {
		t.Fatal("expected error on empty text, got nil")
	}

	// 5. Network error (connection refused on closed port)
	clientNetErr := speechkit.NewClient(speechkit.Config{
		APIKey:   "key",
		Endpoint: "http://127.0.0.1:1", // closed port
		Client:   &http.Client{Timeout: 50 * time.Millisecond},
	})
	if _, err := clientNetErr.Synthesize(context.Background(), speechkit.SynthesizeRequest{Text: "Test"}); err == nil {
		t.Fatal("expected error on network error, got nil")
	}
}

func TestSpeechKit_OversizedResponseBounded(t *testing.T) {
	// Protocol test: verify that responses exceeding MaxResponseBytes are rejected
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		// Write MaxResponseBytes + 1024 bytes
		chunk := make([]byte, 64*1024)
		for total := 0; total < speechkit.MaxResponseBytes+1024; total += len(chunk) {
			_, _ = w.Write(chunk)
		}
	}))
	defer srv.Close()

	client := speechkit.NewClient(speechkit.Config{
		APIKey:   "key",
		Endpoint: srv.URL,
		Client:   srv.Client(),
	})

	_, err := client.Synthesize(context.Background(), speechkit.SynthesizeRequest{Text: "Oversized"})
	if err == nil {
		t.Fatal("expected oversized response to be rejected, got nil error")
	}
}

func TestSpeechKit_ContextCancellation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := speechkit.NewClient(speechkit.Config{
		APIKey:   "key",
		Endpoint: srv.URL,
		Client:   srv.Client(),
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // pre-canceled

	_, err := client.Synthesize(ctx, speechkit.SynthesizeRequest{
		Text: "Отмена",
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}
