// Package ai реализует серверный AI Gateway для OpenQuasar Server:
// абстракцию провайдеров (OpenAI-compatible, Ollama), потоковую генерацию (SSE),
// профили ассистентов, изолированные сессии и трассировку запросов.
package ai

import (
	"context"
	"errors"
	"time"

	"openquasar/pkg/netguard"
)

// Роли сообщений диалога.
const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// Message — одно сообщение в контексте диалога.
type Message struct {
	Role       string    `json:"role"`
	Content    string    `json:"content"`
	Name       string    `json:"name,omitempty"`
	ToolCallID string    `json:"tool_call_id,omitempty"`
	CreatedAt  time.Time `json:"created_at,omitempty"`
}

// Usage — статистика использования токенов.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// ChatRequest — запрос на генерацию ответа модели.
type ChatRequest struct {
	Messages    []Message `json:"messages"`
	Model       string    `json:"model,omitempty"`
	Temperature *float64  `json:"temperature,omitempty"`
	MaxTokens   int       `json:"max_tokens,omitempty"`
	Stream      bool      `json:"stream,omitempty"`
	Stop        []string  `json:"stop,omitempty"`

	// Идентификаторы маршрутизации и аудита
	ProfileID string `json:"profile_id,omitempty"`
	DeviceID  string `json:"device_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

// ChatResponse — синхронный ответ модели.
type ChatResponse struct {
	ID           string `json:"id"`
	Model        string `json:"model"`
	Content      string `json:"content"`
	FinishReason string `json:"finish_reason"`
	Usage        Usage  `json:"usage"`
}

// StreamChunk — часть потокового ответа (SSE).
type StreamChunk struct {
	Delta        string `json:"delta,omitempty"`
	FinishReason string `json:"finish_reason,omitempty"`
	Usage        *Usage `json:"usage,omitempty"`
	Error        error  `json:"error,omitempty"`
	Done         bool   `json:"done"`
}

// ModelInfo — информация о доступной модели провайдера.
type ModelInfo struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	Provider          string `json:"provider"`
	ContextWindow     int    `json:"context_window,omitempty"`
	SupportsStreaming bool   `json:"supports_streaming"`
}

// ProviderCapabilities — возможности провайдера ИИ.
type ProviderCapabilities struct {
	Chat       bool `json:"chat"`
	Streaming  bool `json:"streaming"`
	ListModels bool `json:"list_models"`
	Tools      bool `json:"tools"`
}

// Provider — типизированный интерфейс провайдера ИИ.
type Provider interface {
	ID() string
	Type() string
	Name() string
	Capabilities() ProviderCapabilities
	Health(ctx context.Context) error
	Chat(ctx context.Context, req *ChatRequest) (*ChatResponse, error)
	StreamChat(ctx context.Context, req *ChatRequest) (<-chan StreamChunk, error)
	ListModels(ctx context.Context) ([]ModelInfo, error)
}

// Ошибки AI Gateway.
var (
	ErrProviderNotFound = errors.New("ai: provider not found")
	ErrModelNotFound    = errors.New("ai: model not found")
	ErrUnauthorized     = errors.New("ai: provider authentication failed")
	ErrRateLimited      = errors.New("ai: rate limit exceeded")
	ErrUpstream         = errors.New("ai: upstream provider error")
	ErrInvalidRequest   = errors.New("ai: invalid request parameters")
	ErrSSRFBlocked      = netguard.ErrSSRFBlocked
	ErrContextCancelled = errors.New("ai: request cancelled by client")
	ErrQuotaExceeded    = errors.New("ai: usage quota exceeded")
	ErrConcurrentLimit  = errors.New("ai: too many concurrent requests to provider")
	ErrProfileNotFound  = errors.New("ai: assistant profile not found")
	ErrSessionNotFound  = errors.New("ai: session not found")
	ErrServiceDisabled  = errors.New("ai: AI Gateway is disabled in server configuration")
	ErrModelUnavailable = errors.New("ai: model is not available locally or upstream")
)
