package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestOpenAIProviderChat(t *testing.T) {
	// Поднимаем mock OpenAI сервер
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-api-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		var req openAIWireRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		resp := openAIWireResponse{
			ID:    "chatcmpl-test-123",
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
				Content: "Привет! Я умная колонка OpenQuasar.",
			},
			FinishReason: "stop",
		})
		resp.Usage.PromptTokens = 15
		resp.Usage.CompletionTokens = 8
		resp.Usage.TotalTokens = 23

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	prov, err := NewOpenAIProvider(OpenAIConfig{
		ID:              "test-openai",
		BaseURL:         server.URL + "/v1",
		APIKey:          "test-api-key",
		DefaultModel:    "gpt-4o-mini",
		Timeout:         5 * time.Second,
		AllowPrivateIPs: true,
		AllowedHosts:    []string{"127.0.0.1", "localhost"},
	})
	if err != nil {
		t.Fatalf("NewOpenAIProvider failed: %v", err)
	}

	req := &ChatRequest{
		Model: "gpt-4o-mini",
		Messages: []Message{
			{Role: RoleUser, Content: "Привет"},
		},
	}

	resp, err := prov.Chat(context.Background(), req)
	if err != nil {
		t.Fatalf("Chat failed: %v", err)
	}

	if resp.ID != "chatcmpl-test-123" {
		t.Errorf("expected ID chatcmpl-test-123, got %s", resp.ID)
	}
	if resp.Content != "Привет! Я умная колонка OpenQuasar." {
		t.Errorf("unexpected content: %s", resp.Content)
	}
	if resp.Usage.TotalTokens != 23 {
		t.Errorf("expected 23 tokens, got %d", resp.Usage.TotalTokens)
	}
}

func TestOpenAIProviderStreamChat(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		flusher.Flush()

		chunks := []string{"Привет", ", ", "мир", "!"}
		for _, word := range chunks {
			chunkJSON := fmt.Sprintf(`{"id":"chatcmpl-stream","choices":[{"delta":{"content":%q}}]}`, word)
			fmt.Fprintf(w, "data: %s\n\n", chunkJSON)
			flusher.Flush()
			time.Sleep(10 * time.Millisecond)
		}

		finishReason := "stop"
		finalJSON := fmt.Sprintf(`{"id":"chatcmpl-stream","choices":[{"finish_reason":%q}],"usage":{"prompt_tokens":5,"completion_tokens":4,"total_tokens":9}}`, finishReason)
		fmt.Fprintf(w, "data: %s\n\n", finalJSON)
		fmt.Fprintf(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer server.Close()

	prov, err := NewOpenAIProvider(OpenAIConfig{
		ID:              "test-stream",
		BaseURL:         server.URL + "/v1",
		APIKey:          "test-key",
		DefaultModel:    "gpt-4o-mini",
		Timeout:         5 * time.Second,
		AllowPrivateIPs: true,
		AllowedHosts:    []string{"127.0.0.1", "localhost"},
	})
	if err != nil {
		t.Fatal(err)
	}

	req := &ChatRequest{
		Model: "gpt-4o-mini",
		Messages: []Message{
			{Role: RoleUser, Content: "Скажи привет"},
		},
	}

	ch, err := prov.StreamChat(context.Background(), req)
	if err != nil {
		t.Fatalf("StreamChat failed: %v", err)
	}

	var fullText string
	var doneReceived bool
	var usageFound bool

	for chunk := range ch {
		if chunk.Error != nil {
			t.Fatalf("chunk error: %v", chunk.Error)
		}
		if chunk.Delta != "" {
			fullText += chunk.Delta
		}
		if chunk.Usage != nil && chunk.Usage.TotalTokens == 9 {
			usageFound = true
		}
		if chunk.Done {
			doneReceived = true
		}
	}

	if fullText != "Привет, мир!" {
		t.Errorf("unexpected streamed text: %q", fullText)
	}
	if !doneReceived {
		t.Errorf("expected stream to complete with Done=true")
	}
	if !usageFound {
		t.Errorf("expected final chunk with usage metrics")
	}
}

func TestOpenAIProviderCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher.Flush()

		// Пишем один чанк и долго ждём
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"start\"}}]}\n\n")
		flusher.Flush()

		time.Sleep(2 * time.Second)
	}))
	defer server.Close()

	prov, err := NewOpenAIProvider(OpenAIConfig{
		ID:              "test-cancel",
		BaseURL:         server.URL + "/v1",
		DefaultModel:    "gpt-4o-mini",
		Timeout:         5 * time.Second,
		AllowPrivateIPs: true,
		AllowedHosts:    []string{"127.0.0.1", "localhost"},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	ch, err := prov.StreamChat(ctx, &ChatRequest{Model: "gpt-4o-mini", Messages: []Message{{Role: RoleUser, Content: "test"}}})
	if err != nil {
		t.Fatal(err)
	}

	// Получаем первый чанк
	first := <-ch
	if first.Delta != "start" {
		t.Fatalf("expected first chunk 'start', got %s", first.Delta)
	}

	// Отменяем контекст клиента
	cancel()

	// Канал должен завершиться с ошибкой отмены
	cancelled := false
	for chunk := range ch {
		if errors.Is(chunk.Error, ErrContextCancelled) || chunk.Done {
			cancelled = true
		}
	}

	if !cancelled {
		t.Errorf("expected stream to terminate upon context cancellation")
	}
}

func TestOpenAIErrorClassification(t *testing.T) {
	testCases := []struct {
		statusCode  int
		expectedErr error
	}{
		{http.StatusUnauthorized, ErrUnauthorized},
		{http.StatusTooManyRequests, ErrRateLimited},
		{http.StatusNotFound, ErrModelNotFound},
		{http.StatusBadRequest, ErrInvalidRequest},
		{http.StatusInternalServerError, ErrUpstream},
		{http.StatusBadGateway, ErrUpstream},
	}

	for _, tc := range testCases {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.statusCode)
			w.Write([]byte(`{"error":"simulated error"}`))
		}))

		prov, err := NewOpenAIProvider(OpenAIConfig{
			ID:              "test-err",
			BaseURL:         server.URL + "/v1",
			DefaultModel:    "gpt-4o",
			AllowPrivateIPs: true,
			AllowedHosts:    []string{"127.0.0.1", "localhost"},
		})
		if err != nil {
			t.Fatal(err)
		}

		_, err = prov.Chat(context.Background(), &ChatRequest{Model: "gpt-4o", Messages: []Message{{Role: RoleUser, Content: "test"}}})
		if !errors.Is(err, tc.expectedErr) {
			t.Errorf("status %d: expected error %v, got %v", tc.statusCode, tc.expectedErr, err)
		}
		server.Close()
	}
}
