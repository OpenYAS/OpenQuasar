// Package wire определяет OpenQuasar Wire Protocol v1 — собственный протокол
// проекта OpenQuasar для обмена между Quasar Server и Quasar Client.
//
// ВАЖНО: это НЕ восстановленный протокол Yandex Quasar. Интерфейсы
// оригинальной платформы (ASIO framing, QuasarMessage protobuf, Glagol WS)
// документируются отдельно в docs/protocols/ и compatibility/.
//
// Транспорт: WebSocket, текстовые кадры JSON. Каждое сообщение — один JSON-объект
// с обязательным полем "type". Спецификация: protocol/specification/PROTOCOL.md.
package wire

import (
	"encoding/json"
	"errors"
	"fmt"
)

// ProtocolVersion — версия wire-протокола, реализуемая этим пакетом.
const ProtocolVersion = 1

// MaxMessageSize — максимальный размер одного сообщения (байт JSON).
const MaxMessageSize = 256 << 10

// Типы сообщений device → server.
const (
	TypeDeviceHello         = "device.hello"
	TypeDeviceState         = "device.state"
	TypeDeviceCommandResult = "device.command_result"
	TypeDeviceHeartbeat     = "device.heartbeat"
	TypeDeviceEvent         = "device.event"
	TypeDeviceGoodbye       = "device.goodbye"
	TypeObserveHello        = "observe.hello"
)

// Типы сообщений server → device / observer.
const (
	TypeServerWelcome   = "server.welcome"
	TypeServerError     = "server.error"
	TypeDeviceCommand   = "device.command"
	TypeStateRequest    = "state.request"
	TypeEventMessage    = "event"
	TypeSnapshotMessage = "snapshot"
)

// Коды ошибок протокола (поле code в server.error, error_code в результатах).
const (
	ErrUnauthorized        = "unauthorized"
	ErrForbidden           = "forbidden"
	ErrProtocolUnsupported = "protocol_unsupported"
	ErrInvalidMessage      = "invalid_message"
	ErrUnknownDevice       = "unknown_device"
	ErrCommandUnsupported  = "command_unsupported"
	ErrCommandTimeout      = "command_timeout"
	ErrBusy                = "busy"
	ErrDeviceOffline       = "device_offline"
	ErrInvalidPayload      = "invalid_payload"
	ErrPersistence         = "persistence_error"
	ErrServerClosing       = "server_closing"
	ErrInternal            = "internal"
)

// Envelope — универсальный конверт. Конкретные поля сообщений переносятся
// в типизированные поля ниже; хелперы заполняют их корректно.
type Envelope struct {
	Type            string `json:"type"`
	RequestID       string `json:"request_id,omitempty"`
	ProtocolVersion int    `json:"protocol_version,omitempty"`

	// Поля device.hello (плоские, как в спецификации).
	Device DeviceInfo `json:"device,omitempty"`
	Auth   AuthInfo   `json:"auth,omitempty"`

	// Поля device.state.
	State *DeviceState `json:"state,omitempty"`
	Full  bool         `json:"full,omitempty"`

	// Поля device.command / device.command_result.
	Command string          `json:"command,omitempty"`
	Params  json.RawMessage `json:"payload,omitempty"` // параметры команды (совместимо со спецификацией)
	Status  string          `json:"status,omitempty"`  // ok | error
	Result  json.RawMessage `json:"result,omitempty"`
	Error   string          `json:"error,omitempty"`
	ErrCode string          `json:"error_code,omitempty"`

	// server.error.
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`

	// server.welcome.
	SessionID         string   `json:"session_id,omitempty"`
	ServerVersion     string   `json:"server_version,omitempty"`
	HeartbeatInterval int      `json:"heartbeat_interval_sec,omitempty"`
	Capabilities      []string `json:"server_capabilities,omitempty"`

	// device.event.
	EventType string          `json:"event_type,omitempty"`
	EventData json.RawMessage `json:"event_data,omitempty"`

	// observer (snapshot / sequence / replay).
	Sequence int64        `json:"sequence,omitempty"`
	Since    int64        `json:"since,omitempty"`
	Devices  []DeviceInfo `json:"devices,omitempty"`
}

// DeviceInfo — идентификация устройства в device.hello и списках.
type DeviceInfo struct {
	ID       string            `json:"id"`
	Model    string            `json:"model,omitempty"`
	Name     string            `json:"name,omitempty"`
	Firmware string            `json:"firmware,omitempty"`
	Platform string            `json:"platform,omitempty"`
	Caps     map[string]bool   `json:"capabilities,omitempty"`
	Extra    map[string]string `json:"extra,omitempty"`
}

// AuthInfo — данные аутентификации устройства.
type AuthInfo struct {
	Token string `json:"token"`
}

// BatteryState — показания встроенной батареи устройства (read-only).
type BatteryState struct {
	CapacityPercent *int   `json:"capacity_percent,omitempty"` // 0..100
	Status          string `json:"status,omitempty"`           // Charging, Discharging, Not charging, Full
	HealthPercent   *int   `json:"health_percent,omitempty"`   // 0..100 (cw2217 soh)
	CycleCount      *int   `json:"cycle_count,omitempty"`      // charge cycle count
	IsPD            *bool  `json:"is_pd,omitempty"`            // USB-PD negotiation active
	PDProtocol      string `json:"pd_protocol,omitempty"`      // negotiated PD protocol label
}

// DeviceState — состояние устройства. Значения контролируются клиентом;
// сервер хранит и раздаёт их без интерпретации (кроме перечисленных ниже).
type DeviceState struct {
	Volume    *int              `json:"volume,omitempty"` // 0..100
	Playing   *bool             `json:"playing,omitempty"`
	Muted     *bool             `json:"muted,omitempty"`
	Track     map[string]string `json:"track,omitempty"` // title/artist/…
	Battery   *BatteryState     `json:"battery,omitempty"`
	Extra     map[string]string `json:"extra,omitempty"`
	UpdatedAt string            `json:"updated_at,omitempty"`
}

// KnownCapabilities — имена capabilities, которые понимает mock-клиент и
// сервер использует в документации. Клиент может объявлять и другие.
const (
	CapDeviceState   = "device.state"
	CapAudioVolume   = "audio.volume"
	CapAudioMute     = "audio.mute"
	CapAudioPlayback = "audio.playback"
	CapLED           = "led.rgb"
	CapLEDPatterns   = "led.patterns"
	CapDisplayText   = "display.text"
	CapTimers        = "device.timers"
	CapDiagnostics   = "device.diagnostics"
	CapMultiroom     = "device.multiroom"
)

// Команды, исполняемые эталонной реализацией клиента.
const (
	CmdVolumeSet          = "volume.set"
	CmdAudioSetMute       = "audio.setMute"
	CmdPlaybackPlay       = "playback.play"
	CmdPlaybackPause      = "playback.pause"
	CmdPlaybackStop       = "playback.stop"
	CmdPlaybackNext       = "playback.next"
	CmdPlaybackPrev       = "playback.prev"
	CmdLEDSetRGB          = "led.setRGB"
	CmdLEDSetState        = "led.setState"
	CmdDisplaySetText     = "display.setText"
	CmdDisplayClear       = "display.clear"
	CmdTimersList         = "timers.list"
	CmdTimerSet           = "timers.set"
	CmdAlarmSet           = "alarms.set"
	CmdTimerControl       = "timers.control"
	CmdMultiroomConfigure = "multiroom.configure"
	CmdMultiroomStatus    = "multiroom.status"
	CmdMultiroomStop      = "multiroom.stop"
	CmdDeviceGetState     = "device.getState"
	CmdPing               = "ping"
)

// StatusOK / StatusError — значения поля status в device.command_result.
const (
	StatusOK    = "ok"
	StatusError = "error"
)

var ErrUnknownType = errors.New("wire: unknown message type")
var ErrTooLarge = fmt.Errorf("wire: message exceeds %d bytes", MaxMessageSize)

// Encode сериализует конверт в JSON-байты (один текстовый кадр WS).
func (e *Envelope) Encode() ([]byte, error) {
	b, err := json.Marshal(e)
	if err != nil {
		return nil, fmt.Errorf("wire encode: %w", err)
	}
	if len(b) > MaxMessageSize {
		return nil, ErrTooLarge
	}
	return b, nil
}

// Decode разбирает JSON-кадр в конверт и проверяет наличие типа.
func Decode(b []byte) (*Envelope, error) {
	if len(b) > MaxMessageSize {
		return nil, ErrTooLarge
	}
	var e Envelope
	if err := json.Unmarshal(b, &e); err != nil {
		return nil, fmt.Errorf("wire decode: %w", err)
	}
	if e.Type == "" {
		return nil, ErrInvalidType{}
	}
	return &e, nil
}

type ErrInvalidType struct{}

func (ErrInvalidType) Error() string { return "wire: message has no type field" }

// Hello строит первое сообщение устройства.
func Hello(v int, d DeviceInfo, token string) *Envelope {
	return &Envelope{Type: TypeDeviceHello, ProtocolVersion: v, Device: d, Auth: AuthInfo{Token: token}}
}

// Welcome строит ответ сервера на hello.
func Welcome(sessionID, serverVersion string, heartbeatSec int) *Envelope {
	return &Envelope{
		Type: TypeServerWelcome, SessionID: sessionID, ServerVersion: serverVersion,
		HeartbeatInterval: heartbeatSec,
		Capabilities:      []string{"commands", "state_sync", "events", "heartbeat", "reconnect"},
	}
}

// State строит сообщение состояния.
func State(d *DeviceState, full bool) *Envelope {
	return &Envelope{Type: TypeDeviceState, State: d, Full: full}
}

// StateRequest — сервер запрашивает полное состояние (после welcome).
func StateRequest(requestID string) *Envelope {
	return &Envelope{Type: TypeStateRequest, RequestID: requestID}
}

// Command — сервер доставляет команду устройству.
func Command(requestID, command string, params json.RawMessage) *Envelope {
	return &Envelope{Type: TypeDeviceCommand, RequestID: requestID, Command: command, Params: params}
}

// CommandResultOK — устройство подтверждает успех.
func CommandResultOK(requestID string, result json.RawMessage) *Envelope {
	return &Envelope{Type: TypeDeviceCommandResult, RequestID: requestID, Status: StatusOK, Result: result}
}

// CommandResultError — устройство сообщает об ошибке выполнения.
func CommandResultError(requestID, code, message string) *Envelope {
	return &Envelope{Type: TypeDeviceCommandResult, RequestID: requestID, Status: StatusError, ErrCode: code, Error: message}
}

// Heartbeat — периодическое сообщение живости.
func Heartbeat() *Envelope { return &Envelope{Type: TypeDeviceHeartbeat} }

// ServerError — ошибка протокольного уровня.
func ServerError(code, message string, requestID string) *Envelope {
	return &Envelope{Type: TypeServerError, Code: code, Message: message, RequestID: requestID}
}

// ValidateHello проверяет корректность полей device.hello.
func (e *Envelope) ValidateHello() error {
	if e.Type != TypeDeviceHello {
		return fmt.Errorf("expected %s, got %q", TypeDeviceHello, e.Type)
	}
	if e.ProtocolVersion == 0 {
		return errors.New("protocol_version is required")
	}
	if e.Device.ID == "" {
		return errors.New("device.id is required")
	}
	if len(e.Device.ID) > 128 {
		return errors.New("device.id too long (max 128)")
	}
	if e.Auth.Token == "" {
		return errors.New("auth.token is required")
	}
	return nil
}
