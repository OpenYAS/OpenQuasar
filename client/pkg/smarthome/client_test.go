package smarthome

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClient_VoiceRoutingAuthAndSecurityRefusal(t *testing.T) {
	var sawDeviceID, sawAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawDeviceID = r.Header.Get("X-Device-ID")
		sawAuth = r.Header.Get("Authorization")
		var in struct {
			Text string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.Text == "выключи свет на кухне" {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if in.Text == "открой замок входной двери" {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": "управление замками запрещено",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"handled":   true,
			"reply":     "Включаю Свет на кухне",
			"entity_id": "light.kitchen",
		})
	}))
	defer srv.Close()

	cl := NewClient(srv.URL+"/api/v1/ws", "station-1", "dev-secret-tok")
	cl.SetHTTPClient(srv.Client())

	// Non-smarthome phrase does not hit server.
	if reply, handled, err := cl.HandleVoiceQuery(context.Background(), "какая погода"); handled || err != nil || reply != "" || sawDeviceID != "" {
		t.Fatalf("expected non-smarthome phrase ignored without HTTP call, got reply=%q handled=%v err=%v", reply, handled, err)
	}

	reply, handled, err := cl.HandleVoiceQuery(context.Background(), "включи свет на кухне")
	if err != nil || !handled || reply != "Включаю Свет на кухне" {
		t.Fatalf("unexpected smarthome reply: %q handled=%v err=%v", reply, handled, err)
	}
	if sawDeviceID != "station-1" || sawAuth != "Bearer dev-secret-tok" {
		t.Fatalf("missing device auth headers: id=%q auth=%q", sawDeviceID, sawAuth)
	}

	// Explicit security denial surfaced cleanly to user without error crash.
	reply, handled, err = cl.HandleVoiceQuery(context.Background(), "открой замок входной двери")
	if err != nil || !handled || reply != "управление замками запрещено" {
		t.Fatalf("expected security refusal string, got %q handled=%v err=%v", reply, handled, err)
	}
	reply, handled, err = cl.HandleVoiceQuery(context.Background(), "выключи свет на кухне")
	if err != nil || !handled || reply != "Достигнут лимит запросов к умному дому. Попробуйте позже." {
		t.Fatalf("expected the quota refusal to stay in Smart Home, got %q handled=%v err=%v", reply, handled, err)
	}
}
