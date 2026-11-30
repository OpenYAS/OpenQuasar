package ai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSafeHTTPClientBlocksPrivateIPByDefault(t *testing.T) {
	// Поднимаем локальный тестовый HTTP-сервер на 127.0.0.1
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("secret internal data"))
	}))
	defer ts.Close()

	// Safe клиент без разрешения приватных IP
	client := NewSafeHTTPClient(SSRFConfig{
		AllowPrivateIPs: false,
	}, 2*time.Second)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL, nil)
	if err != nil {
		t.Fatal(err)
	}

	_, err = client.Do(req)
	if err == nil {
		t.Fatal("expected request to private IP to be blocked, but it succeeded")
	}
	if !strings.Contains(err.Error(), "SSRF") && !strings.Contains(err.Error(), "private IP") {
		t.Fatalf("unexpected error message: %v", err)
	}
}

func TestSafeHTTPClientAllowsWhitelistedPrivateHost(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("allowed local response"))
	}))
	defer ts.Close()

	// Safe клиент с явным разрешением хоста тестового сервера
	client := NewSafeHTTPClient(SSRFConfig{
		AllowPrivateIPs: true,
		AllowedHosts:    []string{"127.0.0.1", "localhost"},
	}, 2*time.Second)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL, nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("expected allowed local request to succeed, got: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected status 200, got %d", resp.StatusCode)
	}
}
