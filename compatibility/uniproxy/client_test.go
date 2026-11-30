package uniproxy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

func TestUniProxyClient_FullSession(t *testing.T) {
	var receivedSync atomic.Bool
	var receivedQuery atomic.Value
	receivedQuery.Store("")

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade error: %v", err)
			return
		}
		defer conn.Close()

		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if mt == websocket.TextMessage {
				var env EventEnvelope
				if err := json.Unmarshal(data, &env); err == nil {
					if env.Event.Header.Name == "TextInput" || env.Event.Header.Namespace == "Vins" {
						receivedQuery.Store("какая погода")
						replyDirective := Directive{
							Header: Header{
								Namespace:    "TTS",
								Name:         "Speak",
								RefMessageID: env.Event.Header.MessageID,
							},
							Payload: json.RawMessage(`{"text":"Погода отличная, 20 градусов","streamId":101}`),
						}
						replyEnvelope := ServerMessageEnvelope{
							Directive: &replyDirective,
						}
						replyBytes, _ := json.Marshal(replyEnvelope)
						ctrlFrame := EncodeControlFrame(replyBytes)
						conn.WriteMessage(websocket.BinaryMessage, ctrlFrame)

						audioChunk := []byte{0xDE, 0xAD, 0xBE, 0xEF}
						audioFrame := EncodeAudioFrame(101, audioChunk)
						conn.WriteMessage(websocket.BinaryMessage, audioFrame)
						continue
					}
				}
			}
			if mt != websocket.BinaryMessage {
				continue
			}

			frame, err := DecodeFrame(data)
			if err != nil {
				continue
			}

			if frame.IsControl {
				if frame.Payload[0] == '{' {
					var env EventEnvelope
					if err := json.Unmarshal(frame.Payload, &env); err == nil {
						switch env.Event.Header.Name {
						case "SynchronizeState":
							receivedSync.Store(true)
						case "TextInput":
							receivedQuery.Store("какая погода")
						}
					}
				} else {
					// Protobuf
					fields, _ := ParseProtoFields(frame.Payload)
					for _, f := range fields {
						if f.Num == 1 && f.Wire == 2 { // Event
							evFields, _ := ParseProtoFields(f.Value)
							var msgID string
							for _, ef := range evFields {
								if ef.Num == 1 && ef.Wire == 2 { // Header
									hf, _ := ParseProtoFields(ef.Value)
									for _, h := range hf {
										if h.Num == 1 {
											msgID = string(h.Value)
										}
									}
								}
								if ef.Num == 5 && ef.Wire == 2 { // SynchronizeStateRequest
									receivedSync.Store(true)
								}
								if ef.Num == 2 && ef.Wire == 2 { // TextInput
									receivedQuery.Store("какая погода")

									replyDirective := Directive{
										Header: Header{
											Namespace:    "TTS",
											Name:         "Speak",
											RefMessageID: msgID,
										},
										Payload: json.RawMessage(`{"text":"Погода отличная, 20 градусов","streamId":101}`),
									}
									replyEnvelope := ServerMessageEnvelope{
										Directive: &replyDirective,
									}
									replyBytes, _ := json.Marshal(replyEnvelope)
									ctrlFrame := EncodeControlFrame(replyBytes)
									conn.WriteMessage(websocket.BinaryMessage, ctrlFrame)

									audioChunk := []byte{0xDE, 0xAD, 0xBE, 0xEF}
									audioFrame := EncodeAudioFrame(101, audioChunk)
									conn.WriteMessage(websocket.BinaryMessage, audioFrame)
								}
							}
						}
					}
				}
			}
		}
	}))
	defer s.Close()

	wsURL := "ws" + strings.TrimPrefix(s.URL, "http")

	cfg := Config{
		URL:      wsURL,
		Token:    "test-oauth",
		DeviceID: "dev-01",
	}

	client := NewClient(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect error: %v", err)
	}
	defer client.Close()

	// Запускаем чтение
	go client.readLoop(ctx)

	// Даём время на SynchronizeState
	for !receivedSync.Load() && ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	if !receivedSync.Load() {
		t.Errorf("expected SynchronizeState to be received")
	}

	// Отправляем TextInput
	resp, err := client.SendTextInput(ctx, "какая погода")
	if err != nil {
		t.Fatalf("SendTextInput error: %v", err)
	}

	if receivedQuery.Load() != "какая погода" {
		t.Errorf("expected received query 'какая погода', got %q", receivedQuery.Load())
	}

	if resp.Text != "Погода отличная, 20 градусов" {
		t.Errorf("unexpected Alice text: %q", resp.Text)
	}
	if resp.StreamID != 101 || !resp.HasAudio {
		t.Errorf("expected StreamID 101 and HasAudio=true")
	}
}

func TestPendingAcksCleanup(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()

		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if mt == websocket.TextMessage {
				var raw map[string]any
				if err := json.Unmarshal(data, &raw); err == nil {
					if ev, ok := raw["event"].(map[string]any); ok {
						if hdr, ok := ev["header"].(map[string]any); ok {
							msgID, _ := hdr["messageId"].(string)
							// Для первого запроса отправляем InputStartAck
							ackEnv := ServerMessageEnvelope{
								Directive: &Directive{
									Header: Header{
										Name:         "InputStartAck",
										RefMessageID: msgID,
									},
								},
							}
							ackBytes, _ := json.Marshal(ackEnv)
							conn.WriteMessage(websocket.TextMessage, ackBytes)
						}
					}
				}
			}
		}
	}))
	defer s.Close()

	wsURL := "ws" + strings.TrimPrefix(s.URL, "http")
	client := NewClient(Config{URL: wsURL, Token: "t", DeviceID: "d"})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect error: %v", err)
	}
	defer client.Close()
	go client.readLoop(ctx)

	// Вызов StartVoiceSession (получит InputStartAck)
	_, _, respCh, err := client.StartVoiceSession(ctx, 10, false)
	if err != nil {
		t.Fatalf("StartVoiceSession: %v", err)
	}

	client.mu.RLock()
	acksCount := len(client.pendingAcks)
	reqsCount := len(client.pendingRequests)
	client.mu.RUnlock()

	if acksCount != 0 {
		t.Errorf("pendingAcks leaked after success: %d", acksCount)
	}
	if reqsCount != 1 {
		t.Errorf("pendingRequests should still have 1 entry waiting for response: %d", reqsCount)
	}
	_ = respCh
}

func TestUniProxyClient_UserAgentAndGenericDefaults(t *testing.T) {
	emptyClient := NewClient(Config{})
	if emptyClient.cfg.Platform != "generic" || emptyClient.cfg.Model != "generic" {
		t.Fatalf("expected generic defaults without Station Lite hardcode, got platform=%q model=%q",
			emptyClient.cfg.Platform, emptyClient.cfg.Model)
	}

	var gotUA, gotModel, gotPlat string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		gotModel = r.Header.Get("X-UPRX-DEVICE-MODEL")
		gotPlat = r.Header.Get("X-UPRX-PLATFORM")
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		<-r.Context().Done()
	}))
	defer s.Close()

	wsURL := "ws" + strings.TrimPrefix(s.URL, "http")
	c := NewClient(Config{
		URL:      wsURL,
		Platform: "orion",
		Model:    "station-3",
		Firmware: "3.21.0",
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := c.Connect(ctx); err != nil {
		t.Fatalf("Connect error: %v", err)
	}
	_ = c.Close()

	if gotUA != "yandex-station-3/3.21.0 (orion)" || gotModel != "station-3" || gotPlat != "orion" {
		t.Fatalf("unexpected UniProxy headers: UA=%q model=%q platform=%q", gotUA, gotModel, gotPlat)
	}
}
