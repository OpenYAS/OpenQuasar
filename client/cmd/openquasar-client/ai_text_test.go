package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAITextStdinToSSE(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/capabilities":
			_, _ = w.Write([]byte(`{"ai":{"enabled":true,"chat":true,"streaming":true}}`))
		case "/api/v1/ai/chat/stream":
			if r.Header.Get("Authorization") != "Bearer fixture" || r.Header.Get("X-Device-ID") != "test" {
				t.Error("wrong device credentials")
				w.WriteHeader(401)
				return
			}
			payload, err := io.ReadAll(r.Body)
			if err != nil || !bytes.Contains(payload, []byte("stdin fixture")) {
				t.Error("missing text from stdin")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: chunk\ndata: {\"delta\":\"fixture response\"}\n\nevent: done\ndata: {\"done\":true}\n\n"))
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	cfg := filepath.Join(t.TempDir(), "client.yaml")
	if err := os.WriteFile(cfg, []byte("device_id: test\ntoken: fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	err := runAIText(context.Background(), []string{"-config", cfg, "-endpoint", server.URL, "-profile", "fixture"}, strings.NewReader("stdin fixture"), &stdout, &stderr)
	if err != nil || stdout.String() != "fixture response\n" {
		t.Fatalf("response: %q %v", stdout.String(), err)
	}
}
