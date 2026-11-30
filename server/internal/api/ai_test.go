package api

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"openquasar/server/internal/ai"
	"openquasar/server/internal/bus"
	"openquasar/server/internal/commands"
	"openquasar/server/internal/config"
	"openquasar/server/internal/metrics"
	"openquasar/server/internal/plugin"
	"openquasar/server/internal/registry"
	"openquasar/server/internal/speech"
	"openquasar/server/internal/storage"
)

// setupAITestStack создаёт тестовый серверный стек с подключённым AI Gateway
// и mock OpenAI upstream сервером.
func setupAITestStack(t *testing.T, synth ...*speech.Service) (*httptest.Server, *config.Config, *httptest.Server) {
	var tts *speech.Service
	if len(synth) > 0 {
		tts = synth[0]
	}
	return setupVoiceTestStack(t, tts, nil, nil)
}

func setupVoiceTestStack(t *testing.T, tts *speech.Service, asr *speech.ASRService, streamingLLM http.HandlerFunc) (*httptest.Server, *config.Config, *httptest.Server) {
	t.Helper()

	// 1. Mock upstream LLM сервер
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			if streamingLLM != nil {
				streamingLLM(w, r)
				return
			}
			var req map[string]any
			json.NewDecoder(r.Body).Decode(&req)
			isStream, _ := req["stream"].(bool)

			if isStream {
				flusher, _ := w.(http.Flusher)
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				flusher.Flush()

				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Ответ \"}}]}\n\n")
				flusher.Flush()
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ИИ-шлюза\"}}]}\n\n")
				flusher.Flush()
				fmt.Fprintf(w, "data: {\"choices\":[{\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":4,\"total_tokens\":9}}\n\n")
				fmt.Fprintf(w, "data: [DONE]\n\n")
				flusher.Flush()
				return
			}

			resp := map[string]any{
				"id":    "chatcmpl-test",
				"model": req["model"],
				"choices": []any{
					map[string]any{
						"index": 0,
						"message": map[string]any{
							"role":    "assistant",
							"content": "Синхронный ответ модели OpenQuasar",
						},
						"finish_reason": "stop",
					},
				},
				"usage": map[string]any{
					"prompt_tokens":     12,
					"completion_tokens": 6,
					"total_tokens":      18,
				},
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(resp)

		case "/v1/models":
			resp := map[string]any{
				"data": []any{
					map[string]any{"id": "gpt-4o-mini"},
					map[string]any{"id": "gpt-4o"},
				},
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(resp)

		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(mockLLM.Close)

	// 2. Конфигурация сервера OpenQuasar
	cfg := config.Default()
	cfg.Auth.AdminKey = "test-admin-key"
	cfg.Auth.Devices["station-lite-01"] = "device-token-123"
	cfg.DatabasePath = ":memory:"

	// 3. Настройка AI Gateway
	cfg.AI.Enabled = true
	cfg.AI.DefaultProfile = "fast"
	cfg.AI.Providers["test_openai"] = config.AIProviderConfig{
		Type:            "openai",
		Name:            "Test OpenAI Upstream",
		BaseURL:         mockLLM.URL + "/v1",
		APIKey:          "sk-test-secret-key-12345",
		DefaultModel:    "gpt-4o-mini",
		TimeoutSec:      5,
		AllowPrivateIPs: true,
		AllowedHosts:    []string{"127.0.0.1", "localhost"},
		MaxConcurrent:   5,
	}
	cfg.AI.Profiles["fast"] = config.AIProfileConfig{
		Name:             "Быстрый",
		Provider:         "test_openai",
		Model:            "gpt-4o-mini",
		SystemPrompt:     "Ты помощник",
		ContextRetention: 5,
		IsDefault:        true,
	}

	store, err := storage.Open(cfg.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })

	met := metrics.New()
	bus_ := bus.New(store, 64)
	reg, err := registry.New(cfg, store, bus_, met)
	if err != nil {
		t.Fatal(err)
	}
	router := commands.New(store, bus_, met, 64)

	// Инициализация AI Gateway
	tracer := ai.NewTracer(100)
	sessMgr := ai.NewSessionManager(10*time.Minute, 5)
	t.Cleanup(sessMgr.Close)

	profMgr, err := ai.NewProfileManager([]*ai.Profile{
		{
			ID:               "fast",
			Name:             "Быстрый",
			ProviderID:       "test_openai",
			ModelID:          "gpt-4o-mini",
			SystemPrompt:     "Ты помощник",
			ContextRetention: 5,
			IsDefault:        true,
			Streaming:        streamingLLM != nil,
		},
	}, "fast")
	if err != nil {
		t.Fatal(err)
	}

	gw := ai.NewGateway(profMgr, sessMgr, tracer, true)
	prov, err := ai.NewOpenAIProvider(ai.OpenAIConfig{
		ID:              "test_openai",
		Name:            "Test OpenAI Upstream",
		BaseURL:         mockLLM.URL + "/v1",
		APIKey:          "sk-test-secret-key-12345",
		DefaultModel:    "gpt-4o-mini",
		Timeout:         5 * time.Second,
		AllowPrivateIPs: true,
		AllowedHosts:    []string{"127.0.0.1", "localhost"},
		MaxConcurrent:   5,
	})
	if err != nil {
		t.Fatal(err)
	}
	gw.RegisterProvider(prov)

	pluginMgr := plugin.NewManager()

	srv := New(Deps{
		TTS:     tts,
		ASR:     asr,
		Cfg:     cfg,
		Store:   store,
		Bus:     bus_,
		Reg:     reg,
		Router:  router,
		Met:     met,
		AI:      gw,
		Plugins: pluginMgr,
		Version: "1.0.0-test",
	})

	server := httptest.NewServer(srv.Handler())
	t.Cleanup(server.Close)

	return server, cfg, mockLLM
}

func TestServerCapabilitiesDiscovery(t *testing.T) {
	server, _, _ := setupAITestStack(t)

	// Capabilities — открытый эндпоинт без авторизации
	resp, err := server.Client().Get(server.URL + "/api/v1/capabilities")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	var caps struct {
		ServerVersion string `json:"server_version"`
		WireProtocol  string `json:"wire_protocol"`
		AI            struct {
			Enabled        bool   `json:"enabled"`
			Chat           bool   `json:"chat"`
			Streaming      bool   `json:"streaming"`
			DefaultProfile string `json:"default_profile"`
		} `json:"ai"`
		Plugins struct {
			Enabled bool   `json:"enabled"`
			Sandbox string `json:"sandbox"`
		} `json:"plugins"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&caps); err != nil {
		t.Fatal(err)
	}

	if !caps.AI.Enabled || !caps.AI.Chat || !caps.AI.Streaming {
		t.Errorf("AI capabilities not advertised properly: %+v", caps.AI)
	}
	if caps.AI.DefaultProfile != "fast" {
		t.Errorf("expected default_profile fast, got %s", caps.AI.DefaultProfile)
	}
	if !caps.Plugins.Enabled || caps.Plugins.Sandbox != "isolated_disabled" {
		t.Errorf("plugins status mismatch: %+v", caps.Plugins)
	}
}

func TestAIProvidersListMasksSecrets(t *testing.T) {
	server, _, _ := setupAITestStack(t)

	req, _ := http.NewRequest("GET", server.URL+"/api/v1/ai/providers", nil)
	req.Header.Set("Authorization", "Bearer test-admin-key")

	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var buf bytes.Buffer
	buf.ReadFrom(resp.Body)
	bodyStr := buf.String()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", resp.StatusCode, bodyStr)
	}

	// Ключ API sk-test-secret-key-12345 НИКОГДА не должен возвращаться в открытом виде!
	if strings.Contains(bodyStr, "sk-test-secret-key-12345") {
		t.Fatalf("SECURITY VIOLATION: provider API key leaked in plain text: %s", bodyStr)
	}
	if !strings.Contains(bodyStr, "test_openai") {
		t.Errorf("provider test_openai missing from response: %s", bodyStr)
	}
}

func TestAIChatSynchronous(t *testing.T) {
	server, _, _ := setupAITestStack(t)

	// 1. Вызов от администратора
	reqBody := `{"profile_id":"fast","messages":[{"role":"user","content":"Привет, колонка!"}]}`
	req, _ := http.NewRequest("POST", server.URL+"/api/v1/ai/chat", strings.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer test-admin-key")
	req.Header.Set("Content-Type", "application/json")

	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		var buf bytes.Buffer
		buf.ReadFrom(resp.Body)
		t.Fatalf("expected 200, got %d: %s", resp.StatusCode, buf.String())
	}

	var data struct {
		Response struct {
			Content string `json:"content"`
			Usage   struct {
				TotalTokens int `json:"total_tokens"`
			} `json:"usage"`
		} `json:"response"`
		Trace struct {
			RequestID    string `json:"request_id"`
			PrivacyRoute string `json:"privacy_route"`
		} `json:"trace"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		t.Fatal(err)
	}

	if data.Response.Content != "Синхронный ответ модели OpenQuasar" {
		t.Errorf("unexpected content: %s", data.Response.Content)
	}
	if data.Trace.RequestID == "" || data.Trace.PrivacyRoute != "external_cloud" {
		t.Errorf("unexpected trace metadata: %+v", data.Trace)
	}

	// 2. Вызов от зарегистрированного устройства (Station Lite)
	req2, _ := http.NewRequest("POST", server.URL+"/api/v1/ai/chat", strings.NewReader(reqBody))
	req2.Header.Set("Authorization", "Bearer device-token-123")
	req2.Header.Set("X-Device-ID", "station-lite-01")
	req2.Header.Set("Content-Type", "application/json")

	resp2, err := server.Client().Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for authenticated device, got %d", resp2.StatusCode)
	}
}

func TestAIChatStreaming(t *testing.T) {
	server, _, _ := setupAITestStack(t)

	reqBody := `{"profile_id":"fast","messages":[{"role":"user","content":"Потоковый запрос"}]}`
	req, _ := http.NewRequest("POST", server.URL+"/api/v1/ai/chat/stream", strings.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer device-token-123")
	req.Header.Set("X-Device-ID", "station-lite-01")
	req.Header.Set("Content-Type", "application/json")

	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		var buf bytes.Buffer
		buf.ReadFrom(resp.Body)
		t.Fatalf("expected 200, got %d: %s", resp.StatusCode, buf.String())
	}

	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %s", ct)
	}

	reader := bufio.NewReader(resp.Body)
	var fullText string
	var doneReceived bool

	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			break
		}
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "data:") {
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			var chunk map[string]any
			if err := json.Unmarshal([]byte(data), &chunk); err == nil {
				if delta, ok := chunk["delta"].(string); ok {
					fullText += delta
				}
				if isDone, _ := chunk["done"].(bool); isDone {
					doneReceived = true
				}
			}
		}
	}

	if fullText != "Ответ ИИ-шлюза" {
		t.Errorf("unexpected streamed text: %q", fullText)
	}
	if !doneReceived {
		t.Errorf("stream did not receive done event")
	}
}

func TestAIWebPanelAndTraces(t *testing.T) {
	server, _, _ := setupAITestStack(t)

	// 1. Web Panel доступна по GET /panel/
	resp, err := server.Client().Get(server.URL + "/panel/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for /panel/, got %d", resp.StatusCode)
	}
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "script-src 'self'") {
		t.Errorf("expected strict CSP header, got %q", csp)
	}
	if resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Errorf("expected X-Frame-Options: DENY, got %q", resp.Header.Get("X-Frame-Options"))
	}
	var buf bytes.Buffer
	buf.ReadFrom(resp.Body)
	if !strings.Contains(buf.String(), "OpenQuasar") {
		t.Errorf("web panel content mismatch")
	}

	// 2. Проверка трейсов администратором
	req, _ := http.NewRequest("GET", server.URL+"/api/v1/ai/traces", nil)
	req.Header.Set("Authorization", "Bearer test-admin-key")
	tResp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer tResp.Body.Close()

	if tResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for traces, got %d", tResp.StatusCode)
	}

	// 3. Проверка статических ассетов встроенной Svelte-панели (/panel/assets/*.css, /panel/assets/*.js)
	panelHTML := buf.String()
	extractAsset := func(suffix string) string {
		marker := `./assets/`
		search := panelHTML
		for {
			idx := strings.Index(search, marker)
			if idx < 0 {
				t.Fatalf("missing embedded %s asset reference in /panel/", suffix)
			}
			rest := search[idx+2:]
			end := strings.IndexAny(rest, `"'`)
			if end > 0 && strings.HasSuffix(rest[:end], suffix) {
				return rest[:end]
			}
			search = search[idx+len(marker):]
		}
	}
	cssResp, err := server.Client().Get(server.URL + "/panel/" + extractAsset(".css"))
	if err != nil || cssResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for embedded panel CSS, got %v", cssResp)
	}
	defer cssResp.Body.Close()
	if !strings.Contains(cssResp.Header.Get("Content-Type"), "text/css") {
		t.Errorf("expected text/css content type, got %s", cssResp.Header.Get("Content-Type"))
	}

	jsResp, err := server.Client().Get(server.URL + "/panel/" + extractAsset(".js"))
	if err != nil || jsResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for embedded panel JS, got %v", jsResp)
	}
	defer jsResp.Body.Close()
	if !strings.Contains(jsResp.Header.Get("Content-Type"), "javascript") {
		t.Errorf("expected javascript content type, got %s", jsResp.Header.Get("Content-Type"))
	}

	// 4. Проверка системных эндпоинтов администратора (/api/v1/system/stats, /api/v1/settings)
	statsReq, _ := http.NewRequest("GET", server.URL+"/api/v1/system/stats", nil)
	statsReq.Header.Set("Authorization", "Bearer test-admin-key")
	sResp, err := server.Client().Do(statsReq)
	if err != nil || sResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for system/stats, got %v", sResp)
	}
	defer sResp.Body.Close()

	var statsData map[string]any
	json.NewDecoder(sResp.Body).Decode(&statsData)
	if statsData["goroutines"] == nil || statsData["num_cpu"] == nil || statsData["uptime_seconds"] == nil {
		t.Errorf("missing runtime metrics in system/stats: %+v", statsData)
	}

	settingsReq, _ := http.NewRequest("GET", server.URL+"/api/v1/settings", nil)
	settingsReq.Header.Set("Authorization", "Bearer test-admin-key")
	setResp, err := server.Client().Do(settingsReq)
	if err != nil || setResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for settings, got %v", setResp)
	}
	defer setResp.Body.Close()

	var settingsData map[string]any
	json.NewDecoder(setResp.Body).Decode(&settingsData)
	if settingsData["server"] == nil || settingsData["ai"] == nil || settingsData["limits"] == nil {
		t.Errorf("missing server config sections in settings: %+v", settingsData)
	}
}

func TestUntrustedIDsAndXSSResilience(t *testing.T) {
	server, _, _ := setupAITestStack(t)

	// Попытка создания профиля со специальными символами и XSS payload в Name и SystemPrompt
	maliciousPayload := map[string]any{
		"id":            "test_xss_probe",
		"name":          "<script>alert('xss')</script>",
		"description":   "';alert(1)//",
		"provider_id":   "mock-openai",
		"model_id":      "mock-model",
		"system_prompt": "\"><img src=x onerror=alert(2)>",
		"temperature":   0.0,
		"max_tokens":    500,
	}
	body, _ := json.Marshal(maliciousPayload)
	req, _ := http.NewRequest("POST", server.URL+"/api/v1/ai/profiles", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-admin-key")
	req.Header.Set("Content-Type", "application/json")

	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 201/200 for profile create with special characters, got %d", resp.StatusCode)
	}

	// Читаем список профилей — сервер должен корректно сериализовать JSON
	getReq, _ := http.NewRequest("GET", server.URL+"/api/v1/ai/profiles", nil)
	getReq.Header.Set("Authorization", "Bearer test-admin-key")
	getResp, err := server.Client().Do(getReq)
	if err != nil {
		t.Fatal(err)
	}
	defer getResp.Body.Close()

	var listData struct {
		Profiles []map[string]any `json:"profiles"`
	}
	if err := json.NewDecoder(getResp.Body).Decode(&listData); err != nil {
		t.Fatal(err)
	}

	found := false
	for _, p := range listData.Profiles {
		if p["id"] == "test_xss_probe" {
			found = true
			if p["name"] != "<script>alert('xss')</script>" {
				t.Errorf("name was unexpectedly altered: %v", p["name"])
			}
			// Проверяем сохранение temperature = 0.0
			if p["temperature"] != float64(0) {
				t.Errorf("temperature 0.0 not preserved: %v", p["temperature"])
			}
		}
	}
	if !found {
		t.Error("test_xss_probe profile not found in list")
	}

	// Проверяем PUT обновление
	updatePayload := map[string]any{
		"id":            "test_xss_probe",
		"name":          "Updated Name Safe",
		"description":   "Updated desc",
		"provider_id":   "mock-openai",
		"model_id":      "mock-model",
		"system_prompt": "Safe prompt",
		"temperature":   0.5,
		"max_tokens":    600,
	}
	updateBody, _ := json.Marshal(updatePayload)
	putReq, _ := http.NewRequest("PUT", server.URL+"/api/v1/ai/profiles/test_xss_probe", bytes.NewReader(updateBody))
	putReq.Header.Set("Authorization", "Bearer test-admin-key")
	putReq.Header.Set("Content-Type", "application/json")

	putResp, err := server.Client().Do(putReq)
	if err != nil {
		t.Fatal(err)
	}
	defer putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for profile PUT update, got %d", putResp.StatusCode)
	}

	// Проверяем DELETE
	delReq, _ := http.NewRequest("DELETE", server.URL+"/api/v1/ai/profiles/test_xss_probe", nil)
	delReq.Header.Set("Authorization", "Bearer test-admin-key")
	delResp, err := server.Client().Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	defer delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for profile DELETE, got %d", delResp.StatusCode)
	}
}
