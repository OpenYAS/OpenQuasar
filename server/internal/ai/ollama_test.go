package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestOllamaProvider(t *testing.T) {
	// Mock Ollama сервер
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			resp := ollamaTagsResponse{}
			resp.Models = append(resp.Models, struct {
				Name       string `json:"name"`
				Model      string `json:"model"`
				ModifiedAt string `json:"modified_at"`
				Size       int64  `json:"size"`
			}{
				Name:  "qwen2.5:7b",
				Model: "qwen2.5:7b",
				Size:  4500000000,
			})
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(resp)

		case "/api/version":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"version":"0.5.1"}`))

		case "/v1/chat/completions":
			var req openAIWireRequest
			json.NewDecoder(r.Body).Decode(&req)
			resp := openAIWireResponse{
				ID:    "ollama-test-1",
				Model: req.Model,
			}
			resp.Choices = append(resp.Choices, struct {
				Index        int           `json:"index"`
				Message      openAIMessage `json:"message"`
				FinishReason string        `json:"finish_reason"`
			}{
				Index: 0,
				Message: openAIMessage{
					Role:    "assistant",
					Content: "Ответ локального Ollama",
				},
				FinishReason: "stop",
			})
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(resp)

		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	prov, err := NewOllamaProvider(OllamaConfig{
		ID:           "test-ollama",
		BaseURL:      server.URL,
		DefaultModel: "qwen2.5:7b",
		Timeout:      5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewOllamaProvider failed: %v", err)
	}

	ctx := context.Background()

	// 1. Проверка доступности Health
	if err := prov.Health(ctx); err != nil {
		t.Fatalf("Health check failed: %v", err)
	}

	// 2. Список моделей ListModels
	models, err := prov.ListModels(ctx)
	if err != nil {
		t.Fatalf("ListModels failed: %v", err)
	}
	if len(models) != 1 || models[0].ID != "qwen2.5:7b" {
		t.Fatalf("unexpected models list: %+v", models)
	}

	// 3. Успешная генерация с установленной моделью
	resp, err := prov.Chat(ctx, &ChatRequest{
		Model: "qwen2.5:7b",
		Messages: []Message{
			{Role: RoleUser, Content: "Привет, домашний сервер!"},
		},
	})
	if err != nil {
		t.Fatalf("Chat with installed model failed: %v", err)
	}
	if resp.Content != "Ответ локального Ollama" {
		t.Errorf("unexpected response content: %s", resp.Content)
	}

	// 4. Защита: запрос неустановленной модели должен завершиться ErrModelUnavailable
	_, err = prov.Chat(ctx, &ChatRequest{
		Model: "heavy-uninstalled-model:70b",
		Messages: []Message{
			{Role: RoleUser, Content: "Скачайся сама"},
		},
	})
	if err == nil {
		t.Fatal("expected error for uninstalled model, but got nil")
	}
	if !errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("expected ErrModelUnavailable, got: %v", err)
	}
}
