package aigateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"
	"unicode/utf8"
)

const (
	maxEvent  = 64 << 10
	maxStream = 2 << 20
)

type Done struct {
	FinishReason string `json:"finish_reason"`
	RequestID    string `json:"request_id"`
}

// Stream synchronously delivers text deltas. The callback can stop consuming
// by returning an error and should respect the caller's cancellation.
func (c *Client) Stream(ctx context.Context, input Request, emit func(string) error) (Done, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	response, err := c.request(ctx, http.MethodPost, "/ai/chat/stream", input, "text/event-stream", true)
	if err != nil {
		return Done{}, err
	}
	defer response.Body.Close()
	if media, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type")); media != "text/event-stream" {
		return Done{}, ErrInvalidResponse
	}
	return decodeSSE(ctx, response.Body, emit)
}

func decodeSSE(ctx context.Context, source io.Reader, emit func(string) error) (Done, error) {
	// Also cap comments and unknown fields, which do not enter the event buffer.
	reader := &io.LimitedReader{R: source, N: maxStream + 1}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), maxEvent+1)
	var data bytes.Buffer
	var event string
	eventBytes := 0
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return Done{}, err
		}
		line := scanner.Text()
		if line == "" {
			if data.Len() != 0 {
				raw := data.Bytes()
				if !utf8.Valid(raw) {
					return Done{}, ErrInvalidResponse
				}
				switch event {
				case "chunk":
					var payload struct {
						Delta string `json:"delta"`
					}
					if json.Unmarshal(raw, &payload) != nil {
						return Done{}, ErrInvalidResponse
					}
					if emit != nil && payload.Delta != "" {
						if err := emit(payload.Delta); err != nil {
							return Done{}, err
						}
					}
				case "done":
					var payload struct {
						Done
						Finished bool `json:"done"`
					}
					if json.Unmarshal(raw, &payload) != nil || !payload.Finished {
						return Done{}, ErrInvalidResponse
					}
					return payload.Done, nil
				case "error":
					return Done{}, ErrStreamFailed
				}
			}
			event = ""
			eventBytes = 0
			data.Reset()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		eventBytes += len(line) + 1
		if eventBytes > maxEvent {
			return Done{}, ErrStreamLimit
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			event = value
		case "data":
			data.WriteString(value)
			data.WriteByte('\n')
		}
	}
	if err := ctx.Err(); err != nil {
		return Done{}, err
	}
	if reader.N == 0 || scanner.Err() == bufio.ErrTooLong {
		return Done{}, ErrStreamLimit
	}
	if err := scanner.Err(); err != nil {
		return Done{}, err
	}
	return Done{}, ErrTruncatedStream
}
