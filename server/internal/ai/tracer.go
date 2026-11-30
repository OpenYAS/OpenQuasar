package ai

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"time"
)

// Уровни приватности маршрута данных.
const (
	PrivacyLocal         = "local"                 // полностью на устройстве
	PrivacyHomeServer    = "home_server"           // на домашнем сервере (Ollama / local)
	PrivacyExternalCloud = "external_cloud"        // внешний облачный ИИ (OpenAI, DeepSeek и др.)
	PrivacyOriginalCloud = "original_yandex_cloud" // оригинальное облако Яндекса
)

// RequestTrace — структурированная диагностика запроса к ИИ.
// Не содержит секретов, ключей API и по умолчанию не сохраняет сырой текст сообщений.
type RequestTrace struct {
	RequestID           string    `json:"request_id"`
	DeviceID            string    `json:"device_id,omitempty"`
	SessionID           string    `json:"session_id,omitempty"`
	ProfileID           string    `json:"profile_id,omitempty"`
	ProviderID          string    `json:"provider_id,omitempty"`
	ProviderType        string    `json:"provider_type,omitempty"`
	ModelID             string    `json:"model_id,omitempty"`
	PrivacyRoute        string    `json:"privacy_route"`
	StartTime           time.Time `json:"start_time"`
	CompletedAt         time.Time `json:"completed_at,omitempty"`
	FirstTokenLatencyMs int64     `json:"first_token_latency_ms,omitempty"`
	TotalDurationMs     int64     `json:"total_duration_ms"`
	Usage               Usage     `json:"usage"`
	Status              string    `json:"status"` // "ok", "error", "cancelled"
	ErrorCategory       string    `json:"error_category,omitempty"`
	ErrorMessage        string    `json:"error_message,omitempty"`
	ToolInvocations     []string  `json:"tool_invocations,omitempty"`
}

// GenerateRequestID создаёт уникальный request_id для трассировки.
func GenerateRequestID() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("req_%d", time.Now().UnixNano())
	}
	return "req_" + hex.EncodeToString(b)
}

// Tracer хранит кольцевой буфер последних диагностических трейсов в памяти.
type Tracer struct {
	mu       sync.RWMutex
	capacity int
	traces   []*RequestTrace
	indexMap map[string]*RequestTrace
}

// NewTracer создаёт новый Tracer с заданной вместимостью кольцевого буфера.
func NewTracer(capacity int) *Tracer {
	if capacity <= 0 {
		capacity = 500
	}
	return &Tracer{
		capacity: capacity,
		traces:   make([]*RequestTrace, 0, capacity),
		indexMap: make(map[string]*RequestTrace),
	}
}

// Record сохраняет или обновляет трейс в кольцевом буфере.
func (t *Tracer) Record(trace *RequestTrace) {
	if trace == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()

	if _, exists := t.indexMap[trace.RequestID]; exists {
		t.indexMap[trace.RequestID] = trace
		for i, existing := range t.traces {
			if existing.RequestID == trace.RequestID {
				t.traces[i] = trace
				return
			}
		}
		return
	}

	if len(t.traces) >= t.capacity {
		oldest := t.traces[0]
		delete(t.indexMap, oldest.RequestID)
		t.traces = t.traces[1:]
	}

	t.traces = append(t.traces, trace)
	t.indexMap[trace.RequestID] = trace
}

// Get возвращает трейс по ID.
func (t *Tracer) Get(requestID string) (*RequestTrace, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()

	tr, ok := t.indexMap[requestID]
	if !ok {
		return nil, false
	}
	cp := *tr
	return &cp, true
}

// List возвращает последние трейсы с фильтрацией по устройству и лимитом.
func (t *Tracer) List(limit int, deviceID string) []*RequestTrace {
	t.mu.RLock()
	defer t.mu.RUnlock()

	if limit <= 0 || limit > len(t.traces) {
		limit = len(t.traces)
	}

	result := make([]*RequestTrace, 0, limit)
	// Идём от самых новых к более старым
	for i := len(t.traces) - 1; i >= 0 && len(result) < limit; i-- {
		tr := t.traces[i]
		if deviceID == "" || tr.DeviceID == deviceID {
			cp := *tr
			result = append(result, &cp)
		}
	}
	return result
}
