package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"openquasar/client/pkg/aigateway"
)

func TestDeviceAIAdapterAgainstGateway(t *testing.T) {
	server, _, _ := setupAITestStack(t)
	ctx := context.Background()
	c, err := aigateway.New(aigateway.Config{BaseURL: server.URL, DeviceID: "station-lite-01", Token: "device-token-123"})
	if err != nil {
		t.Fatal(err)
	}
	caps, err := c.CheckAvailable(ctx)
	if err != nil || !caps.AI.Streaming || caps.AI.DefaultProfile != "fast" {
		t.Fatalf("capabilities: %+v, %v", caps, err)
	}
	profiles, err := c.Profiles(ctx)
	if err != nil || len(profiles) == 0 {
		t.Fatalf("profiles: %v %v", profiles, err)
	}
	profile, err := c.Profile(ctx, "fast")
	if err != nil || profile.ID != "fast" {
		t.Fatalf("profile: %+v, %v", profile, err)
	}
	discover, err := http.NewRequest(http.MethodGet, server.URL+"/api/v1/ai/profiles/fast", nil)
	if err != nil {
		t.Fatal(err)
	}
	discover.Header.Set("Authorization", "Bearer device-token-123")
	discover.Header.Set("X-Device-ID", "station-lite-01")
	raw, err := server.Client().Do(discover)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(raw.Body)
	raw.Body.Close()
	if err != nil || raw.StatusCode != 200 || strings.Contains(string(body), "system_prompt") {
		t.Fatalf("device profile must be public metadata: %v %v", raw.StatusCode, err)
	}
	req := aigateway.Request{ProfileID: "fast", SessionID: aigateway.NewSessionID(), Messages: []aigateway.Message{{Role: "user", Content: "fixture"}}}
	response, err := c.Chat(ctx, req)
	if err != nil || response.Content == "" {
		t.Fatalf("chat: %+v %v", response, err)
	}
	var got strings.Builder
	done, err := c.Stream(ctx, req, func(delta string) error { _, e := got.WriteString(delta); return e })
	if err != nil || done.RequestID == "" || got.String() != "Ответ ИИ-шлюза" {
		t.Fatalf("stream: %q %+v %v", got.String(), done, err)
	}
	sessions, err := c.Sessions(ctx)
	if err != nil || len(sessions) != 1 || sessions[0].ID != req.SessionID {
		t.Fatalf("sessions: %+v %v", sessions, err)
	}
	if err := c.DeleteSession(ctx, req.SessionID); err != nil {
		t.Fatal(err)
	}
	req.ProfileID = "missing"
	if _, err := c.Chat(ctx, req); err == nil {
		t.Fatal("unknown profile succeeded")
	}

	bad, err := aigateway.New(aigateway.Config{BaseURL: server.URL, DeviceID: "station-lite-01", Token: "wrong"})
	if err != nil {
		t.Fatal(err)
	}
	var status *aigateway.HTTPError
	if _, err := bad.Profiles(ctx); !errors.As(err, &status) || status.Status != http.StatusUnauthorized {
		t.Fatalf("unauthorized profile call: %v", err)
	}
}
