// Package commands — маршрутизатор команд устройство↔вызов REST.
// Идемпотентность: повторный Submit с тем же (device_id, request_id) возвращает
// кэшированный результат вместо повторной доставки устройству.
package commands

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"openquasar/pkg/wire"
	"openquasar/server/internal/metrics"
	"openquasar/server/internal/registry"
	"openquasar/server/internal/storage"
)

var (
	ErrReserved  = errors.New("reserved settings command or request ID")
	ErrOffline   = registry.ErrOffline
	ErrTimeout   = errors.New("command timed out")
	ErrDuplicate = errors.New("command with this request_id is already in flight")
)

type pending struct {
	ch        chan *wire.Envelope
	sessionID string
	command   string
	params    string
	done      bool
}

type dedupEntry struct {
	result  *wire.Envelope
	command string
	params  string
}

type Router struct {
	mu       sync.Mutex
	pend     map[string]*pending
	dedup    map[string]*dedupEntry
	order    []string // FIFO ключей dedup для вытеснения
	maxDedup int
	store    *storage.Store
	bus      publisher
	met      *metrics.Registry
}

type publisher interface {
	Publish(typ, deviceID string, data any) (int64, error)
}

func New(store *storage.Store, bus publisher, met *metrics.Registry, maxDedup int) *Router {
	if maxDedup < 16 {
		maxDedup = 16
	}
	r := &Router{
		pend: map[string]*pending{}, dedup: map[string]*dedupEntry{},
		maxDedup: maxDedup, store: store, bus: bus, met: met,
	}
	if met != nil {
		met.GaugeFn("openquasar_commands_pending", "Number of in-flight commands waiting for device response", func() float64 {
			r.mu.Lock()
			defer r.mu.Unlock()
			return float64(len(r.pend))
		})
	}
	return r
}

func key(deviceID, requestID string) string { return deviceID + "\x1f" + requestID }

// NewRequestID генерирует request_id для команд без него.
func NewRequestID() string {
	b := make([]byte, 12)
	rand.Read(b)
	return "req-" + hex.EncodeToString(b)
}

// Submit доставляет команду устройству и ждёт device.command_result.
// Контекст отменяет ожидание (команда при этом НЕ отзывается у устройства —
// результат, если придёт позже, попадёт в dedup-кэш).
const settingsRequestPrefix = "settings-"

func IsSettingsCommand(command string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(command)), "settings.")
}

func (r *Router) Submit(ctx context.Context, reg *registry.Registry, deviceID, requestID, command string, params json.RawMessage, timeout time.Duration) (*wire.Envelope, error) {
	if IsSettingsCommand(command) || strings.HasPrefix(requestID, settingsRequestPrefix) {
		return nil, ErrReserved
	}
	return r.submit(ctx, reg, deviceID, requestID, command, params, timeout, false, "")
}

// SubmitSettings carries only the two settings commands, with a server-generated
// request ID. Their payloads, results and errors are excluded from history and events.
func (r *Router) SubmitSettings(ctx context.Context, reg *registry.Registry, deviceID, sessionID, command string, params json.RawMessage, timeout time.Duration) (*wire.Envelope, error) {
	if command != wire.CmdSettingsGet && command != wire.CmdSettingsApply {
		return nil, ErrReserved
	}
	return r.submit(ctx, reg, deviceID, settingsRequestPrefix+NewRequestID(), command, params, timeout, true, sessionID)
}

func (r *Router) submit(ctx context.Context, reg *registry.Registry, deviceID, requestID, command string, params json.RawMessage, timeout time.Duration, private bool, expectedSession string) (*wire.Envelope, error) {
	if requestID == "" {
		requestID = NewRequestID()
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	k := key(deviceID, requestID)

	r.mu.Lock()
	if e, ok := r.dedup[k]; ok {
		// OQ-A06: проверка совпадения команды и параметров при повторном Submit
		if e.command != "" && (e.command != command || (len(params) > 0 && e.params != string(params))) {
			r.mu.Unlock()
			return nil, fmt.Errorf("%w: command mismatch for request_id", ErrDuplicate)
		}
		r.mu.Unlock()
		return e.result, nil
	}
	if _, busy := r.pend[k]; busy {
		r.mu.Unlock()
		return nil, ErrDuplicate
	}
	p := &pending{
		ch:      make(chan *wire.Envelope, 1),
		command: command,
		params:  string(params),
	}
	r.pend[k] = p
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		if cur, ok := r.pend[k]; ok && cur == p {
			cur.done = true
			delete(r.pend, k)
		}
		r.mu.Unlock()
	}()

	sender, online := reg.Sender(deviceID)
	if !online || (expectedSession != "" && sender.SessionID() != expectedSession) {
		return nil, ErrOffline
	}

	// OQ-A02: привязка команды к поколению соединения (сессии)
	r.mu.Lock()
	if cur, ok := r.pend[k]; ok && cur == p {
		p.sessionID = sender.SessionID()
	}
	r.mu.Unlock()

	if !private {
		if err := r.store.InsertCommand(deviceID, requestID, command, params, time.Now().UTC()); err != nil && !errors.Is(err, storage.ErrConflict) {
			return nil, fmt.Errorf("audit: %w", err)
		}
		r.bus.Publish("command.sent", deviceID, map[string]any{"request_id": requestID, "command": command})
	}

	if err := sender.Send(wire.Command(requestID, command, params)); err != nil {
		return nil, ErrOffline
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case env, ok := <-p.ch:
		if !ok || env == nil {
			return nil, ErrOffline
		}
		if !private {
			r.finish(deviceID, requestID, env)
		}
		return env, nil
	case <-timer.C:
		if !private {
			r.store.FinishCommand(deviceID, requestID, "timeout", nil, "timeout", time.Now().UTC())
			r.met.Counter("openquasar_commands_total{status=\"timeout\"}", "Routed commands by status", 1)
			r.bus.Publish("command.failed", deviceID, map[string]any{"request_id": requestID, "command": command, "error": "timeout"})
		}
		return nil, ErrTimeout
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (r *Router) finish(deviceID, requestID string, env *wire.Envelope) {
	status := "ok"
	if env.Status != wire.StatusOK {
		status = "error"
	}
	r.store.FinishCommand(deviceID, requestID, status, env.Result, env.Error, time.Now().UTC())
	r.met.Counter(fmt.Sprintf("openquasar_commands_total{status=%q}", status), "Routed commands by status", 1)
	if status == "ok" {
		r.bus.Publish("command.completed", deviceID, map[string]any{"request_id": requestID, "result": json.RawMessage(env.Result)})
	} else {
		r.bus.Publish("command.failed", deviceID, map[string]any{"request_id": requestID, "error": env.Error, "error_code": env.ErrCode})
	}
}

// OnResult вызывается сессией при получении device.command_result.
// Безопасен при конкурентном вызове с FailPending, Submit и тайм-аутами.
func (r *Router) OnResult(deviceID, requestID string, env *wire.Envelope, sessionID ...string) {
	k := key(deviceID, requestID)
	r.mu.Lock()
	p, ok := r.pend[k]
	if strings.HasPrefix(requestID, settingsRequestPrefix) {
		if ok && !p.done && len(sessionID) == 1 && p.sessionID == sessionID[0] {
			p.done = true
			delete(r.pend, k)
			p.ch <- env
		}
		r.mu.Unlock()
		return
	}
	var ch chan *wire.Envelope
	cmdName := ""
	cmdParams := ""
	if ok && !p.done {
		p.done = true
		delete(r.pend, k)
		ch = p.ch
		cmdName = p.command
		cmdParams = p.params
	}
	// OQ-A06: всегда кэшируем результат для идемпотентности (в том числе при позднем ответе)
	r.dedup[k] = &dedupEntry{
		result:  env,
		command: cmdName,
		params:  cmdParams,
	}
	r.order = append(r.order, k)
	for len(r.order) > r.maxDedup {
		old := r.order[0]
		r.order = r.order[1:]
		delete(r.dedup, old)
	}
	r.mu.Unlock()

	if ch != nil {
		select {
		case ch <- env:
		default:
		}
	} else {
		// Поздний ответ после тайм-аута или отмены: фиксируем завершение в БД
		r.finish(deviceID, requestID, env)
	}
}

// FailPending завершает ожидающие команды устройства ошибкой offline.
// При передаче sessionID завершаются только команды, привязанные к этой конкретной
// сессии/поколению соединения (OQ-A02: разрыв старого WS не отменяет запросы нового WS).
// Использует доставку nil вместо close(ch), предотвращая panic "send on closed channel" (OQ-A01).
func (r *Router) FailPending(deviceID string, sessionID ...string) {
	targetSession := ""
	if len(sessionID) > 0 {
		targetSession = sessionID[0]
	}
	r.mu.Lock()
	var toNotify []chan *wire.Envelope
	for k, p := range r.pend {
		if !matchDevice(k, deviceID) {
			continue
		}
		if targetSession != "" && p.sessionID != "" && p.sessionID != targetSession {
			continue
		}
		if !p.done {
			p.done = true
			delete(r.pend, k)
			toNotify = append(toNotify, p.ch)
		}
	}
	r.mu.Unlock()

	for _, ch := range toNotify {
		select {
		case ch <- nil:
		default:
		}
	}
}

func matchDevice(k, deviceID string) bool {
	return len(k) > len(deviceID) && k[:len(deviceID)] == deviceID && k[len(deviceID)] == '\x1f'
}
