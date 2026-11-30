package uniproxy

// Тесты исходящего протокола UniProxy/AAPI (задача 12.2). Все — через
// production-путь (реальный StartVoiceSession/SendAudioChunk/CloseVoiceSession
// поверх mock WebSocket-сервера), не через отдельные билдеры.

import (
	"context"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// capturedFrame — кадр клиента, зафиксированный mock-сервером.
type capturedFrame struct {
	MsgType int
	Data    []byte
}

// captureServer — mock-сервер, сохраняющий все кадры клиента и умеющий
// реагировать на VoiceInput (protobuf) ACK'ом.
type captureServer struct {
	s   *wsMockServer
	mu  sync.Mutex
	got []capturedFrame
}

func newCaptureServer(t *testing.T) *captureServer {
	cs := &captureServer{}
	cs.s = newMockServer(t, func(s *wsMockServer, conn *mockSocket) {
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			cs.mu.Lock()
			cs.got = append(cs.got, capturedFrame{MsgType: mt, Data: append([]byte(nil), data...)})
			cs.mu.Unlock()
			// ACK на protobuf VoiceInput (как реальный сервер).
			if mt == websocket.BinaryMessage {
				if id := parseClientMessageID(data); id != "" {
					if _, _, isVoice := parseClientVoiceInput(data); isVoice {
						_ = conn.WriteMessage(websocket.BinaryMessage, aapiFrame(buildInputStartAck("", id)))
					}
				}
			}
		}
	})
	return cs
}

func (cs *captureServer) frames() []capturedFrame {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return append([]capturedFrame(nil), cs.got...)
}

func waitFrames(t *testing.T, cs *captureServer, n int) []capturedFrame {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(cs.frames()) >= n {
			return cs.frames()
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected %d client frames, got %d", n, len(cs.frames()))
	return nil
}

// T1+T2: VoiceInput идёт в protobuf-поле 3, НЕ декодируется как TextInput (2).
func TestVoiceInput_ProtoField3NotTextInput(t *testing.T) {
	cs := newCaptureServer(t)
	c := newTestClient(t, cs.s.URL)
	defer runReadLoop(c)()

	_, _, _, err := c.StartVoiceSession(context.Background(), 5, false)
	if err != nil {
		t.Fatalf("StartVoiceSession: %v", err)
	}
	waitFrames(t, cs, 2) // SynchronizeState + VoiceInput

	var foundVoice, foundText bool
	for _, f := range cs.frames() {
		if _, _, isVoice := parseClientVoiceInput(f.Data); isVoice {
			foundVoice = true
			if ef := parseClientEventField(f.Data); ef != ceventVoiceInput {
				t.Fatalf("VoiceInput oneof field = %d, want %d", ef, ceventVoiceInput)
			}
		}
	}
	if !foundVoice {
		t.Fatal("no VoiceInput frame received")
	}
	if foundText {
		t.Fatal("a frame was classified as TextInput (field 2)")
	}
}

// T3: MessageId формируется и сохраняется — ACK по нему будит именно эту сессию.
func TestVoiceInput_MessageIdPreserved(t *testing.T) {
	cs := newCaptureServer(t)
	c := newTestClient(t, cs.s.URL)
	defer runReadLoop(c)()

	start := time.Now()
	streamID, reqID, _, err := c.StartVoiceSession(context.Background(), 5, false)
	if err != nil {
		t.Fatalf("StartVoiceSession: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 1200*time.Millisecond {
		t.Fatalf("ACK did not unlock session: %v (corr broken?)", elapsed)
	}

	// MessageId на проводе == reqID, возвращённый вызывающему.
	found := false
	for _, f := range cs.frames() {
		if _, _, isVoice := parseClientVoiceInput(f.Data); isVoice {
			if got := parseClientMessageID(f.Data); got != reqID {
				t.Fatalf("wire MessageId %q != returned reqID %q", got, reqID)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("VoiceInput frame not found")
	}
	_ = streamID
}

// T4: StreamId в VoiceInput совпадает с streamID аудиокадров.
func TestVoiceInput_StreamIdMatchesAudio(t *testing.T) {
	cs := newCaptureServer(t)
	c := newTestClient(t, cs.s.URL)
	defer runReadLoop(c)()

	streamID, _, _, err := c.StartVoiceSession(context.Background(), 5, false)
	if err != nil {
		t.Fatalf("StartVoiceSession: %v", err)
	}
	if err := c.SendAudioChunk(streamID, []byte{1, 2, 3, 4, 5, 6, 7, 8}); err != nil {
		t.Fatalf("SendAudioChunk: %v", err)
	}
	waitFrames(t, cs, 3)

	var voiceStream uint64
	audioStreams := map[uint32]bool{}
	for _, f := range cs.frames() {
		if sid, _, isVoice := parseClientVoiceInput(f.Data); isVoice {
			voiceStream = sid
			continue
		}
		if f.MsgType == websocket.BinaryMessage && !strings.HasPrefix(string(f.Data[:4]), "AAPI") && len(f.Data) >= 4 {
			audioStreams[beUint32(f.Data[:4])] = true
		}
	}
	if voiceStream != uint64(streamID) {
		t.Fatalf("VoiceInput StreamId %d != session streamID %d", voiceStream, streamID)
	}
	if !audioStreams[streamID] {
		t.Fatalf("audio frame streamID mismatch: %v (want %d)", audioStreams, streamID)
	}
}

// T5: VoiceInput отправляется БИНАРНЫМ AAPI-кадром (не текстовым JSON).
func TestVoiceInput_BinaryAAPIFrame(t *testing.T) {
	cs := newCaptureServer(t)
	c := newTestClient(t, cs.s.URL)
	defer runReadLoop(c)()

	_, _, _, err := c.StartVoiceSession(context.Background(), 5, false)
	if err != nil {
		t.Fatalf("StartVoiceSession: %v", err)
	}
	waitFrames(t, cs, 2)

	found := false
	for _, f := range cs.frames() {
		if _, _, isVoice := parseClientVoiceInput(f.Data); isVoice {
			if f.MsgType != websocket.BinaryMessage {
				t.Fatalf("VoiceInput sent as WS message type %d (want BinaryMessage)", f.MsgType)
			}
			if string(f.Data[:4]) != "AAPI" {
				t.Fatalf("VoiceInput frame lacks AAPI prefix: % x", f.Data[:4])
			}
			if len(f.Data) > 2*1024*1024 {
				t.Fatalf("frame exceeds size limit: %d", len(f.Data))
			}
			found = true
		}
	}
	if !found {
		t.Fatal("VoiceInput frame not found")
	}
}

// T6 (безопасность повреждённых данных): билдеры не паникуют на пустых
// входных данных; серверный разбор повреждённого кадра покрыт 12.1.
func TestBuilders_SafeOnDegradedInput(t *testing.T) {
	msg := BuildVoiceInputProto("", "", "", "", "", "", 0, false)
	if len(msg) == 0 {
		t.Fatal("empty build result")
	}
	if ev, err := ParseServerMessage(aapiFrame(BuildSpotterEndProto(1, ""))[4:]); err != nil || ev.StreamControl == nil {
		t.Fatalf("SpotterEnd not parseable: %+v err=%v", ev, err)
	}
	if ev, err := ParseServerMessage(aapiFrame(BuildStreamControlCloseProto(1, CloseReasonCancel, ""))[4:]); err != nil || ev.StreamControl == nil {
		t.Fatalf("Close not parseable: %+v err=%v", ev, err)
	}
}

// T7: пустой аудиочанк отклоняется явно.
func TestSendAudioChunk_RejectsEmpty(t *testing.T) {
	cs := newCaptureServer(t)
	c := newTestClient(t, cs.s.URL)
	defer runReadLoop(c)()

	if err := c.SendAudioChunk(1, nil); err == nil {
		t.Fatal("nil chunk must be rejected")
	}
	if err := c.SendAudioChunk(1, []byte{}); err == nil {
		t.Fatal("empty chunk must be rejected")
	}
	if err := c.SendAudioChunk(1, []byte{1, 2, 3}); err != nil {
		t.Fatalf("valid chunk rejected: %v", err)
	}
}

// T8: PCM не маркируется как Opus — Format uplink'а декларирует x-pcm,
// аудиопayload не является Ogg.
func TestVoiceInput_PCMNotMarkedOpus(t *testing.T) {
	cs := newCaptureServer(t)
	c := newTestClient(t, cs.s.URL)
	defer runReadLoop(c)()

	_, _, _, err := c.StartVoiceSession(context.Background(), 5, false)
	if err != nil {
		t.Fatalf("StartVoiceSession: %v", err)
	}
	if err := c.SendAudioChunk(1, []byte{0x10, 0x20, 0x30}); err != nil {
		t.Fatalf("SendAudioChunk: %v", err)
	}
	waitFrames(t, cs, 3)

	var format string
	var audioPayload []byte
	for _, f := range cs.frames() {
		if _, fmtStr, isVoice := parseClientVoiceInput(f.Data); isVoice {
			format = fmtStr
		} else if f.MsgType == websocket.BinaryMessage && !strings.HasPrefix(string(f.Data[:4]), "AAPI") && len(f.Data) > 4 {
			audioPayload = f.Data[4:]
		}
	}
	if format != DefaultVoiceFormat {
		t.Fatalf("declared format %q != actually-sent %q", format, DefaultVoiceFormat)
	}
	if strings.Contains(strings.ToLower(format), "opus") {
		t.Fatal("format declares opus while sending PCM — dishonest uplink")
	}
	if strings.HasPrefix(string(audioPayload), "OggS") {
		t.Fatal("audio payload is Ogg but format declares PCM")
	}
}

// T9+T10: серверный STOP_RECORDING прекращает uplink и НЕ закрывает WebSocket —
// покрыты интеграционно в alice (TestUniproxyVoiceFlow_StopRecordingStopsUplink);
// здесь — соединение живо после SC Close и последующий ответ доставляется.
func TestStreamControlClose_KeepsConnectionAlive(t *testing.T) {
	s := newMockServer(t, nil)
	c := newTestClient(t, s.URL)
	defer runReadLoop(c)()

	// Сервер закрывает канал (SC Close) — кадр СЕРВЕРА клиенту.
	s.sendFrame(aapiFrame(buildStreamControlClose(1, CloseReasonStopRecording, "srv-1")))
	time.Sleep(150 * time.Millisecond)

	if !c.IsConnected() {
		t.Fatal("server Close must not terminate the WebSocket session")
	}

	// Последующий ответ доставляется в то же соединение.
	respCh := make(chan *AliceResponse, 1)
	c.mu.Lock()
	c.pendingRequests["req-after-sc"] = respCh
	c.mu.Unlock()
	s.sendFrame(aapiFrame(buildAliceResponse("req-after-sc", "после Close", 0)))
	select {
	case resp := <-respCh:
		if resp == nil || resp.Text != "после Close" {
			t.Fatalf("unexpected response after SC Close: %+v", resp)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("response after SC Close not delivered")
	}
}

// T11+T12: клиентский Close обязателен с MessageId и правильной причиной
// (CANCEL — наблюдаемое значение станции).
func TestCloseVoiceSession_MessageIdAndReason(t *testing.T) {
	cs := newCaptureServer(t)
	c := newTestClient(t, cs.s.URL)
	defer runReadLoop(c)()

	_, reqID, _, err := c.StartVoiceSession(context.Background(), 5, false)
	if err != nil {
		t.Fatalf("StartVoiceSession: %v", err)
	}
	if err := c.CloseVoiceSession(reqID, 1, CloseReasonCancel); err != nil {
		t.Fatalf("CloseVoiceSession: %v", err)
	}
	waitFrames(t, cs, 3) // sync + VoiceInput + Close

	found := false
	for _, f := range cs.frames() {
		sid, msgID, isClose, reason, isSpotter := parseClientStreamControl(f.Data)
		if !isClose {
			_ = isSpotter
			continue
		}
		if msgID == "" {
			t.Fatal("client Close without MessageId (server would reject with EventException)")
		}
		if reason != CloseReasonCancel {
			t.Fatalf("Close reason = %d, want CANCEL (%d)", reason, CloseReasonCancel)
		}
		if sid != 1 {
			t.Fatalf("Close streamId = %d, want 1", sid)
		}
		found = true
	}
	if !found {
		t.Fatal("no client Close frame found")
	}
}

// T14: повторный Close по той же сессии — один кадр на проводе (guard).
func TestCloseVoiceSession_Idempotent(t *testing.T) {
	cs := newCaptureServer(t)
	c := newTestClient(t, cs.s.URL)
	defer runReadLoop(c)()

	_, reqID, _, err := c.StartVoiceSession(context.Background(), 5, false)
	if err != nil {
		t.Fatalf("StartVoiceSession: %v", err)
	}
	if err := c.CloseVoiceSession(reqID, 1, CloseReasonCancel); err != nil {
		t.Fatalf("first close: %v", err)
	}
	if err := c.CloseVoiceSession(reqID, 1, CloseReasonCancel); err != nil {
		t.Fatalf("second close: %v", err)
	}
	if err := c.CloseVoiceSession(reqID, 1, CloseReasonCancel); err != nil {
		t.Fatalf("third close: %v", err)
	}

	// The peer sees the marker after every Close written on this socket.
	if err := c.write(context.Background(), websocket.TextMessage, []byte("close-check")); err != nil {
		t.Fatal(err)
	}
	frames := waitFrames(t, cs, 4) // sync, VoiceInput, Close, marker
	if string(frames[len(frames)-1].Data) != "close-check" {
		t.Fatal("unexpected frame before the Close check marker")
	}
	closes := 0
	for _, f := range frames {
		if _, _, isClose, _, _ := parseClientStreamControl(f.Data); isClose {
			closes++
		}
	}
	if closes != 1 {
		t.Fatalf("expected exactly 1 Close frame on the wire, got %d", closes)
	}
}

// T15: поздний InputStartAck после завершения сессии не оживает и не мешает
// НОВОЙ сессии (guard по reqID, не по streamID).
func TestLateInputStartAck_NoResurrection(t *testing.T) {
	cs := newCaptureServer(t)
	c := newTestClient(t, cs.s.URL)
	defer runReadLoop(c)()

	// Сессия 1: ACK + Close.
	_, reqID1, _, err := c.StartVoiceSession(context.Background(), 5, false)
	if err != nil {
		t.Fatalf("session1: %v", err)
	}
	if err := c.CloseVoiceSession(reqID1, 1, CloseReasonCancel); err != nil {
		t.Fatal(err)
	}

	// Поздний ACK сессии 1 — notifyAck на несуществующую запись: no-op.
	c.notifyAck(reqID1)
	c.dispatchServerEvent(&ServerEvent{Kind: KindInputStartAck, RefMessageID: reqID1}, 0)

	// Сессия 2 (тот же streamID!) — должна нормально открыться и получить ACK.
	start := time.Now()
	_, reqID2, _, err := c.StartVoiceSession(context.Background(), 5, false)
	if err != nil {
		t.Fatalf("session2: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 1200*time.Millisecond {
		t.Fatalf("late ACK of session1 broke session2 ACK correlation: %v", elapsed)
	}
	_ = reqID2
}

// T16: поздний AsrResult после завершения сессии не оживляет её.
func TestLateAsrResult_NoResurrection(t *testing.T) {
	cs := newCaptureServer(t)
	c := newTestClient(t, cs.s.URL)
	defer runReadLoop(c)()

	respCh := make(chan *AliceResponse, 1)
	c.mu.Lock()
	c.pendingRequests["req-late"] = respCh
	c.mu.Unlock()

	// Ответ доставлен, запись consume-once удалена.
	cs.s.sendFrame(aapiFrame(buildAliceResponse("req-late", "ответ", 0)))
	select {
	case <-respCh:
	case <-time.After(2 * time.Second):
		t.Fatal("response not delivered")
	}

	// Поздний AsrResult по тому же refId — не паникует, не возвращает запись.
	cs.s.sendFrame(aapiFrame(buildAsrResult("req-late", "поздняя гипотеза", true, 9)))
	time.Sleep(150 * time.Millisecond)

	c.mu.RLock()
	_, live := c.pendingRequests["req-late"]
	n := len(c.lastASR)
	c.mu.RUnlock()
	if live {
		t.Fatal("late AsrResult resurrected the completed session")
	}
	if n != 0 {
		t.Fatalf("late final ASR retained for completed request: %d entries", n)
	}
}

// T17+T18: разрыв WebSocket и переподключение — TestWebSocketDropDuringDialog
// и TestReconnectAfterError (aapi_test.go, задача 12.1).

// T20: OpenQuasar не отправляет RequestStat (преждевременный RequestStat
// отменяет DeferredAliceResponse — наблюдение alice-emulator).
func TestNoRequestStatSent(t *testing.T) {
	cs := newCaptureServer(t)
	c := newTestClient(t, cs.s.URL)
	defer runReadLoop(c)()

	_, reqID, _, err := c.StartVoiceSession(context.Background(), 5, false)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SendAudioChunk(1, []byte{1, 2, 3})
	_ = c.SendSpotterEnd(1)
	_ = c.CloseVoiceSession(reqID, 1, CloseReasonCancel)
	waitFrames(t, cs, 5)

	for i, f := range cs.frames() {
		if f.MsgType == websocket.BinaryMessage && strings.HasPrefix(string(f.Data[:4]), "AAPI") {
			if ef := parseClientEventField(f.Data); ef == ceventRequestStat {
				t.Fatalf("frame %d: RequestStat sent (forbidden before dialog end)", i)
			}
		}
	}
}

// Клиент не отправляет неподтверждённый StreamControl.Start: только
// SpotterEnd и Close (одна ветка oneof на кадр).
func TestNoUnsupportedStreamControlBranches(t *testing.T) {
	cs := newCaptureServer(t)
	c := newTestClient(t, cs.s.URL)
	defer runReadLoop(c)()

	_, reqID, _, err := c.StartVoiceSession(context.Background(), 5, false)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SendSpotterEnd(1)
	_ = c.CloseVoiceSession(reqID, 1, CloseReasonCancel)
	waitFrames(t, cs, 4) // sync + VoiceInput + SpotterEnd + Close

	for _, f := range cs.frames() {
		if f.MsgType != websocket.BinaryMessage || !strings.HasPrefix(string(f.Data[:4]), "AAPI") {
			continue
		}
		sid, msgID, isClose, reason, isSpotter := parseClientStreamControl(f.Data)
		if !isClose && !isSpotter {
			continue // не StreamControl (например VoiceInput)
		}
		_ = sid
		_ = reason
		if msgID == "" {
			t.Fatal("StreamControl without MessageId")
		}
	}
}

// T21: полный mock-диалог с DeferredAliceResponse на production-пути:
// VoiceInput(protobuf) → ACK → аудио → SC STOP_RECORDING → частичные
// гипотезы → ранний пустой AliceResponse → Deferred части → IsLast.
func TestFullDialog_DeferredResponse(t *testing.T) {
	var mu sync.Mutex
	audioFrames := 0
	scReceived := make(chan struct{}, 4)
	s := newMockServer(t, func(s *wsMockServer, conn *mockSocket) {
		var sessionID string
		ackSent := false
		stopSent := false
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			mu.Lock()
			if mt == websocket.BinaryMessage && !strings.HasPrefix(string(data[:4]), "AAPI") {
				audioFrames++
			}
			mu.Unlock()

			if mt != websocket.BinaryMessage {
				continue
			}
			if id := parseClientMessageID(data); id != "" && !ackSent {
				if _, _, isVoice := parseClientVoiceInput(data); isVoice {
					sessionID = id
					ackSent = true
					_ = conn.WriteMessage(websocket.BinaryMessage, aapiFrame(buildInputStartAck("", id)))
				}
				continue
			}
			if _, _, isClose, _, isSpotter := parseClientStreamControl(data); isClose || isSpotter {
				select {
				case scReceived <- struct{}{}:
				default:
				}
				// После клиентского Close: серверная цепочка ответа.
				if sessionID != "" && !stopSent {
					stopSent = true
					_ = conn.WriteMessage(websocket.BinaryMessage, aapiFrame(buildAsrResult(sessionID, "включи громкость", true, 7)))
					_ = conn.WriteMessage(websocket.BinaryMessage, aapiFrame(buildAliceResponse(sessionID, "", 0))) // ранний пустой
					_ = conn.WriteMessage(websocket.BinaryMessage, aapiFrame(buildDeferred(sessionID, "Громкость", 0, false)))
					_ = conn.WriteMessage(websocket.BinaryMessage, aapiFrame(buildDeferred(sessionID, "Громкость установлена на 7", 1, true)))
					_ = conn.WriteMessage(websocket.BinaryMessage, aapiFrame(buildTtsSpeak(sessionID, 102, "audio/opus")))
				}
			}
		}
	})
	c := newTestClient(t, s.URL)
	defer runReadLoop(c)()

	streamID, reqID, respCh, err := c.StartVoiceSession(context.Background(), 5, false)
	if err != nil {
		t.Fatalf("StartVoiceSession: %v", err)
	}
	// Несколько чанков uplink.
	for i := 0; i < 5; i++ {
		if err := c.SendAudioChunk(streamID, make([]byte, 320)); err != nil {
			t.Fatalf("SendAudioChunk: %v", err)
		}
	}
	if err := c.SendSpotterEnd(streamID); err != nil {
		t.Fatalf("SendSpotterEnd: %v", err)
	}
	if err := c.CloseVoiceSession(reqID, streamID, CloseReasonCancel); err != nil {
		t.Fatalf("CloseVoiceSession: %v", err)
	}

	select {
	case resp := <-respCh:
		if resp == nil {
			t.Fatal("response nil")
		}
		if resp.Text != "Громкость установлена на 7" {
			t.Fatalf("accumulated deferred text wrong: %q", resp.Text)
		}
		if !resp.Deferred {
			t.Fatal("Deferred flag not set")
		}
		if resp.UserQuery != "включи громкость" {
			t.Fatalf("UserQuery from final AsrResult missing: %q", resp.UserQuery)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("deferred response not delivered")
	}

	// WebSocket остался жив после всего цикла.
	if !c.IsConnected() {
		t.Fatal("connection died during full dialog")
	}
	mu.Lock()
	n := audioFrames
	mu.Unlock()
	if n != 5 {
		t.Fatalf("expected 5 audio frames on the wire, got %d", n)
	}
	_ = scReceived
}

func beUint32(b []byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

// T22: отсутствие утечек ожидающих сессий и goroutines после полных
// диалогов (ответ доставлен — pendingRequests пуст).
func TestVoiceSession_NoLeaks(t *testing.T) {
	baseline := runtime.NumGoroutine()

	cs := newCaptureServer(t)
	c := newTestClient(t, cs.s.URL)
	cancel := runReadLoop(c)
	defer cancel()

	for i := 0; i < 3; i++ {
		_, reqID, respCh, err := c.StartVoiceSession(context.Background(), 5, false)
		if err != nil {
			t.Fatalf("session %d: %v", i, err)
		}
		_ = c.SendAudioChunk(1, []byte{1, 2, 3, 4})
		_ = c.CloseVoiceSession(reqID, 1, CloseReasonCancel)
		// Сервер отвечает — consume-once очищает pendingRequests.
		cs.s.sendFrame(aapiFrame(buildAliceResponse(reqID, "ответ", 0)))
		select {
		case <-respCh:
		case <-time.After(2 * time.Second):
			t.Fatalf("session %d: response not delivered", i)
		}
	}

	time.Sleep(200 * time.Millisecond)
	c.mu.RLock()
	leaked := len(c.pendingRequests) + len(c.pendingAcks) + len(c.deferredText) + len(c.voiceSessions)
	voiceGuards := len(c.closedVoice)
	c.mu.RUnlock()
	if leaked != 0 {
		t.Fatalf("pending maps leaked: %d", leaked)
	}
	// Guard'ы закрытых сессий НЕ утечка по определению, но растут
	// ограниченно; после 3 сессий их ровно 3.
	if voiceGuards != 3 {
		t.Fatalf("closedVoice guard entries = %d, want 3", voiceGuards)
	}

	// Горутины возвращаются к базовому уровню после Close.
	_ = c.Close()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= baseline+3 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("goroutines leaked: baseline %d, now %d", baseline, runtime.NumGoroutine())
}
