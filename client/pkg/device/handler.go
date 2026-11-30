// Package device — контракт устройства Quasar Client: обработка команд,
// состояние, capabilities.
package device

import (
	"context"
	"encoding/json"

	"openquasar/pkg/wire"
)

// CommandError — ошибка выполнения команды на устройстве.
type CommandError struct {
	Code    string
	Message string
}

func (e *CommandError) Error() string { return e.Code + ": " + e.Message }

func ErrUnsupported(msg string) *CommandError {
	return &CommandError{Code: wire.ErrCommandUnsupported, Message: msg}
}

func ErrPayload(msg string) *CommandError {
	return &CommandError{Code: wire.ErrInvalidPayload, Message: msg}
}

// Link — канал связи с сервером, доступный устройству после установки сессии.
type Link interface {
	// SendEvent публикует произвольное событие устройства.
	SendEvent(eventType string, data json.RawMessage) error
	// SendState отправляет состояние (full=true — полная синхронизация).
	SendState(st *wire.DeviceState, full bool) error
	// Drop разрывает текущее соединение (для тестирования реконнекта).
	Drop(reason string)
}

// Handler — реализация устройства. Вызывается из потока чтения сессии;
// долгие операции должны использовать ctx.
type Handler interface {
	// HandleCommand выполняет команду. stateChanged=true → сессия отправит
	// обновлённое State() как device.state.
	HandleCommand(ctx context.Context, command string, params json.RawMessage) (result json.RawMessage, stateChanged bool, err *CommandError)
	// State — текущее состояние.
	State() *wire.DeviceState
	// Capabilities — объявляемые возможности.
	Capabilities() map[string]bool
	// OnLink вызывается при каждой успешной установке соединения
	// (после welcome). Link валиден до разрыва.
	OnLink(ctx context.Context, link Link)
	// OnUnlink вызывается при разрыве текущего соединения.
	OnUnlink()
}
