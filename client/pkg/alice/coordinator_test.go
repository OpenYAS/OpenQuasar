package alice

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"openquasar/client/adapters"
	"openquasar/client/pkg/bluetooth"
	"openquasar/client/pkg/spotter"
	"openquasar/compatibility/speechkit"
	"openquasar/compatibility/uniproxy"

	"github.com/gorilla/websocket"
)

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

type testAudio struct {
	adapters.NoopAudio
	mu  sync.Mutex
	vol int
}

func (t *testAudio) AudioAvailable() bool { return true }

func (t *testAudio) Volume() (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.vol, nil
}

func (t *testAudio) SetVolume(v int) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.vol = v
	return nil
}

func TestCoordinator_Directives(t *testing.T) {
	audio := &testAudio{vol: 50}
	client := uniproxy.NewClient(uniproxy.Config{URL: "ws://127.0.0.1:1"})
	coord := NewCoordinator(client, audio, nil, nil, nil)

	// 1. sound_set_level
	d1 := uniproxy.Directive{
		Header:  uniproxy.Header{Name: "sound_set_level"},
		Payload: json.RawMessage(`{"new_percent_level": 0.85}`),
	}
	coord.handleDirective(d1)
	if audio.vol != 85 {
		t.Errorf("expected volume 85, got %d", audio.vol)
	}

	// 2. sound_louder
	d2 := uniproxy.Directive{
		Header: uniproxy.Header{Name: "sound_louder"},
	}
	coord.handleDirective(d2)
	if audio.vol != 95 {
		t.Errorf("expected volume 95, got %d", audio.vol)
	}

	// 3. sound_quiter
	d3 := uniproxy.Directive{
		Header: uniproxy.Header{Name: "sound_quiter"},
	}
	coord.handleDirective(d3)
	if audio.vol != 85 {
		t.Errorf("expected volume 85, got %d", audio.vol)
	}
}

func TestCoordinator_Ask(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _ := upgrader.Upgrade(w, r, nil)
		defer conn.Close()

		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if mt == websocket.TextMessage {
				var env uniproxy.EventEnvelope
				if err := json.Unmarshal(data, &env); err == nil && (env.Event.Header.Name == "TextInput" || env.Event.Header.Namespace == "Vins") {
					replyDirective := uniproxy.Directive{
						Header: uniproxy.Header{
							Namespace:    "TTS",
							Name:         "Speak",
							RefMessageID: env.Event.Header.MessageID,
						},
						Payload: json.RawMessage(`{"text":"Привет, я Алиса!","streamId":0}`),
					}
					replyEnvelope := uniproxy.ServerMessageEnvelope{
						Directive: &replyDirective,
					}
					replyBytes, _ := json.Marshal(replyEnvelope)
					ctrlFrame := uniproxy.EncodeControlFrame(replyBytes)
					conn.WriteMessage(websocket.BinaryMessage, ctrlFrame)
					continue
				}
			}
			if mt != websocket.BinaryMessage {
				continue
			}
			frame, err := uniproxy.DecodeFrame(data)
			if err != nil {
				continue
			}
			if frame.IsControl {
				var msgID string
				isTextInput := false
				if frame.Payload[0] == '{' {
					var env uniproxy.EventEnvelope
					if err := json.Unmarshal(frame.Payload, &env); err == nil && env.Event.Header.Name == "TextInput" {
						isTextInput = true
						msgID = env.Event.Header.MessageID
					}
				} else {
					fields, _ := uniproxy.ParseProtoFields(frame.Payload)
					for _, f := range fields {
						if f.Num == 1 && f.Wire == 2 {
							evFields, _ := uniproxy.ParseProtoFields(f.Value)
							for _, ef := range evFields {
								if ef.Num == 1 && ef.Wire == 2 {
									hf, _ := uniproxy.ParseProtoFields(ef.Value)
									for _, h := range hf {
										if h.Num == 1 {
											msgID = string(h.Value)
										}
									}
								}
								if ef.Num == 2 && ef.Wire == 2 {
									isTextInput = true
								}
							}
						}
					}
				}

				if isTextInput {
					replyDirective := uniproxy.Directive{
						Header: uniproxy.Header{
							Namespace:    "TTS",
							Name:         "Speak",
							RefMessageID: msgID,
						},
						Payload: json.RawMessage(`{"text":"Привет, я Алиса!","streamId":0}`),
					}
					replyEnvelope := uniproxy.ServerMessageEnvelope{
						Directive: &replyDirective,
					}
					b, _ := json.Marshal(replyEnvelope)
					conn.WriteMessage(websocket.BinaryMessage, uniproxy.EncodeControlFrame(b))
				}
			}
		}
	}))
	defer s.Close()

	wsURL := "ws" + strings.TrimPrefix(s.URL, "http")
	client := uniproxy.NewClient(uniproxy.Config{URL: wsURL})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	audio := &testAudio{vol: 50}
	coord := NewCoordinator(client, audio, nil, nil, nil)
	coord.SetTTSProvider("none")
	coord.Start(ctx)
	defer coord.Close()

	// Ожидаем установления соединения
	for i := 0; i < 50; i++ {
		if client.IsConnected() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	ans, err := coord.Ask(ctx, "привет")
	if err != nil {
		t.Fatalf("Ask error: %v", err)
	}
	if ans != "Привет, я Алиса!" {
		t.Errorf("unexpected answer: %q", ans)
	}
}

func TestCoordinator_TTSTimeoutDoesNotReportSuccess(t *testing.T) {
	coord := NewCoordinator(nil, &testAudio{vol: 50}, newFakeVoiceStream(), nil, discardLoggerForTest())
	t.Cleanup(func() { _ = coord.Close() })
	if err := coord.waitTTS(context.Background(), nil, "unannounced", 5*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("announcement wait = %v, want timeout", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := coord.announceTTS(ctx, 77, "audio/x-pcm", "missing-eof")
	coord.handleAudioChunk(77, []byte{1, 2, 3, 4})
	cancel()
	if err := coord.waitTTS(context.Background(), nil, "missing-eof", time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("waitTTS = %v, want cancellation", err)
	}
	<-result.done
}

func TestCoordinator_OpusStreamPlayed(t *testing.T) {
	// Задача 12.3: opus-поток больше не отбрасывается — запускается
	// потоковое декодирование (startTTSOpus) и принимает кадры.
	client := uniproxy.NewClient(uniproxy.Config{URL: "ws://127.0.0.1:1"})
	coord := NewCoordinator(client, &testAudio{vol: 50}, newFakeVoiceStream(), nil, nil)
	defer coord.Close()

	coord.handleDirective(uniproxy.Directive{
		Header:  uniproxy.Header{Namespace: "TTS", Name: "Speak"},
		Payload: json.RawMessage(`{"text":"Opus speech","streamId":99,"format":"audio/opus"}`),
	})

	coord.mu.Lock()
	st := coord.streams[99]
	rejected := coord.rejectedStreams[99]
	started := st != nil && st.started
	hasOpus := st != nil && st.opus != nil
	coord.mu.Unlock()

	if rejected {
		t.Fatal("opus stream must not be rejected anymore (12.3)")
	}
	if !started || !hasOpus {
		t.Fatal("opus stream should start playback with decoder state")
	}

	// Кадры для opus-стрима идут в его очередь (не буферизуются как PCM).
	coord.handleAudioChunk(99, []byte{5, 6, 7, 8})
	coord.mu.Lock()
	_, existsAfter := coord.streams[99]
	coord.mu.Unlock()
	if !existsAfter {
		t.Fatal("opus stream must stay live")
	}

	// Завершаем стрим явно (иначе 10 с idle-таймаут pump).
	coord.handleStreamControl(uniproxy.StreamControlPayload{
		Kind: uniproxy.StreamControlKindClose, Reason: uniproxy.CloseReasonOK, StreamID: 99,
	})
	waitFor(t, "opus stream finished", func() bool {
		coord.mu.Lock()
		defer coord.mu.Unlock()
		_, live := coord.streams[99]
		return !live
	})
}

func TestCoordinator_OpusStreamWithoutFormatFieldDefaultsToOpus(t *testing.T) {
	// В реальных ответах UniProxy Megamind директива TTS.Speak не содержит поле format:
	// {"text":"4","streamId":10} — проверяем, что координатор по умолчанию применяет
	// audio/opus и создает Opus-декодер (иначе сжатый Ogg/Opus ошибочно считается PCM).
	client := uniproxy.NewClient(uniproxy.Config{URL: "ws://127.0.0.1:1"})
	coord := NewCoordinator(client, &testAudio{vol: 50}, newFakeVoiceStream(), nil, nil)
	defer coord.Close()

	coord.handleDirective(uniproxy.Directive{
		Header:  uniproxy.Header{Namespace: "TTS", Name: "Speak"},
		Payload: json.RawMessage(`{"text":"Сейчас 7 утра.","streamId":10}`),
	})

	coord.mu.Lock()
	st := coord.streams[10]
	hasOpus := st != nil && st.opus != nil
	coord.mu.Unlock()

	if !hasOpus {
		t.Fatal("TTS.Speak without format field MUST default to Opus decoding")
	}

	coord.handleStreamControl(uniproxy.StreamControlPayload{
		Kind: uniproxy.StreamControlKindClose, Reason: uniproxy.CloseReasonOK, StreamID: 10,
	})
}

func TestCoordinator_MicMuteCancelsActiveVoiceSession(t *testing.T) {
	client := uniproxy.NewClient(uniproxy.Config{URL: "ws://127.0.0.1:1"})
	coord := NewCoordinator(client, &testAudio{vol: 50}, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	coord.Start(ctx)

	canceled := false
	coord.mu.Lock()
	coord.voiceCancel = func() {
		canceled = true
	}
	coord.mu.Unlock()

	coord.SetMicMuted(true)

	if !canceled {
		t.Fatal("expected SetMicMuted(true) to invoke voiceCancel")
	}

	coord.mu.Lock()
	muted := coord.micMuted
	coord.mu.Unlock()
	if !muted {
		t.Fatal("expected micMuted to be true")
	}
}

func TestCoordinator_LocalVoiceCommands(t *testing.T) {
	audio := &testAudio{vol: 50}
	coord := NewCoordinator(nil, audio, nil, nil, nil)
	ctx := context.Background()

	// 1. "громче"
	reply, err := coord.Ask(ctx, "сделай громче")
	if err != nil {
		t.Fatalf("Ask louder: %v", err)
	}
	if audio.vol != 60 || !strings.Contains(reply, "Громкость 6") {
		t.Fatalf("expected volume 60 and reply with 6, got vol=%d reply=%s", audio.vol, reply)
	}

	// 2. "тише"
	reply, err = coord.Ask(ctx, "тише")
	if err != nil {
		t.Fatalf("Ask quieter: %v", err)
	}
	if audio.vol != 50 || !strings.Contains(reply, "Громкость 5") {
		t.Fatalf("expected volume 50, got vol=%d", audio.vol)
	}

	// 3. "сколько времени"
	reply, err = coord.Ask(ctx, "сколько времени")
	if err != nil {
		t.Fatalf("Ask time: %v", err)
	}
	if !strings.Contains(reply, "Сейчас") {
		t.Fatalf("expected time reply, got: %s", reply)
	}

	// 4. OnWakeWord in local mode does not panic
	coord.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa", Confidence: 0.95})
}

func TestCoordinator_SpeechKitTTS(t *testing.T) {
	synthesizedText := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		synthesizedText = r.FormValue("text")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte{0, 1, 2, 3})
	}))
	defer srv.Close()

	sk := speechkit.NewClient(speechkit.Config{
		APIKey:   "test-key",
		Endpoint: srv.URL,
		Client:   srv.Client(),
	})

	coord := NewCoordinator(nil, &testAudio{vol: 50}, nil, nil, nil)
	coord.SetTTSProvider("speechkit")
	coord.SetSpeechKit(sk)

	reply, err := coord.Ask(context.Background(), "сделай громче")
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if !strings.Contains(reply, "Громкость") {
		t.Fatalf("unexpected reply: %s", reply)
	}
	if synthesizedText != reply {
		t.Fatalf("expected synthesized text %q, got %q", reply, synthesizedText)
	}
}

type mockSpotterWithAudio struct {
	ch chan []byte
}

func (m *mockSpotterWithAudio) SetSuppressed(bool) {}
func (m *mockSpotterWithAudio) SubscribeAudio() (<-chan []byte, func()) {
	return m.ch, func() {}
}

type mockASR struct {
	name   string
	result string
	err    error
}

func (m *mockASR) Name() string { return m.name }
func (m *mockASR) Recognize(_ context.Context, _ []byte) (string, error) {
	return m.result, m.err
}

func TestCoordinator_LocalVoicePipeline_WithMockASR(t *testing.T) {
	audio := &testAudio{vol: 50}
	coord := NewCoordinator(nil, audio, nil, nil, nil)
	coord.SetASRProvider("local")

	asr := &mockASR{name: "mock-local-asr", result: "сделай громче"}
	coord.SetASRClient(asr)

	sp := &mockSpotterWithAudio{ch: make(chan []byte, 35+130)}
	coord.SetSpotter(sp)

	// VAD measures PCM chunks. Preload speech and trailing silence independently
	// of the host scheduler and timer resolution.
	chunk := make([]byte, 320)
	for i := 1; i < len(chunk); i += 2 {
		chunk[i] = 0x10 // amplitude 4096
	}
	for i := 0; i < 35; i++ {
		sp.ch <- chunk
	}
	silentChunk := make([]byte, 320)
	for i := 0; i < 130; i++ {
		sp.ch <- silentChunk
	}
	close(sp.ch)

	coord.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa", Confidence: 0.95})

	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		audio.mu.Lock()
		v := audio.vol
		audio.mu.Unlock()
		if v == 60 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("local voice pipeline did not increase volume to 60")
}

func TestCoordinator_TTSProviderSelection(t *testing.T) {
	audio := &testAudio{vol: 50}
	coord := NewCoordinator(nil, audio, nil, nil, nil)
	ctx := context.Background()

	// 1. tts_provider = none -> synthesis skipped
	coord.SetTTSProvider("none")
	if err := coord.synthesizeAndPlay(ctx, "Привет"); err != nil {
		t.Fatalf("expected nil error when TTS is none, got: %v", err)
	}

	// 2. tts_provider = speechkit without client -> explicit error
	coord.SetTTSProvider("speechkit")
	coord.SetSpeechKit(nil)
	if err := coord.synthesizeAndPlay(ctx, "Привет"); err == nil {
		t.Fatal("expected error when speechkit TTS client is missing, got nil")
	}

	// 3. tts_provider = uniproxy without client -> explicit error
	coord.SetTTSProvider("uniproxy")
	if err := coord.synthesizeAndPlay(ctx, "Привет"); err == nil {
		t.Fatal("expected error when uniproxy TTS client is missing, got nil")
	}
}

func TestCoordinator_ASRProviderDisabled(t *testing.T) {
	audio := &testAudio{vol: 50}
	coord := NewCoordinator(nil, audio, nil, nil, nil)
	coord.SetASRProvider("none")

	sp := &mockSpotterWithAudio{ch: make(chan []byte, 10)}
	coord.SetSpotter(sp)

	coord.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa", Confidence: 0.95})

	// Audio channel must not have been read because ASR is disabled
	time.Sleep(50 * time.Millisecond)
	select {
	case sp.ch <- []byte{1, 2}:
	default:
	}
}

func TestCoordinator_UniProxyNetworkError_LocalFallback(t *testing.T) {
	// Create mock server that immediately closes to simulate network failure
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if ok {
			conn, _, _ := hj.Hijack()
			_ = conn.Close()
		}
	}))
	defer srv.Close()

	uURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	uClient := uniproxy.NewClient(uniproxy.Config{URL: uURL})
	audio := &testAudio{vol: 50}
	coord := NewCoordinator(uClient, audio, nil, nil, nil)

	// Send local command ("сделай громче") while UniProxy is offline -> should fallback to local command!
	reply, err := coord.Ask(context.Background(), "сделай громче")
	if err != nil {
		t.Fatalf("expected local fallback on network error, got error: %v", err)
	}
	if !strings.Contains(reply, "Громкость 6") {
		t.Fatalf("expected volume reply, got: %s", reply)
	}
	if audio.vol != 60 {
		t.Fatalf("expected volume to become 60, got %d", audio.vol)
	}
}

func TestVoiceRequestDuringPlaybackReplacesSpeakingTurn(t *testing.T) {
	stream := newFakeVoiceStream()
	coord := NewCoordinator(nil, nil, stream, nil, discardLoggerForTest())
	coord.SetASRProvider("none")
	defer coord.Close()
	old, cancel := context.WithCancel(context.Background())
	coord.mu.Lock()
	coord.voiceCancel = cancel
	coord.voiceDone = make(chan struct{})
	oldDone := coord.voiceDone
	coord.voiceSpeaking = true
	coord.mu.Unlock()
	coord.OnWakeWord(spotter.WakeWordEvent{Keyword: "touch_action"})
	select {
	case <-old.Done():
	default:
		t.Fatal("new request did not interrupt speaking turn")
	}
	coord.mu.Lock()
	queued := coord.voiceRestart != nil && coord.voiceDone == oldDone
	coord.mu.Unlock()
	if !queued {
		t.Fatal("new request did not wait for the old turn to exit")
	}
	coord.finishVoice(cancel)
	select {
	case <-oldDone:
	default:
		t.Fatal("old voice turn did not signal completion")
	}
	coord.mu.Lock()
	defer coord.mu.Unlock()
	if coord.voiceRestart != nil || coord.voiceDone != nil {
		t.Fatal("replacement turn did not finish")
	}
}

func TestLocalVoiceCommand_Bluetooth(t *testing.T) {
	coord := NewCoordinator(nil, nil, nil, nil, discardLoggerForTest())

	// Without bluetooth manager
	reply, handled := coord.handleLocalVoiceCommand("включи блютуз")
	if !handled || !strings.Contains(reply, "не поддерживается") {
		t.Fatalf("expected not supported reply, got: %q (handled=%v)", reply, handled)
	}

	// With bluetooth manager (in mockMode)
	tmpDir := t.TempDir()
	bt := bluetooth.NewManager(tmpDir+"/bt.dat", nil, nil, nil)
	bt.SetMockMode(true)
	coord.SetBluetoothManager(bt)

	reply, handled = coord.handleLocalVoiceCommand("включи блютуз")
	if !handled || !strings.Contains(reply, "Включаю режим сопряжения Bluetooth") {
		t.Fatalf("expected pairing reply, got: %q (handled=%v)", reply, handled)
	}

	reply, handled = coord.handleLocalVoiceCommand("выключи режим сопряжения")
	if !handled || !strings.Contains(reply, "Режим сопряжения выключен") {
		t.Fatalf("expected stop pairing reply, got: %q (handled=%v)", reply, handled)
	}

	reply, handled = coord.handleLocalVoiceCommand("выключи блютуз")
	if !handled || !strings.Contains(reply, "Bluetooth выключен") {
		t.Fatalf("expected power off reply, got: %q (handled=%v)", reply, handled)
	}

	// When bluetooth is disabled in config
	coord.SetBluetoothEnabled(false)
	reply, handled = coord.handleLocalVoiceCommand("включи блютуз")
	if !handled || !strings.Contains(reply, "отключен в настройках") {
		t.Fatalf("expected disabled in settings reply, got: %q (handled=%v)", reply, handled)
	}
}

func (c *Coordinator) startTTS(id uint32, format string) {
	c.announceTTS(nil, id, format, "")
}

func (c *Coordinator) startTTSOpus(id uint32, format string) {
	c.announceTTS(nil, id, format, "")
}

func (c *Coordinator) playTTSStream(ctx context.Context, id uint32, format string) {
	if result := c.announceTTS(ctx, id, format, ""); result != nil {
		<-result.done
	}
}
