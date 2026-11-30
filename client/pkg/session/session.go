// Package session — клиентская сессия Quasar Client: подключение к серверу,
// регистрация, heartbeat, приём команд, реконнект с backoff.
package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"openquasar/client/pkg/clientconf"
	"openquasar/client/pkg/device"
	"openquasar/pkg/wire"
)

// State — состояние конечного автомата сессии (см. docs/architecture/STATE_MACHINES.md).
type State string

const (
	StateDisconnected State = "disconnected"
	StateConnecting   State = "connecting"
	StateHelloSent    State = "hello_sent"
	StateOnline       State = "online"
	StateBackoff      State = "backoff"
)

// Stats — счётчики сессии для диагностики и тестов.
type Stats struct {
	Connects       int
	Reconnects     int
	Commands       int
	Errors         int
	LastWelcome    time.Time
	LastDrop       time.Time
	LastDropReason string
}

type Session struct {
	cfg     *clientconf.Config
	handler device.Handler
	log     *log.Logger

	// ProtocolVersionOverride — тестовый крючок: если >0, hello отправляется
	// с этой версией (e2e-проверка несовпадения версий протокола).
	ProtocolVersionOverride int

	mu         sync.Mutex
	state      State
	stats      Stats
	conn       *websocket.Conn
	serverCaps []string
	wmu        chan struct{} // сериализует записи с отменяемым ожиданием
	dialer     websocket.Dialer

	// OQ-A06: кэш дедупликации входящих команд на клиенте
	dedupMu   sync.Mutex
	dedupResp map[string]*wire.Envelope
	dedupOrd  []string
}

func New(cfg *clientconf.Config, h device.Handler, lg *log.Logger) *Session {
	if lg == nil {
		lg = log.Default()
	}
	return &Session{
		cfg:       cfg,
		handler:   h,
		log:       lg,
		state:     StateDisconnected,
		wmu:       make(chan struct{}, 1),
		dedupResp: make(map[string]*wire.Envelope),
	}
}

func (s *Session) State() State { s.mu.Lock(); defer s.mu.Unlock(); return s.state }
func (s *Session) Stats() Stats { s.mu.Lock(); defer s.mu.Unlock(); return s.stats }

// ServerCapabilities returns a snapshot for the current managed connection.
func (s *Session) ServerCapabilities() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.serverCaps...)
}

func (s *Session) setState(st State) {
	s.mu.Lock()
	if s.state != st {
		s.state = st
	}
	if st != StateOnline {
		s.serverCaps = nil
	}
	s.mu.Unlock()
}

// fatal — ошибки, при которых бессмысленно сразу переподключаться
// (например, несовпадение версии протокола: сервер не изменится от ретрая).
var errFatal = errors.New("fatal session error")

// Run блокирует до отмены ctx: подключение → регистрация → цикл → обрыв →
// backoff → повтор. Gracious shutdown: при отмене отправляет device.goodbye.
func (s *Session) Run(ctx context.Context) error {
	defer s.setState(StateDisconnected)
	if err := s.cfg.Validate(); err != nil {
		return err
	}
	backoff := s.cfg.Reconnect.MinBackoffSec
	for {
		err := s.connectOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, errFatal) {
			return err
		}
		if err != nil {
			s.bump("errors")
			s.log.Printf("session: %v", err)
		}
		// Стабильное соединение сбрасывает backoff.
		if s.wasStable() {
			backoff = s.cfg.Reconnect.MinBackoffSec
		}
		s.setState(StateBackoff)
		wait := backoff * (0.75 + 0.5*rand.Float64()) // джиттер ±25%
		s.log.Printf("session: reconnecting in %.1fs", wait)
		select {
		case <-time.After(time.Duration(wait * float64(time.Second))):
		case <-ctx.Done():
			return nil
		}
		backoff *= s.cfg.Reconnect.Multiplier
		if backoff > s.cfg.Reconnect.MaxBackoffSec {
			backoff = s.cfg.Reconnect.MaxBackoffSec
		}
	}
}

func (s *Session) wasStable() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stats.LastWelcome.IsZero() || s.stats.LastDrop.IsZero() {
		return false
	}
	return s.stats.LastDrop.Sub(s.stats.LastWelcome).Seconds() >= s.cfg.Reconnect.StableAfterSec
}

func (s *Session) bump(field string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch field {
	case "connects":
		s.stats.Connects++
	case "reconnects":
		s.stats.Reconnects++
	case "commands":
		s.stats.Commands++
	case "errors":
		s.stats.Errors++
	}
}

// connectOnce обслуживает одно соединение от dial до разрыва.
func (s *Session) connectOnce(ctx context.Context) error {
	ctx, cancelConnection := context.WithCancel(ctx)
	defer cancelConnection()
	s.setState(StateConnecting)

	dialCtx, cancelDial := context.WithTimeout(ctx, 15*time.Second)
	conn, resp, err := s.dialer.DialContext(dialCtx, s.cfg.ServerURL, http.Header{
		"Sec-WebSocket-Protocol": []string{"openquasar.v1"},
	})
	cancelDial()
	if err != nil {
		if resp != nil {
			return fmt.Errorf("dial: %w (http %d)", err, resp.StatusCode)
		}
		return fmt.Errorf("dial: %w", err)
	}
	s.mu.Lock()
	wasConnected := s.stats.Connects > 0
	s.stats.Connects++
	if wasConnected {
		s.stats.Reconnects++
	}
	s.conn = conn
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.conn = nil
		s.mu.Unlock()
		conn.Close()
	}()

	// Аварийное закрытие нижележащего TCP при отмене ctx (иначе ReadMessage
	// может висеть до серверного таймаута).
	raw := conn.UnderlyingConn()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-ctx.Done():
			goodbyeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = s.writeTo(goodbyeCtx, conn, &wire.Envelope{Type: wire.TypeDeviceGoodbye})
			cancel()
			raw.Close()
		case <-stop:
		}
	}()

	conn.SetReadLimit(wire.MaxMessageSize + 1024)

	// --- hello → welcome ---
	s.setState(StateHelloSent)
	protoVer := wire.ProtocolVersion
	if s.ProtocolVersionOverride > 0 {
		protoVer = s.ProtocolVersionOverride
	}
	hello := wire.Hello(protoVer, wire.DeviceInfo{
		ID: s.cfg.DeviceID, Name: s.cfg.Device.Name, Model: s.cfg.Device.Model,
		Platform: s.cfg.Device.Platform, Firmware: s.cfg.Device.Firmware,
		Caps: s.handler.Capabilities(),
	}, s.cfg.Token)
	if err := s.write(ctx, hello); err != nil {
		return fmt.Errorf("hello: %w", err)
	}
	conn.SetReadDeadline(time.Now().Add(time.Duration(s.cfg.HelloTimeoutSec) * time.Second))
	first, err := s.read()
	if err != nil {
		return fmt.Errorf("welcome: %w", err)
	}
	if first.Type != wire.TypeServerWelcome {
		if first.Type == wire.TypeServerError {
			if first.Code == wire.ErrProtocolUnsupported {
				return fmt.Errorf("%w: server rejected protocol version: %s", errFatal, first.Message)
			}
			if first.Code == wire.ErrUnauthorized {
				// Токен неверен; ретрай бессмыслен до смены конфигурации,
				// но оставляем цикл — токен может поправить на лету нельзя,
				// поэтому помечаем fatal.
				return fmt.Errorf("%w: unauthorized: %s", errFatal, first.Message)
			}
			return fmt.Errorf("server error: %s (%s)", first.Message, first.Code)
		}
		return fmt.Errorf("expected server.welcome, got %q", first.Type)
	}
	heartbeat := s.cfg.HeartbeatIntervalSec
	if first.HeartbeatInterval > 0 {
		// Сервер может задать свой интервал; берём минимум (чаще — безопаснее).
		if first.HeartbeatInterval < heartbeat {
			heartbeat = first.HeartbeatInterval
		}
	}
	if first.ProtocolVersion != 0 && first.ProtocolVersion != wire.ProtocolVersion {
		return fmt.Errorf("%w: protocol mismatch after welcome: %d", errFatal, first.ProtocolVersion)
	}

	s.mu.Lock()
	s.stats.LastWelcome = time.Now()
	s.stats.LastDropReason = ""
	s.serverCaps = append([]string(nil), first.Capabilities...)
	s.state = StateOnline
	s.mu.Unlock()
	s.log.Printf("session: online (server %s, session %s, heartbeat %ds)",
		first.ServerVersion, first.SessionID, heartbeat)

	link := &clientLink{sess: s, conn: conn, ctx: ctx}
	s.handler.OnLink(ctx, link)
	defer func() {
		s.setState(StateDisconnected)
		cancelConnection()
		s.handler.OnUnlink()
	}()

	// Heartbeat-тикер и цикл чтения.
	hbCtx, hbCancel := context.WithCancel(ctx)
	defer hbCancel()
	go s.heartbeatLoop(hbCtx, conn, heartbeat)

	readDeadline := heartbeat * 3
	if readDeadline < 10 {
		readDeadline = 10
	}
	conn.SetPingHandler(func(appData string) error {
		_ = conn.SetReadDeadline(time.Now().Add(time.Duration(readDeadline) * time.Second))
		return conn.WriteControl(websocket.PongMessage, []byte(appData), time.Now().Add(5*time.Second))
	})
	for {
		conn.SetReadDeadline(time.Now().Add(time.Duration(readDeadline) * time.Second))
		env, err := s.read()
		if err != nil {
			s.mu.Lock()
			s.stats.LastDrop = time.Now()
			s.stats.LastDropReason = err.Error()
			s.mu.Unlock()
			if ctx.Err() != nil {
				// graceful: уже отправили goodbye? попробуем здесь.
				return nil
			}
			return fmt.Errorf("read: %w", err)
		}
		if err := s.dispatch(ctx, env); err != nil {
			if errors.Is(err, errFatal) {
				return err
			}
			s.log.Printf("session: dispatch %q: %v", env.Type, err)
		}
	}
}

// dispatch обрабатывает одно входящее сообщение сервера.
func (s *Session) dispatch(ctx context.Context, env *wire.Envelope) error {
	switch env.Type {
	case wire.TypeDeviceCommand:
		s.bump("commands")

		// OQ-A06: проверка кэша дедупликации на клиенте перед выполнением
		if env.RequestID != "" {
			s.dedupMu.Lock()
			if cached, exists := s.dedupResp[env.RequestID]; exists {
				s.dedupMu.Unlock()
				return s.write(ctx, cached)
			}
			s.dedupMu.Unlock()
		}

		result, changed, cerr := s.handler.HandleCommand(ctx, env.Command, env.Params)
		var reply *wire.Envelope
		switch {
		case cerr != nil:
			reply = wire.CommandResultError(env.RequestID, cerr.Code, cerr.Message)
		default:
			reply = wire.CommandResultOK(env.RequestID, result)
		}

		if env.RequestID != "" {
			s.dedupMu.Lock()
			s.dedupResp[env.RequestID] = reply
			s.dedupOrd = append(s.dedupOrd, env.RequestID)
			for len(s.dedupOrd) > 256 {
				old := s.dedupOrd[0]
				s.dedupOrd = s.dedupOrd[1:]
				delete(s.dedupResp, old)
			}
			s.dedupMu.Unlock()
		}

		if err := s.write(ctx, reply); err != nil {
			return err
		}
		if changed {
			st := s.handler.State()
			st.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
			if err := s.write(ctx, wire.State(st, false)); err != nil {
				return err
			}
		}
		return nil

	case wire.TypeStateRequest:
		st := s.handler.State()
		st.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		return s.write(ctx, wire.State(st, true))

	case wire.TypeServerError:
		s.log.Printf("session: server error %s: %s (request %s)", env.Code, env.Message, env.RequestID)
		return nil

	case wire.TypeEventMessage, wire.TypeSnapshotMessage:
		return nil // для клиента не значимы

	default:
		return fmt.Errorf("unexpected message type %q", env.Type)
	}
}

func (s *Session) heartbeatLoop(ctx context.Context, conn *websocket.Conn, everySec int) {
	if everySec <= 0 {
		everySec = 30
	}
	t := time.NewTicker(time.Duration(everySec) * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.writeTo(ctx, conn, wire.Heartbeat()); err != nil {
				return
			}
		}
	}
}

func (s *Session) read() (*wire.Envelope, error) {
	for {
		mt, data, err := s.connRead()
		if err != nil {
			return nil, err
		}
		if mt != websocket.TextMessage {
			continue
		}
		env, err := wire.Decode(data)
		if err != nil {
			s.log.Printf("session: ignoring malformed frame: %v", err)
			continue
		}
		return env, nil
	}
}

func (s *Session) connRead() (int, []byte, error) {
	s.mu.Lock()
	c := s.conn
	s.mu.Unlock()
	if c == nil {
		return 0, nil, errors.New("connection closed")
	}
	return c.ReadMessage()
}

// write сериализует запись (одновременные писатели: read loop, heartbeat, link).
func (s *Session) write(ctx context.Context, env *wire.Envelope) error {
	s.mu.Lock()
	c := s.conn
	s.mu.Unlock()
	return s.writeTo(ctx, c, env)
}

func (s *Session) writeTo(ctx context.Context, c *websocket.Conn, env *wire.Envelope) error {
	b, err := env.Encode()
	if err != nil {
		return err
	}
	if c == nil {
		return errors.New("connection closed")
	}
	select {
	case s.wmu <- struct{}{}:
		defer func() { <-s.wmu }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	active := s.conn == c
	s.mu.Unlock()
	if !active {
		return errors.New("connection expired")
	}
	deadline := time.Now().Add(10 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := c.SetWriteDeadline(deadline); err != nil {
		return err
	}
	return c.WriteMessage(websocket.TextMessage, b)
}

// clientLink — реализация device.Link поверх активной сессии.
type clientLink struct {
	sess *Session
	conn *websocket.Conn
	ctx  context.Context
}

func (l *clientLink) SendEvent(eventType string, data json.RawMessage) error {
	return l.sess.writeTo(l.ctx, l.conn, &wire.Envelope{
		Type: wire.TypeDeviceEvent, EventType: eventType, EventData: data,
	})
}

func (l *clientLink) SendState(st *wire.DeviceState, full bool) error {
	st.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	return l.sess.writeTo(l.ctx, l.conn, wire.State(st, full))
}

func (l *clientLink) Drop(reason string) {
	s := l.sess
	s.mu.Lock()
	if s.conn != l.conn || l.ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	c := l.conn
	s.stats.LastDrop = time.Now()
	s.stats.LastDropReason = reason
	s.mu.Unlock()
	if c != nil {
		// Жёсткий разрыв TCP: read loop получит ошибку и запустит реконнект.
		c.UnderlyingConn().Close()
	}
}

// Goodbye — graceful отключение (вызывается из main перед отменой ctx).
func (s *Session) Goodbye(ctx context.Context) {
	gctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = s.write(gctx, &wire.Envelope{Type: wire.TypeDeviceGoodbye})
}

// TestDrop разрывает текущее соединение (обрыв сети; e2e-тесты и диагностика).
func (s *Session) TestDrop() {
	s.mu.Lock()
	c := s.conn
	s.stats.LastDrop = time.Now()
	s.stats.LastDropReason = "test drop"
	s.mu.Unlock()
	if c != nil {
		c.UnderlyingConn().Close()
	}
}
