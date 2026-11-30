package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// OllamaConfig — конфигурация подключения к Ollama.
type OllamaConfig struct {
	ID            string        `json:"id"`
	Name          string        `json:"name"`
	BaseURL       string        `json:"base_url"` // например http://127.0.0.1:11434
	DefaultModel  string        `json:"default_model"`
	Timeout       time.Duration `json:"timeout"`
	MaxConcurrent int           `json:"max_concurrent"`
}

// OllamaProvider — адаптер для локального/сетевого сервера Ollama.
// Использует OpenAI-совместимый эндпоинт Ollama (/v1/chat/completions), дополненный
// специализированными проверками моделей через /api/tags для предотвращения
// непреднамеренного скачивания тяжёлых моделей и проверки здоровья.
type OllamaProvider struct {
	cfg       OllamaConfig
	openAI    *OpenAIProvider
	nativeURL string
	client    *http.Client
}

// NewOllamaProvider создаёт новый экземпляр провайдера Ollama.
func NewOllamaProvider(cfg OllamaConfig) (*OllamaProvider, error) {
	if cfg.ID == "" {
		return nil, fmt.Errorf("provider ID is required")
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = "http://127.0.0.1:11434"
	}

	u, err := ValidateEndpointURL(cfg.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("ollama provider %s invalid base_url: %w", cfg.ID, err)
	}

	rawBase := strings.TrimRight(u.String(), "/")
	nativeBase := strings.TrimSuffix(rawBase, "/v1")
	v1Base := nativeBase + "/v1"

	if cfg.Timeout <= 0 {
		cfg.Timeout = 90 * time.Second
	}
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 2 // по умолчанию для локального Ollama
	}

	hostName := u.Hostname()
	allowedHosts := []string{hostName, "127.0.0.1", "localhost"}

	openAICfg := OpenAIConfig{
		ID:              cfg.ID,
		Name:            cfg.Name,
		BaseURL:         v1Base,
		APIKey:          "ollama", // Ollama игнорирует ключ, но OpenAI-совместимый клиент передаёт заголовок
		DefaultModel:    cfg.DefaultModel,
		Timeout:         cfg.Timeout,
		AllowPrivateIPs: true,
		AllowedHosts:    allowedHosts,
		MaxConcurrent:   cfg.MaxConcurrent,
	}

	openAIProv, err := NewOpenAIProvider(openAICfg)
	if err != nil {
		return nil, fmt.Errorf("init ollama openai backend: %w", err)
	}

	safeClient := NewSafeHTTPClient(SSRFConfig{
		AllowPrivateIPs: true,
		AllowedHosts:    allowedHosts,
	}, cfg.Timeout)

	return &OllamaProvider{
		cfg:       cfg,
		openAI:    openAIProv,
		nativeURL: nativeBase,
		client:    safeClient,
	}, nil
}

func (p *OllamaProvider) ID() string   { return p.cfg.ID }
func (p *OllamaProvider) Type() string { return "ollama" }
func (p *OllamaProvider) Name() string {
	if p.cfg.Name != "" {
		return p.cfg.Name
	}
	return "Ollama (" + p.cfg.ID + ")"
}

func (p *OllamaProvider) Capabilities() ProviderCapabilities {
	return ProviderCapabilities{
		Chat:       true,
		Streaming:  true,
		ListModels: true,
		Tools:      false, // базовый Ollama без явного тулинга
	}
}

// checkModelExists проверяет, установлена ли модель локально в Ollama.
func (p *OllamaProvider) checkModelExists(ctx context.Context, model string) (bool, error) {
	if model == "" {
		return false, fmt.Errorf("model name is empty")
	}

	models, err := p.ListModels(ctx)
	if err != nil {
		return false, err
	}

	cleanTarget := strings.TrimSpace(model)
	cleanTargetShort := strings.TrimSuffix(cleanTarget, ":latest")

	for _, m := range models {
		mClean := strings.TrimSpace(m.ID)
		mCleanShort := strings.TrimSuffix(mClean, ":latest")
		if mClean == cleanTarget || mCleanShort == cleanTargetShort {
			return true, nil
		}
	}
	return false, nil
}

// Chat выполняет проверку наличия модели и отправляет запрос на генерацию.
func (p *OllamaProvider) Chat(ctx context.Context, req *ChatRequest) (*ChatResponse, error) {
	model := req.Model
	if model == "" {
		model = p.cfg.DefaultModel
	}
	if model == "" {
		return nil, fmt.Errorf("%w: model not specified", ErrInvalidRequest)
	}

	// Защита: не начинаем тяжёлый запрос, если модели нет локально
	exists, err := p.checkModelExists(ctx, model)
	if err != nil {
		return nil, fmt.Errorf("ollama check model: %w", err)
	}
	if !exists {
		return nil, fmt.Errorf("%w: model %q is not downloaded in Ollama (auto-pull disabled for safety)", ErrModelUnavailable, model)
	}

	return p.openAI.Chat(ctx, req)
}

// StreamChat выполняет потоковую генерацию через OpenAI-compatible API Ollama.
func (p *OllamaProvider) StreamChat(ctx context.Context, req *ChatRequest) (<-chan StreamChunk, error) {
	model := req.Model
	if model == "" {
		model = p.cfg.DefaultModel
	}
	if model == "" {
		return nil, fmt.Errorf("%w: model not specified", ErrInvalidRequest)
	}

	exists, err := p.checkModelExists(ctx, model)
	if err != nil {
		return nil, fmt.Errorf("ollama check model: %w", err)
	}
	if !exists {
		return nil, fmt.Errorf("%w: model %q is not downloaded in Ollama (auto-pull disabled for safety)", ErrModelUnavailable, model)
	}

	return p.openAI.StreamChat(ctx, req)
}

// ollamaTagsResponse — структура ответа /api/tags.
type ollamaTagsResponse struct {
	Models []struct {
		Name       string `json:"name"`
		Model      string `json:"model"`
		ModifiedAt string `json:"modified_at"`
		Size       int64  `json:"size"`
	} `json:"models"`
}

// ListModels получает список локально загруженных моделей из /api/tags Ollama.
func (p *OllamaProvider) ListModels(ctx context.Context) ([]ModelInfo, error) {
	ctxTimeout, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	endpoint := p.nativeURL + "/api/tags"
	httpReq, err := http.NewRequestWithContext(ctxTimeout, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create ollama tags request: %w", err)
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("%w: failed to connect to Ollama at %s: %v", ErrUpstream, p.nativeURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8*1024))
		return nil, classifyHTTPError(resp.StatusCode, string(respBody))
	}

	var tagsResp ollamaTagsResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&tagsResp); err != nil {
		return nil, fmt.Errorf("decode ollama tags: %w", err)
	}

	var result []ModelInfo
	for _, m := range tagsResp.Models {
		result = append(result, ModelInfo{
			ID:                m.Name,
			Name:              m.Name,
			Provider:          p.cfg.ID,
			SupportsStreaming: true,
		})
	}
	return result, nil
}

// Health проверяет доступность Ollama через эндпоинт /api/version.
func (p *OllamaProvider) Health(ctx context.Context) error {
	ctxTimeout, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	endpoint := p.nativeURL + "/api/version"
	httpReq, err := http.NewRequestWithContext(ctxTimeout, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("ollama health check failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ollama returned status %d", resp.StatusCode)
	}
	return nil
}
