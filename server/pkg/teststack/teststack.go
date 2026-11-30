// Package teststack поднимает полный Quasar Server на случайном порту с
// in-memory SQLite. Используется e2e-тестами и примерами.
package teststack

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"openquasar/server/internal/api"
	"openquasar/server/internal/bus"
	"openquasar/server/internal/commands"
	"openquasar/server/internal/config"
	"openquasar/server/internal/metrics"
	"openquasar/server/internal/registry"
	"openquasar/server/internal/storage"
)

// Stack — запущенный серверный стек.
type Stack struct {
	HS     *httptest.Server
	Cfg    *config.Config
	Store  *storage.Store
	Bus    *bus.Bus
	Reg    *registry.Registry
	Router *commands.Router
	Met    *metrics.Registry
	API    *api.Server
}

// Options — точечная настройка стенда.
type Options struct {
	AdminKey         string
	OpenRegistration bool
	Devices          map[string]string // id → token
	DatabasePath     string            // пусто → :memory:
	HeartbeatSec     int
	CommandTimeout   time.Duration
}

// Tester — минимальный контракт *testing.T для стенда. Может быть nil
// (тогда ошибки — panic, а Cleanup игнорируется: вызывающий закрывает сам).
type Tester interface {
	Cleanup(func())
	Logf(string, ...any)
	Fatalf(string, ...any)
}

// Start поднимает стек; при t != nil закрытие регистрируется в t.Cleanup.
func Start(t Tester, opt Options) *Stack {
	var fatalf = func(format string, a ...any) {
		if t != nil {
			t.Fatalf(format, a...)
		}
		panic(fmt.Sprintf("teststack: "+format, a...))
	}
	cfg := config.Default()
	if opt.AdminKey != "" {
		cfg.Auth.AdminKey = opt.AdminKey
	}
	cfg.Auth.OpenRegistration = opt.OpenRegistration
	if opt.Devices != nil {
		cfg.Auth.Devices = opt.Devices
	}
	if opt.DatabasePath != "" {
		cfg.DatabasePath = opt.DatabasePath
	} else {
		cfg.DatabasePath = ":memory:"
	}
	if opt.HeartbeatSec > 0 {
		cfg.Heartbeat.Interval = opt.HeartbeatSec
		cfg.Heartbeat.Timeout = 3 * opt.HeartbeatSec
	}
	if opt.CommandTimeout > 0 {
		cfg.Command.DefaultTimeout = int(opt.CommandTimeout / time.Second)
		if cfg.Command.DefaultTimeout < 1 {
			cfg.Command.DefaultTimeout = 1
		}
	}
	if err := cfg.Validate(); err != nil {
		fatalf("config: %v", err)
	}
	if cfg.Auth.AdminKey == "" {
		cfg.Auth.AdminKey = "teststack-admin"
	}

	store, err := storage.Open(cfg.DatabasePath)
	if err != nil {
		fatalf("storage: %v", err)
	}
	if t != nil {
		t.Cleanup(func() { store.Close() })
	}
	met := metrics.New()
	b := bus.New(store, cfg.EventHistory)
	reg, err := registry.New(cfg, store, b, met)
	if err != nil {
		fatalf("registry: %v", err)
	}
	router := commands.New(store, b, met, cfg.Command.MaxDedupSize)
	srv := api.New(api.Deps{
		Cfg: cfg, Store: store, Bus: b, Reg: reg, Router: router, Met: met, Version: "teststack",
	})
	hs := httptest.NewServer(srv.Handler())
	if t != nil {
		t.Cleanup(hs.Close)
	}
	return &Stack{HS: hs, Cfg: cfg, Store: store, Bus: b, Reg: reg, Router: router, Met: met, API: srv}
}

// WSURL — адрес WebSocket-эндпоинта для устройств.
func (s *Stack) WSURL() string {
	return "ws" + s.HS.URL[len("http"):] + "/api/v1/ws"
}

// AdminGet — GET с admin-ключом стенда.
func (s *Stack) AdminGet(path string) (*http.Response, error) {
	req, err := http.NewRequest("GET", s.HS.URL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.Cfg.Auth.AdminKey)
	return http.DefaultClient.Do(req)
}

// AdminPostJSON — POST JSON с admin-ключом; возвращает статус и тело.
func (s *Stack) AdminPostJSON(path string, body string) (int, string, error) {
	req, err := http.NewRequest("POST", s.HS.URL+path, strings.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Authorization", "Bearer "+s.Cfg.Auth.AdminKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 1024)
	for {
		n, err := resp.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			break
		}
	}
	return resp.StatusCode, string(buf), nil
}
