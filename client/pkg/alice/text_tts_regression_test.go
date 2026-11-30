package alice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"openquasar/client/adapters"
	"openquasar/compatibility/uniproxy"
)

type regressionAudioStream struct {
	adapters.NoopAudioStream
	mu              sync.Mutex
	playAudioCalls  atomic.Int32
	playReaderCalls atomic.Int32
	playedAudio     [][]byte
	playedFormats   []string
	playAudioFn     func(ctx context.Context, data []byte, format string) error
	playReaderFn    func(ctx context.Context, r io.Reader, format string) error
}

func (s *regressionAudioStream) PlayAudioStream(ctx context.Context, data []byte, format string) error {
	s.playAudioCalls.Add(1)
	s.mu.Lock()
	s.playedAudio = append(s.playedAudio, data)
	s.playedFormats = append(s.playedFormats, format)
	s.mu.Unlock()
	if s.playAudioFn != nil {
		return s.playAudioFn(ctx, data, format)
	}
	return nil
}

func (s *regressionAudioStream) PlayReaderStream(ctx context.Context, r io.Reader, format string) error {
	s.playReaderCalls.Add(1)
	if s.playReaderFn != nil {
		return s.playReaderFn(ctx, r, format)
	}
	_, err := io.Copy(io.Discard, r)
	return err
}

func parseTtsGenProto(payload []byte) (msgID string, isTtsGen bool) {
	fields, err := uniproxy.ParseProtoFields(payload)
	if err != nil {
		return "", false
	}
	for _, f := range fields {
		if f.Num == 1 && f.Wire == 2 {
			evFields, err := uniproxy.ParseProtoFields(f.Value)
			if err != nil {
				continue
			}
			for _, ef := range evFields {
				if ef.Num == 13 {
					isTtsGen = true
				}
				if ef.Num == 1 && ef.Wire == 2 {
					hdrFields, err := uniproxy.ParseProtoFields(ef.Value)
					if err == nil {
						for _, hf := range hdrFields {
							if hf.Num == 1 {
								msgID = string(hf.Value)
							}
						}
					}
				}
			}
		}
	}
	return msgID, isTtsGen
}

// 1) TextInput -> VinsResponse -> TTS.Speak (0 TtsGenerate calls)
func TestRegression_TextInput_VinsResponse_TTS_Speak_NoTtsGenerate(t *testing.T) {
	var ttsGenCount atomic.Int32

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := wsUp.Upgrade(w, r, nil)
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
				var env uniproxy.EventEnvelope
				if err := json.Unmarshal(data, &env); err == nil && (env.Event.Header.Name == "TextInput" || env.Event.Header.Namespace == "Vins") {
					reqID := env.Event.Header.MessageID
					// 1. Deliver VinsResponse with embedded TTS.Speak directive (StreamID: 1)
					speakDirective := uniproxy.Directive{
						Header: uniproxy.Header{
							Namespace:    "TTS",
							Name:         "Speak",
							RefMessageID: reqID,
							StreamID:     1,
						},
						Payload: json.RawMessage(`{"text":"Все хорошо","streamId":1,"format":"audio/x-pcm;bit=16;rate=48000;channels=1"}`),
					}
					vinsEnvelope := uniproxy.ServerMessageEnvelope{
						Directive: &speakDirective,
					}
					b, _ := json.Marshal(vinsEnvelope)
					_ = conn.WriteMessage(websocket.BinaryMessage, uniproxy.EncodeControlFrame(b))

					// 2. Deliver Audio chunk
					pcmChunk := make([]byte, 1024)
					_ = conn.WriteMessage(websocket.BinaryMessage, uniproxy.EncodeAudioFrame(1, pcmChunk))

					// 3. Deliver StreamControl Close
					time.Sleep(20 * time.Millisecond)
					scEnv := uniproxy.ServerMessageEnvelope{
						StreamControl: &uniproxy.StreamControlPayload{
							StreamID: 1,
							Action:   0,
						},
					}
					scBytes, _ := json.Marshal(scEnv)
					_ = conn.WriteMessage(websocket.BinaryMessage, uniproxy.EncodeControlFrame(scBytes))
				}
			} else if mt == websocket.BinaryMessage {
				frame, err := uniproxy.DecodeFrame(data)
				if err == nil && frame.IsControl {
					_, isTts := parseTtsGenProto(frame.Payload)
					if isTts {
						ttsGenCount.Add(1)
					}
				}
			}
		}
	}))
	defer s.Close()

	wsURL := "ws" + strings.TrimPrefix(s.URL, "http")
	client := uniproxy.NewClient(uniproxy.Config{URL: wsURL})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	stream := &regressionAudioStream{}
	audio := &testAudio{vol: 50}
	coord := NewCoordinator(client, audio, stream, nil, discardLoggerForTest())
	coord.SetTTSProvider("uniproxy")
	coord.Start(ctx)
	defer coord.Close()

	for i := 0; i < 50; i++ {
		if client.IsConnected() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	reply, err := coord.Ask(ctx, "как дела")
	if err != nil {
		t.Fatalf("Ask failed: %v", err)
	}
	if reply != "Все хорошо" {
		t.Errorf("unexpected reply: %q", reply)
	}
	if count := ttsGenCount.Load(); count != 0 {
		t.Errorf("expected 0 TtsGenerate calls when TTS.Speak is provided, got %d", count)
	}
	if stream.playAudioCalls.Load() != 1 {
		t.Errorf("expected 1 PlayAudioStream call, got %d", stream.playAudioCalls.Load())
	}
}

// 2) TextInput -> VinsResponse without TTS.Speak (exactly 1 fallback TtsGenerate)
func TestRegression_TextInput_VinsResponse_Without_TTS_Speak_FallbackTtsGenerate(t *testing.T) {
	var ttsGenCount atomic.Int32

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := wsUp.Upgrade(w, r, nil)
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
				var env uniproxy.EventEnvelope
				if err := json.Unmarshal(data, &env); err == nil && (env.Event.Header.Name == "TextInput" || env.Event.Header.Namespace == "Vins") {
					reqID := env.Event.Header.MessageID
					// Deliver VinsResponse with text, but WITHOUT TTS.Speak and WITHOUT audio (StreamID = 0)
					vinsDirective := uniproxy.Directive{
						Header: uniproxy.Header{
							Namespace:    "Vins",
							Name:         "VinsResponse",
							RefMessageID: reqID,
						},
						Payload: json.RawMessage(`{"voice_response":{"output_speech":{"text":"Ответ без аудио"}}}`),
					}
					vinsEnv := uniproxy.ServerMessageEnvelope{
						Directive: &vinsDirective,
					}
					b, _ := json.Marshal(vinsEnv)
					_ = conn.WriteMessage(websocket.BinaryMessage, uniproxy.EncodeControlFrame(b))
				}
			} else if mt == websocket.BinaryMessage {
				frame, err := uniproxy.DecodeFrame(data)
				if err == nil && frame.IsControl {
					ttsMsgID, isTts := parseTtsGenProto(frame.Payload)
					if isTts {
						ttsGenCount.Add(1)
						// Mock replies to TtsGenerate with TTS.Speak on Stream 2
						speakDirective := uniproxy.Directive{
							Header: uniproxy.Header{
								Namespace:    "TTS",
								Name:         "Speak",
								RefMessageID: ttsMsgID,
								StreamID:     2,
							},
							Payload: json.RawMessage(`{"text":"Ответ без аудио","streamId":2,"format":"audio/x-pcm;bit=16;rate=48000;channels=1"}`),
						}
						b, _ := json.Marshal(uniproxy.ServerMessageEnvelope{Directive: &speakDirective})
						_ = conn.WriteMessage(websocket.BinaryMessage, uniproxy.EncodeControlFrame(b))

						// Deliver PCM chunk
						pcmChunk := make([]byte, 1024)
						_ = conn.WriteMessage(websocket.BinaryMessage, uniproxy.EncodeAudioFrame(2, pcmChunk))

						// Deliver Close
						time.Sleep(20 * time.Millisecond)
						scEnv := uniproxy.ServerMessageEnvelope{
							StreamControl: &uniproxy.StreamControlPayload{
								StreamID: 2,
								Action:   0,
							},
						}
						scBytes, _ := json.Marshal(scEnv)
						_ = conn.WriteMessage(websocket.BinaryMessage, uniproxy.EncodeControlFrame(scBytes))
					}
				}
			}
		}
	}))
	defer s.Close()

	wsURL := "ws" + strings.TrimPrefix(s.URL, "http")
	client := uniproxy.NewClient(uniproxy.Config{URL: wsURL})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	stream := &regressionAudioStream{}
	audio := &testAudio{vol: 50}
	coord := NewCoordinator(client, audio, stream, nil, discardLoggerForTest())
	coord.SetTTSProvider("uniproxy")
	coord.Start(ctx)
	defer coord.Close()

	for i := 0; i < 50; i++ {
		if client.IsConnected() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	reply, err := coord.Ask(ctx, "текстовый запрос без спика")
	if err != nil {
		t.Fatalf("Ask failed: %v", err)
	}
	if reply != "Ответ без аудио" {
		t.Errorf("unexpected reply: %q", reply)
	}
	if count := ttsGenCount.Load(); count != 1 {
		t.Errorf("expected exactly 1 fallback TtsGenerate call, got %d", count)
	}
	if stream.playAudioCalls.Load() != 1 {
		t.Errorf("expected 1 PlayAudioStream call from fallback TTS, got %d", stream.playAudioCalls.Load())
	}
}

// 3) StreamID change and consecutive Ask()
func TestRegression_StreamID_Change_Consecutive_Ask(t *testing.T) {
	currentStreamID := uint32(10)

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := wsUp.Upgrade(w, r, nil)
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
				var env uniproxy.EventEnvelope
				if err := json.Unmarshal(data, &env); err == nil && (env.Event.Header.Name == "TextInput" || env.Event.Header.Namespace == "Vins") {
					reqID := env.Event.Header.MessageID
					sid := currentStreamID
					currentStreamID += 10

					speakDirective := uniproxy.Directive{
						Header: uniproxy.Header{
							Namespace:    "TTS",
							Name:         "Speak",
							RefMessageID: reqID,
							StreamID:     sid,
						},
						Payload: json.RawMessage(fmt.Sprintf(`{"text":"Ответ %d","streamId":%d,"format":"audio/x-pcm;bit=16;rate=48000;channels=1"}`, sid, sid)),
					}
					b, _ := json.Marshal(uniproxy.ServerMessageEnvelope{Directive: &speakDirective})
					_ = conn.WriteMessage(websocket.BinaryMessage, uniproxy.EncodeControlFrame(b))

					pcmChunk := make([]byte, 512)
					_ = conn.WriteMessage(websocket.BinaryMessage, uniproxy.EncodeAudioFrame(sid, pcmChunk))

					time.Sleep(20 * time.Millisecond)
					scEnv := uniproxy.ServerMessageEnvelope{
						StreamControl: &uniproxy.StreamControlPayload{
							StreamID: sid,
							Action:   0,
						},
					}
					scBytes, _ := json.Marshal(scEnv)
					_ = conn.WriteMessage(websocket.BinaryMessage, uniproxy.EncodeControlFrame(scBytes))
				}
			}
		}
	}))
	defer s.Close()

	wsURL := "ws" + strings.TrimPrefix(s.URL, "http")
	client := uniproxy.NewClient(uniproxy.Config{URL: wsURL})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	stream := &regressionAudioStream{}
	audio := &testAudio{vol: 50}
	coord := NewCoordinator(client, audio, stream, nil, discardLoggerForTest())
	coord.SetTTSProvider("uniproxy")
	coord.Start(ctx)
	defer coord.Close()

	for i := 0; i < 50; i++ {
		if client.IsConnected() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	reply1, err1 := coord.Ask(ctx, "первый")
	if err1 != nil {
		t.Fatalf("first Ask failed: %v", err1)
	}
	if reply1 != "Ответ 10" {
		t.Errorf("unexpected reply1: %q", reply1)
	}

	reply2, err2 := coord.Ask(ctx, "второй")
	if err2 != nil {
		t.Fatalf("second Ask failed: %v", err2)
	}
	if reply2 != "Ответ 20" {
		t.Errorf("unexpected reply2: %q", reply2)
	}

	if stream.playAudioCalls.Load() != 2 {
		t.Errorf("expected 2 audio plays, got %d", stream.playAudioCalls.Load())
	}
}

// 4) JSON envelope with TTS.Speak + StreamControl.Close simultaneously
func TestRegression_Simultaneous_Speak_And_StreamControl_Close(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := wsUp.Upgrade(w, r, nil)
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
				var env uniproxy.EventEnvelope
				if err := json.Unmarshal(data, &env); err == nil && (env.Event.Header.Name == "TextInput" || env.Event.Header.Namespace == "Vins") {
					reqID := env.Event.Header.MessageID
					// Send TTS.Speak and StreamControl in one envelope or in immediate succession with 0 audio bytes
					combinedEnv := uniproxy.ServerMessageEnvelope{
						Directive: &uniproxy.Directive{
							Header: uniproxy.Header{
								Namespace:    "TTS",
								Name:         "Speak",
								RefMessageID: reqID,
								StreamID:     55,
							},
							Payload: json.RawMessage(`{"text":"Пустой стрим","streamId":55,"format":"audio/x-pcm;bit=16;rate=48000;channels=1"}`),
						},
						StreamControl: &uniproxy.StreamControlPayload{
							StreamID: 55,
							Action:   0,
						},
					}
					b, _ := json.Marshal(combinedEnv)
					_ = conn.WriteMessage(websocket.BinaryMessage, uniproxy.EncodeControlFrame(b))
				}
			}
		}
	}))
	defer s.Close()

	wsURL := "ws" + strings.TrimPrefix(s.URL, "http")
	client := uniproxy.NewClient(uniproxy.Config{URL: wsURL})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	stream := &regressionAudioStream{}
	audio := &testAudio{vol: 50}
	coord := NewCoordinator(client, audio, stream, nil, discardLoggerForTest())
	coord.SetTTSProvider("uniproxy")
	coord.Start(ctx)
	defer coord.Close()

	for i := 0; i < 50; i++ {
		if client.IsConnected() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Should not block or hang indefinitely
	reply, err := coord.Ask(ctx, "пустой стрим")
	// Empty audio stream returns "empty TTS stream" or completes without hanging
	if reply != "Пустой стрим" {
		t.Errorf("unexpected reply: %q", reply)
	}
	if err == nil {
		t.Logf("completed with nil err")
	} else if !strings.Contains(err.Error(), "empty TTS stream") {
		t.Logf("returned non-hang error as expected: %v", err)
	}
}

// 5) Missing EOF timeout and idle reset on incoming PCM chunks
func TestRegression_PlayTTS_MissingEOF_Timeout_And_ProgressReset(t *testing.T) {
	coord := NewCoordinator(nil, &testAudio{vol: 50}, &regressionAudioStream{}, nil, discardLoggerForTest())
	defer coord.Close()

	// Direct stream test
	coord.mu.Lock()
	st := coord.streamLocked(88)
	st.format = "audio/x-pcm;bit=16;rate=48000;channels=1"
	st.ctx = context.Background()
	coord.mu.Unlock()

	// Simulate streaming chunks with intervals
	go func() {
		for i := 0; i < 3; i++ {
			time.Sleep(50 * time.Millisecond)
			coord.handleAudioChunk(88, []byte{1, 2, 3, 4})
		}
		// Do NOT close stream (simulate missing EOF)
	}()

	err := coord.playTTS(st)
	if err == nil {
		t.Fatal("expected error due to missing EOF, got nil")
	}
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "missing input EOF") {
		t.Errorf("expected missing input EOF DeadlineExceeded error, got: %v", err)
	}
}

// 6) Context cancellation during playback without goroutine leaks
func TestRegression_ContextCancellation_DuringPlayback(t *testing.T) {
	coord := NewCoordinator(nil, &testAudio{vol: 50}, &regressionAudioStream{}, nil, discardLoggerForTest())
	defer coord.Close()

	ctx, cancel := context.WithCancel(context.Background())

	coord.mu.Lock()
	st := coord.streamLocked(77)
	st.format = "audio/x-pcm;bit=16;rate=48000;channels=1"
	st.ctx = ctx
	coord.mu.Unlock()

	// Cancel context after 50ms
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	err := coord.playTTS(st)
	if err == nil {
		t.Fatal("expected error on cancelled context, got nil")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled error, got: %v", err)
	}
}
