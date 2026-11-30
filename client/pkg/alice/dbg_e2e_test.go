package alice

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"openquasar/compatibility/uniproxy"
)

func TestOpusTTSPlayback_WebSocketDrop(t *testing.T) {
	frames := buildOpusStream(1, 3)
	drop := make(chan struct{})
	var connections atomicInt64ForTest
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := wsUp.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		if connections.Add(1) != 1 {
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
		event := alicePBBytes(1, append(alicePBString(2, "dropped"), alicePBVarint(4, 1)...))
		event = append(event, alicePBBytes(14, alicePBString(1, "audio/opus"))...)
		_ = conn.WriteMessage(websocket.BinaryMessage, uniproxy.EncodeControlFrame(alicePBBytes(1, event)))
		for _, page := range frames {
			_ = conn.WriteMessage(websocket.BinaryMessage, uniproxy.EncodeAudioFrame(1, page))
		}
		<-drop
	}))
	defer s.Close()
	dropped := false
	defer func() {
		if !dropped {
			close(drop)
		}
	}()

	uc := uniproxy.NewClient(uniproxy.Config{
		URL: "ws" + strings.TrimPrefix(s.URL, "http"), Logger: discardLoggerForTest(),
	})
	stream := newFakeVoiceStream()
	started := make(chan struct{})
	stream.playReaderStreamFunc = func(_ context.Context, r io.Reader, _ string) error {
		if _, err := io.ReadFull(r, make([]byte, 2)); err != nil {
			return err
		}
		close(started)
		_, err := io.Copy(io.Discard, r)
		return err
	}
	c := NewCoordinator(uc, nil, stream, nil, discardLoggerForTest())
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	uc.Start(ctx)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("stream did not start")
	}

	c.mu.Lock()
	result := c.ttsResults[ttsKey{"dropped", 1}]
	c.mu.Unlock()
	close(drop)
	dropped = true
	select {
	case <-result.done:
		if !errors.Is(result.err, uniproxy.ErrDisconnected) {
			t.Fatalf("playback after WS drop = %v", result.err)
		}
	case <-ctx.Done():
		t.Fatal("WS drop did not cancel playback")
	}
}
