// Package session — серверная сторона WS-сессии устройства OpenQuasar.
package session

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"openquasar/pkg/wire"
	"openquasar/server/internal/commands"
	"openquasar/server/internal/config"
	"openquasar/server/internal/metrics"
	"openquasar/server/internal/registry"
)

var (
	ErrSendTimeout = errors.New("session: send timeout")
	ErrClosed      = errors.New("session: closed")
)

// close-коды протокола (4xxx — локальное пространство приложения).
const (
	CloseUnauthorized    = 4001
	CloseProtocolVersion = 4003
	CloseReplaced        = 4010
	CloseInvalidMessages = 4008
	CloseServerShutdown  = 4001
)

// Limiter абстрагирует защиту от перебора аутентификации.
type Limiter interface {
	RecordFailure(key string)
	RecordSuccess(key string)
	IsBlocked(key string) bool
}

type DeviceSession struct {
	conn            *websocket.Conn
	reg             *registry.Registry
	router          *commands.Router
	met             *metrics.Registry
	cfg             *config.Config
	limiter         Limiter
	settingsTrusted bool
	remote          string
	id              string
	deviceID        string
	log             *log.Logger

	send      chan *wire.Envelope
	closeOnce sync.Once
	closed    chan struct{}
}

func newSessionID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return "sess-" + hex.EncodeToString(b)
}

// Handle обслуживает одно подключение: handshake device.hello → welcome →
// цикл сообщений. first — уже прочитанное и разобранное первое сообщение
// (обязано быть device.hello). Возвращает после закрытия соединения.
func Handle(conn *websocket.Conn, first *wire.Envelope, cfg *config.Config, reg *registry.Registry, router *commands.Router, met *metrics.Registry, lg *log.Logger, remote string, limiter Limiter, settingsTrusted bool) {
	s := &DeviceSession{
		conn: conn, reg: reg, router: router, met: met, cfg: cfg, limiter: limiter,
		remote: remote, settingsTrusted: settingsTrusted, id: newSessionID(), log: lg,
		send: make(chan *wire.Envelope, 64), closed: make(chan struct{}),
	}
	s.run(first)
}

func (s *DeviceSession) SessionID() string { return s.id }
func (s *DeviceSession) DeviceID() string  { return s.deviceID }

// Send ставит сообщение в очередь на запись; таймаут 5с при полной очереди.
func (s *DeviceSession) Send(env *wire.Envelope) error {
	select {
	case s.send <- env:
		return nil
	case <-s.closed:
		return ErrClosed
	case <-time.After(5 * time.Second):
		return ErrSendTimeout
	}
}

func (s *DeviceSession) run(first *wire.Envelope) {
	defer s.shutdown("connection closed")

	s.conn.SetReadLimit(wire.MaxMessageSize + 1024)

	// --- Фаза 1: handshake (device.hello уже прочитан вызывающим) ---
	if first.Type != wire.TypeDeviceHello {
		s.sendNow(wire.ServerError(wire.ErrInvalidMessage, "first message must be device.hello", ""))
		s.closeNow(CloseInvalidMessages, "expected device.hello")
		return
	}
	if err := first.ValidateHello(); err != nil {
		s.sendNow(wire.ServerError(wire.ErrInvalidMessage, err.Error(), ""))
		s.closeNow(CloseInvalidMessages, "invalid hello")
		return
	}
	if first.ProtocolVersion != wire.ProtocolVersion {
		s.sendNow(wire.ServerError(wire.ErrProtocolUnsupported,
			"server speaks protocol v1, client sent v"+itoa(first.ProtocolVersion), first.RequestID))
		s.closeNow(CloseProtocolVersion, "protocol version mismatch")
		return
	}
	clientIP := s.remote
	if host, _, err := net.SplitHostPort(s.remote); err == nil {
		clientIP = host
	}
	if s.limiter != nil && (s.limiter.IsBlocked("ip:"+clientIP) || s.limiter.IsBlocked("dev:"+first.Device.ID)) {
		s.sendNow(wire.ServerError(wire.ErrUnauthorized, "too many authentication attempts, rate limited", first.RequestID))
		s.closeNow(CloseUnauthorized, "rate limited")
		return
	}

	ok, err := s.reg.Authenticate(first.Device.ID, first.Auth.Token)
	if err != nil {
		s.log.Printf("session %s: auth error for %s: %v", s.id, first.Device.ID, err)
	}
	if !ok {
		if s.limiter != nil {
			s.limiter.RecordFailure("ip:" + clientIP)
			s.limiter.RecordFailure("dev:" + first.Device.ID)
		}
		time.Sleep(50 * time.Millisecond)
		s.met.Counter("openquasar_auth_failures_total", "Failed device authentications", 1)
		s.sendNow(wire.ServerError(wire.ErrUnauthorized, "device authentication failed", first.RequestID))
		s.closeNow(CloseUnauthorized, "unauthorized")
		return
	}
	if s.limiter != nil {
		s.limiter.RecordSuccess("ip:" + clientIP)
		s.limiter.RecordSuccess("dev:" + first.Device.ID)
	}

	s.deviceID = first.Device.ID
	// Attach publishes the sender to command callers. Reserve the first two
	// queue positions before that happens. The writer starts only on success.
	s.send <- wire.Welcome(s.id, s.cfg.ServerVersion, s.cfg.Heartbeat.Interval)
	s.send <- wire.StateRequest("state-sync-" + s.id)
	if err := s.reg.Attach(s, first.Device, s.remote, s.settingsTrusted); err != nil {
		s.sendNow(wire.ServerError(wire.ErrInternal, err.Error(), first.RequestID))
		s.closeNow(CloseServerShutdown, "attach failed")
		return
	}
	// Замещённая сессия закроется сама; наш Detach не должен снять заменившую.
	defer s.reg.Detach(s, "session end")
	defer s.router.FailPending(s.deviceID, s.id)

	// --- Фаза 2: запись welcome, запроса состояния и следующих сообщений ---
	writeDone := make(chan struct{})
	go s.writeLoop(writeDone)
	defer func() {
		s.closeOnce.Do(func() { close(s.closed) })
		s.conn.Close()
		select {
		case <-writeDone:
		case <-time.After(2 * time.Second):
		}
	}()

	// --- Фаза 3: цикл сообщений ---
	s.conn.SetReadDeadline(time.Now().Add(s.cfg.HeartbeatTimeoutDur()))
	invalid := 0
	for {
		env, err := s.readOne()
		if err != nil {
			return
		}
		s.conn.SetReadDeadline(time.Now().Add(s.cfg.HeartbeatTimeoutDur()))
		switch env.Type {
		case wire.TypeDeviceHeartbeat:
			s.reg.Touch(s.deviceID)

		case wire.TypeDeviceState:
			if env.State == nil {
				s.Send(wire.ServerError(wire.ErrInvalidMessage, "device.state requires state", env.RequestID))
				invalid++
				break
			}
			env.State.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
			if err := s.reg.UpdateState(s.deviceID, env.State); err != nil {
				s.log.Printf("session %s: state update: %v", s.id, err)
			}

		case wire.TypeDeviceCommandResult:
			s.router.OnResult(s.deviceID, env.RequestID, env, s.id)
			s.reg.Touch(s.deviceID)

		case wire.TypeDeviceEvent:
			s.met.Counter("openquasar_device_events_total", "Custom events received from devices", 1)
			s.reg.Touch(s.deviceID)

		case wire.TypeDeviceGoodbye:
			s.closeNow(websocket.CloseNormalClosure, "goodbye")
			return

		default:
			invalid++
			s.Send(wire.ServerError(wire.ErrInvalidMessage, "unexpected message type "+env.Type, env.RequestID))
		}
		if invalid >= 3 {
			s.closeNow(CloseInvalidMessages, "too many invalid messages")
			return
		}
	}
}

func itoa(v int) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (s *DeviceSession) readOne() (*wire.Envelope, error) {
	for {
		mt, data, err := s.conn.ReadMessage()
		if err != nil {
			return nil, err
		}
		if mt != websocket.TextMessage {
			s.sendNow(wire.ServerError(wire.ErrInvalidMessage, "text frames only", ""))
			continue
		}
		env, err := wire.Decode(data)
		if err != nil {
			s.sendNow(wire.ServerError(wire.ErrInvalidMessage, err.Error(), ""))
			continue
		}
		return env, nil
	}
}

// sendNow — синхронная запись (только до старта writeLoop).
func (s *DeviceSession) sendNow(env *wire.Envelope) {
	b, err := env.Encode()
	if err != nil {
		return
	}
	s.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	s.conn.WriteMessage(websocket.TextMessage, b)
}

func (s *DeviceSession) writeLoop(done chan struct{}) {
	defer close(done)
	pingEvery := s.cfg.HeartbeatIntervalDur() / 2
	if pingEvery < time.Second {
		pingEvery = time.Second
	}
	ticker := time.NewTicker(pingEvery)
	defer ticker.Stop()
	for {
		select {
		case <-s.closed:
			return
		case env := <-s.send:
			b, err := env.Encode()
			if err != nil {
				continue
			}
			s.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if s.conn.WriteMessage(websocket.TextMessage, b) != nil {
				return
			}
		case <-ticker.C:
			s.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if s.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) != nil {
				return
			}
		}
	}
}

func (s *DeviceSession) closeNow(code int, reason string) {
	s.closeOnce.Do(func() { close(s.closed) })
	s.conn.WriteControl(websocket.CloseMessage,
		websocket.FormatCloseMessage(code, reason), time.Now().Add(time.Second))
	s.conn.Close()
}

func (s *DeviceSession) shutdown(reason string) {
	s.closeOnce.Do(func() { close(s.closed) })
	s.conn.Close()
}

// Upgrade выполняет WS-apgrade с общими ограничениями (origin не проверяем:
// протокол устройств не браузерный; для observer-канала origin проверяет api).
func Upgrade(w http.ResponseWriter, r *http.Request) (*websocket.Conn, error) {
	up := websocket.Upgrader{
		Subprotocols:    []string{"openquasar.v1"},
		ReadBufferSize:  4096,
		WriteBufferSize: 4096,
		CheckOrigin:     func(r *http.Request) bool { return true },
	}
	c, err := up.Upgrade(w, r, nil)
	if err != nil {
		return nil, err
	}
	return c, nil
}
