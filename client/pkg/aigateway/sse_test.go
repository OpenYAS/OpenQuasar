package aigateway

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestDecodeSSEFragmentedAndMultiline(t *testing.T) {
	stream := ": heartbeat\r\n\r\nevent: chunk\r\ndata: {\r\ndata: \"delta\":\"Привет\"}\r\n\r\n" +
		"event: chunk\ndata: {\"delta\":\" мир\"}\n\nevent: done\ndata: {\"done\":true,\"request_id\":\"req1\"}\n\n"
	var text strings.Builder
	done, err := decodeSSE(context.Background(), iotest.OneByteReader(strings.NewReader(stream)), func(delta string) error {
		_, err := io.WriteString(&text, delta)
		return err
	})
	if err != nil || done.RequestID != "req1" || text.String() != "Привет мир" {
		t.Fatalf("unexpected stream: %q %+v %v", text.String(), done, err)
	}
}

func TestDecodeSSEFailures(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		want         error
	}{
		{"missing done", "event: chunk\ndata: {\"delta\":\"hello\"}\n\n", ErrTruncatedStream},
		{"incomplete done", "event: done\ndata: {\"done\":true}\n", ErrTruncatedStream},
		{"invalid done", "event: done\ndata: {\"done\":false}\n\n", ErrInvalidResponse},
		{"error", "event: error\ndata: {\"error\":\"private upstream message\"}\n\n", ErrStreamFailed},
		{"oversize", "event: chunk\ndata: " + strings.Repeat("x", maxEvent) + "\n\n", ErrStreamLimit},
		{"invalid UTF8", "event: chunk\ndata: {\"delta\":\"\xff\"}\n\n", ErrInvalidResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeSSE(context.Background(), strings.NewReader(tc.source), nil); !errors.Is(err, tc.want) {
				t.Fatalf("got %v want %v", err, tc.want)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := decodeSSE(ctx, strings.NewReader(""), nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	stop := errors.New("consumer stopped")
	if _, err := decodeSSE(context.Background(), strings.NewReader("event: chunk\ndata: {\"delta\":\"hello\"}\n\n"), func(string) error { return stop }); !errors.Is(err, stop) {
		t.Fatal(err)
	}
}
