package aigateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestClientCancellationAndSubsequentRequest(t *testing.T) {
	closed := make(chan struct{})
	var streams atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/capabilities" {
			fmt.Fprint(w, `{"ai":{"enabled":false}}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer fixture-token" || r.Header.Get("X-Device-ID") != "fixture" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		first := streams.Add(1) == 1
		fmt.Fprint(w, "event: chunk\ndata: {\"delta\":\"fixture\"}\n\n")
		w.(http.Flusher).Flush()
		if first {
			<-r.Context().Done()
			close(closed)
			return
		}
		fmt.Fprint(w, "event: done\ndata: {\"done\":true}\n\n")
	}))
	defer server.Close()
	client, err := New(Config{BaseURL: server.URL, DeviceID: "fixture", Token: "fixture-token", Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.CheckAvailable(context.Background()); !errors.Is(err, ErrDisabled) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := client.Stream(ctx, Request{}, func(string) error { cancel(); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("HTTP upstream did not observe cancellation")
	}
	if _, err := client.Stream(context.Background(), Request{}, nil); err != nil {
		t.Fatalf("subsequent stream: %v", err)
	}
}

func TestClientDoesNotSendCredentialsThroughRedirect(t *testing.T) {
	var reached atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Store(true) }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	client, err := New(Config{BaseURL: redirect.URL, DeviceID: "fixture", Token: "fixture-token"})
	if err != nil {
		t.Fatal(err)
	}
	var failure *HTTPError
	if _, err := client.Profiles(context.Background()); !errors.As(err, &failure) || failure.Status != 307 || reached.Load() {
		t.Fatalf("unexpected redirect: %v", err)
	}
	if _, err := New(Config{BaseURL: "http://192.0.2.10", DeviceID: "fixture", Token: "fixture-token"}); err == nil {
		t.Fatal("cleartext LAN endpoint accepted")
	}
	redirect.Close()
	if _, err := client.Profiles(context.Background()); err == nil {
		t.Fatal("offline server returned profiles")
	}
}
