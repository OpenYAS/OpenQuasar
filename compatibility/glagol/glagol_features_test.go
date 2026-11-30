package glagol

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

func TestMDNSServiceInfoAndPacket(t *testing.T) {
	info := DefaultMDNSInfo("LG12345678", "0.369.1.50")
	entries := info.TXTEntries()

	foundDevice := false
	foundPlatform := false
	for _, e := range entries {
		if strings.HasPrefix(e, "deviceId=LG12345678") {
			foundDevice = true
		}
		if strings.HasPrefix(e, "platform=yandexmicro") {
			foundPlatform = true
		}
	}
	if !foundDevice || !foundPlatform {
		t.Errorf("TXT entries missing required metadata: %v", entries)
	}

	adv := NewAdvertiser(info)
	packet := adv.buildAnnouncementPacket()
	if len(packet) < 20 {
		t.Fatalf("packet too short: %d", len(packet))
	}
	if !bytes.Contains(packet, []byte("_yandexio")) {
		t.Errorf("packet missing _yandexio service name")
	}
}

func TestClientReadOnlyOperations(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}

	// Mock Glagol server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade error: %v", err)
			return
		}
		defer conn.Close()

		for {
			var req struct {
				ID      string  `json:"id"`
				Payload Command `json:"payload"`
			}
			if err := conn.ReadJSON(&req); err != nil {
				return
			}
			switch req.Payload.Command {
			case "softwareVersion":
				conn.WriteJSON(map[string]any{
					"id":              req.ID,
					"status":          "ok",
					"softwareVersion": "0.369.1.50",
				})
			case "ping":
				vol := 0.5
				conn.WriteJSON(map[string]any{
					"id":     req.ID,
					"status": "ok",
					"state": map[string]any{
						"volume": vol,
					},
				})
			}
		}
	}))
	defer ts.Close()

	u, _ := url.Parse(ts.URL)
	port, _ := strconv.Atoi(u.Port())

	client := New(Device{
		Host:  u.Hostname(),
		Port:  port,
		Token: "test-token",
	}, nil)

	// Inject active connection
	dialer := websocket.Dialer{}
	wsConn, _, err := dialer.Dial("ws://"+u.Host, nil)
	if err != nil {
		t.Fatalf("dial error: %v", err)
	}
	defer wsConn.Close()

	client.conn = wsConn

	// Start reader goroutine
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() {
		for {
			var r reply
			if err := wsConn.ReadJSON(&r); err != nil {
				return
			}
			client.mu.Lock()
			if ch := client.pending[r.matchID()]; ch != nil {
				ch <- r
			}
			client.mu.Unlock()
		}
	}()

	// 1. Test SoftwareVersion
	ver, err := client.SoftwareVersion(ctx)
	if err != nil {
		t.Fatalf("SoftwareVersion error: %v", err)
	}
	if ver != "0.369.1.50" {
		t.Errorf("expected version 0.369.1.50, got %s", ver)
	}

	// 2. Test Ping
	st, err := client.Ping(ctx)
	if err != nil {
		t.Fatalf("Ping error: %v", err)
	}
	if st == nil || st.Volume == nil || *st.Volume != 0.5 {
		t.Errorf("expected state volume 0.5, got %v", st)
	}

	// 3. Test Capabilities
	caps, err := client.Capabilities(ctx)
	if err != nil {
		t.Fatalf("Capabilities error: %v", err)
	}
	if !caps["glagol.software_version"] || !caps["glagol.ping"] {
		t.Errorf("missing capabilities in: %v", caps)
	}
}
