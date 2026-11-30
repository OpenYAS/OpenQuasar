package alice

// Тесты исходящего голосового протокола (задача 12.2): pacing накопленного
// аудио с подменяемыми часами и интеграция полного голосового хода через
// РЕАЛЬНЫЙ uniproxy.Client поверх mock WebSocket-сервера.

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"openquasar/client/adapters"
	"openquasar/client/pkg/spotter"
	"openquasar/compatibility/uniproxy"
)

// ── Fake clock для детерминированных тестов pacing ─────────────────────────

type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	sleeps []time.Duration
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Unix(0, 0)}
}

func (f *fakeClock) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fakeClock) Since(t time.Time) time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now.Sub(t)
}

// Sleep мгновенно продвигает виртуальные часы (детерминизм: реального
// ожидания нет, паузы только фиксируются).
func (f *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	f.mu.Lock()
	f.now = f.now.Add(d)
	f.sleeps = append(f.sleeps, d)
	f.mu.Unlock()
	return ctx.Err()
}

func (f *fakeClock) totalSleep() time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	var sum time.Duration
	for _, d := range f.sleeps {
		sum += d
	}
	return sum
}

// ── Тесты pacing (19) ──────────────────────────────────────────────────────

// T19a: 1 секунда накопленного аудио отправляется чанками по 10 мс с
// суммарной паузой ≈ длительность аудио минус длительность последнего чанка.
func TestFlushPacedAudio_Timing(t *testing.T) {
	clock := newFakeClock()
	var sent []int
	var mu sync.Mutex

	oneSecond := make([]byte, 32000) // 1 с S16LE 16 кГц моно
	err := flushPacedAudio(context.Background(), clock, func(chunk []byte) error {
		mu.Lock()
		sent = append(sent, len(chunk))
		mu.Unlock()
		return nil
	}, oneSecond)
	if err != nil {
		t.Fatalf("flush: %v", err)
	}

	mu.Lock()
	n := len(sent)
	total := 0
	for _, l := range sent {
		total += l
	}
	mu.Unlock()
	if n != 100 { // 32000 / 320 = 100 чанков по 10 мс
		t.Fatalf("expected 100 chunks, got %d", n)
	}
	if total != len(oneSecond) {
		t.Fatalf("bytes lost in pacing: %d of %d", total, len(oneSecond))
	}
	if got := clock.totalSleep(); got != 990*time.Millisecond {
		t.Fatalf("total sleep %v, want 990ms (99 пауз по 10 мс)", got)
	}
}

// T19b: отмена контекста прерывает paced-отправку.
func TestFlushPacedAudio_Cancel(t *testing.T) {
	clock := newFakeClock()
	sent := 0
	err := flushPacedAudio(context.Background(), clock, func(chunk []byte) error {
		sent++
		return nil
	}, make([]byte, 32000))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if sent == 0 {
		t.Fatal("nothing sent")
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel() // контекст уже отменён
	sent2 := 0
	err = flushPacedAudio(cancelled, clock, func(chunk []byte) error {
		sent2++
		return nil
	}, make([]byte, 32000))
	if err == nil {
		t.Fatal("expected cancellation error")
	}
	if sent2 == 0 {
		t.Fatal("at least the first chunk should be attempted even on a cancelled context")
	}
}

// T19c: ошибка отправки останавливает цикл без зависших горутин.
func TestFlushPacedAudio_SendErrorStops(t *testing.T) {
	clock := newFakeClock()
	sent := 0
	const failAt = 3
	err := flushPacedAudio(context.Background(), clock, func(chunk []byte) error {
		sent++
		if sent == failAt {
			return context.Canceled // имитация разрыва соединения
		}
		return nil
	}, make([]byte, 32000))
	if err == nil {
		t.Fatal("expected send error to propagate")
	}
	if sent != failAt {
		t.Fatalf("loop stopped at chunk %d, want %d", sent, failAt)
	}
}

// T19d: короткий буфер (один чанк) не порождает пауз вовсе.
func TestFlushPacedAudio_SingleChunkNoWait(t *testing.T) {
	clock := newFakeClock()
	if err := flushPacedAudio(context.Background(), clock, func(chunk []byte) error { return nil }, make([]byte, 320)); err != nil {
		t.Fatal(err)
	}
	if clock.totalSleep() != 0 {
		t.Fatalf("single-chunk flush must not sleep, got %v", clock.totalSleep())
	}
}

// ── Мини-построители protobuf для mock-сервера (поля 12.1/12.2) ────────────

func pbVarint(field uint32, val uint64) []byte {
	out := binary.AppendUvarint(nil, uint64(field)<<3)
	return binary.AppendUvarint(out, val)
}

func pbBytes(field uint32, data []byte) []byte {
	out := binary.AppendUvarint(nil, uint64(field)<<3|2)
	out = binary.AppendUvarint(out, uint64(len(data)))
	return append(out, data...)
}

func pbString(field uint32, s string) []byte { return pbBytes(field, []byte(s)) }

func protoACK(refID string) []byte {
	ack := pbVarint(1, 1)                       // TInputStartAck.RequestStartTime
	ev := pbBytes(1, pbBytes(2, []byte(refID))) // TEvent{Header{RefMessageId=2}}
	ev = append(ev, pbBytes(10, ack)...)        // TEvent.InputStartAck = 10
	return uniproxy.EncodeControlFrame(pbBytes(1, ev))
}

func protoSCClose(streamID uint64, reason int64) []byte {
	closeMsg := pbVarint(1, uint64(reason)) // TActionClose.Reason
	sc := pbVarint(1, streamID)             // TStreamControl.StreamId
	sc = append(sc, pbString(2, "srv-close-1")...)
	sc = append(sc, pbBytes(3, closeMsg)...) // Close (oneof Action)
	return uniproxy.EncodeControlFrame(pbBytes(2, sc))
}

func protoDeferred(refID, text string, partial uint64, isLast bool) []byte {
	d := pbBytes(1, pbString(1, text)) // BaseResponse(1){Text(1)} — тело Defered
	d = append(d, pbVarint(3, partial)...)
	if isLast {
		d = append(d, pbVarint(4, 1)...) // IsLast
	}
	d = append(d, pbString(6, "req-"+refID)...) // RequestId = 6
	ev := pbBytes(1, pbString(2, refID))        // Header{RefMessageId}
	ev = append(ev, pbBytes(3, d)...)           // DeferredAliceResponse = 3
	return uniproxy.EncodeControlFrame(pbBytes(1, ev))
}

// ── Декодеры клиентских кадров для mock-сервера ────────────────────────────

func aliceClientMessageID(data []byte) string {
	frame, err := uniproxy.DecodeFrame(data)
	if err != nil || !frame.IsControl {
		return ""
	}
	root, _ := uniproxy.ParseProtoFields(frame.Payload)
	for _, f := range root {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		ev, _ := uniproxy.ParseProtoFields(f.Value)
		for _, ef := range ev {
			if ef.Num != 1 || ef.Wire != 2 {
				continue
			}
			hdr, _ := uniproxy.ParseProtoFields(ef.Value)
			for _, hf := range hdr {
				if hf.Num == 1 && hf.Wire == 2 {
					return string(hf.Value)
				}
			}
		}
	}
	return ""
}

func aliceClientVoiceInput(data []byte) (streamID uint64, format string, isVoice bool) {
	frame, err := uniproxy.DecodeFrame(data)
	if err != nil || !frame.IsControl {
		return
	}
	root, _ := uniproxy.ParseProtoFields(frame.Payload)
	for _, f := range root {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		ev, _ := uniproxy.ParseProtoFields(f.Value)
		for _, ef := range ev {
			switch {
			case ef.Num == 1 && ef.Wire == 2:
				hdr, _ := uniproxy.ParseProtoFields(ef.Value)
				for _, hf := range hdr {
					if hf.Num == 4 && hf.Wire == 0 {
						streamID = hf.Varint
					}
				}
			case ef.Num == 3 && ef.Wire == 2: // VoiceInput = 3 (не TextInput=2!)
				isVoice = true
				req, _ := uniproxy.ParseProtoFields(ef.Value)
				for _, rf := range req {
					if rf.Num == 22 && rf.Wire == 2 { // TAliceRequestProto.Format = 22
						format = string(rf.Value)
					}
				}
			}
		}
	}
	return streamID, format, isVoice
}

func aliceClientStreamControl(data []byte) (msgID string, isClose bool, reason int64, isSpotterEnd bool) {
	frame, err := uniproxy.DecodeFrame(data)
	if err != nil || !frame.IsControl {
		return
	}
	root, _ := uniproxy.ParseProtoFields(frame.Payload)
	for _, f := range root {
		if f.Num != 2 || f.Wire != 2 { // TClientMessage.StreamControl = 2
			continue
		}
		sc, _ := uniproxy.ParseProtoFields(f.Value)
		for _, sf := range sc {
			switch {
			case sf.Num == 2 && sf.Wire == 2:
				msgID = string(sf.Value)
			case sf.Num == 3 && sf.Wire == 2:
				isClose = true
				cl, _ := uniproxy.ParseProtoFields(sf.Value)
				for _, cf := range cl {
					if cf.Num == 1 && cf.Wire == 0 {
						reason = int64(cf.Varint)
					}
				}
			case sf.Num == 4 && sf.Wire == 2:
				isSpotterEnd = true
			}
		}
	}
	return
}

// ── Интеграция полного голосового хода (T9–T13, T20, T21) ──────────────────

// Проверяет production-путь координатора: protobuf VoiceInput (поле 3,
// честный PCM-формат), paced uplink, серверный STOP_RECORDING останавливает
// микрофон, клиентский Close{OK} после ответа и TTS, WebSocket жив,
// Deferred-ответ доставляется координатору, RequestStat отсутствует.
func TestUniproxyVoiceFlow_StopRecordingStopsUplink(t *testing.T) {
	testUniproxyVoiceFlow(t, true)
}

func TestUniproxyVoiceFlow_LocalVADClosesUplink(t *testing.T) {
	testUniproxyVoiceFlow(t, false)
}

func testUniproxyVoiceFlow(t *testing.T, serverEOS bool) {
	t.Helper()
	var (
		mu              sync.Mutex
		voiceFrames     int
		audioFrameCount int
		spotterEndSeen  bool
		closeSeen       bool
		closeReason     int64
		closeMsgID      string
		voiceSeen       = make(chan struct{}, 1)
		spotterEndCh    = make(chan struct{}, 1)
		closeCh         = make(chan struct{}, 1)
		reqID           string
		voiceStreamID   uint64
		voiceFormat     string
	)

	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		sendReply := func() {
			_ = conn.WriteMessage(websocket.BinaryMessage, protoDeferred(reqID, "Громкость установлена на 7", 0, true))
			header := append(pbString(2, reqID), pbVarint(4, 4)...)
			speak := append(pbBytes(1, header), pbBytes(14, pbString(1, "audio/x-pcm;rate=48000;channels=2"))...)
			_ = conn.WriteMessage(websocket.BinaryMessage, uniproxy.EncodeControlFrame(pbBytes(1, speak)))
			_ = conn.WriteMessage(websocket.BinaryMessage, uniproxy.EncodeAudioFrame(4, make([]byte, 3840)))
			_ = conn.WriteMessage(websocket.BinaryMessage, protoSCClose(4, uniproxy.CloseReasonOK))
		}
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			mu.Lock()
			if mt == websocket.BinaryMessage && !strings.HasPrefix(string(data[:4]), "AAPI") {
				audioFrameCount++ // uplink-кадр (big-endian streamID + PCM)
				mu.Unlock()
				continue
			}
			// 1) ACK на protobuf VoiceInput.
			if id := aliceClientMessageID(data); id != "" {
				if _, format, isVoice := aliceClientVoiceInput(data); isVoice {
					voiceFrames++
					voiceStreamID, voiceFormat, reqID = streamIDOf(data), format, id
					select {
					case voiceSeen <- struct{}{}:
					default:
					}
					mu.Unlock()
					_ = conn.WriteMessage(websocket.BinaryMessage, protoACK(id))
					continue
				}
			}
			// Reply to SpotterEnd with the legacy EOS observed on Station Lite,
			// then send the response and its audio independently of client Close.
			_, _, _, isSpotter := aliceClientStreamControl(data)
			if isSpotter {
				spotterEndSeen = true
				mu.Unlock()
				spotterEndCh <- struct{}{}
				if serverEOS {
					_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"streamcontrol":{"streamId":1,"action":0,"reason":0}}`))
					sendReply()
				}
				continue
			}
			msgID, isClose, reason, _ := aliceClientStreamControl(data)
			if isClose {
				closeSeen, closeReason, closeMsgID = true, reason, msgID
				mu.Unlock()
				select {
				case closeCh <- struct{}{}:
				default:
				}
				if !serverEOS {
					sendReply()
				}
				continue
			}
			mu.Unlock()
		}
	}))
	defer s.Close()

	// РЕАЛЬНЫЙ uniproxy.Client на mock-сервере.
	uc := uniproxy.NewClient(uniproxy.Config{
		URL:      "ws" + strings.TrimPrefix(s.URL, "http"),
		Token:    "test-token",
		DeviceID: "dev-122",
		Logger:   log.New(io.Discard, "", 0),
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Production-путь: Start (connect + readLoop), как в реальном клиенте.
	uc.Start(ctx)
	t.Cleanup(func() { _ = uc.Close() })
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !uc.IsConnected() {
		time.Sleep(20 * time.Millisecond)
	}
	if !uc.IsConnected() {
		t.Fatal("uniproxy client did not connect to mock server")
	}

	// Координатор с реальным клиентом, instant-часами и фейковым споттером.
	sp := newFakeSpotter()
	stream := newFakeVoiceStream()
	audio := &testAudio{vol: 50}
	c := NewCoordinator(uc, audio, stream, nil, log.New(io.Discard, "", 0))
	c.SetSpotter(sp)
	c.SetASRProvider("uniproxy")
	c.ipc = nil // IPC-порт в тесте не поднимаем
	c.clock = newFakeClock()

	c.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa", Confidence: 0.95})

	// Голосовой ход дошёл до сервера: VoiceInput — protobuf поля 3, x-pcm.
	select {
	case <-voiceSeen:
	case <-time.After(3 * time.Second):
		t.Fatal("protobuf VoiceInput not received by mock server")
	}
	mu.Lock()
	if voiceStreamID != 1 {
		t.Fatalf("VoiceInput StreamId = %d, want 1", voiceStreamID)
	}
	if voiceFormat != uniproxy.DefaultVoiceFormat {
		t.Fatalf("VoiceInput Format = %q, want %q", voiceFormat, uniproxy.DefaultVoiceFormat)
	}
	if voiceFrames != 1 {
		t.Fatalf("VoiceInput frames = %d, want 1 (одна сессия — один запрос)", voiceFrames)
	}
	mu.Unlock()

	// Микрофон: речь во время настройки + живые чанки.
	sp.send(loudChunk(0xAA))
	sp.send(loudChunk(0xBB))
	waitFor(t, "uplink audio", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return audioFrameCount > 0
	})

	if !serverEOS {
		select {
		case <-spotterEndCh:
		case <-time.After(3 * time.Second):
			t.Fatal("SpotterEnd not received")
		}
		// Exercise a different frame size from the microphone's usual 10 ms.
		for range 10 {
			sp.send(bytes.Repeat(loudChunk(), 5))
		}
		for range 30 {
			sp.send(bytes.Repeat(silentChunk(), 5))
		}
	}

	// Either server EOS or local VAD must finish uplink with CloseReasonOK.
	select {
	case <-closeCh:
	case <-time.After(5 * time.Second):
		mu.Lock()
		se, cs := spotterEndSeen, closeSeen
		mu.Unlock()
		t.Fatalf("client Close not received (spotterEnd=%v close=%v)", se, cs)
	}
	mu.Lock()
	if closeReason != uniproxy.CloseReasonOK {
		t.Fatalf("Close reason = %d, want OK (%d)", closeReason, uniproxy.CloseReasonOK)
	}
	if closeMsgID == "" {
		t.Fatal("client Close without MessageId (server would reject)")
	}
	audioAtClose := audioFrameCount
	mu.Unlock()

	// Upink остановлен: продолжаем «говорить» — счётчик аудиокадров не растёт.
	for i := 0; i < 30; i++ {
		sp.send(loudChunk(0xCC))
	}
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	audioAfter := audioFrameCount
	mu.Unlock()
	if audioAfter != audioAtClose {
		t.Fatalf("uplink continued after server STOP_RECORDING: %d -> %d frames", audioAtClose, audioAfter)
	}

	// WebSocket жив (SC Close не рвёт соединение).
	if !uc.IsConnected() {
		t.Fatal("server STOP_RECORDING must not close the WebSocket session")
	}

	// Deferred-ответ доставлен координатору (resp.Text → lastReply).
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		got := c.lastReply
		c.mu.Unlock()
		if got == "Громкость установлена на 7" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	c.mu.Lock()
	lastReply := c.lastReply
	c.mu.Unlock()
	if lastReply != "Громкость установлена на 7" {
		t.Fatalf("deferred response not delivered to coordinator, lastReply=%q", lastReply)
	}

	waitFor(t, "voice pipeline finished", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.voiceCancel == nil
	})
}

func streamIDOf(data []byte) uint64 {
	sid, _, _ := aliceClientVoiceInput(data)
	return sid
}

type suspendOrderingAddon struct {
	adapters.PlaybackAddon
	onSuspend func()
	released  bool
	mu        sync.Mutex
}

func (a *suspendOrderingAddon) Suspend() func() {
	if a.onSuspend != nil {
		a.onSuspend()
	}
	return func() {
		a.mu.Lock()
		a.released = true
		a.mu.Unlock()
	}
}

func TestUniproxyVoiceFlow_SubscribesBeforeSuspend(t *testing.T) {
	var (
		mu              sync.Mutex
		reqID           string
		audioFrameCount int
	)
	spotterEndCh := make(chan struct{}, 1)
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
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
			if mt != websocket.BinaryMessage || len(data) < 4 {
				continue
			}
			if !strings.HasPrefix(string(data[:4]), "AAPI") {
				mu.Lock()
				audioFrameCount++
				mu.Unlock()
				continue
			}
			if id := aliceClientMessageID(data); id != "" {
				if _, _, isVoice := aliceClientVoiceInput(data); isVoice {
					mu.Lock()
					reqID = id
					mu.Unlock()
					_ = conn.WriteMessage(websocket.BinaryMessage, protoACK(id))
					continue
				}
			}
			_, isClose, _, isSpotterEnd := aliceClientStreamControl(data)
			if isSpotterEnd {
				select {
				case spotterEndCh <- struct{}{}:
				default:
				}
				continue
			}
			if isClose {
				mu.Lock()
				rid := reqID
				mu.Unlock()
				if rid != "" {
					_ = conn.WriteMessage(websocket.BinaryMessage, protoDeferred(rid, "(директива выполнена)", 0, true))
				}
			}
		}
	}))
	defer s.Close()

	uc := uniproxy.NewClient(uniproxy.Config{
		URL:      "ws" + strings.TrimPrefix(s.URL, "http"),
		Token:    "test-token",
		DeviceID: "dev-order",
		Logger:   log.New(io.Discard, "", 0),
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	uc.Start(ctx)
	defer func() { _ = uc.Close() }()
	waitFor(t, "uniproxy connected", uc.IsConnected)

	sp := newFakeSpotter()
	stream := newFakeVoiceStream()
	close(stream.releaseEarcon)
	c := NewCoordinator(uc, &testAudio{vol: 50}, stream, nil, log.New(io.Discard, "", 0))
	c.suppressionDelay = 0
	c.clock = newFakeClock()
	c.SetSpotter(sp)
	c.SetASRProvider("uniproxy")
	c.SetTTSProvider("none")

	var subsAtSuspend int
	addon := &suspendOrderingAddon{
		onSuspend: func() {
			subsAtSuspend = sp.subscriptions()
			sp.send(loudChunk(0x42))
		},
	}
	c.SetPlaybackAddon(addon)

	c.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa", Confidence: 0.95})
	if subsAtSuspend != 1 {
		t.Fatalf("SubscribeAudio must run before Suspend; got %d subscriptions inside Suspend", subsAtSuspend)
	}

	select {
	case <-spotterEndCh:
	case <-time.After(3 * time.Second):
		t.Fatal("SpotterEnd not received")
	}

	for range 12 {
		sp.send(bytes.Repeat(loudChunk(0x43), 5))
	}
	for range 30 {
		sp.send(bytes.Repeat(silentChunk(), 5))
	}
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer waitCancel()
	if err := c.WaitVoiceTurn(waitCtx); err != nil {
		t.Fatalf("WaitVoiceTurn: %v", err)
	}
	mu.Lock()
	frames := audioFrameCount
	mu.Unlock()
	if frames == 0 {
		t.Fatal("expected audio uplink frames from SubscribeAudio before Suspend")
	}
	addon.mu.Lock()
	released := addon.released
	addon.mu.Unlock()
	if !released {
		t.Fatal("playback addon suspend lease was not released")
	}
}
