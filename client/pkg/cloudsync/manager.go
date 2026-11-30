// Package cloudsync обеспечивает фоновую синхронизацию клиента OpenQuasar
// с облачными сервисами Яндекса (quasar.yandex.net, scbh.yandex.net, clck.yandex.net).
package cloudsync

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"openquasar/compatibility/cloud"
	"openquasar/compatibility/quasarcfg"
)

// Config содержит настройки менеджера синхронизации с облаком Яндекса.
type Config struct {
	DeviceID             string        `json:"device_id"`
	Platform             string        `json:"platform"`
	Version              string        `json:"version"`
	Revision             string        `json:"revision"`
	Token                string        `json:"token"`
	UserConfigCachePath  string        `json:"user_config_cache_path"`
	OTAScriptPath        string        `json:"ota_script_path"`
	AutoUpdate           bool          `json:"auto_update"`
	ConnectivityInterval time.Duration `json:"connectivity_interval"`
	SyncInterval         time.Duration `json:"sync_interval"`
	MetricsInterval      time.Duration `json:"metrics_interval"`
	OTAInterval          time.Duration `json:"ota_interval"`
}

// DefaultConfig возвращает стандартные интервалы и пути облачной синхронизации.
// Поле Platform заполняется из HAL/идентичности конкретной модели станции.
func DefaultConfig() Config {
	return Config{
		Version:              quasarcfg.FallbackFirmwareVersion,
		Revision:             "default",
		UserConfigCachePath:  "/data/quasar/data/user_config.dat",
		AutoUpdate:           false,
		ConnectivityInterval: 60 * time.Second,
		SyncInterval:         300 * time.Second,
		MetricsInterval:      30 * time.Second,
		OTAInterval:          600 * time.Second,
	}
}

// Status содержит оперативный снимок состояния связности и синхронизации.
type Status struct {
	LastConnectivity time.Time     `json:"last_connectivity"`
	Latency          time.Duration `json:"latency"`
	PingOK           bool          `json:"ping_ok"`
	LastSync         time.Time     `json:"last_sync"`
	SyncOK           bool          `json:"sync_ok"`
	LastMetrics      time.Time     `json:"last_metrics"`
	MetricsOK        bool          `json:"metrics_ok"`
	LastOTA          time.Time     `json:"last_ota"`
	HasUpdate        bool          `json:"has_update"`
	UpdateVersion    string        `json:"update_version,omitempty"`
}

// Manager оркестрирует взаимодействие клиента OpenQuasar с сервисами Яндекса.
type Manager struct {
	cfg          Config
	client       cloud.OriginalYandex
	logger       *log.Logger
	mu           sync.RWMutex
	status       Status
	stop         context.CancelFunc
	onConfigSync func(resp *cloud.SyncInfoResponse)
	onOTAUpdate  func(resp *cloud.UpdateCheckResponse)
}

func New(cfg Config, client cloud.OriginalYandex, lg *log.Logger) *Manager {
	if cfg.ConnectivityInterval <= 0 {
		cfg.ConnectivityInterval = 60 * time.Second
	}
	if cfg.SyncInterval <= 0 {
		cfg.SyncInterval = 300 * time.Second
	}
	if cfg.MetricsInterval <= 0 {
		cfg.MetricsInterval = 30 * time.Second
	}
	if cfg.OTAInterval <= 0 {
		cfg.OTAInterval = 600 * time.Second
	}
	if lg == nil {
		lg = log.Default()
	}

	return &Manager{
		cfg:    cfg,
		client: client,
		logger: lg,
	}
}

// SetOnConfigSync регистрирует callback при успешном получении новой конфигурации.
func (m *Manager) SetOnConfigSync(fn func(resp *cloud.SyncInfoResponse)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onConfigSync = fn
}

// SetOnOTAUpdate регистрирует callback при обнаружении нового OTA-обновления.
func (m *Manager) SetOnOTAUpdate(fn func(resp *cloud.UpdateCheckResponse)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onOTAUpdate = fn
}

// Status возвращает текущий снимок состояния связности и синхронизации.
func (m *Manager) Status() Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.status
}

// Start запускает фоновые воркеры опроса и синхронизации.
func (m *Manager) Start(ctx context.Context) {
	// Собственный производный контекст: Stop() останавливает всех воркеров,
	// даже если внешний ctx не был отменен (напр. rt.Close() без сигнала).
	runCtx, cancel := context.WithCancel(ctx)
	m.mu.Lock()
	m.stop = cancel
	m.mu.Unlock()

	m.logger.Printf("[cloud-sync] starting cloud synchronization workers (platform=%s, version=%s)",
		m.cfg.Platform, m.cfg.Version)

	// Запускаем первичное выполнение синхронизации сразу в фоне
	go func() {
		_ = m.SyncOnce(runCtx)
	}()

	// 1. Connectivity & Ping Watchdog
	go m.loop(runCtx, m.cfg.ConnectivityInterval, func(c context.Context) {
		_, _ = m.CheckConnectivity(c)
	})

	// 2. Config Sync Watchdog (/get_sync_info)
	go m.loop(runCtx, m.cfg.SyncInterval, func(c context.Context) {
		_, _ = m.SyncConfig(c)
	})

	// 3. Metrics Collector (/quasar_metrics/write/batch)
	go m.loop(runCtx, m.cfg.MetricsInterval, func(c context.Context) {
		_ = m.FlushMetrics(c)
	})

	// 4. OTA Update Watcher (/check_updates)
	go m.loop(runCtx, m.cfg.OTAInterval, func(c context.Context) {
		_, _ = m.CheckOTA(c)
	})
}

// Stop останавливает все фоновые воркеры синхронизации.
func (m *Manager) Stop() {
	m.mu.Lock()
	cancel := m.stop
	m.stop = nil
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// SyncOnce выполняет однократный полный цикл взаимодействия с облачными сервисами.
func (m *Manager) SyncOnce(ctx context.Context) error {
	m.logger.Printf("[cloud-sync] executing full sync cycle...")
	var errs []string

	if _, err := m.CheckConnectivity(ctx); err != nil {
		errs = append(errs, fmt.Sprintf("connectivity: %v", err))
	}
	if _, err := m.SyncConfig(ctx); err != nil {
		errs = append(errs, fmt.Sprintf("config: %v", err))
	}
	if _, err := m.CheckOTA(ctx); err != nil {
		errs = append(errs, fmt.Sprintf("ota: %v", err))
	}
	if err := m.FlushMetrics(ctx); err != nil {
		errs = append(errs, fmt.Sprintf("metrics: %v", err))
	}

	if len(errs) > 0 {
		return fmt.Errorf("sync errors: %s", strings.Join(errs, "; "))
	}
	return nil
}

// CheckConnectivity проверяет связь с scbh.yandex.net/generate_204 и quasar.yandex.net/ping.
func (m *Manager) CheckConnectivity(ctx context.Context) (time.Duration, error) {
	latency, err204 := m.client.Generate204(ctx)
	_, errPing := m.client.Ping(ctx)

	m.mu.Lock()
	m.status.LastConnectivity = time.Now()
	m.status.Latency = latency
	m.status.PingOK = (errPing == nil)
	m.mu.Unlock()

	if err204 != nil {
		m.logger.Printf("[cloud-sync] generate_204 check failed: %v", err204)
		return latency, err204
	}
	if errPing != nil {
		m.logger.Printf("[cloud-sync] ping check failed: %v", errPing)
		return latency, errPing
	}

	return latency, nil
}

// SyncConfig запрашивает актуальные настройки из quasar.yandex.net/get_sync_info.
func (m *Manager) SyncConfig(ctx context.Context) (*cloud.SyncInfoResponse, error) {
	req := cloud.SyncInfoRequest{
		DeviceID:  m.cfg.DeviceID,
		Platform:  m.cfg.Platform,
		Version:   m.cfg.Version,
		Revision:  m.cfg.Revision,
		Locale:    "ru_RU",
		FetchNext: true,
	}

	resp, err := m.client.GetSyncInfo(ctx, req, m.cfg.Token)
	if err == nil {
		err = resp.Validate()
	}
	if err == nil && m.cfg.UserConfigCachePath != "" {
		raw := resp.RawJSON
		if len(raw) == 0 {
			raw, err = json.Marshal(resp)
		}
		if err == nil {
			err = writeCache(m.cfg.UserConfigCachePath, raw)
		}
	}
	m.mu.Lock()
	m.status.LastSync = time.Now()
	m.status.SyncOK = err == nil
	callback := m.onConfigSync
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}

	if callback != nil {
		callback(resp)
	}
	return resp, nil
}

// CheckOTA опрашивает quasar.yandex.net/check_updates о наличии новых версий прошивки.
func (m *Manager) CheckOTA(ctx context.Context) (*cloud.UpdateCheckResponse, error) {
	req := cloud.UpdateCheckRequest{
		DeviceID:        m.cfg.DeviceID,
		Platform:        m.cfg.Platform,
		Version:         m.cfg.Version,
		Revision:        m.cfg.Revision,
		Locale:          "ru_RU",
		ForceAutoUpdate: m.cfg.AutoUpdate,
		Redirects:       true,
	}

	resp, err := m.client.CheckUpdates(ctx, req)
	if err == nil {
		err = resp.Validate()
	}
	m.mu.Lock()
	m.status.LastOTA = time.Now()
	if err == nil {
		m.status.HasUpdate = resp.HasUpdate
		m.status.UpdateVersion = resp.Version
	}
	callback := m.onOTAUpdate
	autoUpdate := m.cfg.AutoUpdate
	scriptPath := m.cfg.OTAScriptPath
	m.mu.Unlock()

	if err != nil {
		m.logger.Printf("[cloud-sync] check_updates failed: %v", err)
		return nil, err
	}

	if resp.HasUpdate {
		m.logger.Printf("[cloud-sync] OTA update available: version=%s, download=%s, critical=%d",
			resp.Version, resp.DownloadURL, resp.Critical)

		if callback != nil {
			callback(resp)
		}

		if autoUpdate {
			if scriptPath == "" || !filepath.IsAbs(scriptPath) {
				return nil, fmt.Errorf("OTA requires explicit absolute script path")
			}
			allowed, err := m.client.AllowUpdate(ctx, cloud.UpdateActionRequest{DeviceID: m.cfg.DeviceID, Version: resp.Version})
			if err != nil {
				return nil, err
			}
			if !allowed {
				return nil, fmt.Errorf("OTA authorization denied")
			}
			cmd := exec.CommandContext(ctx, "/bin/sh", scriptPath)
			cmd.WaitDelay = time.Second
			if err := cmd.Run(); err != nil {
				return nil, fmt.Errorf("OTA script: %w", err)
			}
		}
	}

	return resp, nil
}

// FlushMetrics собирает системную телеметрию и отправляет её в clck.yandex.net.
func (m *Manager) FlushMetrics(ctx context.Context) error {
	batch := m.collectTelemetryBatch()
	err := m.client.SendMetrics(ctx, batch)

	m.mu.Lock()
	m.status.LastMetrics = time.Now()
	m.status.MetricsOK = (err == nil)
	m.mu.Unlock()

	if err != nil {
		m.logger.Printf("[cloud-sync] send metrics failed: %v", err)
		return err
	}
	return nil
}

func (m *Manager) loop(ctx context.Context, interval time.Duration, task func(context.Context)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			taskCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			task(taskCtx)
			cancel()
		}
	}
}

func (m *Manager) collectTelemetryBatch() []byte {
	metrics := map[string]interface{}{
		"device_id": m.cfg.DeviceID,
		"platform":  m.cfg.Platform,
		"version":   m.cfg.Version,
		"timestamp": time.Now().Unix(),
		"arch":      runtime.GOARCH,
		"os":        runtime.GOOS,
	}

	// Сбор данных из /proc на Linux
	if loadavg, err := os.ReadFile("/proc/loadavg"); err == nil {
		metrics["loadavg"] = strings.TrimSpace(string(loadavg))
	}
	if uptime, err := os.ReadFile("/proc/uptime"); err == nil {
		metrics["uptime"] = strings.TrimSpace(string(uptime))
	}

	b, _ := json.Marshal(metrics)
	return b
}

func writeCache(path string, raw []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".config-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(raw); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
