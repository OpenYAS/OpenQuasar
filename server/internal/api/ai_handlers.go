package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"openquasar/pkg/wire"
	"openquasar/server/internal/ai"
	"openquasar/server/internal/plugin"
)

// serverCapabilities объявляет клиентам доступные серверные функции (Capability Discovery).
// Не объявляет несуществующие возможности доступными.
func (s *Server) serverCapabilities(w http.ResponseWriter, r *http.Request) {
	aiEnabled := s.deps.AI != nil && s.deps.AI.IsEnabled()
	pluginsEnabled := s.deps.Plugins != nil

	caps := map[string]any{
		"server_version": s.deps.Version,
		"wire_protocol":  "openquasar.v1",
		"wire_version":   wire.ProtocolVersion,
		"ai": map[string]any{
			"enabled":   aiEnabled,
			"chat":      aiEnabled,
			"streaming": aiEnabled,
			"models":    aiEnabled,
			"profiles":  aiEnabled,
			"sessions":  aiEnabled,
			"tracing":   aiEnabled,
		},
		"plugins": map[string]any{
			"enabled": pluginsEnabled,
			"sandbox": "isolated_disabled",
		},
		"asr": map[string]any{
			"server_configured": false,
			"status":            "not_configured",
		},
		"tts": map[string]any{
			"server_configured": false,
			"status":            "not_configured",
		},
	}

	if s.deps.TTS != nil {
		ttsCap := map[string]any{
			"server_configured": true,
			"status":            "configured",
			"streaming":         false,
		}
		if m := s.deps.TTS.Model(); m != "" {
			ttsCap["model"] = m
		}
		if v := s.deps.TTS.Voice(); v != "" {
			ttsCap["voice"] = v
		}
		if dp := s.deps.TTS.DefaultProfile(); dp != "" {
			ttsCap["default_profile"] = dp
		}
		caps["tts"] = ttsCap
	}
	if s.deps.ASR != nil {
		asrCap := map[string]any{
			"server_configured":  true,
			"status":             "configured",
			"streaming":          s.deps.ASR.SupportsStreaming(),
			"streaming_partials": s.deps.ASR.SupportsStreamingPartials(),
		}
		if b := s.deps.ASR.Backend(); b != "" {
			asrCap["backend"] = b
		}
		if m := s.deps.ASR.Model(); m != "" {
			asrCap["model"] = m
		}
		if lang := s.deps.ASR.Language(); lang != "" {
			asrCap["language"] = lang
		}
		if dp := s.deps.ASR.DefaultProfile(); dp != "" {
			asrCap["default_profile"] = dp
		}
		caps["asr"] = asrCap
	}
	if aiEnabled {
		if def, err := s.deps.AI.Profiles().GetDefault(); err == nil && def != nil {
			caps["ai"].(map[string]any)["default_profile"] = def.ID
		}
	}

	writeJSON(w, http.StatusOK, caps)
}

// speechHealth активно проверяет доступность настроенных ASR и TTS бэкендов.
func (s *Server) speechHealth(w http.ResponseWriter, r *http.Request) {
	if !settingsTrustedConnection(r) {
		failJSON(w, http.StatusForbidden, "SPEECH_TRANSPORT_FORBIDDEN", "speech health requires HTTPS or loopback")
		return
	}
	isAdmin := s.adminAuthorized(r)
	devID := r.Header.Get("X-Device-ID")

	aiEnabled := s.deps.AI != nil && s.deps.AI.IsEnabled()
	aiSummary := map[string]any{
		"enabled":   aiEnabled,
		"streaming": aiEnabled,
	}
	if aiEnabled {
		if def, err := s.deps.AI.Profiles().GetDefault(); err == nil && def != nil {
			aiSummary["default_profile"] = def.ID
		}
	}

	var asrRes any
	if s.deps.ASR == nil || isAdmin || s.deps.ASR.AllowsDevice(devID) {
		st := s.deps.ASR.CheckHealth(r.Context())
		if s.deps.ASR != nil {
			if tel, ok := s.deps.ASR.Telemetry(); ok {
				asrRes = map[string]any{"configured": st.Configured, "available": st.Available, "status": st.Status, "backend": st.Backend, "model": st.Model, "language": st.Language, "streaming": st.Streaming, "streaming_partials": st.StreamingPartials, "detail": st.Detail, "checked_at": st.CheckedAt, "telemetry": tel}
			} else {
				asrRes = st
			}
		} else {
			asrRes = st
		}
	} else {
		asrRes = map[string]any{"configured": true, "available": false, "status": "forbidden"}
	}

	var ttsRes any
	if s.deps.TTS == nil || isAdmin || s.deps.TTS.AllowsDevice(devID) {
		st := s.deps.TTS.CheckHealth(r.Context())
		if s.deps.TTS != nil {
			if tel, ok := s.deps.TTS.Telemetry(); ok {
				ttsRes = map[string]any{"configured": st.Configured, "available": st.Available, "status": st.Status, "model": st.Model, "voice": st.Voice, "detail": st.Detail, "checked_at": st.CheckedAt, "telemetry": tel}
			} else {
				ttsRes = st
			}
		} else {
			ttsRes = st
		}
	} else {
		ttsRes = map[string]any{"configured": true, "available": false, "status": "forbidden"}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ai":  aiSummary,
		"asr": asrRes,
		"tts": ttsRes,
	})
}

// aiListProviders возвращает список настроенных ИИ-провайдеров без раскрытия секретов.
func (s *Server) aiListProviders(w http.ResponseWriter, r *http.Request) {
	if s.deps.AI == nil || !s.deps.AI.IsEnabled() {
		failJSON(w, http.StatusServiceUnavailable, "AI_GATEWAY_DISABLED", "AI Gateway is disabled on this server")
		return
	}
	providers := s.deps.AI.ListProviders(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"providers": providers})
}

// aiProviderHealth проверяет доступность конкретного провайдера.
func (s *Server) aiProviderHealth(w http.ResponseWriter, r *http.Request) {
	if s.deps.AI == nil || !s.deps.AI.IsEnabled() {
		failJSON(w, http.StatusServiceUnavailable, "AI_GATEWAY_DISABLED", "AI Gateway is disabled")
		return
	}
	id := r.PathValue("id")
	prov, err := s.deps.AI.GetProvider(id)
	if err != nil {
		failJSON(w, http.StatusNotFound, "PROVIDER_NOT_FOUND", err.Error())
		return
	}
	if err := prov.Health(r.Context()); err != nil {
		failJSON(w, http.StatusBadGateway, "PROVIDER_UNHEALTHY", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "provider_id": id})
}

// aiProviderModels возвращает список моделей, о которых сообщает провайдер.
func (s *Server) aiProviderModels(w http.ResponseWriter, r *http.Request) {
	if s.deps.AI == nil || !s.deps.AI.IsEnabled() {
		failJSON(w, http.StatusServiceUnavailable, "AI_GATEWAY_DISABLED", "AI Gateway is disabled")
		return
	}
	id := r.PathValue("id")
	prov, err := s.deps.AI.GetProvider(id)
	if err != nil {
		failJSON(w, http.StatusNotFound, "PROVIDER_NOT_FOUND", err.Error())
		return
	}
	models, err := prov.ListModels(r.Context())
	if err != nil {
		failJSON(w, http.StatusBadGateway, "MODELS_DISCOVERY_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"provider_id": id, "models": models})
}

type deviceProfile struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Streaming bool   `json:"streaming"`
	IsDefault bool   `json:"is_default"`
}

func profileForDevice(p *ai.Profile) deviceProfile {
	return deviceProfile{ID: p.ID, Name: p.Name, Streaming: p.Streaming, IsDefault: p.IsDefault}
}

// aiListProfiles возвращает список профилей ассистентов.
func (s *Server) aiListProfiles(w http.ResponseWriter, r *http.Request) {
	if s.deps.AI == nil || !s.deps.AI.IsEnabled() {
		failJSON(w, http.StatusServiceUnavailable, "AI_GATEWAY_DISABLED", "AI Gateway is disabled")
		return
	}
	profiles := s.deps.AI.Profiles().List()
	if s.adminAuthorized(r) {
		writeJSON(w, http.StatusOK, map[string]any{"profiles": profiles})
		return
	}
	catalog := make([]deviceProfile, 0, len(profiles))
	for _, p := range profiles {
		catalog = append(catalog, profileForDevice(p))
	}
	writeJSON(w, http.StatusOK, map[string]any{"profiles": catalog})
}

// aiGetProfile возвращает профиль ассистента по ID.
func (s *Server) aiGetProfile(w http.ResponseWriter, r *http.Request) {
	if s.deps.AI == nil || !s.deps.AI.IsEnabled() {
		failJSON(w, http.StatusServiceUnavailable, "AI_GATEWAY_DISABLED", "AI Gateway is disabled")
		return
	}
	id := r.PathValue("id")
	prof, err := s.deps.AI.Profiles().Get(id)
	if err != nil {
		failJSON(w, http.StatusNotFound, "PROFILE_NOT_FOUND", err.Error())
		return
	}
	if s.adminAuthorized(r) {
		writeJSON(w, http.StatusOK, prof)
		return
	}
	writeJSON(w, http.StatusOK, profileForDevice(prof))
}

// aiCreateProfile создаёт новый профиль ассистента (только для администратора).
func (s *Server) aiCreateProfile(w http.ResponseWriter, r *http.Request) {
	if s.deps.AI == nil || !s.deps.AI.IsEnabled() {
		failJSON(w, http.StatusServiceUnavailable, "AI_GATEWAY_DISABLED", "AI Gateway is disabled")
		return
	}
	var prof ai.Profile
	if !s.decodeBody(w, r, &prof) {
		return
	}
	created, err := s.deps.AI.Profiles().Create(&prof)
	if err != nil {
		failJSON(w, http.StatusBadRequest, "PROFILE_CREATION_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

// aiUpdateProfile обновляет профиль ассистента (только для администратора).
func (s *Server) aiUpdateProfile(w http.ResponseWriter, r *http.Request) {
	if s.deps.AI == nil || !s.deps.AI.IsEnabled() {
		failJSON(w, http.StatusServiceUnavailable, "AI_GATEWAY_DISABLED", "AI Gateway is disabled")
		return
	}
	id := r.PathValue("id")
	var prof ai.Profile
	if !s.decodeBody(w, r, &prof) {
		return
	}
	updated, err := s.deps.AI.Profiles().Update(id, &prof)
	if err != nil {
		if errors.Is(err, ai.ErrProfileNotFound) {
			failJSON(w, http.StatusNotFound, "PROFILE_NOT_FOUND", err.Error())
			return
		}
		failJSON(w, http.StatusBadRequest, "PROFILE_UPDATE_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// aiDeleteProfile удаляет профиль ассистента (только для администратора).
func (s *Server) aiDeleteProfile(w http.ResponseWriter, r *http.Request) {
	if s.deps.AI == nil || !s.deps.AI.IsEnabled() {
		failJSON(w, http.StatusServiceUnavailable, "AI_GATEWAY_DISABLED", "AI Gateway is disabled")
		return
	}
	id := r.PathValue("id")
	if err := s.deps.AI.Profiles().Delete(id); err != nil {
		if errors.Is(err, ai.ErrProfileNotFound) {
			failJSON(w, http.StatusNotFound, "PROFILE_NOT_FOUND", err.Error())
			return
		}
		failJSON(w, http.StatusBadRequest, "PROFILE_DELETE_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "deleted", "id": id})
}

// aiChat выполняет синхронный запрос к модели ИИ.
func (s *Server) aiChat(w http.ResponseWriter, r *http.Request) {
	if s.deps.AI == nil || !s.deps.AI.IsEnabled() {
		failJSON(w, http.StatusServiceUnavailable, "AI_GATEWAY_DISABLED", "AI Gateway is disabled")
		return
	}

	var req ai.GatewayChatRequest
	if !s.decodeBody(w, r, &req) {
		return
	}

	// Если запрос выполняет колонка, фиксируем DeviceID из заголовка
	devID := r.Header.Get("X-Device-ID")
	if devID != "" {
		req.DeviceID = devID
	}

	resp, trace, err := s.deps.AI.Chat(r.Context(), &req)
	if err != nil {
		if errors.Is(err, ai.ErrSessionNotFound) {
			failJSON(w, http.StatusNotFound, "SESSION_NOT_FOUND", "session is not available")
			return
		}
		status := http.StatusBadGateway
		if errors.Is(err, ai.ErrProfileNotFound) || errors.Is(err, ai.ErrInvalidRequest) {
			status = http.StatusBadRequest
		} else if errors.Is(err, ai.ErrRateLimited) || errors.Is(err, ai.ErrConcurrentLimit) {
			status = http.StatusTooManyRequests
		} else if errors.Is(err, ai.ErrUnauthorized) {
			status = http.StatusUnauthorized
		} else if errors.Is(err, ai.ErrModelUnavailable) {
			status = http.StatusNotFound
		}
		failJSON(w, status, "AI_CHAT_ERROR", err.Error())
		return
	}

	payload := map[string]any{
		"response": resp,
		"trace": map[string]any{
			"request_id":    trace.RequestID,
			"privacy_route": trace.PrivacyRoute,
			"duration_ms":   trace.TotalDurationMs,
			"model":         trace.ModelID,
			"provider":      trace.ProviderID,
		},
	}
	writeJSON(w, http.StatusOK, payload)
}

// aiStreamChat выполняет потоковый запрос (SSE) к модели ИИ.
func (s *Server) aiStreamChat(w http.ResponseWriter, r *http.Request) {
	if s.deps.AI == nil || !s.deps.AI.IsEnabled() {
		failJSON(w, http.StatusServiceUnavailable, "AI_GATEWAY_DISABLED", "AI Gateway is disabled")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		failJSON(w, http.StatusInternalServerError, "STREAMING_UNSUPPORTED", "ResponseWriter does not support flushing")
		return
	}

	var req ai.GatewayChatRequest
	if !s.decodeBody(w, r, &req) {
		return
	}

	devID := r.Header.Get("X-Device-ID")
	if devID != "" {
		req.DeviceID = devID
	}

	ch, trace, err := s.deps.AI.StreamChat(r.Context(), &req)
	if err != nil {
		if errors.Is(err, ai.ErrSessionNotFound) {
			failJSON(w, http.StatusNotFound, "SESSION_NOT_FOUND", "session is not available")
			return
		}
		status := http.StatusBadGateway
		if errors.Is(err, ai.ErrProfileNotFound) || errors.Is(err, ai.ErrInvalidRequest) {
			status = http.StatusBadRequest
		} else if errors.Is(err, ai.ErrRateLimited) || errors.Is(err, ai.ErrConcurrentLimit) {
			status = http.StatusTooManyRequests
		}
		failJSON(w, status, "AI_STREAM_ERROR", err.Error())
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	for chunk := range ch {
		if chunk.Error != nil {
			errData, _ := json.Marshal(map[string]any{"error": chunk.Error.Error()})
			fmt.Fprintf(w, "event: error\ndata: %s\n\n", errData)
			flusher.Flush()
			return
		}

		if chunk.Done {
			donePayload := map[string]any{
				"done":          true,
				"finish_reason": chunk.FinishReason,
			}
			if chunk.Usage != nil {
				donePayload["usage"] = chunk.Usage
			}
			if trace != nil {
				donePayload["request_id"] = trace.RequestID
			}
			doneData, _ := json.Marshal(donePayload)
			fmt.Fprintf(w, "event: done\ndata: %s\n\n", doneData)
			flusher.Flush()
			return
		}

		chunkData, _ := json.Marshal(map[string]any{"delta": chunk.Delta})
		fmt.Fprintf(w, "event: chunk\ndata: %s\n\n", chunkData)
		flusher.Flush()
	}
}

// aiListSessions возвращает список активных сессий (изолированных по устройству).
func (s *Server) aiListSessions(w http.ResponseWriter, r *http.Request) {
	if s.deps.AI == nil || !s.deps.AI.IsEnabled() {
		failJSON(w, http.StatusServiceUnavailable, "AI_GATEWAY_DISABLED", "AI Gateway is disabled")
		return
	}

	callerDeviceID := r.Header.Get("X-Device-ID")
	targetDeviceID := callerDeviceID
	if targetDeviceID == "" && s.adminAuthorized(r) {
		targetDeviceID = r.URL.Query().Get("device_id")
	}

	sessions := s.deps.AI.Sessions().ListForDevice(targetDeviceID)
	writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
}

// aiDeleteSession удаляет сессию с проверкой владения.
func (s *Server) aiDeleteSession(w http.ResponseWriter, r *http.Request) {
	if s.deps.AI == nil || !s.deps.AI.IsEnabled() {
		failJSON(w, http.StatusServiceUnavailable, "AI_GATEWAY_DISABLED", "AI Gateway is disabled")
		return
	}

	id := r.PathValue("id")
	callerDeviceID := r.Header.Get("X-Device-ID")
	if s.adminAuthorized(r) {
		callerDeviceID = ""
	}

	if err := s.deps.AI.Sessions().Delete(callerDeviceID, id); err != nil {
		failJSON(w, http.StatusNotFound, "SESSION_NOT_FOUND", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "deleted", "session_id": id})
}

// aiListTraces возвращает кольцевой буфер последних диагностических трейсов (только для администратора).
func (s *Server) aiListTraces(w http.ResponseWriter, r *http.Request) {
	if s.deps.AI == nil || !s.deps.AI.IsEnabled() {
		failJSON(w, http.StatusServiceUnavailable, "AI_GATEWAY_DISABLED", "AI Gateway is disabled")
		return
	}

	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	deviceID := r.URL.Query().Get("device_id")

	traces := s.deps.AI.Tracer().List(limit, deviceID)
	writeJSON(w, http.StatusOK, map[string]any{"traces": traces})
}

// pluginList возвращает список плагинов и статус изолированной песочницы.
func (s *Server) pluginList(w http.ResponseWriter, r *http.Request) {
	if s.deps.Plugins == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "plugins_disabled",
			"plugins": []any{},
			"sandbox": "disabled",
		})
		return
	}
	plugins := s.deps.Plugins.List()
	writeJSON(w, http.StatusOK, map[string]any{
		"sandbox": s.deps.Plugins.SandboxStatus(),
		"plugins": plugins,
	})
}

// pluginValidate валидирует манифест плагина без его выполнения.
func (s *Server) pluginValidate(w http.ResponseWriter, r *http.Request) {
	var m plugin.Manifest
	if !s.decodeBody(w, r, &m) {
		return
	}
	if err := m.Validate(); err != nil {
		failJSON(w, http.StatusBadRequest, "MANIFEST_INVALID", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"valid":   true,
		"plugin":  m.ID,
		"version": m.Version,
		"type":    m.Type,
		"sandbox": "isolated_disabled",
	})
}
