package wakeword

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"openquasar/client/adapters"
)

// Config — параметры сервиса своих слов активации.
type Config struct {
	Enabled       bool   `yaml:"enabled"`
	UIAddr        string `yaml:"ui_addr"`        // web-панель записи (default 127.0.0.1:8780)
	AllowExternal bool   `yaml:"allow_external"` // разрешить bind вне loopback
	AuthToken     string `yaml:"auth_token"`     // токен авторизации (обязателен при allow_external)
	StoreDir      string `yaml:"store_dir"`      // /data/openquasar/wakeword
	OnHitURL      string `yaml:"on_hit_url"`     // webhook POST {word,score,at}
}

// Service — сборка всего: хранилище, запись сэмплов, детектор, web-панель.
type Service struct {
	cfg    Config
	store  *Store
	enroll *Enroll
	det    *Detector
	server *http.Server
	lg     *log.Logger

	onHitMu sync.Mutex
	onHit   func(word string, score float32)

	// Защита от параллельной записи сэмплов через web-панель
	recMu     sync.Mutex
	recording bool
}

// isLoopbackAddr возвращает true, только если адрес привязан исключительно к loopback interface (OQ-A03, OQ-A05).
func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	if host == "" || host == "0.0.0.0" || host == "::" || host == "[::]" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// NewService собирает сервис из конфига и аудио-адаптера (запись дублей
// идет через тот же ALSA-захват, что и детекция).
func NewService(cfg Config, stream adapters.AudioStreamAdapter, lg *log.Logger) *Service {
	if lg == nil {
		lg = log.Default()
	}
	if cfg.UIAddr == "" {
		cfg.UIAddr = "127.0.0.1:8780"
	}
	store := NewStore(cfg.StoreDir)
	params := DefaultFeatureParams()
	return &Service{
		cfg:    cfg,
		store:  store,
		enroll: NewEnroll(stream, store, params),
		det:    NewDetector(params, 2.0),
		lg:     lg,
	}
}

// AttachAudioSource подключает общий источник аудио (например, SpotterEngine.SubscribeAudio)
// для записи обучающих дублей, предотвращая повторное открытие ALSA hw:0,1 и ошибку EBUSY.
func (s *Service) AttachAudioSource(src func() (<-chan []byte, func())) {
	s.recMu.Lock()
	defer s.recMu.Unlock()
	if s.enroll != nil {
		s.enroll.SetAudioSource(src)
	}
}

// RecordTake выполняет запись обучающего дубля слова заданной длительности.
func (s *Service) RecordTake(ctx context.Context, word string, seconds int) (string, error) {
	s.recMu.Lock()
	defer s.recMu.Unlock()
	if s.enroll == nil {
		return "", fmt.Errorf("wakeword: enroll not initialized")
	}
	return s.enroll.RecordTake(ctx, word, seconds)
}

// OnHit регистрирует обработчик срабатывания (вызывается из builder).
func (s *Service) OnHit(fn func(word string, score float32)) {
	s.onHitMu.Lock()
	s.onHit = fn
	s.onHitMu.Unlock()
}

// Feed подает чанк аудио (10 мс PCM16 LE) в детектор — вызывается из
// SpotterEngine.ProcessChunk для каждого чанка захвата.
func (s *Service) Feed(chunkBytes []byte) {
	if hit := s.det.Feed(chunkBytes); hit != nil {
		s.lg.Printf("[wakeword] HIT: %q (score=%.2f)", hit.Word, hit.Score)
		s.onHitMu.Lock()
		fn := s.onHit
		url := s.cfg.OnHitURL
		s.onHitMu.Unlock()
		if fn != nil {
			go fn(hit.Word, hit.Score)
		}
		if url != "" {
			go postWebhook(url, hit)
		}
	}
}

// Reset discards incomplete matches across capture, mute and session boundaries.
func (s *Service) Reset() { s.det.Reset() }

// Start запускает web-панель (слова подгружаются из хранилища на flash).
func (s *Service) Start(ctx context.Context) error {
	words, err := s.store.Load()
	if err != nil {
		s.lg.Printf("[wakeword] warning: load templates: %v", err)
	}
	if len(words) > 0 {
		s.det.SetWords(words)
		s.lg.Printf("[wakeword] loaded %d word(s) from %s", len(words), s.cfg.StoreDir)
	} else {
		s.lg.Printf("[wakeword] no trained words yet; open http://<station-ip>%s to add one", s.cfg.UIAddr)
	}

	if !isLoopbackAddr(s.cfg.UIAddr) {
		if !s.cfg.AllowExternal || s.cfg.AuthToken == "" {
			return fmt.Errorf("wakeword: external listen on %s requires allow_external: true and non-empty auth_token", s.cfg.UIAddr)
		}
	}

	mux := http.NewServeMux()
	s.registerHandlers(mux)
	s.server = &http.Server{
		Addr:              s.cfg.UIAddr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ln, err := net.Listen("tcp", s.cfg.UIAddr)
	if err != nil {
		return fmt.Errorf("wakeword: web listen %s: %w", s.cfg.UIAddr, err)
	}
	go func() {
		if err := s.server.Serve(ln); err != nil && err != http.ErrServerClosed {
			s.lg.Printf("[wakeword] web server: %v", err)
		}
	}()
	go func() {
		<-ctx.Done()
		_ = s.server.Close()
	}()
	s.lg.Printf("[wakeword] web panel running on %s", s.cfg.UIAddr)
	return nil
}

// Stop останавливает web-панель (идемпотентно).
func (s *Service) Stop() error {
	if s.server != nil {
		return s.server.Close()
	}
	return nil
}

// postWebhook — POST срабатывания на on_hit_url (таймаут 2 c).
func postWebhook(url string, hit *Hit) {
	client := &http.Client{Timeout: 2 * time.Second}
	body := fmt.Sprintf(`{"word":%q,"score":%.3f,"at":%d}`, hit.Word, hit.Score, time.Now().UnixMilli())
	resp, err := client.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		return
	}
	_ = resp.Body.Close()
}
