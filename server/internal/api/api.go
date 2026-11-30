// Package api — HTTP/WS интерфейс Quasar Server.
package api

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"openquasar/pkg/wire"
	"openquasar/server/internal/ai"
	"openquasar/server/internal/bus"
	"openquasar/server/internal/commands"
	"openquasar/server/internal/config"
	"openquasar/server/internal/metrics"
	"openquasar/server/internal/plugin"
	"openquasar/server/internal/registry"
	"openquasar/server/internal/session"
	"openquasar/server/internal/speech"
	"openquasar/server/internal/storage"
)

// Deps — зависимости API-слоя.
type Deps struct {
	Cfg        *config.Config
	Store      *storage.Store
	Bus        *bus.Bus
	Reg        *registry.Registry
	Router     *commands.Router
	Met        *metrics.Registry
	Logger     *log.Logger
	Version    string // версия сборки (переопределяет cfg при непустой)
	AI         *ai.Gateway
	TTS        *speech.Service
	ASR        *speech.ASRService
	Plugins    *plugin.Manager
	ShutdownFn func()
}

type Server struct {
	deps            Deps
	mu              sync.Mutex
	startTime       time.Time
	wsCount         atomic.Int64
	haEventStreams  atomic.Int64
	smartHomeQuota  smartHomeRequestQuota
	authLimiter     *AuthLimiter
	multiroomGroups map[string]*groupMultiroomSession
	handler         http.Handler
}

func New(d Deps) *Server {
	s := &Server{
		deps:        d,
		startTime:   time.Now().UTC(),
		authLimiter: NewAuthLimiter(5, time.Minute, time.Minute),
	}
	d.Met.GaugeFn("openquasar_ws_sessions", "Active WebSocket upgrades", func() float64 {
		return float64(s.wsCount.Load())
	})
	s.handler = s.build()
	return s
}

func (s *Server) Handler() http.Handler { return s.handler }

func (s *Server) build() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/v1/health", s.health)
	mux.HandleFunc("GET /api/v1/version", s.version)
	mux.HandleFunc("GET /api/v1/capabilities", s.serverCapabilities)
	mux.HandleFunc("GET /api/v1/devices", s.listDevices)
	mux.HandleFunc("GET /api/v1/devices/{id}", s.getDevice)
	mux.HandleFunc("GET /api/v1/devices/{id}/state", s.getDeviceState)
	mux.HandleFunc("GET /api/v1/devices/{id}/settings", s.getDeviceSettings)
	mux.HandleFunc("PUT /api/v1/devices/{id}/settings", s.putDeviceSetting)
	mux.HandleFunc("GET /api/v1/devices/{id}/capabilities", s.getDeviceCaps)
	mux.HandleFunc("GET /api/v1/devices/{id}/commands", s.commandHistory)
	mux.HandleFunc("POST /api/v1/devices/{id}/commands", s.postCommand)
	mux.HandleFunc("POST /api/v1/commands/batch", s.postBatchCommand)
	mux.HandleFunc("GET /api/v1/groups", s.listGroups)
	mux.HandleFunc("POST /api/v1/groups", s.createGroup)
	mux.HandleFunc("GET /api/v1/groups/{id}", s.getGroup)
	mux.HandleFunc("PUT /api/v1/groups/{id}", s.updateGroup)
	mux.HandleFunc("DELETE /api/v1/groups/{id}", s.deleteGroup)
	mux.HandleFunc("POST /api/v1/groups/{id}/commands", s.postGroupCommand)
	mux.HandleFunc("POST /api/v1/groups/{id}/prune-offline", s.pruneGroupOffline)
	mux.HandleFunc("POST /api/v1/groups/{id}/volume", s.setGroupVolume)
	mux.HandleFunc("POST /api/v1/groups/{id}/stop", s.stopGroupPlayback)
	mux.HandleFunc("GET /api/v1/groups/{id}/multiroom", s.getGroupMultiroom)
	mux.HandleFunc("POST /api/v1/groups/{id}/multiroom", s.configureGroupMultiroom)
	mux.HandleFunc("POST /api/v1/groups/{id}/multiroom/play", s.playGroupMultiroom)
	mux.HandleFunc("POST /api/v1/groups/{id}/multiroom/pause", s.pauseGroupMultiroom)
	mux.HandleFunc("POST /api/v1/groups/{id}/multiroom/stop", s.stopGroupMultiroom)
	mux.HandleFunc("GET /api/v1/integrations/homeassistant", s.homeAssistantDiscovery)
	mux.HandleFunc("GET /api/v1/integrations/homeassistant/config", s.homeAssistantConfig)
	mux.HandleFunc("GET /api/v1/integrations/homeassistant/events", s.homeAssistantEvents)
	mux.HandleFunc("GET /api/v1/integrations/homeassistant/mqtt", s.homeAssistantMQTTDiscovery)
	mux.HandleFunc("POST /api/v1/integrations/homeassistant/services", s.homeAssistantService)
	mux.HandleFunc("GET /api/v1/smarthome/entities", s.smartHomeListEntities)
	mux.HandleFunc("POST /api/v1/smarthome/voice", s.smartHomeVoice)
	mux.HandleFunc("GET /api/v1/events", s.getEvents)
	mux.HandleFunc("GET /api/v1/metrics", s.getMetrics)
	mux.HandleFunc("GET /api/v1/system/stats", s.systemStats)
	mux.HandleFunc("GET /api/v1/settings", s.serverSettings)
	mux.HandleFunc("POST /api/v1/asr/recognize", s.asrRecognize)
	mux.HandleFunc("POST /api/v1/asr/recognize/stream", s.asrRecognizeStream)
	mux.HandleFunc("GET /api/v1/asr/capabilities", s.asrCapabilities)
	mux.HandleFunc("GET /api/v1/speech/health", s.speechHealth)
	mux.HandleFunc("GET /api/v1/ws", s.ws)

	// AI Gateway маршруты
	mux.HandleFunc("GET /api/v1/ai/providers", s.aiListProviders)
	mux.HandleFunc("GET /api/v1/ai/providers/{id}/health", s.aiProviderHealth)
	mux.HandleFunc("GET /api/v1/ai/providers/{id}/models", s.aiProviderModels)
	mux.HandleFunc("GET /api/v1/ai/profiles", s.aiListProfiles)
	mux.HandleFunc("GET /api/v1/ai/profiles/{id}", s.aiGetProfile)
	mux.HandleFunc("POST /api/v1/ai/profiles", s.aiCreateProfile)
	mux.HandleFunc("PUT /api/v1/ai/profiles/{id}", s.aiUpdateProfile)
	mux.HandleFunc("DELETE /api/v1/ai/profiles/{id}", s.aiDeleteProfile)
	mux.HandleFunc("POST /api/v1/ai/chat", s.aiChat)
	mux.HandleFunc("POST /api/v1/ai/chat/stream", s.aiStreamChat)
	mux.HandleFunc("GET /api/v1/tts/capabilities", s.ttsCapabilities)
	mux.HandleFunc("POST /api/v1/tts/synthesize", s.ttsSynthesize)
	mux.HandleFunc("GET /api/v1/ai/sessions", s.aiListSessions)
	mux.HandleFunc("DELETE /api/v1/ai/sessions/{id}", s.aiDeleteSession)
	mux.HandleFunc("GET /api/v1/ai/traces", s.aiListTraces)

	// Plugin маршруты
	mux.HandleFunc("GET /api/v1/plugins", s.pluginList)
	mux.HandleFunc("POST /api/v1/plugins/validate", s.pluginValidate)

	// Admin Lifecycle & Backup маршруты
	mux.HandleFunc("POST /api/v1/admin/shutdown", s.adminShutdown)
	mux.HandleFunc("POST /api/v1/admin/backup", s.adminBackup)

	// Web UI Dashboard
	mux.HandleFunc("GET /panel/", s.webPanel)
	mux.HandleFunc("GET /panel", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/panel/", http.StatusMovedPermanently)
	})

	return s.wrap(mux)
}

// asrFormatPCM16kMono — единственный формат, принимаемый ASR-эндпоинтом:
// сырой PCM (НЕ WAV-контейнер), mono 16 кГц S16_LE. Клиент обязан заявлять
// его заголовком X-ASR-Format; расхождение отвергается до чтения тела.
const asrFormatPCM16kMono = "pcm;s16le;rate=16000;channels=1"

// isDeviceAllowedPath возвращает true для маршрутов, доступных как администратору,
// так и зарегистрированному устройству (колонка Station Lite).
func (s *Server) isDeviceAllowedPath(r *http.Request) bool {
	path := r.URL.Path
	if (r.Method == http.MethodGet && (path == "/api/v1/asr/capabilities" || path == "/api/v1/tts/capabilities" || path == "/api/v1/speech/health")) ||
		(r.Method == http.MethodPost && (path == "/api/v1/asr/recognize" || path == "/api/v1/asr/recognize/stream" || path == "/api/v1/tts/synthesize")) {
		return true
	}
	if r.Method == http.MethodPost && (path == "/api/v1/ai/chat" || path == "/api/v1/ai/chat/stream") {
		return true
	}
	if r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/ai/profiles") {
		return true
	}
	if strings.HasPrefix(path, "/api/v1/ai/sessions") {
		return true
	}
	if (r.Method == http.MethodGet && path == "/api/v1/smarthome/entities") ||
		(r.Method == http.MethodPost && path == "/api/v1/smarthome/voice") {
		return true
	}
	return false
}

// deviceAuthorized проверяет Bearer-токен устройства против registry.
func (s *Server) deviceAuthorized(r *http.Request) bool {
	h := r.Header.Get("Authorization")
	const p = "Bearer "
	if !strings.HasPrefix(h, p) {
		return false
	}
	deviceID := r.Header.Get("X-Device-ID")
	if deviceID == "" {
		return false
	}
	ok, err := s.deps.Reg.Authenticate(deviceID, h[len(p):])
	return err == nil && ok
}

func (s *Server) asrCapabilities(w http.ResponseWriter, r *http.Request) {
	if !settingsTrustedConnection(r) || (s.deps.ASR != nil && !s.adminAuthorized(r) && !s.deps.ASR.AllowsDevice(r.Header.Get("X-Device-ID"))) {
		failJSON(w, http.StatusForbidden, "ASR_FORBIDDEN", "ASR requires trusted transport and an authorized device")
		return
	}
	enabled := s.deps.ASR != nil
	result := map[string]any{
		"recognize":          enabled,
		"streaming":          enabled && s.deps.ASR.SupportsStreaming(),
		"streaming_partials": enabled && s.deps.ASR.SupportsStreamingPartials(),
		"format":             asrFormatPCM16kMono,
	}
	if enabled {
		result["max_audio_bytes"] = s.deps.ASR.MaxPCMBytes()
		if b := s.deps.ASR.Backend(); b != "" {
			result["backend"] = b
		}
		if m := s.deps.ASR.Model(); m != "" {
			result["model"] = m
		}
		if lang := s.deps.ASR.Language(); lang != "" {
			result["language"] = lang
		}
		if dp := s.deps.ASR.DefaultProfile(); dp != "" {
			result["default_profile"] = dp
		}
		if tel, ok := s.deps.ASR.Telemetry(); ok {
			result["telemetry"] = tel
		}
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) prepareASRRequest(w http.ResponseWriter, r *http.Request) (*speech.ASRService, int64, bool) {
	if !settingsTrustedConnection(r) {
		failJSON(w, http.StatusForbidden, "ASR_TRANSPORT_FORBIDDEN", "ASR requires HTTPS or loopback")
		return nil, 0, false
	}
	if ct := r.Header.Get("Content-Type"); ct != "application/octet-stream" {
		failJSON(w, http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE", "audio must be application/octet-stream")
		return nil, 0, false
	}
	if f := r.Header.Get("X-ASR-Format"); f != asrFormatPCM16kMono {
		failJSON(w, http.StatusUnsupportedMediaType, "UNSUPPORTED_AUDIO_FORMAT",
			fmt.Sprintf("audio format must be %q", asrFormatPCM16kMono))
		return nil, 0, false
	}

	maxReq := int64(512 * 1024)
	service := s.deps.ASR
	if service != nil {
		if (!s.adminAuthorized(r) && !service.AllowsDevice(r.Header.Get("X-Device-ID"))) ||
			!service.AllowsProfile(r.Header.Get("X-ASR-Profile")) {
			failJSON(w, http.StatusForbidden, "ASR_POLICY_FORBIDDEN", "device or profile is not authorized for ASR")
			return nil, 0, false
		}
		maxReq = int64(service.MaxPCMBytes())
	}
	return service, maxReq, true
}

func asrErrorDetails(err error, maxReq int64) (status int, code, message string, canceled bool) {
	var mbe *http.MaxBytesError
	switch {
	case errors.As(err, &mbe):
		return http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", fmt.Sprintf("audio exceeds the %d byte limit", maxReq), false
	case errors.Is(err, speech.ErrInvalidAudio):
		return http.StatusBadRequest, "ASR_INVALID_AUDIO", "invalid PCM16 audio", false
	case errors.Is(err, speech.ErrBusy):
		return http.StatusTooManyRequests, "ASR_BUSY", "too many ASR requests", false
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "ASR_TIMEOUT", "ASR upstream timed out", false
	case errors.Is(err, context.Canceled):
		return 0, "", "", true
	default:
		return http.StatusBadGateway, "ASR_UPSTREAM_ERROR", "ASR upstream failed", false
	}
}

func (s *Server) asrRecognize(w http.ResponseWriter, r *http.Request) {
	service, maxReq, ok := s.prepareASRRequest(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxReq)
	pcm, err := io.ReadAll(r.Body)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			failJSON(w, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE",
				fmt.Sprintf("audio exceeds the %d byte limit", maxReq))
			return
		}
		failJSON(w, http.StatusBadRequest, "BAD_REQUEST", "failed to read audio body")
		return
	}

	if service == nil {
		failJSON(w, http.StatusNotImplemented, "ASR_BACKEND_NOT_CONFIGURED", "ASR is not configured")
		return
	}
	text, err := service.Recognize(r.Context(), pcm)
	if err == nil {
		writeJSON(w, http.StatusOK, map[string]string{"text": text})
		return
	}
	status, code, msg, canceled := asrErrorDetails(err, maxReq)
	if canceled {
		return
	}
	failJSON(w, status, code, msg)
}

func (s *Server) asrRecognizeStream(w http.ResponseWriter, r *http.Request) {
	service, maxReq, ok := s.prepareASRRequest(w, r)
	if !ok {
		return
	}
	if service == nil {
		if r.ContentLength > maxReq {
			failJSON(w, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE",
				fmt.Sprintf("audio exceeds the %d byte limit", maxReq))
			return
		}
		failJSON(w, http.StatusNotImplemented, "ASR_BACKEND_NOT_CONFIGURED", "ASR is not configured")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxReq)
	rc := http.NewResponseController(w)
	_ = rc.EnableFullDuplex()

	var writeMu sync.Mutex
	var headersSent bool
	writeEvent := func(payload map[string]string) {
		raw, err := json.Marshal(payload)
		if err != nil {
			return
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		if !headersSent {
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Accel-Buffering", "no")
			w.WriteHeader(http.StatusOK)
			headersSent = true
		}
		_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_, _ = w.Write(append(raw, '\n'))
		_ = rc.Flush()
		_ = rc.SetWriteDeadline(time.Time{})
	}

	text, err := service.RecognizeStream(r.Context(), r.Body, func(partial string) {
		if partial != "" {
			writeEvent(map[string]string{"type": "partial", "text": partial})
		}
	})
	if err == nil {
		writeEvent(map[string]string{"type": "final", "text": text})
		return
	}

	status, code, msg, canceled := asrErrorDetails(err, maxReq)
	if canceled {
		return
	}
	writeMu.Lock()
	alreadyStreaming := headersSent
	writeMu.Unlock()
	if alreadyStreaming {
		writeEvent(map[string]string{"type": "error", "code": code, "error": msg})
		return
	}
	failJSON(w, status, code, msg)
}

// wrap добавляет метрики запросов, security-заголовки и Bearer-аутентификацию
// администратора. Открытые пути: health, version, capabilities, ws (аутентификация в протоколе),
// а также веб-панель /panel/.
func (s *Server) wrap(next http.Handler) http.Handler {
	open := map[string]bool{
		"/api/v1/health":       true,
		"/api/v1/version":      true,
		"/api/v1/capabilities": true,
		"/api/v1/ws":           true,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, code: 200}
		defer func() {
			s.deps.Met.Counter(
				fmt.Sprintf("openquasar_http_requests_total{code=\"%d\"}", sw.code),
				"HTTP requests by status code", 1)
			if strings.HasPrefix(r.URL.Path, "/api/") {
				s.deps.Met.Observe("openquasar_http_request_seconds", "HTTP request duration", time.Since(start).Seconds())
			}
		}()
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")

		isPanel := strings.HasPrefix(r.URL.Path, "/panel")
		if !strings.HasPrefix(r.URL.Path, "/api/") && !isPanel {
			http.NotFound(sw, r)
			return
		}
		if open[r.URL.Path] || isPanel {
			next.ServeHTTP(sw, r)
			return
		}

		clientIP := ExtractIP(r.RemoteAddr)
		if s.authLimiter.IsBlocked("ip:" + clientIP) {
			w.Header().Set("Retry-After", "60")
			writeJSON(sw, 429, map[string]string{"error": "too many authentication attempts, rate limited"})
			return
		}

		// Маршруты, разрешённые для устройства (Station Lite) или администратора
		if s.isDeviceAllowedPath(r) {
			if s.adminAuthorized(r) || s.deviceAuthorized(r) {
				s.authLimiter.RecordSuccess("ip:" + clientIP)
				next.ServeHTTP(sw, r)
				return
			}
			s.authLimiter.RecordFailure("ip:" + clientIP)
			time.Sleep(50 * time.Millisecond)
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeJSON(sw, 401, map[string]string{"error": "invalid admin key or device credentials"})
			return
		}

		// Остальные маршруты доступны только администратору
		if !s.adminAuthorized(r) {
			s.authLimiter.RecordFailure("ip:" + clientIP)
			time.Sleep(50 * time.Millisecond)
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeJSON(sw, 401, map[string]string{"error": "authentication required"})
			return
		}
		s.authLimiter.RecordSuccess("ip:" + clientIP)
		next.ServeHTTP(sw, r)
	})
}

func (s *Server) adminAuthorized(r *http.Request) bool {
	h := r.Header.Get("Authorization")
	const p = "Bearer "
	if !strings.HasPrefix(h, p) {
		return false
	}
	tok := strings.TrimSpace(h[len(p):])
	if tok == "" {
		return false
	}
	a := []byte(tok)
	for _, rawKey := range strings.Split(s.deps.Cfg.Auth.AdminKey, ",") {
		key := strings.TrimSpace(rawKey)
		if key == "" {
			continue
		}
		b := []byte(key)
		if len(a) == len(b) && subtle.ConstantTimeCompare(a, b) == 1 {
			return true
		}
	}
	return false
}

func (s *Server) adminShutdown(w http.ResponseWriter, r *http.Request) {
	if !s.adminAuthorized(r) {
		failJSON(w, http.StatusUnauthorized, wire.ErrUnauthorized, "unauthorized")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "shutting_down",
		"message": "graceful shutdown initiated",
		"time":    time.Now().UTC(),
	})
	if s.deps.ShutdownFn != nil {
		go func() {
			time.Sleep(100 * time.Millisecond)
			s.deps.ShutdownFn()
		}()
	}
}

func (s *Server) adminBackup(w http.ResponseWriter, r *http.Request) {
	if !s.adminAuthorized(r) {
		failJSON(w, http.StatusUnauthorized, wire.ErrUnauthorized, "unauthorized")
		return
	}
	var req struct {
		TargetPath string `json:"target_path"`
	}
	if r.Header.Get("Content-Type") == "application/json" {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	targetPath := strings.TrimSpace(req.TargetPath)
	if targetPath == "" {
		targetPath = r.URL.Query().Get("target_path")
	}
	if targetPath == "" {
		timestamp := time.Now().Format("20060102_150405")
		targetPath = filepath.Join("deployments", "backup", fmt.Sprintf("openquasar_snapshot_%s.db", timestamp))
	}
	if s.deps.Store == nil {
		failJSON(w, http.StatusInternalServerError, "store_unavailable", "database store is nil")
		return
	}
	if err := s.deps.Store.Backup(targetPath); err != nil {
		failJSON(w, http.StatusInternalServerError, "backup_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "ok",
		"backup_file": targetPath,
		"time":        time.Now().UTC(),
	})
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(c int) { w.code = c; w.ResponseWriter.WriteHeader(c) }
func (w *statusWriter) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = 200
	}
	return w.ResponseWriter.Write(b)
}
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// Hijack пробрасывается обязательно: WebSocket upgrade требует http.Hijacker.
func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("api: underlying writer does not support hijack")
	}
	return h.Hijack()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.Encode(v)
}

func failJSON(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": msg, "code": code})
}

func (s *Server) decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, s.maxBody())
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		failJSON(w, 400, wire.ErrInvalidMessage, "invalid JSON body")
		return false
	}
	if dec.Decode(new(json.RawMessage)) != io.EOF {
		failJSON(w, 400, wire.ErrInvalidMessage, "exactly one JSON document required")
		return false
	}
	return true
}

func (s *Server) maxBody() int64 {
	if s.deps.Cfg.Limits.MaxBodyBytes <= 0 {
		return 16 << 10
	}
	return s.deps.Cfg.Limits.MaxBodyBytes
}

// --- REST handlers ---

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{
		"status": "ok", "devices_online": s.deps.Reg.OnlineCount(), "time": time.Now().UTC(),
	})
}

func (s *Server) version(w http.ResponseWriter, r *http.Request) {
	v := s.deps.Version
	if v == "" {
		v = s.deps.Cfg.ServerVersion
	}
	writeJSON(w, 200, map[string]any{
		"version": v, "protocol": "openquasar.v1", "protocol_version": wire.ProtocolVersion,
	})
}

func (s *Server) listDevices(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.deps.Reg.List())
}

func (s *Server) getDevice(w http.ResponseWriter, r *http.Request) {
	d, err := s.deps.Reg.Get(r.PathValue("id"))
	if err != nil {
		failJSON(w, 404, wire.ErrUnknownDevice, "device not found")
		return
	}
	writeJSON(w, 200, d)
}

func (s *Server) getDeviceState(w http.ResponseWriter, r *http.Request) {
	d, err := s.deps.Reg.Get(r.PathValue("id"))
	if err != nil {
		failJSON(w, 404, wire.ErrUnknownDevice, "device not found")
		return
	}
	var st any
	if len(d.State) > 0 {
		st = json.RawMessage(d.State)
	}
	writeJSON(w, 200, map[string]any{
		"device_id": d.ID, "online": d.Online, "state": st, "updated_at": d.StateUpdated,
	})
}

func (s *Server) getDeviceCaps(w http.ResponseWriter, r *http.Request) {
	d, err := s.deps.Reg.Get(r.PathValue("id"))
	if err != nil {
		failJSON(w, 404, wire.ErrUnknownDevice, "device not found")
		return
	}
	writeJSON(w, 200, map[string]any{"device_id": d.ID, "capabilities": d.Capabilities})
}

func (s *Server) commandHistory(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.deps.Reg.Get(id); err != nil {
		failJSON(w, 404, wire.ErrUnknownDevice, "device not found")
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	rows, err := s.deps.Store.CommandHistory(id, limit)
	if err != nil {
		if s.deps.Logger != nil {
			s.deps.Logger.Printf("commandHistory store error: %v", err)
		}
		failJSON(w, 500, wire.ErrInternal, "internal server error")
		return
	}
	writeJSON(w, 200, rows)
}

// capabilityRequirement — соответствие команда → capability (для превентивной
// проверки; неизвестные серверу команды пропускаются как есть).
var capabilityRequirement = map[string]string{
	wire.CmdVolumeSet:          wire.CapAudioVolume,
	wire.CmdAudioSetMute:       wire.CapAudioMute,
	wire.CmdPlaybackPlay:       wire.CapAudioPlayback,
	wire.CmdPlaybackPause:      wire.CapAudioPlayback,
	wire.CmdPlaybackStop:       wire.CapAudioPlayback,
	wire.CmdPlaybackNext:       wire.CapAudioPlayback,
	wire.CmdPlaybackPrev:       wire.CapAudioPlayback,
	wire.CmdLEDSetRGB:          wire.CapLED,
	wire.CmdLEDSetState:        wire.CapLED,
	wire.CmdDisplaySetText:     wire.CapDisplayText,
	wire.CmdDisplayClear:       wire.CapDisplayText,
	wire.CmdTimersList:         wire.CapTimers,
	wire.CmdTimerSet:           wire.CapTimers,
	wire.CmdAlarmSet:           wire.CapTimers,
	wire.CmdTimerControl:       wire.CapTimers,
	wire.CmdMultiroomConfigure: wire.CapMultiroom,
	wire.CmdMultiroomStatus:    wire.CapMultiroom,
	wire.CmdMultiroomStop:      wire.CapMultiroom,
	wire.CmdDeviceGetState:     wire.CapDeviceState,
}

func (s *Server) postCommand(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RequestID string          `json:"request_id"`
		Command   string          `json:"command"`
		Payload   json.RawMessage `json:"payload"`
	}
	if !s.decodeBody(w, r, &in) {
		return
	}
	if code, errCode, msg := s.validateCommandEnvelope(in.Command); code != 0 {
		failJSON(w, code, errCode, msg)
		return
	}
	timeout := parseCommandTimeout(r.URL.Query().Get("timeout_sec"), s.deps.Cfg.CommandTimeoutDur())
	httpCode, wireErrCode, msg, out := s.dispatchDeviceCommand(r.Context(), r.PathValue("id"), in.RequestID, in.Command, in.Payload, timeout)
	if httpCode != 200 {
		failJSON(w, httpCode, wireErrCode, msg)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) validateCommandEnvelope(command string) (int, string, string) {
	if commands.IsSettingsCommand(command) {
		return http.StatusForbidden, wire.ErrForbidden, "use the device settings API"
	}
	if strings.TrimSpace(command) == "" {
		return 400, wire.ErrInvalidMessage, "command is required"
	}
	return 0, "", ""
}

func parseCommandTimeout(raw string, def time.Duration) time.Duration {
	if raw != "" {
		if sec, err := strconv.Atoi(raw); err == nil && sec > 0 && sec <= 120 {
			return time.Duration(sec) * time.Second
		}
	}
	return def
}

func (s *Server) dispatchDeviceCommand(
	ctx context.Context,
	deviceID, reqID, command string,
	payload json.RawMessage,
	timeout time.Duration,
) (httpCode int, errCode string, errMsg string, response map[string]any) {
	d, err := s.deps.Reg.Get(deviceID)
	if err != nil {
		return 404, wire.ErrUnknownDevice, "device not found", nil
	}
	if need, known := capabilityRequirement[command]; known {
		if v, declared := d.Capabilities[need]; declared && !v {
			return 422, wire.ErrCommandUnsupported, fmt.Sprintf("device declared capability %q as false", need), nil
		}
	}
	if !d.Online {
		return 409, wire.ErrDeviceOffline, "device is offline", nil
	}
	res, err := s.deps.Router.Submit(ctx, s.deps.Reg, deviceID, reqID, command, payload, timeout)
	if err != nil {
		switch {
		case errors.Is(err, commands.ErrTimeout):
			return 504, wire.ErrCommandTimeout, "device did not answer in time", nil
		case errors.Is(err, commands.ErrOffline), errors.Is(err, registry.ErrOffline):
			return 409, wire.ErrDeviceOffline, "device went offline", nil
		case errors.Is(err, commands.ErrReserved):
			return http.StatusForbidden, wire.ErrForbidden, "reserved settings command or request ID", nil
		case errors.Is(err, commands.ErrDuplicate):
			return 409, "duplicate", "request_id already in flight", nil
		case errors.Is(err, context.Canceled):
			return 499, "client_closed", "client closed request", nil
		default:
			if s.deps.Logger != nil {
				s.deps.Logger.Printf("postCommand router error: %v", err)
			}
			return 500, wire.ErrInternal, "internal server error", nil
		}
	}
	out := map[string]any{
		"request_id": res.RequestID, "status": res.Status,
	}
	if res.Status == wire.StatusOK {
		if len(res.Result) > 0 {
			out["result"] = json.RawMessage(res.Result)
		}
		return 200, "", "", out
	}
	out["error"] = res.Error
	out["error_code"] = res.ErrCode
	return 200, "", "", out
}

func (s *Server) getEvents(w http.ResponseWriter, r *http.Request) {
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	rows, err := s.deps.Store.Events(since, limit)
	if err != nil {
		if s.deps.Logger != nil {
			s.deps.Logger.Printf("getEvents store error: %v", err)
		}
		failJSON(w, 500, wire.ErrInternal, "internal server error")
		return
	}
	if rows == nil {
		rows = []storage.EventRow{}
	}
	writeJSON(w, 200, rows)
}

func (s *Server) getMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(200)
	io.WriteString(w, s.deps.Met.Render())
}

// systemStats возвращает реальные метрики производительности сервера (runtime, goroutines, память, устройства).
func (s *Server) systemStats(w http.ResponseWriter, r *http.Request) {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	var dbSizeBytes int64 = -1
	if s.deps.Cfg.DatabasePath != "" && s.deps.Cfg.DatabasePath != ":memory:" {
		if fi, err := os.Stat(s.deps.Cfg.DatabasePath); err == nil {
			dbSizeBytes = fi.Size()
		}
	}

	aiEnabled := s.deps.AI != nil && s.deps.AI.IsEnabled()
	var defaultProf string
	if aiEnabled {
		if def, err := s.deps.AI.Profiles().GetDefault(); err == nil && def != nil {
			defaultProf = def.ID
		}
	}

	stats := map[string]any{
		"server_version":      s.deps.Version,
		"wire_version":        wire.ProtocolVersion,
		"uptime_seconds":      int64(time.Since(s.startTime).Seconds()),
		"start_time":          s.startTime.Format(time.RFC3339),
		"goroutines":          runtime.NumGoroutine(),
		"num_cpu":             runtime.NumCPU(),
		"mem_alloc_mb":        float64(m.Alloc) / (1024 * 1024),
		"mem_sys_mb":          float64(m.Sys) / (1024 * 1024),
		"heap_objects":        m.HeapObjects,
		"devices_online":      s.deps.Reg.OnlineCount(),
		"devices_total":       len(s.deps.Reg.List()),
		"ws_sessions":         s.wsCount.Load(),
		"ai_enabled":          aiEnabled,
		"ai_default_profile":  defaultProf,
		"database_path":       s.deps.Cfg.DatabasePath,
		"database_size_bytes": dbSizeBytes,
	}
	writeJSON(w, http.StatusOK, stats)
}

// serverSettings возвращает безопасный срез активной конфигурации сервера (секреты и API-ключи скрыты).
func (s *Server) serverSettings(w http.ResponseWriter, r *http.Request) {
	cfg := s.deps.Cfg
	settings := map[string]any{
		"server": map[string]any{
			"version":            s.deps.Version,
			"listen":             cfg.Listen,
			"database_path":      cfg.DatabasePath,
			"hello_timeout_sec":  cfg.HelloTimeout,
			"shutdown_grace_sec": cfg.ShutdownGrace,
			"event_history":      cfg.EventHistory,
			"compat_listen":      cfg.CompatListen,
			"compat_mode":        cfg.CompatMode,
		},
		"heartbeat": map[string]any{
			"interval_sec": cfg.Heartbeat.Interval,
			"timeout_sec":  cfg.Heartbeat.Timeout,
		},
		"command": map[string]any{
			"default_timeout_sec": cfg.Command.DefaultTimeout,
			"max_dedup_entries":   cfg.Command.MaxDedupSize,
		},
		"limits": cfg.Limits,
		"auth": map[string]any{
			"open_registration":       cfg.Auth.OpenRegistration,
			"preissued_devices_count": len(cfg.Auth.Devices),
		},
		"ai": map[string]any{
			"enabled":         cfg.AI.Enabled,
			"default_profile": cfg.AI.DefaultProfile,
			"providers_count": len(cfg.AI.Providers),
			"profiles_count":  len(cfg.AI.Profiles),
		},
		"plugins": map[string]any{
			"sandbox": "isolated_disabled",
		},
		"wire": map[string]any{
			"protocol": "openquasar.v1",
			"version":  wire.ProtocolVersion,
		},
		"smarthome": map[string]any{
			"enabled":                    cfg.SmartHome.Enabled,
			"provider":                   cfg.SmartHome.Provider,
			"allow_security_devices":     cfg.SmartHome.AllowSecurityDevices,
			"allowed_domains":            cfg.SmartHome.AllowedDomains,
			"allowed_entities_count":     len(cfg.SmartHome.AllowedEntities),
			"device_permissions_count":   len(cfg.SmartHome.DevicePermissions),
			"device_requests_per_minute": cfg.SmartHome.DeviceRequestLimit(),
		},
	}
	writeJSON(w, http.StatusOK, settings)
}

// --- WebSocket ---

// ws обслуживает /api/v1/ws. Роль определяется первым сообщением:
// device.hello → сессия устройства; observe.hello (с admin-токеном) → лента
// событий для мониторинга.
func (s *Server) ws(w http.ResponseWriter, r *http.Request) {
	if int(s.wsCount.Load()) >= s.deps.Cfg.Limits.MaxWSSessions {
		failJSON(w, 503, wire.ErrServerClosing, "ws session limit reached")
		return
	}
	conn, err := session.Upgrade(w, r)
	if err != nil {
		return
	}
	s.wsCount.Add(1)
	defer s.wsCount.Add(-1)

	conn.SetReadLimit(wire.MaxMessageSize + 1024)
	conn.SetReadDeadline(time.Now().Add(s.deps.Cfg.HelloTimeoutDur()))
	mt, data, err := conn.ReadMessage()
	if err != nil {
		conn.Close()
		return
	}
	env, err := decodeFrame(mt, data)
	if err != nil {
		conn.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(session.CloseInvalidMessages, err.Error()),
			time.Now().Add(time.Second))
		conn.Close()
		return
	}
	switch env.Type {
	case wire.TypeDeviceHello:
		session.Handle(conn, env, s.deps.Cfg, s.deps.Reg, s.deps.Router, s.deps.Met, s.deps.Logger, r.RemoteAddr, s.authLimiter, settingsTrustedConnection(r))
	case wire.TypeObserveHello:
		clientIP := ExtractIP(r.RemoteAddr)
		if s.authLimiter.IsBlocked("ip:" + clientIP) {
			conn.WriteControl(websocket.CloseMessage,
				websocket.FormatCloseMessage(session.CloseUnauthorized, "rate limited"),
				time.Now().Add(time.Second))
			conn.Close()
			return
		}

		origin := r.Header.Get("Origin")
		if !s.isOriginAllowed(origin, r.Host) {
			s.authLimiter.RecordFailure("ip:" + clientIP)
			conn.WriteControl(websocket.CloseMessage,
				websocket.FormatCloseMessage(session.CloseUnauthorized, "origin not allowed"),
				time.Now().Add(time.Second))
			conn.Close()
			return
		}

		if env.Auth.Token == "" {
			// Токен администратора можно передать и в Authorization до апгрейда.
			if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
				env.Auth.Token = strings.TrimPrefix(h, "Bearer ")
			}
		}
		a := []byte(env.Auth.Token)
		b := []byte(s.deps.Cfg.Auth.AdminKey)
		if len(a) != len(b) || subtle.ConstantTimeCompare(a, b) != 1 {
			s.authLimiter.RecordFailure("ip:" + clientIP)
			time.Sleep(50 * time.Millisecond)
			conn.WriteControl(websocket.CloseMessage,
				websocket.FormatCloseMessage(session.CloseUnauthorized, "observer auth failed"),
				time.Now().Add(time.Second))
			conn.Close()
			return
		}
		s.authLimiter.RecordSuccess("ip:" + clientIP)
		sinceVal := env.Since
		if sinceVal <= 0 {
			if qSince, err := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64); err == nil && qSince > 0 {
				sinceVal = qSince
			}
		}
		s.observe(conn, sinceVal)
	default:
		conn.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(session.CloseInvalidMessages,
				"first message must be device.hello or observe.hello"),
			time.Now().Add(time.Second))
		conn.Close()
	}
}

func decodeFrame(mt int, data []byte) (*wire.Envelope, error) {
	if mt != websocket.TextMessage {
		return nil, errors.New("text frames only")
	}
	return wire.Decode(data)
}

// observe — согласованная лента событий Observer WebSocket (OQ-A07):
// подписка до снимка исключает гонку потери живых событий;
// последовательность: snapshot -> replay пропущенных событий -> live stream с дедупликацией по sequence.
func (s *Server) observe(conn *websocket.Conn, sinceReq int64) {
	defer conn.Close()

	// 1. Подписываемся на события шины ДО снимка, чтобы ни одно событие не потерялось в зазоре
	ch, unsub := s.deps.Bus.Subscribe()
	defer unsub()

	// 2. Фиксируем верхнюю границу sequence на момент формирования снимка
	snapSeq := s.deps.Bus.LatestSeq()
	lastSentSeq := sinceReq

	if sinceReq <= 0 {
		// Новое подключение: отправляем полный snapshot устройств с текущим sequence
		if err := writeWS(conn, &wire.Envelope{
			Type:     wire.TypeSnapshotMessage,
			Sequence: snapSeq,
			Devices:  s.deviceInfos(),
		}); err != nil {
			return
		}
		lastSentSeq = snapSeq
	} else {
		// Replay запрос: клиент передал cursor/since.
		// Извлекаем историю из Bus (память)
		history := s.deps.Bus.History(sinceReq)
		if len(history) == 0 && sinceReq < snapSeq && s.deps.Store != nil {
			// Если в памяти события уже вытеснены, читаем из SQLite
			dbEvents, err := s.deps.Store.Events(sinceReq, int(snapSeq-sinceReq)+10)
			if err != nil || len(dbEvents) == 0 {
				// Разрыв истории невозможно восполнить — отправляем snapshot для resync
				if err := writeWS(conn, &wire.Envelope{
					Type:     wire.TypeSnapshotMessage,
					Sequence: snapSeq,
					Devices:  s.deviceInfos(),
				}); err != nil {
					return
				}
				lastSentSeq = snapSeq
			} else {
				for _, dbe := range dbEvents {
					if dbe.Seq <= snapSeq {
						history = append(history, bus.Event{
							Seq: dbe.Seq, Time: dbe.Time, Type: dbe.Type, DeviceID: dbe.DeviceID, Data: dbe.Data,
						})
					}
				}
			}
		}

		// Доливаем пропущенные события до границы snapSeq
		for _, e := range history {
			if e.Seq <= lastSentSeq {
				continue
			}
			if e.Seq > snapSeq {
				break
			}
			if err := writeWS(conn, &wire.Envelope{
				Type:      wire.TypeEventMessage,
				Sequence:  e.Seq,
				EventType: e.Type,
				EventData: mustJSON(e),
			}); err != nil {
				return
			}
			lastSentSeq = e.Seq
		}
	}

	conn.SetReadLimit(512)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case ev, ok := <-ch:
			if !ok {
				conn.WriteControl(websocket.CloseMessage,
					websocket.FormatCloseMessage(1013, "resync required"),
					time.Now().Add(time.Second))
				return
			}
			// Дедупликация: не отправляем повторно события, уже переданные через snapshot или replay
			if ev.Seq <= lastSentSeq {
				continue
			}
			if err := writeWS(conn, &wire.Envelope{
				Type:      wire.TypeEventMessage,
				Sequence:  ev.Seq,
				EventType: ev.Type,
				EventData: mustJSON(ev),
			}); err != nil {
				return
			}
			lastSentSeq = ev.Seq
		case <-ticker.C:
			conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) != nil {
				return
			}
		}
	}
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func writeWS(conn *websocket.Conn, env *wire.Envelope) error {
	b, err := env.Encode()
	if err != nil {
		return err
	}
	conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return conn.WriteMessage(websocket.TextMessage, b)
}

func (s *Server) deviceInfos() []wire.DeviceInfo {
	out := []wire.DeviceInfo{}
	for _, d := range s.deps.Reg.List() {
		out = append(out, wire.DeviceInfo{
			ID: d.ID, Name: d.Name, Model: d.Model, Platform: d.Platform,
			Firmware: d.Firmware, Caps: d.Capabilities,
		})
	}
	return out
}

func (s *Server) isOriginAllowed(originHeader, host string) bool {
	if originHeader == "" {
		return true // Не-браузерные клиенты (CLI, curl, скрипты) не передают Origin
	}
	u, err := url.Parse(originHeader)
	if err != nil {
		return false
	}
	originHost := u.Host
	if strings.EqualFold(originHost, host) {
		return true
	}
	if isLoopbackHost(originHost) && isLoopbackHost(host) {
		return true
	}
	for _, allowed := range s.deps.Cfg.AllowedOrigins {
		if strings.EqualFold(originHeader, allowed) || strings.EqualFold(originHost, allowed) {
			return true
		}
	}
	return false
}

func isLoopbackHost(addr string) bool {
	h, _, err := net.SplitHostPort(addr)
	if err != nil {
		h = addr
	}
	if h == "localhost" || h == "127.0.0.1" || h == "::1" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
