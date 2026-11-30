// Package registry — реестр устройств Quasar Server: метаданные, токены,
// online-сессии, состояния.
package registry

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"openquasar/pkg/wire"
	"openquasar/server/internal/config"
	"openquasar/server/internal/metrics"
	"openquasar/server/internal/storage"
)

var (
	ErrUnknownDevice = errors.New("unknown device")
	ErrOffline       = errors.New("device offline")
	ErrLimit         = errors.New("registry limit reached")
	ErrUnauthorized  = errors.New("device authentication failed")
)

// Sender — интерфейс доставки сообщений устройству (реализуется сессией WS).
type Sender interface {
	Send(env *wire.Envelope) error
	SessionID() string
	DeviceID() string
}

// Device — текущее представление устройства в реестре.
type Device struct {
	ID              string          `json:"id"`
	Name            string          `json:"name,omitempty"`
	Model           string          `json:"model,omitempty"`
	Platform        string          `json:"platform,omitempty"`
	Firmware        string          `json:"firmware,omitempty"`
	Capabilities    map[string]bool `json:"capabilities,omitempty"`
	FirstSeen       time.Time       `json:"first_seen"`
	LastSeen        time.Time       `json:"last_seen"`
	RegisteredBy    string          `json:"registered_by,omitempty"`
	Online          bool            `json:"online"`
	SessionID       string          `json:"session_id,omitempty"`
	OnlineSince     time.Time       `json:"online_since,omitempty"`
	SettingsTrusted bool            `json:"-"`
	RemoteAddr      string          `json:"remote_addr,omitempty"`
	State           json.RawMessage `json:"state,omitempty"`
	StateUpdated    time.Time       `json:"state_updated,omitempty"`
}

type Registry struct {
	mu        sync.RWMutex
	cfg       *config.Config
	store     *storage.Store
	bus       publisher
	met       *metrics.Registry
	devices   map[string]*Device
	senders   map[string]Sender
	sessCount int
	started   time.Time
}

// publisher — минимальный интерфейс шины (избегает цикла импортов).
type publisher interface {
	Publish(typ, deviceID string, data any) (int64, error)
}

func New(cfg *config.Config, store *storage.Store, bus publisher, met *metrics.Registry) (*Registry, error) {
	r := &Registry{
		cfg: cfg, store: store, bus: bus, met: met,
		devices: map[string]*Device{}, senders: map[string]Sender{},
		started: time.Now(),
	}
	recs, err := store.Devices()
	if err != nil {
		return nil, err
	}
	for _, rec := range recs {
		st, updated, _, _ := store.State(rec.ID)
		r.devices[rec.ID] = &Device{
			ID: rec.ID, Name: rec.Name, Model: rec.Model, Platform: rec.Platform,
			Firmware: rec.Firmware, Capabilities: rec.Caps,
			FirstSeen: rec.FirstSeen, LastSeen: rec.LastSeen,
			RegisteredBy: rec.RegisteredBy, State: st, StateUpdated: updated,
		}
	}
	if met != nil {
		met.GaugeFn("openquasar_devices_registered", "Number of registered devices", func() float64 {
			return float64(r.Count())
		})
		met.GaugeFn("openquasar_devices_online", "Number of online devices", func() float64 {
			return float64(r.OnlineCount())
		})
	}
	return r, nil
}

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

// Authenticate проверяет токен устройства: сначала токены из конфигурации,
// затем сохранённые в БД (sha256). При open_registration неизвестное устройство
// регистрируется с предъявленным токеном.
func (r *Registry) Authenticate(deviceID, token string) (bool, error) {
	if deviceID == "" || token == "" {
		return false, nil
	}
	if cfgTok, ok := r.cfg.Auth.Devices[deviceID]; ok {
		for _, rawTok := range strings.Split(cfgTok, ",") {
			wantTok := strings.TrimSpace(rawTok)
			if wantTok == "" {
				continue
			}
			want := hashToken(wantTok)
			got := hashToken(token)
			if subtle.ConstantTimeCompare([]byte(want), []byte(got)) == 1 {
				return true, nil
			}
		}
		return false, nil
	}
	rec, exists, err := r.store.Device(deviceID)
	if err != nil {
		return false, err
	}
	if exists {
		if rec.TokenHash == "" {
			// Устройство записано без токена — закрепляем предъявленный токен
			// только при open_registration.
			if r.cfg.Auth.OpenRegistration {
				if err := r.store.SetTokenHash(deviceID, hashToken(token)); err != nil {
					return false, err
				}
				return true, nil
			}
			return false, nil
		}
		got := hashToken(token)
		return subtle.ConstantTimeCompare([]byte(rec.TokenHash), []byte(got)) == 1, nil
	}
	if r.cfg.Auth.OpenRegistration {
		if err := r.store.SetDeviceToken(deviceID, hashToken(token)); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

// Attach регистрирует сессию устройства: обновляет метаданные, закрывает
// предыдущую сессию этого устройства (замещение), публикует device.online.
func (r *Registry) Attach(s Sender, info wire.DeviceInfo, remote string, trusted ...bool) error {
	now := time.Now().UTC()
	r.mu.Lock()
	if r.sessCount >= r.cfg.Limits.MaxWSSessions {
		r.mu.Unlock()
		return ErrLimit
	}
	d, ok := r.devices[info.ID]
	if !ok {
		if len(r.devices) >= r.cfg.Limits.MaxDevices {
			r.mu.Unlock()
			return ErrLimit
		}
		d = &Device{ID: info.ID, FirstSeen: now, RegisteredBy: "hello"}
		r.devices[info.ID] = d
	}
	old := r.senders[info.ID]
	r.senders[info.ID] = s
	r.sessCount++
	d.Name, d.Model, d.Platform, d.Firmware = info.Name, info.Model, info.Platform, info.Firmware
	d.Capabilities = info.Caps
	d.LastSeen, d.Online, d.SessionID, d.OnlineSince, d.RemoteAddr = now, true, s.SessionID(), now, remote
	d.SettingsTrusted = len(trusted) == 1 && trusted[0]
	view := d.view()
	r.mu.Unlock()

	if old != nil {
		// Замещение: старая сессия получит close от своей shutdown-логики.
		old.Send(wire.ServerError("replaced", "session replaced by new connection", ""))
	}
	if err := r.store.UpsertDevice(storage.DeviceRecord{
		ID: view.ID, Name: view.Name, Model: view.Model, Platform: view.Platform, Firmware: view.Firmware,
		Caps: view.Capabilities, FirstSeen: view.FirstSeen, LastSeen: now,
	}); err != nil {
		return err
	}
	r.bus.Publish("device.online", info.ID, view)
	r.met.Counter("openquasar_sessions_total", "Accepted device sessions", 1)
	return nil
}

// Detach снимает сессию, если она текущая для устройства.
func (r *Registry) Detach(s Sender, reason string) {
	r.mu.Lock()
	d, ok := r.devices[s.DeviceID()]
	if !ok || d.SessionID != s.SessionID() {
		// Сессия уже замещена — состояние устройства не трогаем, но
		// освобождаем карту отправителей и счётчик под локом.
		r.sessReleaseLocked(s)
		r.mu.Unlock()
		return
	}
	d.Online = false
	d.SessionID = ""
	view := d.view()
	delete(r.senders, d.ID)
	r.sessReleaseLocked(s)
	r.mu.Unlock()
	r.bus.Publish("device.offline", s.DeviceID(), map[string]any{"reason": reason, "device": view})
}

func (r *Registry) sessReleaseLocked(s Sender) {
	if cur, ok := r.senders[s.DeviceID()]; ok && cur.SessionID() == s.SessionID() {
		delete(r.senders, s.DeviceID())
	}
	r.sessCount--
	if r.sessCount < 0 {
		r.sessCount = 0
	}
}

// UpdateState сохраняет состояние устройства и публикует state.updated.
func (r *Registry) UpdateState(deviceID string, st *wire.DeviceState) error {
	if st == nil {
		return errors.New("nil state")
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	r.mu.Lock()
	d, ok := r.devices[deviceID]
	if !ok {
		r.mu.Unlock()
		return ErrUnknownDevice
	}
	d.State = raw
	d.StateUpdated = now
	d.LastSeen = now
	view := d.view()
	r.mu.Unlock()
	if err := r.store.SaveState(deviceID, raw, now); err != nil {
		return err
	}
	r.bus.Publish("state.updated", deviceID, map[string]any{"state": st, "device": view})
	return nil
}

// Touch обновляет last_seen (heartbeat/любое сообщение).
func (r *Registry) Touch(deviceID string) {
	r.mu.Lock()
	if d, ok := r.devices[deviceID]; ok {
		d.LastSeen = time.Now().UTC()
	}
	r.mu.Unlock()
}

// Sender возвращает текущий sender устройства.
func (r *Registry) Sender(deviceID string) (Sender, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.senders[deviceID]
	return s, ok
}

func (d *Device) view() Device {
	caps := make(map[string]bool, len(d.Capabilities))
	for k, v := range d.Capabilities {
		caps[k] = v
	}
	var st json.RawMessage
	if d.State != nil {
		st = append(json.RawMessage{}, d.State...)
	}
	return Device{
		ID: d.ID, Name: d.Name, Model: d.Model, Platform: d.Platform, Firmware: d.Firmware,
		Capabilities: caps, FirstSeen: d.FirstSeen, LastSeen: d.LastSeen, RegisteredBy: d.RegisteredBy,
		Online: d.Online, SessionID: d.SessionID, OnlineSince: d.OnlineSince,
		RemoteAddr: d.RemoteAddr, SettingsTrusted: d.SettingsTrusted, State: st, StateUpdated: d.StateUpdated,
	}
}

func (r *Registry) Get(deviceID string) (Device, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	d, ok := r.devices[deviceID]
	if !ok {
		return Device{}, ErrUnknownDevice
	}
	return d.view(), nil
}

func (r *Registry) List() []Device {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Device, 0, len(r.devices))
	for _, d := range r.devices {
		out = append(out, d.view())
	}
	// стабильный порядок
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j-1].ID > out[j].ID; j-- {
			out[j-1], out[j] = out[j], out[j-1]
		}
	}
	return out
}

func (r *Registry) Count() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.devices)
}

func (r *Registry) OnlineCount() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	n := 0
	for _, d := range r.devices {
		if d.Online {
			n++
		}
	}
	return n
}
