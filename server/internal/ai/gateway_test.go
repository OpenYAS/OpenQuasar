package ai

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

type mockGatewayProvider struct {
	id       string
	provType string
	name     string
}

func (m *mockGatewayProvider) ID() string   { return m.id }
func (m *mockGatewayProvider) Type() string { return m.provType }
func (m *mockGatewayProvider) Name() string { return m.name }
func (m *mockGatewayProvider) Capabilities() ProviderCapabilities {
	return ProviderCapabilities{Chat: true, Streaming: true, ListModels: true}
}
func (m *mockGatewayProvider) Health(ctx context.Context) error { return nil }

func (m *mockGatewayProvider) Chat(ctx context.Context, req *ChatRequest) (*ChatResponse, error) {
	var sb strings.Builder
	for _, msg := range req.Messages {
		sb.WriteString(fmt.Sprintf("[%s: %s]", msg.Role, msg.Content))
	}
	return &ChatResponse{
		ID:           "resp-mock-1",
		Model:        req.Model,
		Content:      "Echo: " + sb.String(),
		FinishReason: "stop",
		Usage: Usage{
			PromptTokens:     10,
			CompletionTokens: 5,
			TotalTokens:      15,
		},
	}, nil
}

func (m *mockGatewayProvider) StreamChat(ctx context.Context, req *ChatRequest) (<-chan StreamChunk, error) {
	ch := make(chan StreamChunk, 4)
	go func() {
		defer close(ch)
		ch <- StreamChunk{Delta: "Привет"}
		ch <- StreamChunk{Delta: " от"}
		ch <- StreamChunk{Delta: " шлюза!"}
		ch <- StreamChunk{
			FinishReason: "stop",
			Done:         true,
			Usage:        &Usage{PromptTokens: 8, CompletionTokens: 4, TotalTokens: 12},
		}
	}()
	return ch, nil
}

func (m *mockGatewayProvider) ListModels(ctx context.Context) ([]ModelInfo, error) {
	return []ModelInfo{{ID: "mock-model", Name: "Mock Model", Provider: m.id, SupportsStreaming: true}}, nil
}

func TestGatewayChatAndSession(t *testing.T) {
	prov := &mockGatewayProvider{id: "mock-p1", provType: "ollama", name: "Mock Ollama"}
	profMgr, err := NewProfileManager([]*Profile{
		{
			ID:               "fast",
			Name:             "Быстрый",
			ProviderID:       "mock-p1",
			ModelID:          "mock-model",
			SystemPrompt:     "Ты ассистент",
			ContextRetention: 5,
			IsDefault:        true,
		},
	}, "fast")
	if err != nil {
		t.Fatal(err)
	}

	sessMgr := NewSessionManager(10*time.Minute, 5)
	defer sessMgr.Close()
	tracer := NewTracer(50)

	gw := NewGateway(profMgr, sessMgr, tracer, true)
	gw.RegisterProvider(prov)

	// 1. Первый запрос: проверка инъекции SystemPrompt
	ctx := context.Background()
	resp1, trace1, err := gw.Chat(ctx, &GatewayChatRequest{
		DeviceID:  "speaker-001",
		SessionID: "sess-1",
		Messages:  []Message{{Role: RoleUser, Content: "Привет"}},
	})
	if err != nil {
		t.Fatalf("Chat 1 failed: %v", err)
	}

	if !strings.Contains(resp1.Content, "[system: Ты ассистент]") {
		t.Errorf("system prompt was not injected: %s", resp1.Content)
	}
	if !strings.Contains(resp1.Content, "[user: Привет]") {
		t.Errorf("user message missing: %s", resp1.Content)
	}
	if trace1.PrivacyRoute != PrivacyHomeServer {
		t.Errorf("expected PrivacyHomeServer for ollama type, got %s", trace1.PrivacyRoute)
	}

	// 2. Второй запрос в той же сессии: проверка сохранения контекста
	resp2, _, err := gw.Chat(ctx, &GatewayChatRequest{
		DeviceID:  "speaker-001",
		SessionID: "sess-1",
		Messages:  []Message{{Role: RoleUser, Content: "Как дела?"}},
	})
	if err != nil {
		t.Fatalf("Chat 2 failed: %v", err)
	}

	// Должна присутствовать предыдущая реплика ассистента
	if !strings.Contains(resp2.Content, "Echo:") {
		t.Errorf("expected previous assistant turn in context: %s", resp2.Content)
	}

	// 3. Проверка трейсов в Tracer
	traces := tracer.List(10, "speaker-001")
	if len(traces) != 2 {
		t.Fatalf("expected 2 traces in tracer, got %d", len(traces))
	}
	if traces[0].Status != "ok" || traces[1].Status != "ok" {
		t.Errorf("traces status not ok: %s, %s", traces[0].Status, traces[1].Status)
	}
}

func TestGatewayStreamChat(t *testing.T) {
	prov := &mockGatewayProvider{id: "mock-p2", provType: "openai", name: "Mock OpenAI"}
	profMgr, err := NewProfileManager([]*Profile{
		{
			ID:               "fast",
			Name:             "Быстрый",
			ProviderID:       "mock-p2",
			ModelID:          "mock-model",
			ContextRetention: 5,
			IsDefault:        true,
		},
	}, "fast")
	if err != nil {
		t.Fatal(err)
	}

	sessMgr := NewSessionManager(10*time.Minute, 5)
	defer sessMgr.Close()
	tracer := NewTracer(50)

	gw := NewGateway(profMgr, sessMgr, tracer, true)
	gw.RegisterProvider(prov)

	ch, trace, err := gw.StreamChat(context.Background(), &GatewayChatRequest{
		DeviceID:  "speaker-002",
		SessionID: "sess-stream",
		Messages:  []Message{{Role: RoleUser, Content: "Сгенерируй стрим"}},
	})
	if err != nil {
		t.Fatalf("StreamChat failed: %v", err)
	}

	var fullText string
	for chunk := range ch {
		fullText += chunk.Delta
	}

	if fullText != "Привет от шлюза!" {
		t.Errorf("unexpected streamed text: %q", fullText)
	}

	// Проверяем, что ответ ассистента зафиксирован в сессии
	sess, err := sessMgr.Get("speaker-002", "sess-stream")
	if err != nil {
		t.Fatalf("Get session failed: %v", err)
	}
	found := false
	for _, m := range sess.Messages {
		if m.Role == RoleAssistant && m.Content == "Привет от шлюза!" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected assistant response to be recorded in session messages: %+v", sess.Messages)
	}

	if trace.PrivacyRoute != PrivacyExternalCloud {
		t.Errorf("expected PrivacyExternalCloud for openai type, got %s", trace.PrivacyRoute)
	}
}
