package alice

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"openquasar/client/pkg/aigateway"
	"openquasar/compatibility/uniproxy"
)

type pluginCommandFunc func(context.Context, string, json.RawMessage) (json.RawMessage, bool, error)

func (f pluginCommandFunc) HandleCommand(ctx context.Context, cmd string, body json.RawMessage) (json.RawMessage, bool, error) {
	return f(ctx, cmd, body)
}

func TestAssistantCoordinatorRouting(t *testing.T) {
	var chats, plugins atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/capabilities":
			_, _ = io.WriteString(w, `{"ai":{"enabled":true,"chat":true,"default_profile":"fixture"}}`)
		case "/api/v1/ai/profiles/fixture":
			_, _ = io.WriteString(w, `{"id":"fixture"}`)
		case "/api/v1/ai/chat":
			chats.Add(1)
			_, _ = io.WriteString(w, `{"response":{"content":"answered"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()
	gateway, err := aigateway.New(aigateway.Config{BaseURL: upstream.URL, DeviceID: "device", Token: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	u := uniproxy.NewClient(uniproxy.Config{})
	audio := &testAudio{vol: 10}
	c := NewCoordinator(u, audio, nil, nil, discardLoggerForTest())
	defer c.Close()
	c.SetTTSProvider("none")
	c.ConfigureAssistant(gateway, pluginCommandFunc(func(_ context.Context, cmd string, body json.RawMessage) (json.RawMessage, bool, error) {
		if cmd != "fixture.status" || string(body) != "{}" {
			t.Errorf("unexpected command %q with %s", cmd, body)
		}
		plugins.Add(1)
		return nil, true, nil
	}), map[string]string{"локальный статус": "fixture.status", "громче": "fixture.status"})
	ctx := context.Background()
	if _, err := c.Ask(ctx, "расскажи историю"); err == nil || !strings.Contains(err.Error(), "alice request") || chats.Load() != 0 {
		t.Fatalf("default route did not stay on Original Alice: %v %d", err, chats.Load())
	}
	c.SetAssistantPolicy(AssistantPolicy{Mode: CustomAI})
	if _, err := c.Ask(ctx, "Алиса, громче, пожалуйста"); err != nil || audio.vol != 20 {
		t.Fatalf("local volume: %d %v", audio.vol, err)
	}
	if _, err := c.Ask(ctx, "локальный статус"); err != nil || chats.Load() != 0 || plugins.Load() != 1 {
		t.Fatalf("plugin routing: %v %d %d", err, chats.Load(), plugins.Load())
	}
	if response, err := c.Ask(ctx, "объясни, когда звук становится громче"); err != nil || response != "answered" || chats.Load() != 1 || audio.vol != 20 {
		t.Fatalf("AI route: %q %v %d %d", response, err, chats.Load(), audio.vol)
	}
	c.SetAssistantPolicy(AssistantPolicy{Mode: Hybrid, Profile: "missing"})
	if _, err := c.Ask(ctx, "запрос"); err == nil || strings.Contains(err.Error(), "alice request") || chats.Load() != 1 {
		t.Fatalf("profile failure must remain local: %v %d", err, chats.Load())
	}
	c.SetAssistantPolicy(AssistantPolicy{Mode: Hybrid, Profile: "missing", FallbackAlice: true})
	if _, err := c.Ask(ctx, "явный fallback"); err == nil || !strings.Contains(err.Error(), "alice request") || chats.Load() != 1 {
		t.Fatalf("explicit fallback: %v %d", err, chats.Load())
	}
	c.SetAssistantPolicy(AssistantPolicy{Mode: LocalCommands})
	if _, err := c.Ask(ctx, "не команда"); !errors.Is(err, ErrLocalCommandUnknown) {
		t.Fatalf("local-only route: %v", err)
	}
	c.SetAssistantPolicy(AssistantPolicy{Mode: CustomAI})
	upstream.Close()
	if _, err := c.Ask(ctx, "сервер недоступен"); err == nil || strings.Contains(err.Error(), "alice request") {
		t.Fatalf("network error triggered unapproved fallback: %v", err)
	}
}

func TestAssistantCoordinatorCancellation(t *testing.T) {
	started := make(chan struct{}, 3)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/capabilities" {
			started <- struct{}{}
			<-r.Context().Done()
		}
	}))
	defer upstream.Close()
	gateway, err := aigateway.New(aigateway.Config{BaseURL: upstream.URL, DeviceID: "device", Token: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	c := NewCoordinator(nil, nil, nil, nil, discardLoggerForTest())
	defer c.Close()
	c.ConfigureAssistant(gateway, nil, nil)
	c.SetAssistantPolicy(AssistantPolicy{Mode: CustomAI, Timeout: 100 * time.Millisecond})
	if _, err := c.Ask(context.Background(), "проверка таймаута"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline: %v", err)
	}

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout request never started")
	}
	c.SetAssistantPolicy(AssistantPolicy{Mode: CustomAI, Timeout: 3 * time.Second})
	result := make(chan error, 1)
	go func() { _, err := c.Ask(context.Background(), "проверка отмены"); result <- err }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("request never started")
	}
	c.SetMicMuted(true)
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("mute cancellation: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("request did not stop")
	}
}
