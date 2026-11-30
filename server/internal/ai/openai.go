package ai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// OpenAIConfig — конфигурация OpenAI-compatible провайдера.
type OpenAIConfig struct {
	ID              string        `json:"id"`
	Name            string        `json:"name"`
	BaseURL         string        `json:"base_url"`
	APIKey          string        `json:"api_key"`
	DefaultModel    string        `json:"default_model"`
	Timeout         time.Duration `json:"timeout"`
	AllowPrivateIPs bool          `json:"allow_private_ips"`
	AllowedHosts    []string      `json:"allowed_hosts"`
	MaxConcurrent   int           `json:"max_concurrent"`
}

// OpenAIProvider реализует Provider для любых OpenAI-совместимых эндпоинтов:
// OpenAI, vLLM, LM Studio, Groq, DeepSeek, LocalAI и др.
type OpenAIProvider struct {
	cfg     OpenAIConfig
	client  *http.Client
	sem     chan struct{} // семафор ограничения параллельных запросов
	baseURL string
}

// NewOpenAIProvider создаёт новый экземпляр OpenAI-совместимого провайдера.
func NewOpenAIProvider(cfg OpenAIConfig) (*OpenAIProvider, error) {
	if cfg.ID == "" {
		return nil, fmt.Errorf("provider ID is required")
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.openai.com/v1"
	}
	u, err := ValidateEndpointURL(cfg.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("provider %s invalid base_url: %w", cfg.ID, err)
	}

	cleanBaseURL := strings.TrimRight(u.String(), "/")

	if cfg.Timeout <= 0 {
		cfg.Timeout = 60 * time.Second
	}
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 10
	}

	httpClient := NewSafeHTTPClient(SSRFConfig{
		AllowPrivateIPs: cfg.AllowPrivateIPs,
		AllowedHosts:    cfg.AllowedHosts,
	}, cfg.Timeout)

	return &OpenAIProvider{
		cfg:     cfg,
		client:  httpClient,
		sem:     make(chan struct{}, cfg.MaxConcurrent),
		baseURL: cleanBaseURL,
	}, nil
}

func (p *OpenAIProvider) ID() string   { return p.cfg.ID }
func (p *OpenAIProvider) Type() string { return "openai" }
func (p *OpenAIProvider) Name() string {
	if p.cfg.Name != "" {
		return p.cfg.Name
	}
	return p.cfg.ID
}

func (p *OpenAIProvider) Capabilities() ProviderCapabilities {
	return ProviderCapabilities{
		Chat:       true,
		Streaming:  true,
		ListModels: true,
		Tools:      true,
	}
}

// acquireSem захватывает слот семафора с учётом контекста.
func (p *OpenAIProvider) acquireSem(ctx context.Context) error {
	select {
	case p.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	default:
		return ErrConcurrentLimit
	}
}

func (p *OpenAIProvider) releaseSem() {
	<-p.sem
}

// openAIWireRequest — структура тела запроса OpenAI Chat Completions API.
type openAIWireRequest struct {
	Model       string          `json:"model"`
	Messages    []openAIMessage `json:"messages"`
	Temperature *float64        `json:"temperature,omitempty"`
	MaxTokens   int             `json:"max_tokens,omitempty"`
	Stream      bool            `json:"stream"`
	Stop        []string        `json:"stop,omitempty"`
}

type openAIMessage struct {
	Role       string `json:"role"`
	Content    string `json:"content"`
	Name       string `json:"name,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
}

type openAIWireResponse struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Choices []struct {
		Index        int           `json:"index"`
		Message      openAIMessage `json:"message"`
		FinishReason string        `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    any    `json:"code"`
	} `json:"error,omitempty"`
}

// classifyHTTPError сопоставляет HTTP-код ошибки со стандартными ошибками AI Gateway.
func classifyHTTPError(statusCode int, body string) error {
	switch statusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("%w: upstream status %d: %s", ErrUnauthorized, statusCode, body)
	case http.StatusTooManyRequests:
		return fmt.Errorf("%w: upstream status 429: %s", ErrRateLimited, body)
	case http.StatusNotFound:
		return fmt.Errorf("%w: upstream status 404: %s", ErrModelNotFound, body)
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return fmt.Errorf("%w: upstream status %d: %s", ErrInvalidRequest, statusCode, body)
	default:
		return fmt.Errorf("%w: upstream HTTP status %d: %s", ErrUpstream, statusCode, body)
	}
}

// Chat выполняет синхронный запрос к модели.
func (p *OpenAIProvider) Chat(ctx context.Context, req *ChatRequest) (*ChatResponse, error) {
	if err := p.acquireSem(ctx); err != nil {
		return nil, err
	}
	defer p.releaseSem()

	model := req.Model
	if model == "" {
		model = p.cfg.DefaultModel
	}
	if model == "" {
		return nil, fmt.Errorf("%w: model not specified in request or provider config", ErrInvalidRequest)
	}

	wireMsgs := make([]openAIMessage, len(req.Messages))
	for i, m := range req.Messages {
		wireMsgs[i] = openAIMessage{
			Role:       m.Role,
			Content:    m.Content,
			Name:       m.Name,
			ToolCallID: m.ToolCallID,
		}
	}

	wireReq := openAIWireRequest{
		Model:       model,
		Messages:    wireMsgs,
		Temperature: req.Temperature,
		MaxTokens:   req.MaxTokens,
		Stream:      false,
		Stop:        req.Stop,
	}

	bodyBytes, err := json.Marshal(wireReq)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	endpoint := p.baseURL + "/chat/completions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("create http request: %w", err)
	}

	httpReq.Header.Set("Content-Type", "application/json")
	if p.cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, ErrContextCancelled
		}
		if errors.Is(err, ErrSSRFBlocked) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %v", ErrUpstream, err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20)) // лимит 10 МБ на ответ
	if err != nil {
		return nil, fmt.Errorf("read response body: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, classifyHTTPError(resp.StatusCode, string(respBody))
	}

	var wireResp openAIWireResponse
	if err := json.Unmarshal(respBody, &wireResp); err != nil {
		return nil, fmt.Errorf("unmarshal upstream response: %w", err)
	}

	if wireResp.Error != nil && wireResp.Error.Message != "" {
		return nil, fmt.Errorf("%w: %s", ErrUpstream, wireResp.Error.Message)
	}

	if len(wireResp.Choices) == 0 {
		return nil, fmt.Errorf("%w: upstream returned empty choices", ErrUpstream)
	}

	choice := wireResp.Choices[0]
	return &ChatResponse{
		ID:           wireResp.ID,
		Model:        wireResp.Model,
		Content:      choice.Message.Content,
		FinishReason: choice.FinishReason,
		Usage: Usage{
			PromptTokens:     wireResp.Usage.PromptTokens,
			CompletionTokens: wireResp.Usage.CompletionTokens,
			TotalTokens:      wireResp.Usage.TotalTokens,
		},
	}, nil
}

// openAIStreamChunk — структура чанка SSE-потока OpenAI.
type openAIStreamChunk struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Choices []struct {
		Index int `json:"index"`
		Delta struct {
			Role    string `json:"role,omitempty"`
			Content string `json:"content,omitempty"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	} `json:"usage,omitempty"`
}

const maxSSELineLength = 64 * 1024

// readSSELine читает одну строку до '\n' или EOF с жестким ограничением длины maxSSELineLength,
// предотвращая исчерпание памяти при вредоносном или некорректном потоке upstream.
func readSSELine(r *bufio.Reader) (string, error) {
	var buf strings.Builder
	for {
		b, err := r.ReadByte()
		if err != nil {
			return buf.String(), err
		}
		if b == '\n' {
			break
		}
		if buf.Len() < maxSSELineLength {
			buf.WriteByte(b)
		} else {
			return "", fmt.Errorf("sse line exceeds maximum limit of %d bytes", maxSSELineLength)
		}
	}
	return buf.String(), nil
}

// StreamChat выполняет потоковый запрос к модели и передаёт чанки через канал.
func (p *OpenAIProvider) StreamChat(ctx context.Context, req *ChatRequest) (<-chan StreamChunk, error) {
	if err := p.acquireSem(ctx); err != nil {
		return nil, err
	}

	model := req.Model
	if model == "" {
		model = p.cfg.DefaultModel
	}
	if model == "" {
		p.releaseSem()
		return nil, fmt.Errorf("%w: model not specified in request or provider config", ErrInvalidRequest)
	}

	wireMsgs := make([]openAIMessage, len(req.Messages))
	for i, m := range req.Messages {
		wireMsgs[i] = openAIMessage{
			Role:       m.Role,
			Content:    m.Content,
			Name:       m.Name,
			ToolCallID: m.ToolCallID,
		}
	}

	wireReq := openAIWireRequest{
		Model:       model,
		Messages:    wireMsgs,
		Temperature: req.Temperature,
		MaxTokens:   req.MaxTokens,
		Stream:      true,
		Stop:        req.Stop,
	}

	bodyBytes, err := json.Marshal(wireReq)
	if err != nil {
		p.releaseSem()
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	endpoint := p.baseURL + "/chat/completions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		p.releaseSem()
		return nil, fmt.Errorf("create http request: %w", err)
	}

	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	if p.cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		p.releaseSem()
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, ErrContextCancelled
		}
		if errors.Is(err, ErrSSRFBlocked) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %v", ErrUpstream, err)
	}

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		resp.Body.Close()
		p.releaseSem()
		return nil, classifyHTTPError(resp.StatusCode, string(respBody))
	}

	outCh := make(chan StreamChunk, 32)

	go func() {
		defer p.releaseSem()
		defer resp.Body.Close()
		defer close(outCh)

		reader := bufio.NewReader(resp.Body)

		for {
			select {
			case <-ctx.Done():
				outCh <- StreamChunk{Error: ErrContextCancelled, Done: true}
				return
			default:
			}

			line, err := readSSELine(reader)
			if err != nil && !errors.Is(err, io.EOF) {
				if errors.Is(ctx.Err(), context.Canceled) {
					outCh <- StreamChunk{Error: ErrContextCancelled, Done: true}
					return
				}
				outCh <- StreamChunk{Error: fmt.Errorf("stream read error: %w", err), Done: true}
				return
			}
			if errors.Is(err, io.EOF) && strings.TrimSpace(line) == "" {
				outCh <- StreamChunk{Done: true}
				return
			}

			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, ":") {
				// Пустая строка или SSE комментарий/heartbeat
				continue
			}

			if !strings.HasPrefix(line, "data:") {
				continue
			}

			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data == "[DONE]" {
				outCh <- StreamChunk{Done: true}
				return
			}

			var chunk openAIStreamChunk
			if err := json.Unmarshal([]byte(data), &chunk); err != nil {
				// Пропускаем невалидные JSON строки в потоке
				continue
			}

			var deltaText string
			var finishReason string
			if len(chunk.Choices) > 0 {
				c := chunk.Choices[0]
				deltaText = c.Delta.Content
				if c.FinishReason != nil {
					finishReason = *c.FinishReason
				}
			}

			var usage *Usage
			if chunk.Usage != nil {
				usage = &Usage{
					PromptTokens:     chunk.Usage.PromptTokens,
					CompletionTokens: chunk.Usage.CompletionTokens,
					TotalTokens:      chunk.Usage.TotalTokens,
				}
			}

			select {
			case outCh <- StreamChunk{
				Delta:        deltaText,
				FinishReason: finishReason,
				Usage:        usage,
				Done:         finishReason != "",
			}:
			case <-ctx.Done():
				outCh <- StreamChunk{Error: ErrContextCancelled, Done: true}
				return
			}
		}
	}()

	return outCh, nil
}

// ListModels получает список доступных моделей с эндпоинта /models.
func (p *OpenAIProvider) ListModels(ctx context.Context) ([]ModelInfo, error) {
	if err := p.acquireSem(ctx); err != nil {
		return nil, err
	}
	defer p.releaseSem()

	endpoint := p.baseURL + "/models"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create models request: %w", err)
	}

	if p.cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		if errors.Is(err, ErrSSRFBlocked) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %v", ErrUpstream, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		return nil, classifyHTTPError(resp.StatusCode, string(respBody))
	}

	var data struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}

	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&data); err != nil {
		return nil, fmt.Errorf("decode models json: %w", err)
	}

	var result []ModelInfo
	for _, m := range data.Data {
		result = append(result, ModelInfo{
			ID:                m.ID,
			Name:              m.ID,
			Provider:          p.cfg.ID,
			SupportsStreaming: true,
		})
	}
	return result, nil
}

// Health выполняет проверку доступности провайдера.
func (p *OpenAIProvider) Health(ctx context.Context) error {
	ctxTimeout, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	endpoint := p.baseURL + "/models"
	httpReq, err := http.NewRequestWithContext(ctxTimeout, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	if p.cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusUnauthorized {
		// Даже 401 означает, что эндпоинт онлайн и отвечает
		if resp.StatusCode == http.StatusUnauthorized {
			return ErrUnauthorized
		}
		return nil
	}
	return fmt.Errorf("upstream returned status %d", resp.StatusCode)
}
