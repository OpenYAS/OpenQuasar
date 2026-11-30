package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"log"

	"github.com/OpenYAS/yass/pkg/hal"
)

// Аппаратные типы (hal.*) предоставлены YASS (yass/pkg/hal). Сам менеджер
// плагинов — бизнес-слой OpenQuasar: маршрутизация Wire-команд, голосовых
// директив и wake-word не входит в зону ответственности YASS.

// Directive описывает голосовую директиву или команду ассистента.
type Directive struct {
	Namespace string          `json:"namespace"`
	Name      string          `json:"name"`
	MessageID string          `json:"message_id,omitempty"`
	Payload   json.RawMessage `json:"payload"`
}

// CommandHandler обрабатывает кастомные команды Wire v1, зарегистрированные плагином.
type CommandHandler func(ctx context.Context, params json.RawMessage) (result json.RawMessage, err error)

// DirectiveHandler перехватывает голосовые директивы от облачного движка ассистента.
type DirectiveHandler func(d Directive)

// WakeWordHandler вызывается при срабатывании ключевого слова споттера («Алиса», «Яндекс»).
type WakeWordHandler func(keyword string, confidence float32)

// EventHandler обрабатывает события внутренней шины.
type EventHandler func(eventType string, data any)

// Environment предоставляет плагину доступ ко всем подсистемам и сервисам Станции.
type Environment interface {
	// Доступ к аппаратным подсистемам
	HAL() hal.StationHAL
	Audio() hal.AudioController
	LED() hal.LedController
	Input() hal.InputController
	Display() hal.DisplayController
	System() hal.SystemController

	// Регистрация кастомных команд и возможностей
	RegisterCommand(name string, handler CommandHandler)
	HasCommand(name string) bool

	// Подписка на голосовые директивы и споттер
	OnDirective(name string, handler DirectiveHandler)
	OnWakeWord(handler WakeWordHandler)

	// Шина событий
	EmitEvent(eventType string, data any) error
	SubscribeEvents(handler EventHandler) (unsub func())

	// Логирование
	Logger() *log.Logger
}

// Plugin — базовый контракт плагина для OpenQuasar.
type Plugin interface {
	// ID возвращает уникальный символьный идентификатор плагина (например, "airplay", "spotify", "custom-led")
	ID() string

	// Name возвращает человекочитаемое название плагина
	Name() string

	// Version возвращает семантическую версию плагина
	Version() string

	// Init инициализирует плагин, передавая контекст окружения со всеми сервисами
	Init(ctx context.Context, env Environment) error

	// Start запускает фоновую работу плагина
	Start(ctx context.Context) error

	// Stop плавно останавливает плагин при завершении работы
	Stop() error
}

// PluginInfo содержит метаданные о зарегистрированном плагине.
type PluginInfo struct {
	APIVersion   int      `json:"api_version"`
	Status       Status   `json:"status"`
	Enabled      bool     `json:"enabled"`
	Required     bool     `json:"required"`
	FailureStage string   `json:"failure_stage,omitempty"`
	Commands     []string `json:"commands"`
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Version      string   `json:"version"`
	Active       bool     `json:"active"`
}

type Status string

const (
	Disabled Status = "Disabled"
	Starting Status = "Starting"
	Running  Status = "Running"
	Failed   Status = "Failed"
	Stopped  Status = "Stopped"
)

// APIVersion is the major version of the linked Go Plugin and Environment API.
const APIVersion = 1

// Versioned is optional for original v1 plugins. Plugin.Version describes the
// plugin release and is independent of the API major version.
type Versioned interface {
	APIVersion() int
}

type APIVersionError struct {
	PluginID  string
	Requested int
}

func (e *APIVersionError) Error() string {
	return fmt.Sprintf("plugin %q requires API v%d; client supports v%d", e.PluginID, e.Requested, APIVersion)
}
