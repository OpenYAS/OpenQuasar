package spotify

import (
	"context"
	"fmt"
	"log"

	"path/filepath"
	"sync"
	"sync/atomic"

	"time"

	"openquasar/client/pkg/paths"
)

// Config задает параметры запуска и интеграции Spotify Soloist.
type Config struct {
	Enabled          bool   `yaml:"enabled"`
	RuntimeDir       string `yaml:"runtime_dir"` // домашний каталог дополнения: bin/, lib64/, data/, cache/
	BinaryPath       string `yaml:"binary_path"` // явный путь к soloist (иначе <RuntimeDir>/bin/soloist или PATH)
	LoaderPath       string `yaml:"loader_path"` // явный bundled загрузчик (иначе <RuntimeDir>/lib64/ld-linux-*.so.1)
	LibDir           string `yaml:"lib_dir"`     // явный каталог bundled-библиотек (иначе <RuntimeDir>/lib64)
	DeviceName       string `yaml:"device_name"`
	APIKey           string `yaml:"api_key"`
	ClientID         string `yaml:"client_id"`
	ClientSecret     string `yaml:"client_secret"`
	SearchProxy      string `yaml:"search_proxy"`       // SNI-прокси для поиска (гео-блокировка api.spotify.com), напр. "5.175.161.40"
	ExtractDir       string `yaml:"extract_dir"`        // куда распаковывать soloist.gz (flash: page cache вместо 27МБ shmem в RAM)
	UserRefreshToken string `yaml:"user_refresh_token"` // пользовательский OAuth refresh-токен (любимые треки)
	DataDir          string `yaml:"data_dir"`           // по умолчанию <RuntimeDir>/data
	CacheDir         string `yaml:"cache_dir"`          // по умолчанию <RuntimeDir>/cache
	WSPort           int    `yaml:"ws_port"`
	CacheLimitMB     int    `yaml:"cache_limit_mb"` // лимит аудио-кэша в RAM (tmpfs), 0 = без лимита
	InitialVol       int    `yaml:"initial_volume"`
	AutoStart        bool   `yaml:"auto_start"`
	EnableZram       bool   `yaml:"enable_zram"` // включить сжатый swap zram 64МБ (защита от OOM на слабых прошивках)
}

// DefaultRuntimeDir — собственный домашний каталог дополнения Spotify.
// Дистрибутив soloist (официальная сборка или любая совместимая) достаточно
// распаковать сюда: bin/soloist и при необходимости lib64/ с bundled glibc.
const DefaultRuntimeDir = "/tmp/openquasar/spotify"

// DefaultExtractDir — каталог на постоянном носителе для распакованного
// soloist: исполняемый образ через page cache не занимает RAM.
const DefaultExtractDir = "/data/openquasar/spotify/bin"

// DefaultConfig возвращает конфигурацию по умолчанию.
func DefaultConfig() Config {
	return Config{
		Enabled:      false,
		RuntimeDir:   DefaultRuntimeDir,
		ExtractDir:   DefaultExtractDir,
		DeviceName:   "OpenQuasar (Spotify)",
		WSPort:       9090,
		CacheLimitMB: 100,
		InitialVol:   25,
		AutoStart:    true,
	}
}

// Manager управляет жизненным циклом демона Soloist и связанным WebSocket клиентом.
// Дополнение полностью автономно: собственный runtime-каталог, процесс,
// кэш и данные не пересекаются с другими компонентами и исчезают при
// перезагрузке устройства (RAM-only).
type Manager struct {
	cfg         Config
	lg          *log.Logger
	client      *Client
	resolver    *SearchResolver
	mu          sync.Mutex
	cancel      context.CancelFunc
	connectDone chan struct{}
	processDone chan struct{}
	runtime     atomic.Pointer[RuntimeStatus]
}

// RuntimeStatus contains only diagnostics safe to publish through Wire.
type RuntimeStatus struct {
	State    string `json:"state"`
	PID      int    `json:"pid,omitempty"`
	Restarts int    `json:"restarts"`
	LastExit *int   `json:"last_exit,omitempty"`
}

func (m *Manager) RuntimeStatus() RuntimeStatus {
	if status := m.runtime.Load(); status != nil {
		result := *status
		if result.LastExit != nil {
			code := *result.LastExit
			result.LastExit = &code
		}
		return result
	}
	return RuntimeStatus{State: "stopped"}
}

// NewManager создает супервизор Spotify Soloist.
func NewManager(cfg Config, lg *log.Logger) *Manager {
	if lg == nil {
		lg = log.Default()
	}
	if cfg.RuntimeDir == "" {
		cfg.RuntimeDir = DefaultRuntimeDir
	}
	if cfg.WSPort <= 0 {
		cfg.WSPort = paths.SoloistWSPort
	}
	if cfg.CacheLimitMB < 0 {
		cfg.CacheLimitMB = 0
	}
	if cfg.DataDir == "" {
		cfg.DataDir = filepath.Join(cfg.RuntimeDir, "data")
	}
	if cfg.CacheDir == "" {
		cfg.CacheDir = filepath.Join(cfg.RuntimeDir, "cache")
	}
	if cfg.ExtractDir == "" {
		cfg.ExtractDir = DefaultExtractDir
	}
	if cfg.DeviceName == "" {
		cfg.DeviceName = "OpenQuasar"
	}

	wsAddr := fmt.Sprintf("127.0.0.1:%d", cfg.WSPort)
	client := NewClient(wsAddr, lg)
	resolver := NewSearchResolver(cfg.ClientID, cfg.ClientSecret, cfg.SearchProxy)
	resolver.SetUserRefreshToken(cfg.UserRefreshToken)

	return &Manager{
		cfg:      cfg,
		lg:       lg,
		client:   client,
		resolver: resolver,
	}
}

// Client возвращает WebSocket клиент Soloist.
func (m *Manager) Client() *Client {
	return m.client
}

// Resolver возвращает резолвер поиска Spotify.
func (m *Manager) Resolver() *SearchResolver {
	return m.resolver
}

// Start запускает процесс Soloist (при AutoStart=true) и подключает WebSocket клиент.
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.cancel != nil {
		return fmt.Errorf("spotify manager is already running")
	}
	runCtx, cancel := context.WithCancel(ctx)
	m.cancel = cancel
	m.runtime.Store(&RuntimeStatus{State: "external"})

	// 1. Проверяем запуск бинарника Soloist
	if m.cfg.AutoStart {
		if bin := m.resolveBinary(); bin != "" {
			if err := m.startProcess(runCtx, bin); err != nil {
				m.runtime.Store(&RuntimeStatus{State: "blocked"})
				m.lg.Printf("[spotify] warning: failed to start soloist binary %q: %v", bin, err)
			}
		} else {
			m.runtime.Store(&RuntimeStatus{State: "missing"})
			m.lg.Printf("[spotify] soloist binary not found in %s; expecting external daemon on 127.0.0.1:%d",
				filepath.Join(m.cfg.RuntimeDir, "bin"), m.cfg.WSPort)
		}
	}

	// 2. Фоновый цикл подключения WebSocket клиента
	m.connectDone = make(chan struct{})
	go func() {
		defer close(m.connectDone)
		m.connectLoop(runCtx)
	}()

	return nil
}

// Stop останавливает процесс Soloist и закрывает WebSocket соединение.
func (m *Manager) Stop() error {
	m.mu.Lock()
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	if m.connectDone != nil {
		<-m.connectDone
		m.connectDone = nil
	}
	_ = m.client.Close()

	if m.processDone != nil {
		<-m.processDone
		m.processDone = nil
		enforceCacheLimit(m.cfg.CacheDir, m.cfg.DataDir, m.cfg.CacheLimitMB, m.lg)
	}
	m.runtime.Store(&RuntimeStatus{State: "stopped"})
	m.mu.Unlock()

	return nil
}

// errText возвращает текст ошибки для сравнения причин dial-сбоев.
func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (m *Manager) connectLoop(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	// Небольшая пауза для запуска процесса Soloist
	delay := time.NewTimer(500 * time.Millisecond)
	defer delay.Stop()
	select {
	case <-ctx.Done():
		return
	case <-delay.C:
	}

	var lastDialErr error
	for {
		if !m.client.IsConnected() {
			dialCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			err := m.client.Connect(dialCtx)
			cancel()
			if err == nil {
				m.lg.Printf("[spotify] connected to Soloist WebSocket API on 127.0.0.1:%d", m.cfg.WSPort)
				lastDialErr = nil
			} else if err.Error() != errText(lastDialErr) {
				// Пишем только при смене причины: пока Soloist не поднят,
				// одно и то же "connection refused" не спамит лог каждые 2 c.
				m.lg.Printf("[spotify] ws dial failed: %v", err)
				lastDialErr = err
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
