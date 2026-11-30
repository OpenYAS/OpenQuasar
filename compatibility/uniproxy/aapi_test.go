package uniproxy

// Детерминированные тесты входящего протокола UniProxy/AAPI (задача 12.1).
// Синтетические protobuf-кадры строятся по подтверждённым номерам полей
// дескриптора NAlice.NAliceApi (см. docs/audit/UNIPROXY_PROTOCOL_AUDIT.md).
// Все тесты идут через production-путь: реальный client.readLoop поверх
// mock WebSocket-сервера, а не только функцию декодирования.

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// ── Построители синтетических protobuf-сообщений ───────────────────────────

// aapiFrame оборачивает TServerMessage в бинарный AAPI-кадр.
func aapiFrame(body []byte) []byte { return EncodeControlFrame(body) }

// tsmHeader строит TEventHeader: MessageId=1, RefMessageId=2, StreamId=4.
func tsmHeader(msgID, refID string, streamID uint64) []byte {
	var h []byte
	if msgID != "" {
		h = appendString(h, 1, msgID)
	}
	if refID != "" {
		h = appendString(h, 2, refID)
	}
	if streamID > 0 {
		h = appendVarint(h, 4, streamID)
	}
	return h
}

// tEvent собирает тело TEvent: Header=1 { MessageId=1, RefMessageId=2, StreamId=4 },
// затем <oneof поле>=N (без внешней обёртки TServerMessage).
func tEvent(header []byte, oneofField int, oneofBody []byte) []byte {
	var ev []byte
	ev = appendBytes(ev, 1, header)
	if oneofField > 0 {
		ev = appendBytes(ev, uint32(oneofField), oneofBody)
	}
	return ev
}

// tsmEvent собирает TServerMessage: Event=1 { ...tEvent }.
func tsmEvent(header []byte, oneofField int, oneofBody []byte) []byte {
	var msg []byte
	msg = appendBytes(msg, 1, tEvent(header, oneofField, oneofBody))
	return msg
}

// buildInputStartAck: TInputStartAck{RequestStartTime=1}.
func buildInputStartAck(msgID, refID string) []byte {
	var ack []byte
	ack = appendVarint(ack, 1, 12345) // RequestStartTime
	return tsmEvent(tsmHeader(msgID, refID, 0), teventInputStartAck, ack)
}

// buildAsrResult: TAsrResult{MessagesCount=2, EndOfUtt=3, Recognition=4{Normalized=3}, Aggregated=15{RecognizedText=2}}.
func buildAsrResult(refID, text string, endOfUtt bool, msgCount uint64) []byte {
	var asr []byte
	asr = appendVarint(asr, 2, msgCount) // MessagesCount
	if endOfUtt {
		asr = appendVarint(asr, 3, 1) // EndOfUtt
	}
	if text != "" {
		var rec []byte
		rec = appendString(rec, 3, text) // TAsrRecognition.Normalized
		asr = appendBytes(asr, 4, rec)   // Recognition[]
		var aggr []byte
		aggr = appendString(aggr, 2, text) // AggregatedRecognition.RecognizedText
		asr = appendBytes(asr, 15, aggr)
	}
	return tsmEvent(tsmHeader("", refID, 0), teventAsrResult, asr)
}

// buildAliceResponse: TAliceResponseProto{VoiceResponse=2{OutputSpeech=1{Text=2}}}.
func buildAliceResponse(refID, text string, streamID uint64) []byte {
	var os []byte
	os = appendString(os, 2, text) // TOutputSpeech.Text
	var vr []byte
	vr = appendBytes(vr, 1, os) // TVoiceResponse.OutputSpeech = 1
	var alice []byte
	alice = appendBytes(alice, 2, vr) // TAliceResponseProto.VoiceResponse = 2
	return tsmEvent(tsmHeader("", refID, streamID), teventAliceResponse, alice)
}

// buildAliceResponseCard: текст в карточке Response.Cards[].TextCard.Text.
func buildAliceResponseCard(refID, text string) []byte {
	var tc []byte
	tc = appendString(tc, 1, text) // TTextCard.Text
	var card []byte
	card = appendBytes(card, 2, tc) // TCard.TextCard
	var resp []byte
	resp = appendBytes(resp, 1, card) // TResponse.Cards[]
	var msg []byte
	msg = appendBytes(msg, 3, resp) // AliceResponse.Response
	return tsmEvent(tsmHeader("", refID, 0), teventAliceResponse, msg)
}

// buildDeferred: TDeferedAliceResponseProto{BaseResponse=1{Text=1}, PartialNum=3, IsLast=4, RequestId=6}.
func buildDeferred(refID, text string, partialNum uint64, isLast bool) []byte {
	var br []byte
	br = appendString(br, 1, text) // TBaseResponse.Text
	var d []byte
	d = appendBytes(d, 1, br)          // BaseResponse
	d = appendVarint(d, 3, partialNum) // ResponsePartialNum
	if isLast {
		d = appendVarint(d, 4, 1) // IsLast
	}
	d = appendString(d, 6, "req-"+refID) // RequestId
	return tsmEvent(tsmHeader("", refID, 0), teventDeferredAliceResponse, d)
}

// buildTtsSpeak: TTtsSpeak{Format=1}; канал — Header.StreamId (4).
func buildTtsSpeak(refID string, streamID uint64, format string) []byte {
	var tts []byte
	tts = appendString(tts, 1, format) // Format
	return tsmEvent(tsmHeader("", refID, streamID), teventTtsSpeak, tts)
}

// buildInvalidAuth: TInvalidAuth{} (пустое сообщение).
func buildInvalidAuth(refID string) []byte {
	return tsmEvent(tsmHeader("", refID, 0), teventInvalidAuth, nil)
}

// buildUnknownEvent: событие с произвольным (не поддерживаемым) номером поля.
func buildUnknownEvent(fieldNum uint32, refID string) []byte {
	return tsmEvent(tsmHeader("", refID, 0), int(fieldNum), []byte{})
}

// buildStreamControlClose: TServerMessage{StreamControl=2{StreamId=1, MessageId=2, Close=3{Reason=1}}}.
// ВАЖНО: StreamControl — соседнее поле TServerMessage, не внутри Event.
func buildStreamControlClose(streamID uint64, reason int64, msgID string) []byte {
	var closeMsg []byte
	closeMsg = appendVarint(closeMsg, 1, uint64(reason)) // TActionClose.Reason
	var sc []byte
	sc = appendVarint(sc, 1, streamID) // StreamId
	sc = appendString(sc, 2, msgID)    // MessageId
	sc = appendBytes(sc, 3, closeMsg)  // Close (oneof Action)
	var msg []byte
	msg = appendBytes(msg, 2, sc) // TServerMessage.StreamControl (НЕ Event)
	return msg
}

// buildStreamControlSpotterEnd: StreamControl=2{StreamId=1, SpotterEnd=4{}}.
func buildStreamControlSpotterEnd(streamID uint64) []byte {
	var sc []byte
	sc = appendVarint(sc, 1, streamID)
	sc = appendBytes(sc, 4, []byte{}) // SpotterEnd (oneof Action)
	var msg []byte
	msg = appendBytes(msg, 2, sc)
	return msg
}

// ── Инфраструктура mock WS-сервера ─────────────────────────────────────────

// wsMockServer принимает соединения и исполняет сценарий в горутине.
type wsMockServer struct {
	*httptest.Server
	connMu   sync.Mutex
	conns    int
	connCh   chan struct{} // сигнал о каждом новом соединении
	messages chan wsIn     // всё, что прислал клиент
	active   *mockPeer
	t        *testing.T
}

// Gorilla permits a single writer per socket. Serialize injected events
// and replies written by the mock handler on that same connection.
type mockSocket struct {
	*websocket.Conn
	writeMu sync.Mutex
}

func (c *mockSocket) WriteMessage(kind int, data []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.Conn.WriteMessage(kind, data)
}

type mockPeer struct {
	send chan []byte
	done chan struct{}
}

type wsIn struct {
	Kind int
	Data []byte
}

func newMockServer(t *testing.T, handle func(s *wsMockServer, conn *mockSocket)) *wsMockServer {
	t.Helper()
	s := &wsMockServer{
		connCh:   make(chan struct{}, 16),
		messages: make(chan wsIn, 256),
		t:        t,
	}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		socket, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		conn := &mockSocket{Conn: socket}
		peer := &mockPeer{send: make(chan []byte, 64), done: make(chan struct{})}
		s.connMu.Lock()
		s.conns++
		s.active = peer
		s.connMu.Unlock()
		select {
		case s.connCh <- struct{}{}:
		default:
		}
		writerDone := make(chan struct{})
		defer func() {
			close(peer.done)
			_ = conn.Close()
			<-writerDone
		}()
		go func() {
			defer close(writerDone)
			for {
				select {
				case <-peer.done:
					return
				case frame := <-peer.send:
					if err := conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
						return
					}
				}
			}
		}()
		if handle != nil {
			handle(s, conn)
			return
		}
		// Дефолтный сценарий: соединение держится открытым до разрыва,
		// кадры клиента собираются для инспекции.
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			select {
			case s.messages <- wsIn{Kind: mt, Data: data}:
			default:
			}
		}
	}))
	t.Cleanup(s.Close)
	return s
}

// sendFrame инъектирует кадр «с сервера» клиенту (production-направление:
// именно так входящие события достигают readLoop клиента).
func (s *wsMockServer) sendFrame(data []byte) {
	s.t.Helper()
	s.connMu.Lock()
	peer := s.active
	s.connMu.Unlock()
	if peer == nil {
		select {
		case <-s.connCh:
		case <-time.After(3 * time.Second):
			s.t.Fatal("no mock websocket")
		}
		s.connMu.Lock()
		peer = s.active
		s.connMu.Unlock()
	}
	select {
	case peer.send <- data:
	case <-peer.done:
		s.t.Fatal("mock websocket closed before frame delivery")
	case <-time.After(3 * time.Second):
		s.t.Fatal("mock websocket writer did not accept frame")
	}
}

// lastMessageIDOf извлекает messageId из JSON-события клиента
// (VoiceInput/TextInput отправляются текстовыми JSON-кадрами).
func lastMessageIDOf(data []byte) string {
	var env EventEnvelope
	if json.Unmarshal(data, &env) != nil {
		return ""
	}
	return env.Event.Header.MessageID
}

// parseClientMessageID извлекает MessageId (Header.MessageId, поле 1) из
// бинарного AAPI-кадра клиента: TClientMessage{Event=1{TEvent{Header=1{MessageId=1}}}}.
// Используется mock-сервером для корреляции ACK/ответов с VoiceInput/TextInput.
func parseClientMessageID(data []byte) string {
	frame, err := DecodeFrame(data)
	if err != nil || !frame.IsControl {
		return ""
	}
	root, err := ParseProtoFields(frame.Payload)
	if err != nil {
		return ""
	}
	for _, f := range root {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		ev, err := ParseProtoFields(f.Value)
		if err != nil {
			continue
		}
		for _, ef := range ev {
			if ef.Num != 1 || ef.Wire != 2 { // Header
				continue
			}
			hdr, err := ParseProtoFields(ef.Value)
			if err != nil {
				continue
			}
			for _, hf := range hdr {
				if hf.Num == 1 && hf.Wire == 2 {
					return string(hf.Value)
				}
			}
		}
	}
	return ""
}

// parseClientEventField возвращает номер первого не-Header поля события
// клиента (2=TextInput, 3=VoiceInput, 28=RequestStat) в бинарном AAPI-кадре.
func parseClientEventField(data []byte) uint32 {
	frame, err := DecodeFrame(data)
	if err != nil || !frame.IsControl {
		return 0
	}
	root, err := ParseProtoFields(frame.Payload)
	if err != nil {
		return 0
	}
	for _, f := range root {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		ev, err := ParseProtoFields(f.Value)
		if err != nil {
			continue
		}
		for _, ef := range ev {
			if ef.Num != 1 { // Header = 1; событие — любое другое поле
				return ef.Num
			}
		}
	}
	return 0
}

// parseClientVoiceInput декодирует VoiceInput из бинарного AAPI-кадра:
// Header.StreamId, Format и признак VoiceInput (поле 3, не 2).
func parseClientVoiceInput(data []byte) (streamID uint64, format string, isVoiceInput bool) {
	frame, err := DecodeFrame(data)
	if err != nil || !frame.IsControl {
		return 0, "", false
	}
	root, err := ParseProtoFields(frame.Payload)
	if err != nil {
		return 0, "", false
	}
	for _, f := range root {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		ev, err := ParseProtoFields(f.Value)
		if err != nil {
			continue
		}
		for _, ef := range ev {
			switch {
			case ef.Num == 1 && ef.Wire == 2: // Header
				hdr, err := ParseProtoFields(ef.Value)
				if err == nil {
					for _, hf := range hdr {
						if hf.Num == 4 && hf.Wire == 0 {
							streamID = hf.Varint
						}
					}
				}
			case ef.Num == 3 && ef.Wire == 2: // VoiceInput
				isVoiceInput = true
				req, err := ParseProtoFields(ef.Value)
				if err == nil {
					for _, rf := range req {
						if rf.Num == arpFieldFormat && rf.Wire == 2 {
							format = string(rf.Value)
						}
					}
				}
			}
		}
	}
	return streamID, format, isVoiceInput
}

// parseClientStreamControl декодирует исходящий StreamControl клиента:
// StreamId, MessageId, признак Close и его Reason, признак SpotterEnd.
func parseClientStreamControl(data []byte) (streamID uint64, msgID string, isClose bool, reason int64, isSpotterEnd bool) {
	frame, err := DecodeFrame(data)
	if err != nil || !frame.IsControl {
		return
	}
	root, err := ParseProtoFields(frame.Payload)
	if err != nil {
		return
	}
	for _, f := range root {
		if f.Num != tsmFieldStreamControl || f.Wire != 2 {
			continue
		}
		sc, err := ParseProtoFields(f.Value)
		if err != nil {
			continue
		}
		for _, sf := range sc {
			switch {
			case sf.Num == scFieldStreamID && sf.Wire == 0:
				streamID = sf.Varint
			case sf.Num == scFieldMessageID && sf.Wire == 2:
				msgID = string(sf.Value)
			case sf.Num == scFieldClose && sf.Wire == 2:
				isClose = true
				if cl, err := ParseProtoFields(sf.Value); err == nil {
					for _, cf := range cl {
						if cf.Num == 1 && cf.Wire == 0 {
							reason = int64(cf.Varint)
						}
					}
				}
			case sf.Num == scFieldSpotterEnd && sf.Wire == 2:
				isSpotterEnd = true
			}
		}
	}
	return
}

func newTestClient(t *testing.T, srvURL string) *Client {
	t.Helper()
	c := NewClient(Config{URL: "ws" + strings.TrimPrefix(srvURL, "http"), Token: "test-token", DeviceID: "dev-12"})
	if err := c.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func runReadLoop(c *Client) context.CancelFunc {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.readLoop(ctx)
	}()
	return func() { cancel(); <-done }
}

// ── Тесты 1–5: кадрирование и устойчивость к повреждениям ──────────────────

// T1: корректный AAPI-заголовок + protobuf доходит и распознаётся.
func TestAAPI_ValidFrameRoundTrip(t *testing.T) {
	ev, err := ParseServerMessage(aapiFrame(buildInputStartAck("m1", "r1"))[4:])
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if ev.Kind != KindInputStartAck || ev.RefMessageID != "r1" || ev.MessageID != "m1" {
		t.Fatalf("unexpected event: %+v", ev)
	}
}

// T2: повреждённый AAPI-protobuf не роняет readLoop; следующий кадр обрабатывается.
func TestAAPI_CorruptedPayloadDoesNotKillLoop(t *testing.T) {
	s := newMockServer(t, nil)
	c := newTestClient(t, s.URL)
	defer runReadLoop(c)()

	acked := make(chan struct{}, 1)
	c.SetOnASRResult(func(ev ServerEvent) { acked <- struct{}{} })

	// Повреждённый protobuf: тег с обрезанным varint-телом.
	s.sendFrame(aapiFrame([]byte{0x0A, 0xFF}))
	// Валидный кадр следом — должен быть обработан.
	s.sendFrame(aapiFrame(buildAsrResult("r", "привет", true, 1)))

	select {
	case <-acked:
		// повреждение пережито, валидный кадр дошёл
	case <-time.After(2 * time.Second):
		t.Fatal("readLoop died or valid frame lost after corrupted payload")
	}
}

// T3: неполный (обрезанный) protobuf — ошибка декодирования без паники.
func TestAAPI_TruncatedProtobuf(t *testing.T) {
	full := buildAliceResponse("r", "текст", 0)
	truncated := full[:len(full)/2]
	if _, err := ParseServerMessage(truncated); err == nil {
		t.Fatal("expected decode error for truncated protobuf")
	}
	s := newMockServer(t, nil)
	c := newTestClient(t, s.URL)
	defer runReadLoop(c)()

	acked := make(chan struct{}, 1)
	c.SetOnASRResult(func(ev ServerEvent) { acked <- struct{}{} })
	s.sendFrame(aapiFrame(truncated))
	s.sendFrame(aapiFrame(buildAsrResult("r", "после обрыва", true, 1)))
	select {
	case <-acked:
	case <-time.After(2 * time.Second):
		t.Fatal("connection did not survive truncated protobuf")
	}
}

// T4: неизвестное protobuf-поле верхнего уровня не ломает разбор.
func TestAAPI_UnknownTopLevelField(t *testing.T) {
	// TServerMessage с неизвестным полем 99 + валидным Event (оба — поля
	// верхнего уровня TServerMessage, без двойной обёртки).
	var msg []byte
	msg = appendBytes(msg, 99, []byte{0xDE, 0xAD})
	msg = appendBytes(msg, 1, tEvent(tsmHeader("", "r", 0), teventInputStartAck, appendVarint(nil, 1, 7)))
	ev, err := ParseServerMessage(msg)
	if err != nil {
		t.Fatalf("unknown top-level field must not fail parse: %v", err)
	}
	if ev.Kind != KindInputStartAck {
		t.Fatalf("event lost: %+v", ev)
	}
}

// T5: неизвестный тип события (не из 25 oneof-полей) — фиксируется как
// Unknown (диагностика с номером поля), соединение живёт, другие события
// обрабатываются.
func TestAAPI_UnknownEventTypeIgnoredWithDiagnostics(t *testing.T) {
	// Семантика разбора: Kind=Unknown, номер поля сохранён для лога.
	ev, err := ParseServerMessage(buildUnknownEvent(20, "r1"))
	if err != nil {
		t.Fatal(err)
	}
	if ev.Kind != KindUnknown || ev.UnknownField != 20 {
		t.Fatalf("expected Unknown(20), got %+v", ev)
	}

	// Production-путь: кадр с неизвестным событием не роняет readLoop.
	s := newMockServer(t, nil)
	c := newTestClient(t, s.URL)
	defer runReadLoop(c)()

	got := make(chan struct{}, 1)
	c.SetOnASRResult(func(ev ServerEvent) { got <- struct{}{} })

	s.sendFrame(aapiFrame(buildUnknownEvent(20, "r1")))
	s.sendFrame(aapiFrame(buildAsrResult("r2", "жив", true, 1)))

	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("readLoop died after unknown event or valid frame lost")
	}
}

// ── Тесты 6–7: InputStartAck ────────────────────────────────────────────────

// T6: бинарный InputStartAck разблокирует РОВНО ту сессию, чей messageId
// указан в RefMessageId (production-путь: JSON VoiceInput → proto ACK).
func TestInputStartAck_UnblocksOwningSession(t *testing.T) {
	s := newMockServer(t, func(s *wsMockServer, conn *mockSocket) {
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if mt == websocket.BinaryMessage {
				// VoiceInput теперь protobuf: MessageId из Header.MessageId.
				if id := parseClientMessageID(data); id != "" {
					_ = conn.WriteMessage(websocket.BinaryMessage, aapiFrame(buildInputStartAck("", id)))
				}
			}
		}
	})
	c := newTestClient(t, s.URL)
	defer runReadLoop(c)()

	start := time.Now()
	_, _, _, err := c.StartVoiceSession(context.Background(), 5, false)
	if err != nil {
		t.Fatalf("StartVoiceSession: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 1200*time.Millisecond {
		t.Fatalf("ACK did not unlock the session in time: %v (fallback timeout is 1.5s)", elapsed)
	}
}

// T7: ACK чужой сессии не разблокирует текущую — вторая сессия завершается
// только по своему 1.5-секундному таймауту.
func TestInputStartAck_ForeignAckDoesNotUnlock(t *testing.T) {
	var mu sync.Mutex
	var firstID string
	s := newMockServer(t, func(s *wsMockServer, conn *mockSocket) {
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if mt == websocket.BinaryMessage {
				if id := parseClientMessageID(data); id != "" {
					mu.Lock()
					if firstID == "" {
						firstID = id
					}
					target := firstID // ACK всегда для ПЕРВОЙ сессии
					mu.Unlock()
					_ = conn.WriteMessage(websocket.BinaryMessage, aapiFrame(buildInputStartAck("", target)))
				}
			}
		}
	})
	c := newTestClient(t, s.URL)
	defer runReadLoop(c)()

	_, _, _, err := c.StartVoiceSession(context.Background(), 5, false)
	if err != nil {
		t.Fatalf("first session: %v", err)
	}
	start := time.Now()
	_, _, _, err = c.StartVoiceSession(context.Background(), 5, false)
	if err != nil {
		t.Fatalf("second session: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 1300*time.Millisecond {
		t.Fatalf("foreign ACK unlocked the session too fast: %v", elapsed)
	}
}

// ── Тесты 8–10: AsrResult ───────────────────────────────────────────────────

// T8: промежуточная гипотеза доходит колбэком, не завершает сессию
// и не маршрутизируется как команда.
func TestAsrResult_PartialDeliveredNotTerminal(t *testing.T) {
	s := newMockServer(t, nil)
	c := newTestClient(t, s.URL)
	cancel := runReadLoop(c)
	defer cancel()

	var asrEv []ServerEvent
	var mu sync.Mutex
	c.SetOnASRResult(func(ev ServerEvent) {
		mu.Lock()
		asrEv = append(asrEv, ev)
		mu.Unlock()
	})

	// Регистрируем «сессию» вручную: ответа ждать не должны.
	respCh := make(chan *AliceResponse, 1)
	c.mu.Lock()
	c.pendingRequests["req-asr"] = respCh
	c.mu.Unlock()

	s.sendFrame(aapiFrame(buildAsrResult("req-asr", "ско", false, 3)))

	deadline := time.Now().Add(2 * time.Second)
	got := false
	for time.Now().Before(deadline) && !got {
		mu.Lock()
		got = len(asrEv) > 0
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	if !got {
		t.Fatal("partial AsrResult did not reach the callback")
	}
	mu.Lock()
	ev := asrEv[0]
	mu.Unlock()
	if ev.ASR == nil || ev.ASR.EndOfUtt || ev.ASR.Text != "ско" {
		t.Fatalf("unexpected partial: %+v", ev.ASR)
	}
	// Сессия не завершена промежуточной гипотезой.
	select {
	case resp := <-respCh:
		t.Fatalf("partial AsrResult must not complete the session: %+v", resp)
	case <-time.After(300 * time.Millisecond):
	}
	// Текст частичной гипотезы попадает в lastASR (для UserQuery).
	if q := c.userQueryFor("req-asr"); q != "ско" {
		t.Fatalf("lastASR not updated by partial: %q", q)
	}
}

// T9: финальный AsrResult доходит с EndOfUtt=true и сохраняется как UserQuery.
func TestAsrResult_FinalDelivered(t *testing.T) {
	s := newMockServer(t, nil)
	c := newTestClient(t, s.URL)
	defer runReadLoop(c)()

	got := make(chan ServerEvent, 4)
	queryAtCallback := make(chan string, 1)
	c.SetOnASRResult(func(ev ServerEvent) {
		queryAtCallback <- c.userQueryFor(ev.RefMessageID)
		got <- ev
	})
	c.mu.Lock()
	c.pendingRequests["req-f"] = make(chan *AliceResponse, 1)
	c.mu.Unlock()
	s.sendFrame(aapiFrame(buildAsrResult("req-f", "сколько времени", true, 5)))

	select {
	case ev := <-got:
		if !ev.ASR.EndOfUtt || ev.ASR.Text != "сколько времени" {
			t.Fatalf("unexpected final: %+v", ev.ASR)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("final AsrResult did not arrive")
	}
	if q := <-queryAtCallback; q != "сколько времени" {
		t.Fatalf("final text not stored: %q", q)
	}
}

// T10: пустой финальный ASR (endpoint) не затирает последнюю непустую гипотезу.
func TestAsrResult_EmptyFinalKeepsLastPartial(t *testing.T) {
	s := newMockServer(t, nil)
	c := newTestClient(t, s.URL)
	defer runReadLoop(c)()

	var events []ServerEvent
	var mu sync.Mutex
	c.SetOnASRResult(func(ev ServerEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	c.mu.Lock()
	c.pendingRequests["req-e"] = make(chan *AliceResponse, 1)
	c.mu.Unlock()
	s.sendFrame(aapiFrame(buildAsrResult("req-e", "перев", false, 2)))
	time.Sleep(100 * time.Millisecond)
	s.sendFrame(aapiFrame(buildAsrResult("req-e", "", true, 3)))

	deadline := time.Now().Add(2 * time.Second)
	finalSeen := false
	for time.Now().Before(deadline) && !finalSeen {
		mu.Lock()
		for _, ev := range events {
			if ev.ASR != nil && ev.ASR.EndOfUtt {
				finalSeen = true
			}
		}
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	if !finalSeen {
		t.Fatal("empty final did not arrive via callback")
	}
	if q := c.userQueryFor("req-e"); q != "перев" {
		t.Fatalf("empty final must not overwrite last non-empty hypothesis, got %q", q)
	}
}

// ── Тесты 11–12: StreamControl ──────────────────────────────────────────────

// T11: серверный Close (STOP_RECORDING) доходит с корректными Kind/Reason.
func TestStreamControl_CloseDelivered(t *testing.T) {
	s := newMockServer(t, nil)
	c := newTestClient(t, s.URL)
	defer runReadLoop(c)()

	got := make(chan StreamControlPayload, 4)
	c.SetOnStreamControl(func(sc StreamControlPayload) { got <- sc })
	s.sendFrame(aapiFrame(buildStreamControlClose(1, CloseReasonStopRecording, "sc-msg-1")))

	select {
	case sc := <-got:
		if sc.Kind != StreamControlKindClose || sc.Reason != CloseReasonStopRecording || sc.StreamID != 1 || sc.MessageID != "sc-msg-1" {
			t.Fatalf("unexpected streamcontrol: %+v", sc)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("proto StreamControl.Close did not reach the callback")
	}
}

// T12: повторный StreamControl доставляется снова, двойного close-паники нет.
func TestStreamControl_RepeatedNoPanic(t *testing.T) {
	s := newMockServer(t, nil)
	c := newTestClient(t, s.URL)
	defer runReadLoop(c)()

	count := make(chan StreamControlPayload, 8)
	c.SetOnStreamControl(func(sc StreamControlPayload) { count <- sc })
	s.sendFrame(aapiFrame(buildStreamControlClose(1, CloseReasonOK, "m")))
	s.sendFrame(aapiFrame(buildStreamControlClose(1, CloseReasonOK, "m")))
	s.sendFrame(aapiFrame(buildStreamControlSpotterEnd(1)))

	n := 0
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && n < 3 {
		select {
		case <-count:
			n++
		case <-time.After(50 * time.Millisecond):
		}
	}
	if n != 3 {
		t.Fatalf("expected 3 StreamControl deliveries, got %d", n)
	}
}

// ── Тесты 13–15: AliceResponse / DeferredAliceResponse / TtsSpeak ───────────

// T13: proto AliceResponse завершает SendTextInput production-путем.
func TestAliceResponse_CompletesTextInput(t *testing.T) {
	s := newMockServer(t, func(s *wsMockServer, conn *mockSocket) {
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var id string
			if mt == websocket.TextMessage {
				id = lastMessageIDOf(data) // TextInput остаётся legacy-JSON
			} else if mt == websocket.BinaryMessage {
				id = parseClientMessageID(data)
			}
			if id != "" {
				_ = conn.WriteMessage(websocket.BinaryMessage, aapiFrame(buildAliceResponse(id, "Сейчас 12 часов дня", 102)))
			}
		}
	})
	c := newTestClient(t, s.URL)
	defer runReadLoop(c)()

	resp, err := c.SendTextInput(context.Background(), "сколько времени")
	if err != nil {
		t.Fatalf("SendTextInput: %v", err)
	}
	if resp.Text != "Сейчас 12 часов дня" {
		t.Fatalf("unexpected text: %q", resp.Text)
	}
	if resp.StreamID != 102 || !resp.HasAudio {
		t.Fatalf("expected stream 102/HasAudio, got %+v", resp)
	}
}

// T13b: текст из карточки (Response.Cards[].TextCard.Text) тоже доставляется.
func TestAliceResponse_CardText(t *testing.T) {
	resp, err := ParseServerMessage(buildAliceResponseCard("r", "Из карточки"))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "Из карточки" {
		t.Fatalf("card text lost: %q", resp.Text)
	}
}

// T14: DeferredAliceResponse — части копятся, IsLast завершает сессию
// с накопленным текстом и признаком Deferred.
func TestDeferredAliceResponse_PartsThenLast(t *testing.T) {
	s := newMockServer(t, nil)
	c := newTestClient(t, s.URL)
	defer runReadLoop(c)()

	respCh := make(chan *AliceResponse, 1)
	c.mu.Lock()
	c.pendingRequests["req-d"] = respCh
	c.mu.Unlock()

	s.sendFrame(aapiFrame(buildDeferred("req-d", "первая часть", 0, false)))
	s.sendFrame(aapiFrame(buildDeferred("req-d", "вторая часть", 1, false)))
	s.sendFrame(aapiFrame(buildDeferred("req-d", "", 2, true)))

	select {
	case resp := <-respCh:
		if resp.Text != "вторая часть" {
			t.Fatalf("accumulated text lost: %q", resp.Text)
		}
		if !resp.Deferred {
			t.Fatal("Deferred flag not set")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("DeferredAliceResponse IsLast did not complete the session")
	}
	// Накопитель очищен.
	c.mu.RLock()
	_, live := c.deferredText["req-d"]
	c.mu.RUnlock()
	if live {
		t.Fatal("deferred accumulation not cleaned up after completion")
	}
}

// T15: TtsSpeak — объявление канала: сессию НЕ завершает, текст не подменяет.
func TestTtsSpeak_DoesNotCompleteSession(t *testing.T) {
	s := newMockServer(t, nil)
	c := newTestClient(t, s.URL)
	defer runReadLoop(c)()

	respCh := make(chan *AliceResponse, 1)
	c.mu.Lock()
	c.pendingRequests["req-tts"] = respCh
	c.mu.Unlock()

	s.sendFrame(aapiFrame(buildTtsSpeak("req-tts", 102, "audio/opus")))

	select {
	case resp := <-respCh:
		t.Fatalf("TtsSpeak must not complete the session (old code delivered format %q as text)", resp.Text)
	case <-time.After(400 * time.Millisecond):
	}
	// Запрос всё ещё ожидает ответа.
	c.mu.RLock()
	_, live := c.pendingRequests["req-tts"]
	c.mu.RUnlock()
	if !live {
		t.Fatal("pending request was consumed by TtsSpeak")
	}
}

// ── Тест 16: аудиофрейм не принимается за AAPI ──────────────────────────────

func TestAudioFrameNotConfusedWithAAPI(t *testing.T) {
	s := newMockServer(t, nil)
	c := newTestClient(t, s.URL)
	defer runReadLoop(c)()

	chunks := make(chan uint32, 4)
	c.SetOnAudioChunk(func(streamID uint32, chunk []byte) { chunks <- streamID })

	// Аудиокадр: big-endian streamID=1 + PCM payload (не начинается с "AAPI").
	pcm := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08}
	s.sendFrame(EncodeAudioFrame(1, pcm))

	select {
	case id := <-chunks:
		if id != 1 {
			t.Fatalf("wrong stream id: %d", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("audio frame was not delivered as audio")
	}

	// Явная проверка кадрирования: AAPI-магия — control, иначе — аудио.
	f, err := DecodeFrame(aapiFrame(buildInputStartAck("", "")))
	if err != nil || !f.IsControl {
		t.Fatalf("AAPI frame misclassified: %+v err=%v", f, err)
	}
	f2, err := DecodeFrame(EncodeAudioFrame(7, pcm))
	if err != nil || f2.IsControl || f2.StreamID != 7 {
		t.Fatalf("audio frame misclassified: %+v err=%v", f2, err)
	}
	// Кадр короче 4 байт отклоняется.
	if _, err := DecodeFrame([]byte{0x41, 0x41}); err == nil {
		t.Fatal("short frame must be rejected")
	}
	// Big-endian streamID в аудиофрейме (не little-endian).
	raw := make([]byte, 8)
	binary.BigEndian.PutUint32(raw[:4], 0x01020304)
	f3, _ := DecodeFrame(raw)
	if f3.StreamID != 0x01020304 {
		t.Fatalf("streamID endianness broken: %x", f3.StreamID)
	}
}

// ── Тест 17: отмена во время ожидания ACK ───────────────────────────────────

func TestStartVoiceSession_CancelDuringAckWait(t *testing.T) {
	s := newMockServer(t, nil) // сервер молчит: ACK не приходит
	c := newTestClient(t, s.URL)
	defer runReadLoop(c)()

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, _, _, err := c.StartVoiceSession(ctx, 5, false)
		errCh <- err
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()

	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("expected cancellation error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("StartVoiceSession did not return after cancellation")
	}

	// Поздний ACK после отмены — no-op без паники.
	c.mu.RLock()
	var id string
	for k := range c.lastASR { // произвольный несуществующий refID безопасен
		id = k
		break
	}
	c.mu.RUnlock()
	_ = id
	c.notifyAck("never-registered")
	c.dispatchServerEvent(&ServerEvent{Kind: KindInputStartAck, RefMessageID: "cancelled-session"}, 0)
}

// ── Тест 18: разрыв WebSocket во время диалога ──────────────────────────────

func TestWebSocketDropDuringDialog(t *testing.T) {
	closeConn := make(chan struct{})
	s := newMockServer(t, func(s *wsMockServer, conn *mockSocket) {
		<-closeConn
		_ = conn.Close() // рвём соединение при активном диалоге
	})
	c := newTestClient(t, s.URL)
	cancel := runReadLoop(c)
	defer cancel()

	respCh := make(chan *AliceResponse, 1)
	c.mu.Lock()
	c.pendingRequests["req-drop"] = respCh
	c.mu.Unlock()

	close(closeConn) // сервер рвёт соединение

	select {
	case resp := <-respCh:
		if resp != nil {
			t.Fatalf("expected nil (disconnect marker), got %+v", resp)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("pending request not resolved after WS drop")
	}
	c.mu.RLock()
	n := len(c.pendingRequests)
	c.mu.RUnlock()
	if n != 0 {
		t.Fatalf("pendingRequests leaked after disconnect: %d", n)
	}
}

// ── Тест 19: переподключение после разрыва ──────────────────────────────────

func TestReconnectAfterError(t *testing.T) {
	var mu sync.Mutex
	conns := 0
	s := newMockServer(t, func(s *wsMockServer, conn *mockSocket) {
		mu.Lock()
		conns++
		n := conns
		mu.Unlock()
		if n == 1 {
			// Первое соединение: дожидаемся первого кадра клиента
			// (SynchronizeState) и рвём связь — клиент должен переподключиться.
			_, _, _ = conn.ReadMessage()
			_ = conn.Close()
			return
		}
		// Второе соединение держим открытым.
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})

	c := NewClient(Config{URL: "ws" + strings.TrimPrefix(s.URL, "http"), Token: "t", DeviceID: "d"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	defer func() { _ = c.Close() }()

	// Ждём второго соединения (после разрыва первого и reconnect backoff).
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := conns
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	mu.Lock()
	n := conns
	mu.Unlock()
	if n < 2 {
		t.Fatalf("client did not reconnect after error (connections: %d)", n)
	}
}

// ── Тест 20: отсутствие утечек goroutines и pending requests ────────────────

func TestNoGoroutineOrPendingLeaks(t *testing.T) {
	baseline := runtime.NumGoroutine()

	s := newMockServer(t, func(s *wsMockServer, conn *mockSocket) {
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})
	c := newTestClient(t, s.URL)
	cancel := runReadLoop(c)

	// Несколько незавершённых сессий (ответ не придёт).
	for i := 0; i < 3; i++ {
		_, _, respCh, err := c.StartVoiceSession(context.Background(), 5, false)
		if err != nil {
			t.Fatalf("session %d: %v", i, err)
		}
		_ = respCh
	}
	c.mu.RLock()
	reqs := len(c.pendingRequests)
	c.mu.RUnlock()
	if reqs != 3 {
		t.Fatalf("expected 3 pending requests, got %d", reqs)
	}

	_ = c.Close() // disconnect рассылает nil во все pending и чистит карты
	cancel()
	time.Sleep(300 * time.Millisecond)

	c.mu.RLock()
	leaked := len(c.pendingRequests) + len(c.pendingAcks) + len(c.deferredText)
	c.mu.RUnlock()
	if leaked != 0 {
		t.Fatalf("pending maps leaked after Close: %d", leaked)
	}

	// Горутины возвращаются к базовому уровню (допуск на runtime/тест-харнес).
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= baseline+3 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("goroutines leaked: baseline %d, now %d", baseline, runtime.NumGoroutine())
}

// ── Тест InvalidAuth и смешанного кадра ─────────────────────────────────────

func TestInvalidAuthCompletesWithNil(t *testing.T) {
	s := newMockServer(t, nil)
	c := newTestClient(t, s.URL)
	defer runReadLoop(c)()

	respCh := make(chan *AliceResponse, 1)
	c.mu.Lock()
	c.pendingRequests["req-auth"] = respCh
	c.mu.Unlock()

	s.sendFrame(aapiFrame(buildInvalidAuth("req-auth")))

	select {
	case resp := <-respCh:
		if resp != nil {
			t.Fatalf("InvalidAuth must deliver nil, got %+v", resp)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("InvalidAuth did not complete the request")
	}
}

// JSON-путь не сломан: InputStartAck через JSON-директиву будит сессию.
func TestJSONInputStartAckStillWorks(t *testing.T) {
	s := newMockServer(t, func(s *wsMockServer, conn *mockSocket) {
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if mt == websocket.BinaryMessage {
				if id := parseClientMessageID(data); id != "" {
					ack := ServerMessageEnvelope{Directive: &Directive{
						Header: Header{Name: "InputStartAck", RefMessageID: id},
					}}
					b, _ := json.Marshal(ack)
					_ = conn.WriteMessage(websocket.TextMessage, b)
				}
			}
		}
	})
	c := newTestClient(t, s.URL)
	defer runReadLoop(c)()

	start := time.Now()
	_, _, _, err := c.StartVoiceSession(context.Background(), 5, false)
	if err != nil {
		t.Fatalf("StartVoiceSession: %v", err)
	}
	if time.Since(start) > 1200*time.Millisecond {
		t.Fatal("JSON ACK path regressed")
	}
}

func TestVoiceSession_DisconnectAbortsAck(t *testing.T) {
	closeConn := make(chan struct{})
	sawVoice := make(chan struct{})
	s := newMockServer(t, func(_ *wsMockServer, conn *mockSocket) {
		for {
			_, frame, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if _, _, voice := parseClientVoiceInput(frame); voice {
				close(sawVoice)
				<-closeConn
				return
			}
		}
	})
	c := newTestClient(t, s.URL)
	defer runReadLoop(c)()
	done := make(chan error, 1)
	go func() {
		_, _, _, err := c.StartVoiceSession(context.Background(), 5, false)
		done <- err
	}()
	select {
	case <-sawVoice:
	case <-time.After(3 * time.Second):
		close(closeConn)
		t.Fatal("no VoiceInput received")
	}
	close(closeConn)
	select {
	case err := <-done:
		if !errors.Is(err, ErrDisconnected) {
			t.Fatalf("start after disconnect = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ACK wait did not end")
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if len(c.pendingAcks)+len(c.pendingRequests)+len(c.voiceSessions) != 0 {
		t.Fatal("request state survived disconnect")
	}
}

func TestVoiceSession_StaleSessionCannotWriteOnReconnect(t *testing.T) {
	cs := newCaptureServer(t)
	c := newTestClient(t, cs.s.URL)
	stop := runReadLoop(c)
	_, ref, _, err := c.StartVoiceSession(context.Background(), 5, false)
	if err != nil {
		stop()
		t.Fatal(err)
	}
	session, err := c.VoiceSession(ref)
	if err != nil {
		stop()
		t.Fatal(err)
	}
	stop()
	if session.Context().Err() == nil {
		t.Fatal("old connection generation remained live")
	}
	c.mu.RLock()
	retained := c.stopConnWatch != nil || c.connCtx != nil || c.readConn != nil
	c.mu.RUnlock()
	if retained {
		t.Fatal("old connection shutdown retained a watcher or read loop")
	}
	if err := c.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer runReadLoop(c)()
	if err := session.Close(VoiceInputStreamID, CloseReasonCancel); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("old Close after reconnect: %v", err)
	}
	if err := c.SendVoiceAudio(context.Background(), ref, VoiceInputStreamID, []byte{7}); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("old uplink after reconnect: %v", err)
	}
}

func TestPendingResponsesBoundedAndReleased(t *testing.T) {
	cs := newCaptureServer(t)
	c := newTestClient(t, cs.s.URL)
	defer runReadLoop(c)()
	ctx, cancel := context.WithCancel(context.Background())
	_, ref, _, err := c.StartVoiceSession(ctx, 5, false)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	c.retainResponseText(c.deferredText, ref, "partial")
	c.retainResponseText(c.deferredText, "unknown", "ignored")
	c.retainResponseText(c.deferredText, ref, strings.Repeat("x", maxRetainedResponseBytes+1))
	c.mu.RLock()
	if c.deferredText[ref] != "partial" || len(c.deferredText) != 1 {
		c.mu.RUnlock()
		cancel()
		t.Fatal("deferred text accounting lost its bound")
	}
	c.mu.RUnlock()

	cancel()
	deadline := time.Now().Add(3 * time.Second)
	for {
		c.mu.RLock()
		retained := len(c.pendingRequests) + len(c.pendingAcks) + len(c.deferredText) + len(c.voiceSessions)
		c.mu.RUnlock()
		if retained == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cancel retained %d request entries", retained)
		}
		time.Sleep(time.Millisecond)
	}

	c.mu.Lock()
	for i := 0; i < maxPendingRequests; i++ {
		c.pendingRequests[fmt.Sprint(i)] = make(chan *AliceResponse, 1)
	}
	c.mu.Unlock()
	if _, err := c.SendTextInput(context.Background(), "at capacity"); err == nil {
		t.Fatal("accepted pending request above configured limit")
	}
}

func TestTtsSpeakAndCloseInSameEnvelope(t *testing.T) {
	c := NewClient(Config{})
	calls := make([]string, 0, 2)
	c.SetOnTTSSpeakEvent(func(ev ServerEvent) {
		calls = append(calls, ev.RefMessageID)
	})
	c.SetOnStreamControl(func(sc StreamControlPayload) {
		calls = append(calls, sc.Kind)
	})
	frame := append(buildTtsSpeak("reply", 5, "audio/opus"), buildStreamControlClose(5, CloseReasonOK, "close")...)
	c.handleControlMessage(frame)
	if strings.Join(calls, ",") != "reply,close" {
		t.Fatalf("same-stream lifecycle order: %v", calls)
	}
}

func TestClient_CloseCancelsInFlightHandshake(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer s.Close()
	defer close(release)
	c := NewClient(Config{URL: "ws" + strings.TrimPrefix(s.URL, "http")})
	result := make(chan error, 1)
	go func() { result <- c.Connect(context.Background()) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("handshake did not start")
	}
	c.Close()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("client accepted handshake after Close")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Close did not cancel the active dial")
	}
}

func TestJSONSpeakUsesHeaderStreamID(t *testing.T) {
	c := NewClient(Config{})
	response := make(chan *AliceResponse, 1)
	c.pendingRequests["reply"] = response
	c.handleControlJSON([]byte(`{"directive":{"header":{"namespace":"TTS","name":"Speak","refMessageId":"reply","streamId":42},"payload":{"text":"hello"}}}`))
	select {
	case got := <-response:
		if got.RefMessageID != "reply" || got.StreamID != 42 || !got.HasAudio {
			t.Fatalf("response lost header stream association: %+v", got)
		}
	default:
		t.Fatal("no Speak response delivered")
	}
}

func TestTTSSpeakCallbackCanChangeDuringDispatch(t *testing.T) {
	c := NewClient(Config{})
	called := make(chan struct{}, 100)
	c.SetOnTTSSpeakEvent(func(ServerEvent) { called <- struct{}{} })
	updated := make(chan struct{})
	go func() {
		defer close(updated)
		for i := 0; i < cap(called); i++ {
			c.SetOnTTSSpeak(func(uint32, string) {})
			c.SetOnTTSSpeak(nil)
		}
	}()
	for i := 0; i < cap(called); i++ {
		c.dispatchServerEvent(&ServerEvent{Kind: KindTtsSpeak, StreamID: 1}, 0)
	}
	<-updated
	if len(called) != cap(called) {
		t.Fatalf("stable callback called %d times", len(called))
	}
}

func TestWebSocketDiagnosticsOmitPeerPayloads(t *testing.T) {
	const private = "private-peer-data"
	srv := newMockServer(t, func(_ *wsMockServer, conn *mockSocket) {
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"test":"`+private+`"}`))
		payload := tsmEvent(tsmHeader("event", "", 0), 123, appendString(nil, 1, private))
		_ = conn.WriteMessage(websocket.BinaryMessage, aapiFrame(payload))
		_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.ClosePolicyViolation, private), time.Now().Add(time.Second))
	})
	var logs bytes.Buffer
	c := NewClient(Config{URL: "ws" + strings.TrimPrefix(srv.URL, "http"), Verbose: true, Logger: log.New(&logs, "", 0)})
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	c.readLoop(ctx)
	got := logs.String()
	if strings.Contains(got, private) {
		t.Fatal("diagnostics logged peer payload or close reason")
	}
	for _, want := range []string{"SynchronizeStateRequest written", "received text WS message (", "received control AAPI payload (", "oneof field 123", "WebSocket close code: 1008"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing diagnostic %q", want)
		}
	}
}

func TestConnectDoesNotPublishBeforeSynchronizeState(t *testing.T) {
	srv := newMockServer(t, nil)
	c := NewClient(Config{URL: "ws" + strings.TrimPrefix(srv.URL, "http")})
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	c.wmu.Lock()
	locked := true
	defer func() {
		if locked {
			c.wmu.Unlock()
		}
	}()
	result := make(chan error, 1)
	go func() { result <- c.Connect(ctx) }()
	for {
		c.mu.RLock()
		haveSocket := c.conn != nil
		c.mu.RUnlock()
		if haveSocket {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("no handshake socket")
		case <-time.After(time.Millisecond):
		}
	}
	if c.IsConnected() {
		t.Fatal("published connection before SynchronizeState could be written")
	}
	if _, _, _, err := c.StartVoiceSession(ctx, 5, false); err == nil {
		t.Fatal("admitted voice request during synchronization")
	}
	c.wmu.Unlock()
	locked = false
	select {
	case err := <-result:
		if err != nil || !c.IsConnected() {
			t.Fatalf("connection did not become ready: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("connection did not finish synchronizing")
	}
}
