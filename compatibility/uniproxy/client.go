package uniproxy

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"openquasar/compatibility/quasarcfg"
)

// Config определяет параметры подключения к голосовому облаку UniProxy.
type Config struct {
	URL               string
	Token             string
	UID               string
	DeviceID          string
	Platform          string
	Model             string
	Firmware          string
	SupportedFeatures []string
	Logger            *log.Logger
	// Verbose records the size of incoming JSON frames.
	Verbose bool
	// DebugAudio включает подробное логирование каждого аудиочанка (OQ-A28).
	// По умолчанию false: пишется только агрегированная статистика по завершении потока.
	DebugAudio bool
}

// Client реализует исходящий WebSocket-клиент протокола UniProxy.
const (
	VoiceInputStreamID       uint32 = 1
	maxPendingRequests              = 64
	maxRetainedResponseBytes        = 64 << 10
)

var ErrDisconnected = errors.New("uniproxy: disconnected")

// VoiceSession is the connection generation that opened an uplink.
type VoiceSession struct {
	client   *Client
	conn     *websocket.Conn
	lifetime context.Context
	ref      string
	stop     func() bool
	closeMu  sync.Mutex
	closed   bool
}

func (s *VoiceSession) Context() context.Context { return s.lifetime }

func (s *VoiceSession) Close(streamID uint32, reason int32) error {
	return s.client.closeVoiceSession(s, streamID, reason)
}

type Client struct {
	cfg             Config
	lg              *log.Logger
	mu              sync.RWMutex
	wmu             sync.Mutex
	dialmu          sync.Mutex
	done            chan struct{}
	closeCtx        context.Context
	cancelClose     context.CancelFunc
	started         bool
	conn            *websocket.Conn
	readConn        *websocket.Conn
	connCtx         context.Context
	connCancel      context.CancelFunc
	stopConnWatch   func() bool
	disconnecting   bool
	voiceSessions   map[string]*VoiceSession
	onDisconnect    func()
	onTTSSpeakEvent func(ServerEvent)
	connected       bool
	closed          bool
	onDirective     func(d Directive)
	onAudioChunk    func(streamID uint32, chunk []byte)
	onStreamControl func(sc StreamControlPayload)
	onASRResult     func(ev ServerEvent)
	onTTSSpeak      func(streamID uint32, format string)
	pendingRequests map[string]chan *AliceResponse
	pendingAcks     map[string]chan struct{}
	lastASR         map[string]string
	deferredText    map[string]string   // накопленный текст DeferredAliceResponse (не финальные части)
	closedVoice     map[string]struct{} // завершённые голосовые сессии (reqID → guard от повторного Close)
	activeStreamID  uint32
	streamChunks    int
	streamBytes     int
}

func NewClient(cfg Config) *Client {
	if cfg.URL == "" {
		cfg.URL = DefaultUniProxyURL
	}
	if cfg.Platform == "" {
		cfg.Platform = "generic"
	}
	if cfg.Model == "" {
		cfg.Model = "generic"
	}
	if len(cfg.SupportedFeatures) == 0 {
		cfg.SupportedFeatures = []string{
			"relative_volume_change",
			"absolute_volume_change",
			"audio_client",
			"tts_play_placeholder",
			"supports_streaming_response",
		}
	}
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}

	closeCtx, cancelClose := context.WithCancel(context.Background())
	return &Client{
		closeCtx:        closeCtx,
		cancelClose:     cancelClose,
		cfg:             cfg,
		done:            make(chan struct{}),
		lg:              cfg.Logger,
		voiceSessions:   make(map[string]*VoiceSession),
		pendingRequests: make(map[string]chan *AliceResponse),
		pendingAcks:     make(map[string]chan struct{}),
		lastASR:         make(map[string]string),
		deferredText:    make(map[string]string),
		closedVoice:     make(map[string]struct{}),
	}
}

// SetOnDirective задаёт обработчик входящих директив от Алисы.
func (c *Client) SetOnDirective(fn func(d Directive)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onDirective = fn
}

// SetOnAudioChunk задаёт обработчик входящих чанков TTS звука.
func (c *Client) SetOnAudioChunk(fn func(streamID uint32, chunk []byte)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onAudioChunk = fn
}

// SetOnStreamControl задаёт обработчик событий завершения/управления аудиопотоком.
func (c *Client) SetOnStreamControl(fn func(sc StreamControlPayload)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onStreamControl = fn
}

// SetOnASRResult задаёт обработчик событий распознавания (AsrResult:
// промежуточные гипотезы и финалы; финалы с пустым текстом = endpoint).
// Промежуточные гипотезы не маршрутизируются в команды — только наблюдение.
func (c *Client) SetOnASRResult(fn func(ev ServerEvent)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onASRResult = fn
}

// SetOnTTSSpeak задаёт обработчик объявления TTS-канала (TtsSpeak):
// streamID + format ("audio/opus", "audio/x-pcm;..."). Аудиоданные придут
// бинарными кадрами с этим StreamId. Вызывается один раз на канал.
func (c *Client) SetOnTTSSpeak(fn func(streamID uint32, format string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onTTSSpeak = fn
}

// SetOnTTSSpeakEvent exposes the request reference alongside the stream ID.
func (c *Client) SetOnTTSSpeakEvent(fn func(ServerEvent)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onTTSSpeakEvent = fn
}

func (c *Client) SetOnDisconnect(fn func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onDisconnect = fn
}

// IsConnected возвращает текущий статус сетевого соединения с UniProxy.
func (c *Client) IsConnected() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.connected && !c.closed
}

// Token возвращает токен, настроенный для клиента.
func (c *Client) Token() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cfg.Token
}

// Start запускает фоновый процесс соединения и поддержания связи с UniProxy.
func (c *Client) Start(ctx context.Context) {
	c.mu.Lock()
	if c.closed || c.started {
		c.mu.Unlock()
		return
	}
	c.started = true
	c.mu.Unlock()
	go func() {
		backoff := 1 * time.Second
		for {
			select {
			case <-c.done:
				return
			case <-ctx.Done():
				return
			default:
			}

			c.lg.Printf("[uniproxy] connecting to %s...", c.cfg.URL)
			if err := c.Connect(ctx); err != nil {
				c.lg.Printf("[uniproxy] connection error: %v, reconnecting in %v", err, backoff)
				select {
				case <-c.done:
					return
				case <-ctx.Done():
					return
				case <-time.After(backoff):
					backoff *= 2
					if backoff > 30*time.Second {
						backoff = 30 * time.Second
					}
					continue
				}
			}

			backoff = 1 * time.Second
			c.readLoop(ctx)
		}
	}()
}

// Connect устанавливает WebSocket-соединение с UniProxy и выполняет SynchronizeState.
func (c *Client) Connect(ctx context.Context) error {
	c.dialmu.Lock()
	defer c.dialmu.Unlock()
	c.mu.RLock()
	closed, connected := c.closed, c.conn != nil || c.disconnecting
	c.mu.RUnlock()
	if closed {
		return errors.New("uniproxy: closed")
	}
	if connected {
		return errors.New("uniproxy: connected")
	}
	headers := http.Header{}
	token := quasarcfg.CleanOAuthToken(c.cfg.Token)
	if token != "" {
		headers.Set("Authorization", "OAuth "+token)
		headers.Set("X-UPRX-OAUTH-TOKEN", token)
		headers.Set("x-uprx-oauth-token", token)
		headers.Set("X-UPRX-AUTH-TOKEN", token)
		headers.Set("x-uprx-auth-token", token)
	}
	uuid := computeUUID(c.cfg.DeviceID)
	headers.Set("X-UPRX-DEVICE-ID", c.cfg.DeviceID)
	headers.Set("x-uprx-device-id", c.cfg.DeviceID)
	headers.Set("X-UPRX-UUID", uuid)
	headers.Set("x-uprx-uuid", uuid)
	if c.cfg.UID != "" {
		headers.Set("X-UPRX-UID", c.cfg.UID)
		headers.Set("x-uprx-uid", c.cfg.UID)
	}
	headers.Set("X-UPRX-PLATFORM", c.cfg.Platform)
	headers.Set("X-UPRX-DEVICE-MODEL", c.cfg.Model)
	headers.Set("X-UPRX-DEVICE-MANUFACTURER", "Yandex")
	headers.Set("X-UPRX-APP-ID", "aliced")
	headers.Set("X-UPRX-APP-VERSION", "1.0")
	headers.Set("X-UPRX-OS-VERSION", "Linux")
	headers.Set("X-UPRX-FIRMWARE", c.cfg.Firmware)
	headers.Set("X-Quasar-Alice-App-Id", "aliced")
	uaModel := strings.Map(func(r rune) rune {
		if r == ' ' || r == '/' || r == '\r' || r == '\n' {
			return '-'
		}
		return r
	}, strings.TrimSpace(c.cfg.Model))
	if uaModel == "" {
		uaModel = "generic"
	}
	uaFW := strings.TrimSpace(c.cfg.Firmware)
	if uaFW == "" {
		uaFW = "0"
	}
	uaPlat := strings.TrimSpace(c.cfg.Platform)
	if uaPlat == "" {
		uaPlat = "generic"
	}
	headers.Set("User-Agent", fmt.Sprintf("yandex-%s/%s (%s)", uaModel, uaFW, uaPlat))
	headers.Set("Origin", "https://quasar.yandex.net")

	rootCAs := quasarcfg.DefaultRootCAs()

	dialer := websocket.Dialer{
		HandshakeTimeout: 10 * time.Second,
		TLSClientConfig: &tls.Config{
			RootCAs: rootCAs,
		},
	}

	// The caller owns the connection lifetime after the handshake, but Close
	// also has to abort an in-flight dial when that caller remains live.
	dialCtx, cancelDial := context.WithCancel(ctx)
	stopDial := context.AfterFunc(c.closeCtx, cancelDial)
	defer func() {
		stopDial()
		cancelDial()
	}()
	var stopHandshake func() bool
	dialer.NetDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		var tcp net.Dialer
		socket, err := tcp.DialContext(ctx, network, addr)
		if err == nil {
			// Gorilla's handshake read uses a deadline. Close the raw socket
			// on cancellation to wake it immediately, including wss handshakes.
			stopHandshake = context.AfterFunc(dialCtx, func() { socket.Close() })
		}
		return socket, err
	}
	conn, resp, err := dialer.DialContext(dialCtx, c.cfg.URL, headers)
	if stopHandshake != nil {
		stopHandshake()
	}
	if err != nil {
		if resp != nil {
			return fmt.Errorf("dial status %d: %w", resp.StatusCode, err)
		}
		return fmt.Errorf("dial: %w", err)
	}

	c.mu.Lock()
	if c.closed || ctx.Err() != nil {
		c.mu.Unlock()
		conn.Close()
		return errors.New("uniproxy: closed or cancelled")
	}
	c.conn = conn
	c.connCtx, c.connCancel = context.WithCancel(context.Background())
	c.stopConnWatch = context.AfterFunc(ctx, func() { c.disconnect(conn) })
	c.mu.Unlock()

	c.lg.Printf("[uniproxy] WebSocket connected successfully to %s", c.cfg.URL)

	// Отправка первичного SynchronizeState
	if err := c.sendSynchronizeState(ctx, conn); err != nil {
		c.disconnect(conn)
		return err
	}
	c.lg.Print("[uniproxy] SynchronizeStateRequest written")

	c.mu.Lock()
	ready := c.conn == conn && !c.closed && ctx.Err() == nil
	if ready {
		c.connected = true
	}
	c.mu.Unlock()
	if !ready {
		c.disconnect(conn)
		return ErrDisconnected
	}

	return nil
}

// Close закрывает соединение с UniProxy.
func (c *Client) Close() error {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		c.cancelClose()
		close(c.done)
	}
	conn := c.conn
	c.connected = false
	c.mu.Unlock()

	c.disconnect(conn)
	return nil
}

// SendTextInput отправляет текстовый запрос в диалоговый мозг Алисы и ожидает ответа.
func (c *Client) SendTextInput(ctx context.Context, text string) (*AliceResponse, error) {
	return c.SendTextInputWithState(ctx, text, 5, false)
}

// SendTextInputWithState отправляет текстовый запрос с передачей актуального состояния звука и устройства.
func (c *Client) SendTextInputWithState(ctx context.Context, text string, soundLevel int, isMuted bool) (*AliceResponse, error) {
	if !c.IsConnected() {
		return nil, errors.New("uniproxy: client is not connected")
	}

	reqID := newUUID()
	respCh := make(chan *AliceResponse, 1)

	c.mu.Lock()
	if !c.connected {
		c.mu.Unlock()
		return nil, ErrDisconnected
	}
	if len(c.pendingRequests) >= maxPendingRequests {
		c.mu.Unlock()
		return nil, errors.New("uniproxy: too many pending requests")
	}
	conn := c.conn
	c.pendingRequests[reqID] = respCh
	c.mu.Unlock()
	defer c.releaseRequest(reqID)

	token := quasarcfg.CleanOAuthToken(c.cfg.Token)

	jsonBytes := BuildTextInputJSON(reqID, token, text, c.cfg.DeviceID, c.cfg.Platform, c.cfg.Model, soundLevel, isMuted, c.cfg.UID)

	err := c.writeConn(ctx, conn, websocket.TextMessage, jsonBytes)
	if err != nil {
		return nil, fmt.Errorf("write text input frame: %w", err)
	}

	c.lg.Printf("[uniproxy] sent TextInput (reqId: %s, soundLevel: %d)", reqID, soundLevel)

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case resp := <-respCh:
		if resp == nil {
			return nil, errors.New("uniproxy: disconnected")
		}
		return resp, nil
	case <-time.After(15 * time.Second):
		return nil, errors.New("uniproxy: response timeout (15s)")
	}
}

// SendAudioChunk отправляет аудио-чанк в поток uplink (микрофон).
// Пустой чанк отклоняется явно (нечего отправлять — ошибка, не молчание).
func (c *Client) SendAudioChunk(streamID uint32, chunk []byte) error {
	if len(chunk) == 0 {
		return errors.New("uniproxy: empty audio chunk")
	}
	c.mu.RLock()
	conn := c.conn
	connected := c.connected
	c.mu.RUnlock()

	if !connected || conn == nil {
		return errors.New("uniproxy: not connected")
	}

	frame := EncodeAudioFrame(streamID, chunk)
	err := c.writeConn(context.Background(), conn, websocket.BinaryMessage, frame)
	return err
}

// StartVoiceSession запускает голосовую сессию распознавания речи:
// отправляет protobuf VoiceInput (TClientMessage.Event.VoiceInput, поле 3 —
// задача 12.2), дожидается InputStartAck от сервера (мягкий барьер: при
// таймауте стриминг всё равно начинается) и резервирует streamID.
func (c *Client) StartVoiceSession(ctx context.Context, soundLevel int, isMuted bool) (uint32, string, chan *AliceResponse, error) {
	if !c.IsConnected() {
		return 0, "", nil, errors.New("uniproxy: client is not connected")
	}

	reqID := newUUID()
	streamID := VoiceInputStreamID
	respCh := make(chan *AliceResponse, 1)
	ackCh := make(chan struct{}, 1)

	c.mu.Lock()
	if !c.connected {
		c.mu.Unlock()
		return 0, "", nil, ErrDisconnected
	}
	if len(c.pendingRequests) >= maxPendingRequests || len(c.voiceSessions) >= maxPendingRequests {
		c.mu.Unlock()
		return 0, "", nil, errors.New("uniproxy: too many pending voice requests")
	}
	conn, lifetime := c.conn, c.connCtx
	c.pendingRequests[reqID] = respCh
	c.pendingAcks[reqID] = ackCh
	c.voiceSessions[reqID] = &VoiceSession{
		client: c, conn: conn, lifetime: lifetime, ref: reqID,
		stop: context.AfterFunc(ctx, func() { c.releaseRequest(reqID) }),
	}
	c.mu.Unlock()

	success := false
	defer func() {
		if !success {
			c.releaseRequest(reqID)
		}
		c.mu.Lock()
		delete(c.pendingAcks, reqID)
		c.mu.Unlock()
	}()

	token := quasarcfg.CleanOAuthToken(c.cfg.Token)

	// Звук устройства (soundLevel/isMuted) в protobuf-запросе не передаётся:
	// DeviceStateRaw опущен по причине неподтверждённой схемы (12.2) —
	// сервер узнаёт состояние из других источников или из DeviceState в
	// будущих версиях протокола.
	protoBytes := BuildVoiceInputProto(reqID, token, c.cfg.DeviceID, c.cfg.Platform, c.cfg.Model, c.cfg.Firmware, streamID, DefaultEnableSpotterValidation)

	frame := EncodeControlFrame(protoBytes)
	if err := c.writeConn(ctx, conn, websocket.BinaryMessage, frame); err != nil {
		return 0, "", nil, fmt.Errorf("write voice input frame: %w", err)
	}

	c.lg.Printf("[uniproxy] sent VoiceInput protobuf session request (reqId: %s, streamId: %d, spotterValidation: %v), waiting for InputStartAck...",
		reqID, streamID, DefaultEnableSpotterValidation)

	select {
	case <-ackCh:
		c.lg.Printf("[uniproxy] server acknowledged VoiceInput stream %d (InputStartAck received), stream is ready", streamID)
	case <-time.After(1500 * time.Millisecond):
		c.lg.Printf("[uniproxy] InputStartAck timeout (1.5s), proceeding to stream audio")
	case <-lifetime.Done():
		return 0, "", nil, ErrDisconnected
	case <-ctx.Done():
		return 0, "", nil, ctx.Err()
	}

	if lifetime.Err() != nil {
		return 0, "", nil, ErrDisconnected
	}
	if err := ctx.Err(); err != nil {
		return 0, "", nil, err
	}
	success = true

	return streamID, reqID, respCh, nil
}

func (c *Client) VoiceSession(reqID string) (*VoiceSession, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	session, ok := c.voiceSessions[reqID]
	if !ok {
		return nil, ErrDisconnected
	}
	return session, nil
}

// ReleaseVoiceSession drops local request state at the end of a voice turn.
func (c *Client) ReleaseVoiceSession(reqID string) { c.releaseRequest(reqID) }

func (c *Client) releaseRequest(reqID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.pendingRequests, reqID)
	delete(c.pendingAcks, reqID)
	delete(c.lastASR, reqID)
	delete(c.deferredText, reqID)
	c.releaseVoiceSessionLocked(reqID)
}

func (c *Client) releaseVoiceSessionLocked(reqID string) {
	if session, ok := c.voiceSessions[reqID]; ok {
		session.stop()
		delete(c.voiceSessions, reqID)
	}
}

// SendVoiceAudio and SendVoiceSpotterEnd pin writes to the connection that
// opened the turn, even if a different connection is now available.
func (c *Client) SendVoiceAudio(ctx context.Context, reqID string, streamID uint32, chunk []byte) error {
	if len(chunk) == 0 {
		return errors.New("uniproxy: empty audio chunk")
	}
	return c.writeVoice(ctx, reqID, EncodeAudioFrame(streamID, chunk))
}

func (c *Client) SendVoiceSpotterEnd(ctx context.Context, reqID string, streamID uint32) error {
	return c.writeVoice(ctx, reqID, EncodeControlFrame(BuildSpotterEndProto(streamID, newUUID())))
}

func (c *Client) writeVoice(ctx context.Context, reqID string, frame []byte) error {
	c.mu.RLock()
	session, ok := c.voiceSessions[reqID]
	c.mu.RUnlock()
	if !ok {
		return ErrDisconnected
	}
	return c.writeConn(ctx, session.conn, websocket.BinaryMessage, frame)
}

// SendSpotterEnd отправляет сигнал завершения слова активации
// (StreamControl{SpotterEnd}) в аудиопоток — protobuf, задача 12.2.
func (c *Client) SendSpotterEnd(streamID uint32) error {
	frame := EncodeControlFrame(BuildSpotterEndProto(streamID, newUUID()))
	err := c.write(context.Background(), websocket.BinaryMessage, frame)
	if err == nil {
		c.lg.Printf("[uniproxy] sent SpotterEnd streamcontrol for stream %d", streamID)
	}
	return err
}

// CloseVoiceSession отправляет клиентское завершение голосового потока
// (StreamControl{Close{Reason}}) — protobuf, задача 12.2.
// MessageId генерируется обязательно (сервер отвергает Close без него).
// Причина: CANCEL — единственное НАБЛЮДЕННОЕ значение в захватах реальной
// станции для завершения собственной речи (fixtures voice-clock id-047,
// screen-divui id-007). Guard по reqID: повторный вызов для той же сессии
// — no-op (повторный Close не должен ломать состояние).
// ВАЖНО: pendingRequests[reqID] НЕ закрывается — ответ Алисы приходит
// ПОСЛЕ клиентского Close (фикстура voice-clock: Close на 1832 мс, ответ
// на ~3000 мс); ожидание ответа завершается доставкой, disconnect или
// отменой контекста вызывающего.
func (c *Client) CloseVoiceSession(reqID string, streamID uint32, reason int32) error {
	c.mu.RLock()
	_, already := c.closedVoice[reqID]
	session, ok := c.voiceSessions[reqID]
	c.mu.RUnlock()
	if already {
		return nil
	}
	if !ok {
		return ErrDisconnected
	}
	return c.closeVoiceSession(session, streamID, reason)
}

func (c *Client) closeVoiceSession(session *VoiceSession, streamID uint32, reason int32) error {
	session.closeMu.Lock()
	defer session.closeMu.Unlock()
	if session.closed {
		return nil
	}
	frame := EncodeControlFrame(BuildStreamControlCloseProto(streamID, reason, newUUID()))
	if err := c.writeConn(context.Background(), session.conn, websocket.BinaryMessage, frame); err != nil {
		return err
	}
	session.closed = true
	c.mu.Lock()
	if c.conn == session.conn {
		if len(c.closedVoice) >= 512 {
			clear(c.closedVoice)
		}
		c.closedVoice[session.ref] = struct{}{}
		if _, pending := c.pendingRequests[session.ref]; !pending {
			c.releaseVoiceSessionLocked(session.ref)
		}
	}
	c.mu.Unlock()
	c.lg.Printf("[uniproxy] closed VoiceInput session stream %d (Close reason=%d sent)", streamID, reason)
	return nil
}

// RequestTTS отправляет запрос на синтез речи для полученного ответа Alice.
func (c *Client) RequestTTS(ctx context.Context, text string) error {
	_, _, err := c.RequestTTSWithReference(ctx, text)
	return err
}

func (c *Client) RequestTTSWithReference(ctx context.Context, text string) (string, context.Context, error) {
	if text == "" {
		return "", nil, errors.New("uniproxy: empty TTS text")
	}
	c.mu.RLock()
	conn, lifetime := c.conn, c.connCtx
	c.mu.RUnlock()
	reqID := newUUID()
	frame := EncodeControlFrame(BuildTtsGenerateProto(reqID, text, "shitova"))
	if err := c.writeConn(ctx, conn, websocket.BinaryMessage, frame); err != nil {
		return "", nil, fmt.Errorf("write tts frame: %w", err)
	}
	return reqID, lifetime, nil
}

func (c *Client) sendSynchronizeState(ctx context.Context, conn *websocket.Conn) error {
	token := quasarcfg.CleanOAuthToken(c.cfg.Token)

	protoBytes := BuildSynchronizeStateProto(
		newUUID(),
		token,
		DefaultAPIKey,
		c.cfg.DeviceID,
		c.cfg.Platform,
		c.cfg.Model,
		c.cfg.SupportedFeatures,
	)

	frame := EncodeControlFrame(protoBytes)
	return c.writeConnFrame(ctx, conn, websocket.BinaryMessage, frame, true)
}

func (c *Client) readLoop(ctx context.Context) {
	c.mu.Lock()
	conn := c.conn
	if conn == nil || !c.connected || c.readConn != nil {
		c.mu.Unlock()
		return
	}
	c.readConn = conn
	c.mu.Unlock()
	readCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(readCtx, func() { conn.Close() })
	defer stop()
	conn.SetReadLimit(2 * 1024 * 1024)
	conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	conn.SetPongHandler(func(string) error {
		conn.SetReadDeadline(time.Now().Add(90 * time.Second))
		return nil
	})

	// Периодический пинг WebSocket
	pingTicker := time.NewTicker(25 * time.Second)
	defer pingTicker.Stop()

	pingDone := make(chan struct{})
	defer func() {
		cancel()
		_ = conn.Close()
		<-pingDone
		c.finishReadLoop(conn)
	}()

	go func() {
		defer close(pingDone)
		for {
			select {
			case <-readCtx.Done():
				return
			case <-pingTicker.C:

				_ = conn.WriteControl(websocket.PingMessage, []byte("ping"), time.Now().Add(5*time.Second))
			}
		}
	}()

	c.lg.Printf("[uniproxy] readLoop started on connection")

	for {
		msgType, data, err := conn.ReadMessage()
		if err != nil {
			var closeErr *websocket.CloseError
			if errors.As(err, &closeErr) {
				c.lg.Printf("[uniproxy] WebSocket close code: %d", closeErr.Code)
			} else {
				c.lg.Printf("[uniproxy] read error: %v", err)
			}
			break
		}
		c.mu.RLock()
		connected := c.connected && c.conn == conn
		c.mu.RUnlock()
		if !connected {
			return
		}
		conn.SetReadDeadline(time.Now().Add(90 * time.Second))

		if msgType == websocket.TextMessage {
			if c.cfg.Verbose {
				c.lg.Printf("[uniproxy] received text WS message (%d bytes)", len(data))
			}
			c.handleControlMessage(data)
			continue
		}

		if msgType != websocket.BinaryMessage {
			c.lg.Printf("[uniproxy] received unexpected WS msgType: %d", msgType)
			continue
		}

		frame, err := DecodeFrame(data)
		if err != nil {
			c.lg.Printf("[uniproxy] decode frame error: %v (data len: %d)", err, len(data))
			continue
		}

		if !frame.IsControl {
			// Чанк TTS аудио от Алисы (OQ-A28: агрегированная статистика вместо спама логов)
			c.mu.Lock()
			if c.activeStreamID != frame.StreamID {
				if c.streamChunks > 0 {
					c.lg.Printf("[uniproxy] audio stream %d finished: %d chunks (%d bytes)",
						c.activeStreamID, c.streamChunks, c.streamBytes)
				}
				c.activeStreamID = frame.StreamID
				c.streamChunks = 0
				c.streamBytes = 0
				c.lg.Printf("[uniproxy] audio stream %d started", frame.StreamID)
			}
			c.streamChunks++
			c.streamBytes += len(frame.Payload)
			if c.cfg.DebugAudio {
				c.lg.Printf("[uniproxy] audio chunk: streamId=%d, %d bytes", frame.StreamID, len(frame.Payload))
			}
			c.mu.Unlock()

			c.handleAudioChunk(frame.StreamID, frame.Payload)
			continue
		}

		c.lg.Printf("[uniproxy] received control AAPI payload (%d bytes)", len(frame.Payload))
		c.handleControlMessage(frame.Payload)
	}

}

// finishAudioStream сбрасывает счетчики активного аудиопотока и логирует завершение.
func (c *Client) finishAudioStream(streamID uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.streamChunks > 0 && (streamID == 0 || c.activeStreamID == streamID) {
		c.lg.Printf("[uniproxy] audio stream %d finished: %d chunks (%d bytes)",
			c.activeStreamID, c.streamChunks, c.streamBytes)
		c.activeStreamID = 0
		c.streamChunks = 0
		c.streamBytes = 0
	}
}

// handleAudioChunk передает чанк напрямую в стриминговый коллбек.
// OQ-A09: исключено дублирующее накопление в буферах pendingAudio,
// обеспечивая строго ограниченное потребление памяти при длительном TTS.
func (c *Client) handleAudioChunk(streamID uint32, payload []byte) {
	c.mu.RLock()
	cb := c.onAudioChunk
	c.mu.RUnlock()

	if cb != nil {
		cb(streamID, payload)
	}
}

func (c *Client) handleControlMessage(payload []byte) {
	if len(payload) == 0 {
		return
	}

	if payload[0] == '{' {
		// Legacy JSON-конверт (используется для исходящих TextInput/VoiceInput
		// и некоторыми сценариями сервера). Не удалять: часть живых путей.
		c.handleControlJSON(payload)
		return
	}

	// AAPI protobuf TServerMessage — основной формат реальных сессий
	// (наблюдение alice-emulator; все события прилетают protobuf'ом).
	ev, err := ParseServerMessage(payload)
	if err != nil {
		c.lg.Printf("[uniproxy] proto decode error: %v (payload len: %d)", err, len(payload))
		return
	}
	c.dispatchServerEvent(ev, len(payload))
}

// notifyAck будит ожидающую StartVoiceSession сессию по RefMessageId.
// ACK чужой/неизвестной/уже отменённой сессии — no-op (нет записи в
// pendingAcks), бесконечное ожидание исключено таймаутом в StartVoiceSession.
func (c *Client) notifyAck(refID string) {
	if refID == "" {
		return
	}
	c.mu.Lock()
	ackCh, found := c.pendingAcks[refID]
	if found {
		delete(c.pendingAcks, refID)
	}
	c.mu.Unlock()
	if found {
		select {
		case ackCh <- struct{}{}:
		default:
		}
	}
}

// deliverResponse доставляет ответ в ожидающий канал consume-once:
// запись pendingRequests удаляется сразу после доставки, повторные
// терминальные кадры по тому же refID игнорируются.
func (c *Client) deliverResponse(refID string, resp *AliceResponse) {
	if refID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ch, found := c.pendingRequests[refID]
	if !found {
		return
	}
	delete(c.pendingRequests, refID)
	delete(c.lastASR, refID)
	delete(c.deferredText, refID)
	if _, inputClosed := c.closedVoice[refID]; inputClosed {
		c.releaseVoiceSessionLocked(refID)
	}
	if resp != nil {
		resp.RefMessageID = refID
		resp.connection = c.connCtx
	}
	select {
	case ch <- resp:
	default:
	}
}

// userQueryFor возвращает сохранённый финальный ASR-текст запроса
// (заполняется из AsrResult; JSON-путь кладёт то же самое в lastASR).
func (c *Client) userQueryFor(refID string) string {
	if refID == "" {
		return ""
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.lastASR[refID]
}

func (c *Client) dispatchServerEvent(ev *ServerEvent, payloadLen int) {
	c.mu.RLock()
	asrCb := c.onASRResult
	scCb := c.onStreamControl
	c.mu.RUnlock()

	// StreamControl — соседнее поле TServerMessage (не внутри Event):
	// серверное закрытие канала (в т.ч. STOP_RECORDING микрофона).
	// Доставляется всегда — даже если в кадре есть событие (иначе ранние
	// return теряли бы его).
	if ev.StreamControl != nil {
		if ev.StreamControl.Kind == StreamControlKindClose {
			c.finishAudioStream(ev.StreamControl.StreamID)
		}
		if scCb != nil {
			if ev.Kind == KindTtsSpeak && ev.StreamControl.StreamID == ev.StreamID {
				defer scCb(*ev.StreamControl)
			} else {
				scCb(*ev.StreamControl)
			}
		}
	}

	switch ev.Kind {
	case KindInputStartAck:
		// Подтверждение старта аудиоввода: будим именно ту сессию, чей
		// messageId указан в Header.RefMessageId (TInputStartAck других
		// идентификаторов не содержит — подтверждено дескриптором).
		c.lg.Printf("[uniproxy] proto InputStartAck (refId: %s, streamId: %d)", ev.RefMessageID, ev.StreamID)
		c.notifyAck(ev.RefMessageID)
		return

	case KindAsrResult:
		asr := ev.ASR
		if asr == nil {
			return
		}
		// An empty endpoint preserves the last non-empty hypothesis. Notify
		// observers after publishing the latest text for this request.
		if !asr.EndOfUtt || asr.Text != "" {
			c.retainResponseText(c.lastASR, ev.RefMessageID, asr.Text)
		}
		if asrCb != nil {
			asrCb(*ev)
		}
		if asr.EndOfUtt {
			c.lg.Printf("[uniproxy] proto AsrResult final for refId=%s (empty=%t)", ev.RefMessageID, asr.Text == "")
		}
		return

	case KindAliceResponse:
		if ev.Text == "" {
			// Ранний пустой ответ (tts_play_placeholder) НЕ завершает
			// сессию: реальный текст придёт DeferredAliceResponse
			// (наблюдение screen-divui). Ничего не блокируем: у вызывающего
			// есть свой таймаут.
			c.lg.Printf("[uniproxy] proto AliceResponse without text (early/placeholder) for refId=%s; not completing session", ev.RefMessageID)
			return
		}
		c.lg.Printf("[uniproxy] proto AliceResponse for refId=%s", ev.RefMessageID)
		c.deliverResponse(ev.RefMessageID, &AliceResponse{
			Text:      ev.Text,
			UserQuery: c.userQueryFor(ev.RefMessageID),
			StreamID:  ev.StreamID,
			HasAudio:  ev.StreamID > 0,
		})
		return

	case KindDeferredAliceResponse:
		d := ev.Deferred
		if d == nil {
			return
		}
		c.lg.Printf("[uniproxy] proto DeferredAliceResponse part %d (last=%v) for refId=%s",
			d.PartialNum, d.IsLast, ev.RefMessageID)
		if !d.IsLast {
			// Прогрессивная часть: копим текст, сессию не завершаем.
			c.retainResponseText(c.deferredText, ev.RefMessageID, d.Text)
			return
		}
		// Финальная часть: доставляем накопленный текст (последняя
		// непустая часть имеет приоритет над пустым финалом).
		text := d.Text
		if text == "" && ev.RefMessageID != "" {
			c.mu.RLock()
			text = c.deferredText[ev.RefMessageID]
			c.mu.RUnlock()
		}
		if ev.RefMessageID != "" {
			c.mu.Lock()
			delete(c.deferredText, ev.RefMessageID)
			c.mu.Unlock()
		}
		c.deliverResponse(ev.RefMessageID, &AliceResponse{
			Text:      text,
			UserQuery: c.userQueryFor(ev.RefMessageID),
			StreamID:  ev.StreamID,
			HasAudio:  ev.StreamID > 0,
			Deferred:  true,
		})
		return

	case KindTtsSpeak:
		// Объявление TTS-канала (Format в поле 1 — НЕ текст!). Сам аудио
		// пойдёт бинарными фреймами с Header.StreamId. Сессию не завершает.
		c.lg.Printf("[uniproxy] proto TtsSpeak (refId: %s, streamId: %d, format: %q)",
			ev.RefMessageID, ev.StreamID, ev.TTSFormat)
		if ev.StreamID != 0 {
			c.mu.RLock()
			cb, eventCb := c.onTTSSpeak, c.onTTSSpeakEvent
			c.mu.RUnlock()
			if cb != nil {
				cb(ev.StreamID, ev.TTSFormat)
			}
			if eventCb != nil {
				eventCb(*ev)
			}
		}
		return

	case KindInvalidAuth:
		c.lg.Printf("[uniproxy] proto InvalidAuth received for refId=%s", ev.RefMessageID)
		c.deliverResponse(ev.RefMessageID, nil)
		return

	case KindGoAway:
		c.lg.Printf("[uniproxy] proto GoAway from server (refId: %s) — reconnect expected", ev.RefMessageID)
		return

	case KindUnknown:
		// Неизвестное или не требующее действия событие: диагностика без
		// молчаливой потери и без секретов (имя события/номер поля, refId,
		// размер). Сессии не касается.
		if name := eventNameFor(ev.UnknownField); name != "" {
			c.lg.Printf("[uniproxy] proto event %s (oneof field %d, refId: %s) — no action", name, ev.UnknownField, ev.RefMessageID)
		} else {
			c.lg.Printf("[uniproxy] proto unknown event (oneof field %d, refId: %s, %d bytes) — ignored",
				ev.UnknownField, ev.RefMessageID, payloadLen)
		}
		return

	default:
		// SynchronizeStateResponse / Push / Ping / LogAck / TtsTimings и
		// прочие поддержанные, но не требующие действия события.
		if ev.Kind != "" {
			c.lg.Printf("[uniproxy] proto event %s (refId: %s) — no action", ev.Kind, ev.RefMessageID)
		}
	}
}

func (c *Client) handleControlJSON(payload []byte) {
	var env ServerMessageEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return
	}

	var allDirectives []Directive
	if env.Directive != nil {
		allDirectives = append(allDirectives, *env.Directive)
	}
	allDirectives = append(allDirectives, env.Directives...)

	if env.StreamControl != nil {
		sc := *env.StreamControl
		sc.Kind = StreamControlKindJSON
		if sc.Action == 0 {
			c.finishAudioStream(sc.StreamID)
		}
		c.mu.RLock()
		scCb := c.onStreamControl
		c.mu.RUnlock()
		if scCb != nil {
			defer scCb(sc)
		}
	}

	for _, d := range allDirectives {
		c.mu.RLock()
		cb := c.onDirective
		c.mu.RUnlock()
		if cb != nil {
			cb(d)
		}

		// Обрабатываем InputStartAck: сигнализируем ожидающему StartVoiceSession
		if strings.EqualFold(d.Header.Name, "InputStartAck") {
			c.lg.Printf("[uniproxy] JSON input acknowledged by server (InputStartAck refId: %s)", d.Header.RefMessageID)
			c.notifyAck(d.Header.RefMessageID)
			continue
		}

		// Сохраняем распознанный текст речи из ASR.Result
		if strings.EqualFold(d.Header.Namespace, "ASR") && strings.EqualFold(d.Header.Name, "Result") {
			var asrPayload struct {
				Recognition []struct {
					Normalized string `json:"normalized"`
				} `json:"recognition"`
			}
			if err := json.Unmarshal(d.Payload, &asrPayload); err == nil && len(asrPayload.Recognition) > 0 {
				norm := asrPayload.Recognition[0].Normalized
				refID := d.Header.RefMessageID
				if refID == "" {
					refID = d.Header.MessageID
				}
				c.retainResponseText(c.lastASR, refID, norm)
			}
		}

		// Проверяем вложенные директивы в VinsResponse (response.directives)
		var vinsWithDirectives struct {
			Response struct {
				Directives []Directive `json:"directives"`
			} `json:"response"`
		}
		if err := json.Unmarshal(d.Payload, &vinsWithDirectives); err == nil {
			for i := range vinsWithDirectives.Response.Directives {
				subD := vinsWithDirectives.Response.Directives[i]
				if subD.Header.Name == "" && subD.Name != "" {
					subD.Header.Name = subD.Name
				}
				if subD.Header.RefMessageID == "" {
					subD.Header.RefMessageID = d.Header.RefMessageID
				}
				vinsWithDirectives.Response.Directives[i] = subD
				if cb != nil {
					cb(subD)
				}
			}
		}

		// Проверяем, соответствует ли директива ожидающему запросу
		refID := d.Header.RefMessageID
		if refID != "" && terminalDirective(d) {
			c.mu.RLock()
			_, found := c.pendingRequests[refID]
			c.mu.RUnlock()

			if found {
				var speakText string
				var streamID uint32

				// 1. Проверяем Speak директиву
				if directiveName(d) == "Speak" {
					var sp SpeakPayload
					_ = json.Unmarshal(d.Payload, &sp)
					speakText = sp.Text
					streamID = d.Header.StreamID
					if streamID == 0 {
						streamID = sp.StreamID
					}
				}

				// 2. Проверяем Speak директивы внутри вложенных response.directives
				if speakText == "" && len(vinsWithDirectives.Response.Directives) > 0 {
					for _, subD := range vinsWithDirectives.Response.Directives {
						if directiveName(subD) == "Speak" {
							var sp SpeakPayload
							if err := json.Unmarshal(subD.Payload, &sp); err == nil {
								speakText = sp.Text
								streamID = subD.Header.StreamID
								if streamID == 0 {
									streamID = sp.StreamID
								}
								if speakText != "" || streamID != 0 {
									break
								}
							}
						}
					}
				}

				// 2. Проверяем VinsResponse
				var userQuery string
				if speakText == "" {
					var vinsResp struct {
						VoiceResponse struct {
							OutputSpeech struct {
								Text string `json:"text"`
							} `json:"output_speech"`
						} `json:"voice_response"`
						Response struct {
							Card struct {
								Text string `json:"text"`
							} `json:"card"`
							Cards []struct {
								Text string `json:"text"`
							} `json:"cards"`
						} `json:"response"`
						ChatDialogUpdate []struct {
							Messages []struct {
								Content struct {
									Request struct {
										RequestText string `json:"request_text"`
									} `json:"request"`
								} `json:"content"`
							} `json:"messages"`
						} `json:"chat_dialog_update"`
					}
					if err := json.Unmarshal(d.Payload, &vinsResp); err == nil {
						if vinsResp.VoiceResponse.OutputSpeech.Text != "" {
							speakText = vinsResp.VoiceResponse.OutputSpeech.Text
						} else if len(vinsResp.Response.Cards) > 0 && vinsResp.Response.Cards[0].Text != "" {
							speakText = vinsResp.Response.Cards[0].Text
						} else if vinsResp.Response.Card.Text != "" {
							speakText = vinsResp.Response.Card.Text
						}
						for _, up := range vinsResp.ChatDialogUpdate {
							for _, msg := range up.Messages {
								if msg.Content.Request.RequestText != "" {
									userQuery = msg.Content.Request.RequestText
									break
								}
							}
							if userQuery != "" {
								break
							}
						}
					}
				}

				if userQuery == "" && refID != "" {
					c.mu.RLock()
					userQuery = c.lastASR[refID]
					c.mu.RUnlock()
				}

				resp := &AliceResponse{
					Text:       speakText,
					UserQuery:  userQuery,
					Directives: allDirectives,
					StreamID:   streamID,
					HasAudio:   streamID > 0,
				}
				c.deliverResponse(refID, resp)
			}
		}
	}
}

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func directiveName(d Directive) string {
	if d.Header.Name != "" {
		return d.Header.Name
	}
	return d.Name
}
func terminalDirective(d Directive) bool {
	switch directiveName(d) {
	case "Speak", "VinsResponse", "TTS.Speak":
		return true
	}
	return false
}

func (c *Client) retainResponseText(dst map[string]string, refID, text string) {
	if refID == "" || text == "" || len(text) > maxRetainedResponseBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.pendingRequests[refID]; ok {
		dst[refID] = text
	}
}

func (c *Client) disconnect(conn *websocket.Conn) {
	if conn == nil {
		return
	}
	conn.Close()
	c.mu.Lock()
	if c.conn != conn {
		c.mu.Unlock()
		return
	}
	c.conn = nil
	c.connected = false
	c.disconnecting = true
	c.stopConnWatch()
	c.stopConnWatch = nil
	c.connCancel()
	c.connCtx, c.connCancel = nil, nil
	for _, ch := range c.pendingRequests {
		select {
		case ch <- nil:
		default:
		}
	}
	for _, session := range c.voiceSessions {
		session.stop()
	}
	clear(c.pendingRequests)
	clear(c.voiceSessions)
	clear(c.pendingAcks)
	clear(c.lastASR)
	clear(c.deferredText)
	clear(c.closedVoice)
	reading := c.readConn == conn
	c.mu.Unlock()
	if !reading {
		c.finishDisconnect()
	}
}

func (c *Client) finishReadLoop(conn *websocket.Conn) {
	c.disconnect(conn)
	c.mu.Lock()
	c.readConn = nil
	c.mu.Unlock()
	// Old read callbacks have returned before a reconnect can publish a new
	// socket or before the coordinator drops the old streams.
	c.finishDisconnect()
}

func (c *Client) finishDisconnect() {
	c.mu.RLock()
	callback := c.onDisconnect
	c.mu.RUnlock()
	if callback != nil {
		callback()
	}
	c.mu.Lock()
	c.disconnecting = false
	c.mu.Unlock()
}

func (c *Client) write(ctx context.Context, kind int, data []byte) error {
	c.mu.RLock()
	conn := c.conn
	c.mu.RUnlock()
	return c.writeConn(ctx, conn, kind, data)
}

func (c *Client) writeConn(ctx context.Context, conn *websocket.Conn, kind int, data []byte) error {
	return c.writeConnFrame(ctx, conn, kind, data, false)
}

func (c *Client) writeConnFrame(ctx context.Context, conn *websocket.Conn, kind int, data []byte, synchronizing bool) error {
	deadline := time.Now().Add(5 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for !c.wmu.TryLock() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.done:
			return errors.New("uniproxy: closed")
		case <-ticker.C:
			if time.Now().After(deadline) {
				return context.DeadlineExceeded
			}
		}
	}
	defer c.wmu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.RLock()
	ready := c.conn == conn && (c.connected || synchronizing) && !c.closed
	c.mu.RUnlock()
	if !ready || conn == nil {
		return ErrDisconnected
	}
	if err := conn.SetWriteDeadline(deadline); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	return conn.WriteMessage(kind, data)
}
