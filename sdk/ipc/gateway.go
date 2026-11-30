package ipc

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/input"

	"openquasar/sdk/plugin"
)

// GatewayConfig задает параметры запуска локального шлюза.
type GatewayConfig struct {
	ListenAddr    string // по умолчанию "127.0.0.1:9850"
	AllowExternal bool   // разрешение на bind вне loopback (OQ-A18)
	AuthToken     string // токен авторизации (обязателен при AllowExternal)
	Logger        *log.Logger
	// Hub — fan-out хаб ввода YASS. Единственный корректный источник событий
	// кнопок: сырой канал hal.Input().Events() принадлежит хабу, читать его
	// напрямую нельзя. nil — SSE-эндпоинт ввода недоступен.
	Hub      *input.Hub
	Settings SettingsService
}

type sseEventMsg struct {
	Seq   int64          `json:"sequence"`
	Event hal.InputEvent `json:"event"`
}

type sseSubscriber struct {
	ch      chan sseEventMsg
	dropped atomic.Int64
}

// Gateway предоставляет локальный HTTP REST и Server-Sent Events (SSE) интерфейс
// для управления Станцией из внешних скриптов (Python, Bash/curl, Node.js, Rust).
// Аппаратные операции делегируются hal.StationHAL из YASS.
type Gateway struct {
	cfg       GatewayConfig
	hal       hal.StationHAL
	pluginMgr *plugin.Manager
	server    *http.Server
	listener  net.Listener
	lg        *log.Logger
	mu        sync.RWMutex
	sseSubs   map[*sseSubscriber]struct{}
	sseSeq    atomic.Int64
	inputSub  *input.Subscription
	closed    bool
}

// isLoopbackAddr возвращает true, только если адрес привязан исключительно к loopback interface (OQ-A18).
func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	if host == "" || host == "0.0.0.0" || host == "::" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// NewGateway создает экземпляр локального шлюза.
func NewGateway(cfg GatewayConfig, h hal.StationHAL, pm *plugin.Manager) *Gateway {
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "127.0.0.1:9850"
	}
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}

	gw := &Gateway{
		cfg:       cfg,
		hal:       h,
		pluginMgr: pm,
		lg:        cfg.Logger,
		sseSubs:   make(map[*sseSubscriber]struct{}),
	}

	mux := http.NewServeMux()
	// Read-only эндпоинты
	mux.HandleFunc("/api/v1/system/info", gw.wrap(gw.handleSystemInfo, false))
	mux.HandleFunc("/api/v1/system/stats", gw.wrap(gw.handleSystemStats, false))
	mux.HandleFunc("/api/v1/plugins", gw.wrap(gw.handlePlugins, false))
	mux.HandleFunc("/api/v1/settings", gw.handleSettings)
	mux.HandleFunc("/api/v1/input/events", gw.wrap(gw.handleInputEventsSSE, false))

	// Эндпоинты с раздельными методами чтения и модификации (GET vs POST)
	mux.HandleFunc("/api/v1/audio/volume", gw.handleAudioVolumeRouted)

	// Mutating эндпоинты (POST)
	mux.HandleFunc("/api/v1/audio/chime", gw.wrap(gw.handleAudioChime, true))
	mux.HandleFunc("/api/v1/led/color", gw.wrap(gw.handleLEDColor, true))
	mux.HandleFunc("/api/v1/led/state", gw.wrap(gw.handleLEDState, true))
	mux.HandleFunc("/api/v1/led/pattern", gw.wrap(gw.handleLEDPattern, true))
	mux.HandleFunc("/api/v1/display/text", gw.wrap(gw.handleDisplayText, true))
	mux.HandleFunc("/api/v1/command", gw.wrap(gw.handleCustomCommand, true))

	gw.server = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      0, // 0 для долгоживущих SSE-подключений
		IdleTimeout:       60 * time.Second,
	}

	return gw
}

// wrap применяет политики безопасности (OQ-A18):
// - Лимит тела запроса http.MaxBytesReader(64KB) для мутирующих вызовов
// - Проверка Origin/CSRF: запрет cross-site для мутирующих запросов
// - Аутентификация токена (если AuthToken задан)
func (g *Gateway) wrap(next http.HandlerFunc, isMutating bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if g.cfg.AuthToken == "" && !isLoopbackAddr(r.Host) {
			writeError(w, http.StatusForbidden, "loopback Host required")
			return
		}
		if isMutating {
			r.Body = http.MaxBytesReader(w, r.Body, 64*1024)

			// Защита от CSRF
			if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
				writeError(w, http.StatusForbidden, "cross-site request forbidden")
				return
			}
			origin := r.Header.Get("Origin")
			if origin != "" {
				host := r.Host
				allowed := origin == "http://"+host || origin == "https://"+host ||
					strings.HasPrefix(origin, "http://127.0.0.1:") || strings.HasPrefix(origin, "http://localhost:")
				if !allowed {
					writeError(w, http.StatusForbidden, "invalid origin")
					return
				}
			}
		}

		if g.cfg.AuthToken != "" {
			tok := ""
			auth := r.Header.Get("Authorization")
			if strings.HasPrefix(auth, "Bearer ") {
				tok = strings.TrimPrefix(auth, "Bearer ")
			} else {
				tok = r.URL.Query().Get("token")
			}
			if subtle.ConstantTimeCompare([]byte(tok), []byte(g.cfg.AuthToken)) != 1 {
				writeError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
		}

		next(w, r)
	}
}

// Start запускает слушатель HTTP/SSE шлюза и фоновый fanout событий ввода.
func (g *Gateway) Start() error {
	// Проверка безопасного сетевого бинда (OQ-A18)
	if !isLoopbackAddr(g.cfg.ListenAddr) {
		if !g.cfg.AllowExternal || g.cfg.AuthToken == "" {
			return fmt.Errorf("sdk ipc: listening beyond loopback (%s) requires AllowExternal: true and non-empty AuthToken", g.cfg.ListenAddr)
		}
	}

	l, err := net.Listen("tcp", g.cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("sdk ipc listen %s: %w", g.cfg.ListenAddr, err)
	}
	g.listener = l
	g.lg.Printf("[sdk-ipc] local gateway listening on http://%s", l.Addr())

	// Фоновый fanout событий ввода для SSE подписчиков
	go g.fanoutInputEvents()

	go func() {
		if err := g.server.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			g.lg.Printf("[sdk-ipc] server error: %v", err)
		}
	}()

	return nil
}

// Addr возвращает адрес слушателя.
func (g *Gateway) Addr() net.Addr {
	if g.listener != nil {
		return g.listener.Addr()
	}
	return nil
}

// Close останавливает шлюз, закрывает соединения и подписку на ввод.
func (g *Gateway) Close() error {
	g.mu.Lock()
	g.closed = true
	inputSub := g.inputSub
	g.inputSub = nil
	for sub := range g.sseSubs {
		close(sub.ch)
	}
	g.sseSubs = make(map[*sseSubscriber]struct{})
	g.mu.Unlock()

	if inputSub != nil {
		inputSub.Close()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return g.server.Shutdown(ctx)
}

func (g *Gateway) fanoutInputEvents() {
	if g.cfg.Hub == nil {
		g.lg.Printf("[sdk-ipc] input hub not configured; /api/v1/input/events disabled")
		return
	}
	sub, err := g.cfg.Hub.Subscribe(context.Background())
	if err != nil {
		g.lg.Printf("[sdk-ipc] input subscribe: %v", err)
		return
	}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		sub.Close()
		return
	}
	g.inputSub = sub
	g.mu.Unlock()

	defer func() {
		g.mu.Lock()
		g.inputSub = nil
		g.mu.Unlock()
	}()

	for ev := range sub.Events {
		seq := g.sseSeq.Add(1)
		msg := sseEventMsg{Seq: seq, Event: ev}

		g.mu.RLock()
		if g.closed {
			g.mu.RUnlock()
			return
		}
		for sub := range g.sseSubs {
			select {
			case sub.ch <- msg:
			default:
				// OQ-A33: индикация потерянных событий медленным подписчикам
				sub.dropped.Add(1)
			}
		}
		g.mu.RUnlock()
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeHALError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, hal.ErrUnsupported):
		writeError(w, http.StatusNotImplemented, err.Error())
	case errors.Is(err, hal.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

func (g *Gateway) handleSystemInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, g.hal.System().Info())
}

func (g *Gateway) handleSystemStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	stats, err := g.hal.System().Stats()
	if err != nil {
		writeHALError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

// handleAudioVolumeRouted разделяет проверку безопасности для GET (read-only) и POST (mutating).
func (g *Gateway) handleAudioVolumeRouted(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		g.wrap(g.handleAudioVolumeGet, false)(w, r)
	case http.MethodPost:
		g.wrap(g.handleAudioVolumePost, true)(w, r)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (g *Gateway) handleAudioVolumeGet(w http.ResponseWriter, r *http.Request) {
	vol, err := g.hal.Audio().Volume()
	if err != nil {
		writeHALError(w, err)
		return
	}
	res := map[string]any{"volume": vol}
	if muted, muteErr := g.hal.Audio().IsMuted(); muteErr == nil {
		res["muted"] = muted
		res["mute_supported"] = true
	} else {
		res["mute_supported"] = !errors.Is(muteErr, hal.ErrUnsupported)
	}
	writeJSON(w, http.StatusOK, res)
}

func (g *Gateway) handleAudioVolumePost(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Volume *int  `json:"volume"`
		Muted  *bool `json:"muted"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if req.Volume != nil {
		if *req.Volume < 0 || *req.Volume > 100 {
			writeError(w, http.StatusBadRequest, "volume must be 0..100")
			return
		}
		if err := g.hal.Audio().SetVolume(*req.Volume); err != nil {
			writeHALError(w, err)
			return
		}
	}
	if req.Muted != nil {
		if err := g.hal.Audio().SetMuted(*req.Muted); err != nil {
			writeHALError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (g *Gateway) handleAudioChime(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Chime string `json:"chime"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}
	if err := g.hal.Audio().PlayChime(r.Context(), req.Chime); err != nil {
		writeHALError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (g *Gateway) handleLEDColor(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		R uint8 `json:"r"`
		G uint8 `json:"g"`
		B uint8 `json:"b"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if err := g.hal.LED().SetRGB(req.R, req.G, req.B); err != nil {
		writeHALError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (g *Gateway) handleLEDState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		State string `json:"state"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.State == "" {
		writeError(w, http.StatusBadRequest, "missing state field")
		return
	}
	if err := g.hal.LED().SetState(req.State); err != nil {
		writeHALError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (g *Gateway) handleLEDPattern(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Name string `json:"name"`
		Data string `json:"data"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if req.Data != "" {
		if err := g.hal.LED().PlayPatternData(context.Background(), req.Data); err != nil {
			writeHALError(w, err)
			return
		}
	} else if req.Name != "" {
		if err := g.hal.LED().PlayPattern(req.Name); err != nil {
			writeHALError(w, err)
			return
		}
	} else {
		if err := g.hal.LED().Stop(); err != nil && !errors.Is(err, hal.ErrUnsupported) {
			writeHALError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (g *Gateway) handleDisplayText(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}
	if err := g.hal.Display().SetText(req.Text); err != nil {
		writeHALError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleInputEventsSSE реализует надежный SSE-канал с sequence IDs, keepalive и индикацией потерь (OQ-A33).
func (g *Gateway) handleInputEventsSSE(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if _, ok := w.(http.Flusher); !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	sub := &sseSubscriber{ch: make(chan sseEventMsg, 32)}
	g.mu.Lock()
	if g.closed || len(g.sseSubs) >= 32 {
		g.mu.Unlock()
		writeError(w, http.StatusServiceUnavailable, "input event stream unavailable")
		return
	}
	g.sseSubs[sub] = struct{}{}
	currentSeq := g.sseSeq.Load()
	g.mu.Unlock()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	response := http.NewResponseController(w)
	write := func(frame string) bool {
		if err := response.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil {
			return false
		}
		_, err := fmt.Fprint(w, frame)
		return err == nil && response.Flush() == nil
	}

	defer func() {
		g.mu.Lock()
		delete(g.sseSubs, sub)
		g.mu.Unlock()
	}()

	// Стартовое событие с текущим sequence
	if !write(fmt.Sprintf("event: connected\nid: %d\ndata: {\"status\":\"ok\",\"sequence\":%d}\n\n", currentSeq, currentSeq)) {
		return
	}

	keepaliveTicker := time.NewTicker(15 * time.Second)
	defer keepaliveTicker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case msg, open := <-sub.ch:
			if !open {
				return
			}
			// Уведомление о пропущенных событиях при переполнении буфера (OQ-A33)
			if dropped := sub.dropped.Swap(0); dropped > 0 {
				if !write(fmt.Sprintf("event: warning\nid: %d\ndata: {\"warning\":\"events_dropped\",\"dropped_count\":%d,\"seq\":%d}\n\n", msg.Seq, dropped, msg.Seq)) {
					return
				}
			}
			b, _ := json.Marshal(msg.Event)
			if !write(fmt.Sprintf("event: input\nid: %d\ndata: %s\n\n", msg.Seq, b)) {
				return
			}
		case <-keepaliveTicker.C:
			// Периодический ping/keepalive для поддержания соединения через прокси и NAT
			if !write(": keepalive\n\n") {
				return
			}
		}
	}
}

func (g *Gateway) handlePlugins(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	reply := struct {
		Plugins  []plugin.PluginInfo `json:"plugins"`
		Commands []string            `json:"commands"`
	}{Plugins: []plugin.PluginInfo{}, Commands: []string{}}
	if g.pluginMgr != nil {
		reply.Plugins = g.pluginMgr.ListPlugins()
		reply.Commands = g.pluginMgr.Commands()
	}
	writeJSON(w, http.StatusOK, reply)
}

func (g *Gateway) handleCustomCommand(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if g.pluginMgr == nil {
		writeError(w, http.StatusNotImplemented, "plugin manager not configured")
		return
	}
	var req struct {
		Command string          `json:"command"`
		Params  json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Command == "" {
		writeError(w, http.StatusBadRequest, "invalid command request")
		return
	}
	res, handled, err := g.pluginMgr.HandleCommand(r.Context(), req.Command, req.Params)
	if !handled {
		writeError(w, http.StatusNotFound, "unknown command: "+req.Command)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(res)
}
