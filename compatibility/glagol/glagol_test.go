package glagol

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type envelope struct {
	Token   string  `json:"conversationToken"`
	ID      string  `json:"id"`
	Sent    int64   `json:"sentTime"`
	Payload Command `json:"payload"`
}

func mock(t *testing.T, reject, drop bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	count := &atomic.Int32{}
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up := websocket.Upgrader{}
		c, e := up.Upgrade(w, r, nil)
		if e != nil {
			return
		}
		defer c.Close()
		n := count.Add(1)
		for {
			var q envelope
			if e = c.ReadJSON(&q); e != nil {
				return
			}
			if q.Token != "authorized-test-token" || q.ID == "" || q.Sent == 0 {
				t.Error("invalid authenticated envelope")
				return
			}
			if drop && n == 1 {
				return
			}
			status := "SUCCESS"
			if reject {
				status = "ERROR"
			}
			c.WriteJSON(map[string]any{"requestId": q.ID, "status": status, "state": map[string]any{"volume": .3}})
		}
	}))
	t.Cleanup(s.Close)
	return s, count
}

func testClient(t *testing.T, s *httptest.Server, trust bool) *Client {
	t.Helper()
	u, _ := url.Parse(s.URL)
	host, port, _ := net.SplitHostPort(u.Host)
	n, _ := strconv.Atoi(port)
	roots := x509.NewCertPool()
	if trust {
		roots.AddCert(s.Certificate())
	}
	t.Setenv("TEST_GLAGOL_TOKEN", "authorized-test-token")
	return New(Device{Host: host, Port: n, TokenEnv: "TEST_GLAGOL_TOKEN"},
		&tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12})
}

func TestAuthenticatedCommandAndReconnect(t *testing.T) {
	s, count := mock(t, false, true)
	c := testClient(t, s, true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	connected := make(chan bool, 8)
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx, func(ok bool, _ string) { connected <- ok }) }()
	defer func() {
		cancel()
		c.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("shutdown stuck")
		}
	}()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case ok := <-connected:
			if ok {
				goto ready
			}
		case <-timer.C:
			t.Fatal("did not reconnect")
		}
	}
ready:
	if count.Load() < 2 {
		t.Fatal("no reconnect")
	}
	probe, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	if e := c.Command(probe, Command{Command: "ping"}); e != nil {
		t.Fatal(e)
	}
}

func TestUntrustedTLSRejected(t *testing.T) {
	s, _ := mock(t, false, false)
	c := testClient(t, s, false)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if e := c.session(ctx, func(bool, string) { t.Error("untrusted endpoint connected") }); e == nil {
		t.Fatal("untrusted cert accepted")
	}
}

func TestWrongTLSHostnameRejected(t *testing.T) {
	s, _ := mock(t, false, false)
	c := testClient(t, s, true)
	c.Device.ServerName = "wrong-host.example"
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if e := c.session(ctx, func(bool, string) { t.Error("wrong hostname connected") }); e == nil {
		t.Fatal("hostname mismatch accepted")
	}
}

func TestRejectedTokenNeverConnected(t *testing.T) {
	s, _ := mock(t, true, false)
	c := testClient(t, s, true)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if e := c.session(ctx, func(bool, string) { t.Error("rejected token considered connected") }); e == nil {
		t.Fatal("rejection ignored")
	}
}

func TestMissingAckTimesOut(t *testing.T) {
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, e := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if e != nil {
			return
		}
		defer c.Close()
		for {
			_, b, e := c.ReadMessage()
			if e != nil {
				return
			}
			var q map[string]any
			json.Unmarshal(b, &q)
			c.WriteJSON(map[string]any{"requestId": "wrong-request", "status": "SUCCESS"})
		}
	}))
	defer s.Close()
	c := testClient(t, s, true)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if e := c.session(ctx, func(bool, string) { t.Error("uncorrelated response accepted") }); e == nil {
		t.Fatal("missing ack succeeded")
	}
}
