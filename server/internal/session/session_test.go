package session

import (
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"openquasar/pkg/wire"
	"openquasar/server/internal/commands"
	"openquasar/server/internal/config"
	"openquasar/server/internal/metrics"
	"openquasar/server/internal/registry"
	"openquasar/server/internal/storage"
)

type sessionPublisher func(string, string, any) (int64, error)

func (fn sessionPublisher) Publish(kind, id string, data any) (int64, error) {
	return fn(kind, id, data)
}

func TestWelcomePrecedesCommandsOnPublishedSession(t *testing.T) {
	cfg := config.Default()
	cfg.Auth.Devices["fixture-device"] = "fixture-token"
	store, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	met := metrics.New()
	var reg *registry.Registry
	publisher := sessionPublisher(func(kind, id string, _ any) (int64, error) {
		if kind == "device.online" {
			sender, ok := reg.Sender(id)
			if !ok {
				t.Error("published session is not available to command callers")
			} else {
				return 0, sender.Send(wire.StateRequest("from-online-event"))
			}
		}
		return 0, nil
	})
	reg, err = registry.New(cfg, store, publisher, met)
	if err != nil {
		t.Fatal(err)
	}
	router := commands.New(store, publisher, met, 32)
	finished := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		conn, err := Upgrade(w, r)
		if err != nil {
			t.Error(err)
			return
		}
		hello := wire.Hello(wire.ProtocolVersion, wire.DeviceInfo{ID: "fixture-device"}, "fixture-token")
		Handle(conn, hello, cfg, reg, router, met, log.New(io.Discard, "", 0), r.RemoteAddr, nil, true)
	}))
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = conn.Close()
		<-finished
	}()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for _, want := range []string{"welcome", "initial state", "event command"} {
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		envelope, err := wire.Decode(data)
		if err != nil {
			t.Fatal(err)
		}
		switch want {
		case "welcome":
			if envelope.Type != wire.TypeServerWelcome {
				t.Fatalf("first frame is %q, want server.welcome", envelope.Type)
			}
		case "initial state":
			if !strings.HasPrefix(envelope.RequestID, "state-sync-") {
				t.Fatalf("second frame ID is %q", envelope.RequestID)
			}
		case "event command":
			if envelope.RequestID != "from-online-event" {
				t.Fatalf("third frame ID is %q", envelope.RequestID)
			}
		}
	}
}
