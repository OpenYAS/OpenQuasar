package ai

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// GatewayChatRequest — запрос к AI Gateway с поддержкой профилей и сессий.
type GatewayChatRequest struct {
	ProfileID   string    `json:"profile_id,omitempty"`
	DeviceID    string    `json:"device_id,omitempty"`
	SessionID   string    `json:"session_id,omitempty"`
	Messages    []Message `json:"messages"`
	Model       string    `json:"model,omitempty"`       // переопределение модели из профиля (если разрешено)
	Temperature *float64  `json:"temperature,omitempty"` // переопределение температуры
	MaxTokens   int       `json:"max_tokens,omitempty"`
	Stop        []string  `json:"stop,omitempty"`
}

// ProviderSummary — безопасная сводка о провайдере для API и Web UI (без API-ключей!).
type ProviderSummary struct {
	ID           string               `json:"id"`
	Type         string               `json:"type"`
	Name         string               `json:"name"`
	Capabilities ProviderCapabilities `json:"capabilities"`
	Healthy      bool                 `json:"healthy"`
	HealthError  string               `json:"health_error,omitempty"`
}

// Gateway — центральный координатор AI в OpenQuasar Server.
type Gateway struct {
	mu        sync.RWMutex
	providers map[string]Provider
	profiles  *ProfileManager
	sessions  *SessionManager
	tracer    *Tracer
	enabled   bool
}

// NewGateway создаёт новый экземпляр AI Gateway.
func NewGateway(profiles *ProfileManager, sessions *SessionManager, tracer *Tracer, enabled bool) *Gateway {
	if tracer == nil {
		tracer = NewTracer(500)
	}
	if sessions == nil {
		sessions = NewSessionManager(30*time.Minute, 10)
	}
	return &Gateway{
		providers: make(map[string]Provider),
		profiles:  profiles,
		sessions:  sessions,
		tracer:    tracer,
		enabled:   enabled,
	}
}

// IsEnabled возвращает статус активности AI Gateway.
func (g *Gateway) IsEnabled() bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.enabled
}

// RegisterProvider регистрирует провайдер в шлюзе.
func (g *Gateway) RegisterProvider(p Provider) error {
	if p == nil {
		return fmt.Errorf("provider cannot be nil")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.providers[p.ID()] = p
	return nil
}

// GetProvider возвращает зарегистрированный провайдер по ID.
func (g *Gateway) GetProvider(id string) (Provider, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	p, ok := g.providers[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrProviderNotFound, id)
	}
	return p, nil
}

// ListProviders возвращает безопасные сводки всех зарегистрированных провайдеров.
func (g *Gateway) ListProviders(ctx context.Context) []ProviderSummary {
	g.mu.RLock()
	provs := make([]Provider, 0, len(g.providers))
	for _, p := range g.providers {
		provs = append(provs, p)
	}
	g.mu.RUnlock()

	result := make([]ProviderSummary, len(provs))
	for i, p := range provs {
		s := ProviderSummary{
			ID:           p.ID(),
			Type:         p.Type(),
			Name:         p.Name(),
			Capabilities: p.Capabilities(),
			Healthy:      true,
		}
		if err := p.Health(ctx); err != nil {
			s.Healthy = false
			s.HealthError = err.Error()
		}
		result[i] = s
	}
	return result
}

// Profiles возвращает менеджер профилей.
func (g *Gateway) Profiles() *ProfileManager { return g.profiles }

// Sessions возвращает менеджер сессий.
func (g *Gateway) Sessions() *SessionManager { return g.sessions }

// Tracer возвращает систему трассировки.
func (g *Gateway) Tracer() *Tracer { return g.tracer }

// determinePrivacyRoute определяет уровень приватности по типу провайдера.
func determinePrivacyRoute(p Provider) string {
	switch p.Type() {
	case "ollama":
		return PrivacyHomeServer
	case "openai":
		return PrivacyExternalCloud
	default:
		return PrivacyExternalCloud
	}
}

// prepareRequest подготавливает профиль, сессию, историю и контекст для отправки провайдеру.
func (g *Gateway) prepareRequest(req *GatewayChatRequest) (*Profile, Provider, *Session, []Message, *RequestTrace, error) {
	if !g.enabled {
		return nil, nil, nil, nil, nil, ErrServiceDisabled
	}

	var prof *Profile
	var err error

	if req.ProfileID != "" {
		prof, err = g.profiles.Get(req.ProfileID)
		if err != nil {
			return nil, nil, nil, nil, nil, err
		}
	} else {
		prof, err = g.profiles.GetDefault()
		if err != nil {
			return nil, nil, nil, nil, nil, fmt.Errorf("no default profile configured: %w", err)
		}
	}

	prov, err := g.GetProvider(prof.ProviderID)
	if err != nil {
		return nil, nil, nil, nil, nil, fmt.Errorf("provider %q for profile %q: %w", prof.ProviderID, prof.ID, err)
	}

	model := prof.ModelID
	if req.Model != "" {
		model = req.Model
	}

	// Инициализация или получение диалоговой сессии
	var sess *Session
	if req.DeviceID != "" || req.SessionID != "" {
		retention := prof.ContextRetention
		sess, err = g.sessions.GetOrCreate(req.DeviceID, req.SessionID, prof.ID, retention)
		if err != nil {
			return nil, nil, nil, nil, nil, err
		}
	}

	// Сборка сообщений: System Prompt -> История сессии -> Новые сообщения запроса
	var fullMessages []Message
	if prof.SystemPrompt != "" {
		fullMessages = append(fullMessages, Message{
			Role:    RoleSystem,
			Content: prof.SystemPrompt,
		})
	}

	if sess != nil && len(sess.Messages) > 0 {
		fullMessages = append(fullMessages, sess.Messages...)
	}

	fullMessages = append(fullMessages, req.Messages...)

	reqID := GenerateRequestID()
	sessID := ""
	if sess != nil {
		sessID = sess.ID
	}

	trace := &RequestTrace{
		RequestID:    reqID,
		DeviceID:     req.DeviceID,
		SessionID:    sessID,
		ProfileID:    prof.ID,
		ProviderID:   prov.ID(),
		ProviderType: prov.Type(),
		ModelID:      model,
		PrivacyRoute: determinePrivacyRoute(prov),
		StartTime:    time.Now().UTC(),
		Status:       "working",
	}

	return prof, prov, sess, fullMessages, trace, nil
}

// Chat выполняет синхронный запрос к выбранному ассистенту.
func (g *Gateway) Chat(ctx context.Context, req *GatewayChatRequest) (*ChatResponse, *RequestTrace, error) {
	prof, prov, sess, messages, trace, err := g.prepareRequest(req)
	if err != nil {
		return nil, nil, err
	}

	model := prof.ModelID
	if req.Model != "" {
		model = req.Model
	}

	temp := prof.Temperature
	if req.Temperature != nil {
		temp = req.Temperature
	}

	maxTokens := prof.MaxTokens
	if req.MaxTokens > 0 {
		maxTokens = req.MaxTokens
	}

	chatReq := &ChatRequest{
		Messages:    messages,
		Model:       model,
		Temperature: temp,
		MaxTokens:   maxTokens,
		Stream:      false,
		Stop:        req.Stop,
		ProfileID:   prof.ID,
		DeviceID:    req.DeviceID,
		SessionID:   trace.SessionID,
	}

	resp, err := prov.Chat(ctx, chatReq)
	duration := time.Since(trace.StartTime)
	trace.TotalDurationMs = duration.Milliseconds()
	trace.CompletedAt = time.Now().UTC()

	if err != nil {
		trace.Status = "error"
		trace.ErrorMessage = err.Error()
		if errors.Is(err, ErrContextCancelled) || errors.Is(ctx.Err(), context.Canceled) {
			trace.Status = "cancelled"
		}
		g.tracer.Record(trace)
		return nil, trace, err
	}

	trace.Status = "ok"
	trace.Usage = resp.Usage
	g.tracer.Record(trace)

	// Сохранение шага диалога в сессию (новые сообщения запроса + ответ ассистента)
	if sess != nil {
		var toAppend []Message
		toAppend = append(toAppend, req.Messages...)
		toAppend = append(toAppend, Message{
			Role:      RoleAssistant,
			Content:   resp.Content,
			CreatedAt: trace.CompletedAt,
		})
		_ = g.sessions.AppendMessages(sess, toAppend...)
	}

	return resp, trace, nil
}

// StreamChat выполняет потоковый запрос к выбранному ассистенту.
func (g *Gateway) StreamChat(ctx context.Context, req *GatewayChatRequest) (<-chan StreamChunk, *RequestTrace, error) {
	prof, prov, sess, messages, trace, err := g.prepareRequest(req)
	if err != nil {
		return nil, nil, err
	}

	model := prof.ModelID
	if req.Model != "" {
		model = req.Model
	}

	temp := prof.Temperature
	if req.Temperature != nil {
		temp = req.Temperature
	}

	maxTokens := prof.MaxTokens
	if req.MaxTokens > 0 {
		maxTokens = req.MaxTokens
	}

	chatReq := &ChatRequest{
		Messages:    messages,
		Model:       model,
		Temperature: temp,
		MaxTokens:   maxTokens,
		Stream:      true,
		Stop:        req.Stop,
		ProfileID:   prof.ID,
		DeviceID:    req.DeviceID,
		SessionID:   trace.SessionID,
	}

	upstreamCh, err := prov.StreamChat(ctx, chatReq)
	if err != nil {
		trace.Status = "error"
		trace.ErrorMessage = err.Error()
		trace.TotalDurationMs = time.Since(trace.StartTime).Milliseconds()
		trace.CompletedAt = time.Now().UTC()
		g.tracer.Record(trace)
		return nil, trace, err
	}

	outCh := make(chan StreamChunk, 32)

	go func() {
		defer close(outCh)

		var fullContent strings.Builder
		var lastUsage *Usage
		firstTokenRecorded := false

		for chunk := range upstreamCh {
			if !firstTokenRecorded && chunk.Delta != "" {
				trace.FirstTokenLatencyMs = time.Since(trace.StartTime).Milliseconds()
				firstTokenRecorded = true
			}

			if chunk.Delta != "" {
				fullContent.WriteString(chunk.Delta)
			}
			if chunk.Usage != nil {
				lastUsage = chunk.Usage
			}

			select {
			case outCh <- chunk:
			case <-ctx.Done():
				trace.Status = "cancelled"
				trace.CompletedAt = time.Now().UTC()
				trace.TotalDurationMs = time.Since(trace.StartTime).Milliseconds()
				g.tracer.Record(trace)
				return
			}
		}

		trace.CompletedAt = time.Now().UTC()
		trace.TotalDurationMs = time.Since(trace.StartTime).Milliseconds()
		if lastUsage != nil {
			trace.Usage = *lastUsage
		}

		if ctx.Err() != nil {
			trace.Status = "cancelled"
		} else {
			trace.Status = "ok"
		}
		g.tracer.Record(trace)

		// Сохранение шага диалога в сессию
		if sess != nil && fullContent.Len() > 0 {
			var toAppend []Message
			toAppend = append(toAppend, req.Messages...)
			toAppend = append(toAppend, Message{
				Role:      RoleAssistant,
				Content:   fullContent.String(),
				CreatedAt: trace.CompletedAt,
			})
			_ = g.sessions.AppendMessages(sess, toAppend...)
		}
	}()

	return outCh, trace, nil
}

// Close завершает фоновые задачи шлюза.
func (g *Gateway) Close() {
	if g.sessions != nil {
		g.sessions.Close()
	}
}
