package session

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"openquasar/client/pkg/clientconf"
	"openquasar/client/pkg/device"
	"openquasar/pkg/wire"
)

type linkedDevice struct{ links chan linkedContext }
type linkedContext struct {
	link device.Link
	ctx  context.Context
}

func (*linkedDevice) Capabilities() map[string]bool {
	return map[string]bool{wire.CapDeviceState: true}
}
func (*linkedDevice) State() *wire.DeviceState { return &wire.DeviceState{} }
func (*linkedDevice) HandleCommand(context.Context, string, json.RawMessage) (json.RawMessage, bool, *device.CommandError) {
	return nil, false, nil
}
func (d *linkedDevice) OnLink(ctx context.Context, link device.Link) {
	d.links <- linkedContext{link, ctx}
}
func (*linkedDevice) OnUnlink() {}

func TestReconnectExpiresOldLink(t *testing.T) {
	events := make(chan *wire.Envelope, 16)
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		if _, _, err = conn.ReadMessage(); err != nil {
			return
		}
		welcome, _ := wire.Welcome("test", "test", 1).Encode()
		if err = conn.WriteMessage(websocket.TextMessage, welcome); err != nil {
			return
		}
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			env, err := wire.Decode(data)
			if err != nil {
				return
			}
			select {
			case events <- env:
			default:
			}
		}
	}))
	defer server.Close()
	cfg := clientconf.Default()
	cfg.ServerURL = "ws" + strings.TrimPrefix(server.URL, "http")
	cfg.DeviceID, cfg.Token = "test", "local-device-token"
	cfg.Reconnect.MinBackoffSec, cfg.Reconnect.MaxBackoffSec = .01, .01
	d := &linkedDevice{links: make(chan linkedContext, 4)}
	s := New(cfg, d, log.New(io.Discard, "", 0))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("Run did not stop")
		}
	})
	getLink := func() linkedContext {
		t.Helper()
		select {
		case l := <-d.links:
			return l
		case <-time.After(3 * time.Second):
			t.Fatal("no link")
			return linkedContext{}
		}
	}
	first := getLink()
	caps := s.ServerCapabilities()
	if len(caps) == 0 || caps[0] != "commands" {
		t.Fatalf("capabilities after welcome: %v", caps)
	}
	caps[0] = "modified"
	if s.ServerCapabilities()[0] != "commands" {
		t.Fatal("capabilities snapshot aliases session state")
	}
	first.link.Drop("reconnect test")
	second := getLink()
	select {
	case <-first.ctx.Done():
	default:
		t.Fatal("old connection context remains live")
	}
	if err := first.link.SendEvent("stale", json.RawMessage(`{}`)); err == nil {
		t.Fatal("stale link wrote into reconnected session")
	}
	first.link.Drop("must not close replacement")
	if err := second.link.SendEvent("fresh", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("replacement link: %v", err)
	}
	deadline := time.After(2 * time.Second)
	for {
		select {
		case env := <-events:
			if env.EventType == "stale" {
				t.Fatal("stale event delivered")
			}
			if env.EventType == "fresh" {
				return
			}
		case <-deadline:
			t.Fatal("fresh event not delivered")
		}
	}
}

func TestWriteQueueHonorsCancellation(t *testing.T) {
	s := New(clientconf.Default(), nil, nil)
	conn := &websocket.Conn{}
	s.conn = conn
	s.wmu <- struct{}{}
	defer func() { <-s.wmu }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := s.writeTo(ctx, conn, wire.Heartbeat()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("write waiting for writer returned %v", err)
	}
}

func TestRunRejectsInvalidConfig(t *testing.T) {
	cfg := clientconf.Default()
	cfg.DeviceID, cfg.Token = "test", "test"
	cfg.HelloTimeoutSec = 0
	s := New(cfg, nil, nil)
	if err := s.Run(context.Background()); err == nil {
		t.Fatal("invalid config accepted")
	}
	if s.State() != StateDisconnected {
		t.Fatal("session not disconnected")
	}
}
