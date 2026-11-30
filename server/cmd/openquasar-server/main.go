// openquasar-server — Quasar Server: управление устройствами, обмен
// сообщениями и обработка команд по OpenQuasar Wire Protocol v1.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"openquasar/compatibility/cloud"
	"openquasar/server/internal/ai"
	"openquasar/server/internal/api"
	"openquasar/server/internal/bus"
	"openquasar/server/internal/commands"
	"openquasar/server/internal/config"
	"openquasar/server/internal/metrics"
	"openquasar/server/internal/plugin"
	"openquasar/server/internal/registry"
	"openquasar/server/internal/speech"
	"openquasar/server/internal/storage"
)

var buildVersion = "dev"

func main() {
	cfgPath := flag.String("config", "", "путь к YAML-конфигурации (пусто — значения по умолчанию)")
	modeFlag := flag.String("mode", "both", "режим работы сервера: native, compat, both")
	showVersion := flag.Bool("version", false, "печатать версию и выходить")
	flag.Parse()
	if *showVersion {
		os.Stdout.WriteString(buildVersion + "\n")
		return
	}

	lg := log.New(os.Stderr, "[server] ", log.LstdFlags|log.Lmicroseconds)

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		lg.Fatalf("config: %v", err)
	}
	for _, w := range cfg.Warnings {
		lg.Println(w)
	}
	if generated, err := cfg.EnsureAdminKey(); err != nil {
		lg.Fatalf("admin key: %v", err)
	} else if generated {
		// Эфемерный ключ только для loopback-режима разработки.
		lg.Printf("WARNING: admin_key not set; generated ephemeral key: %s", cfg.Auth.AdminKey)
		lg.Printf("WARNING: set auth.admin_key in config for stable access")
	}

	store, err := storage.Open(cfg.DatabasePath)
	if err != nil {
		lg.Fatalf("storage: %v", err)
	}
	defer store.Close()

	met := metrics.New()
	bus_ := bus.New(store, cfg.EventHistory)
	reg, err := registry.New(cfg, store, bus_, met)
	if err != nil {
		lg.Fatalf("registry: %v", err)
	}
	router := commands.New(store, bus_, met, cfg.Command.MaxDedupSize)

	aiGateway, pluginMgr := initAIGateway(cfg, store, lg)
	if aiGateway != nil {
		defer aiGateway.Close()
	}

	var (
		httpSrv   *http.Server
		compatSrv *http.Server
	)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	shutdownCtx, cancelShutdown := context.WithCancel(context.Background())
	defer cancelShutdown()

	startNative := *modeFlag == "native" || *modeFlag == "both"
	startCompat := *modeFlag == "compat" || *modeFlag == "both"

	if startNative {
		tts, err := speech.New(cfg.TTS)
		if err != nil {
			lg.Printf("TTS disabled: %v", err)
		}
		asr, err := speech.NewASR(cfg.ASR)
		if err != nil {
			lg.Printf("ASR disabled: %v", err)
		} else if asr != nil {
			go func(parent context.Context) {
				warmCtx, warmCancel := context.WithTimeout(parent, 25*time.Second)
				defer warmCancel()
				if werr := asr.Warmup(warmCtx); werr != nil && parent.Err() == nil {
					lg.Printf("ASR warmup: %v", werr)
				}
			}(shutdownCtx)
		}
		srv := api.New(api.Deps{
			Cfg: cfg, Store: store, Bus: bus_, Reg: reg, Router: router,
			Met: met, Logger: lg, Version: buildVersion,
			AI: aiGateway, Plugins: pluginMgr, TTS: tts, ASR: asr,
			ShutdownFn: cancelShutdown,
		})
		httpSrv = &http.Server{
			Addr:              cfg.Listen,
			Handler:           srv.Handler(),
			ReadHeaderTimeout: 10 * time.Second,
		}
	}

	if startCompat {
		cloudCfg := cloud.DefaultConfig()
		if cfg.UpstreamBackendURL != "" {
			cloudCfg.BackendURL = cfg.UpstreamBackendURL
		}
		if cfg.UpstreamScbhURL != "" {
			cloudCfg.ScbhURL = cfg.UpstreamScbhURL
		}
		if cfg.UpstreamMetricsURL != "" {
			cloudCfg.MetricsURL = cfg.UpstreamMetricsURL
		}
		cloudClient := cloud.NewClient(cloudCfg)
		proxyMode := cloud.ProxyMode(cfg.CompatMode)
		cloudProxy := cloud.NewProxy(cloudClient, proxyMode, lg)

		compatAddr := cfg.CompatListen
		if *modeFlag == "compat" {
			compatAddr = cfg.Listen
		}
		compatSrv = &http.Server{
			Addr:              compatAddr,
			Handler:           cloudProxy,
			ReadHeaderTimeout: 10 * time.Second,
		}
	}

	go func() {
		bus_.Publish("server.started", "", map[string]any{
			"version": buildVersion, "listen": cfg.Listen, "mode": *modeFlag, "protocol": wireVersion(),
		})
	}()

	errCh := make(chan error, 2)

	if httpSrv != nil {
		go func() {
			if cfg.TLSCert != "" && cfg.TLSKey != "" {
				lg.Printf("listening native on https://%s (TLS enabled)", cfg.Listen)
				errCh <- httpSrv.ListenAndServeTLS(cfg.TLSCert, cfg.TLSKey)
			} else {
				lg.Printf("listening native on http://%s (plain HTTP, ensure TLS reverse-proxy for production)", cfg.Listen)
				errCh <- httpSrv.ListenAndServe()
			}
		}()
	}

	if compatSrv != nil {
		go func() {
			lg.Printf("listening compat (mode=%s) on http://%s", cfg.CompatMode, compatSrv.Addr)
			errCh <- compatSrv.ListenAndServe()
		}()
	}

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			lg.Fatalf("http: %v", err)
		}
	case <-ctx.Done():
	case <-shutdownCtx.Done():
		lg.Printf("received graceful shutdown request via admin API")
	}

	lg.Printf("shutting down (grace %s)...", cfg.ShutdownGraceDur())
	shCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownGraceDur())
	defer cancel()

	if httpSrv != nil {
		if err := httpSrv.Shutdown(shCtx); err != nil {
			lg.Printf("shutdown native: %v", err)
		}
	}
	if compatSrv != nil {
		if err := compatSrv.Shutdown(shCtx); err != nil {
			lg.Printf("shutdown compat: %v", err)
		}
	}
	bus_.Publish("server.stopped", "", nil)
	if err := store.Checkpoint(); err != nil {
		lg.Printf("checkpoint: %v", err)
	}
	lg.Printf("bye")
}

func wireVersion() int { return 1 }

func initAIGateway(cfg *config.Config, store *storage.Store, lg *log.Logger) (*ai.Gateway, *plugin.Manager) {
	if !cfg.AI.Enabled {
		return nil, plugin.NewManager()
	}

	tracer := ai.NewTracer(cfg.AI.Tracing.Capacity)
	sessTTL := time.Duration(cfg.AI.Sessions.DefaultTTLSec) * time.Second
	sessMgr := ai.NewSessionManager(sessTTL, cfg.AI.Sessions.DefaultRetention)

	var initialProfiles []*ai.Profile
	for pID, pCfg := range cfg.AI.Profiles {
		p := &ai.Profile{
			ID:               pID,
			Name:             pCfg.Name,
			Description:      pCfg.Description,
			ProviderID:       pCfg.Provider,
			ModelID:          pCfg.Model,
			SystemPrompt:     pCfg.SystemPrompt,
			Temperature:      pCfg.Temperature,
			MaxTokens:        pCfg.MaxTokens,
			Streaming:        pCfg.Streaming,
			AllowedTools:     pCfg.AllowedTools,
			ContextRetention: pCfg.ContextRetention,
			RoutingMode:      pCfg.RoutingMode,
			PreferredASR:     pCfg.PreferredASR,
			PreferredTTS:     pCfg.PreferredTTS,
			Voice: ai.VoiceProfile{
				Speaker: pCfg.Voice.Speaker,
				Speed:   pCfg.Voice.Speed,
				Emotion: pCfg.Voice.Emotion,
				Pitch:   pCfg.Voice.Pitch,
			},
			Limits: ai.ProfileLimits{
				MaxRequestsPerMinute: pCfg.Limits.MaxRequestsPerMinute,
				MaxTokensPerRequest:  pCfg.Limits.MaxTokensPerRequest,
			},
			IsDefault: pCfg.IsDefault || (pID == cfg.AI.DefaultProfile),
		}
		initialProfiles = append(initialProfiles, p)
	}

	profileStore := &sqliteProfileStore{store: store}
	profMgr, err := ai.NewProfileManagerWithStore(initialProfiles, cfg.AI.DefaultProfile, profileStore)
	if err != nil {
		lg.Printf("WARNING: init AI profile manager: %v", err)
	}

	gw := ai.NewGateway(profMgr, sessMgr, tracer, true)

	for pID, pCfg := range cfg.AI.Providers {
		timeout := time.Duration(pCfg.TimeoutSec) * time.Second
		switch pCfg.Type {
		case "openai":
			prov, err := ai.NewOpenAIProvider(ai.OpenAIConfig{
				ID:              pID,
				Name:            pCfg.Name,
				BaseURL:         pCfg.BaseURL,
				APIKey:          pCfg.APIKey,
				DefaultModel:    pCfg.DefaultModel,
				Timeout:         timeout,
				AllowPrivateIPs: pCfg.AllowPrivateIPs,
				AllowedHosts:    pCfg.AllowedHosts,
				MaxConcurrent:   pCfg.MaxConcurrent,
			})
			if err != nil {
				lg.Printf("WARNING: failed to init OpenAI provider %q: %v", pID, err)
				continue
			}
			gw.RegisterProvider(prov)
			lg.Printf("AI Gateway: registered OpenAI provider %q (base_url=%s, default_model=%s)", pID, pCfg.BaseURL, pCfg.DefaultModel)
		case "ollama":
			prov, err := ai.NewOllamaProvider(ai.OllamaConfig{
				ID:            pID,
				Name:          pCfg.Name,
				BaseURL:       pCfg.BaseURL,
				DefaultModel:  pCfg.DefaultModel,
				Timeout:       timeout,
				MaxConcurrent: pCfg.MaxConcurrent,
			})
			if err != nil {
				lg.Printf("WARNING: failed to init Ollama provider %q: %v", pID, err)
				continue
			}
			gw.RegisterProvider(prov)
			lg.Printf("AI Gateway: registered Ollama provider %q (base_url=%s, default_model=%s)", pID, pCfg.BaseURL, pCfg.DefaultModel)
		}
	}

	lg.Printf("AI Gateway enabled: %d provider(s), %d profile(s)", len(cfg.AI.Providers), len(initialProfiles))
	return gw, plugin.NewManager()
}

// sqliteProfileStore реализует ai.ProfileStore для персистентного хранения профилей в SQLite.
// Сохраняет только настройки моделей, промпты и параметры — секреты/API-ключи здесь отсутствуют.
type sqliteProfileStore struct {
	store *storage.Store
}

func (s *sqliteProfileStore) SaveProfile(p *ai.Profile) error {
	if s.store == nil || p == nil {
		return nil
	}
	toolsBytes, _ := json.Marshal(p.AllowedTools)
	voiceBytes, _ := json.Marshal(p.Voice)
	limitsBytes, _ := json.Marshal(p.Limits)
	return s.store.SaveAIProfile(storage.AIProfileRecord{
		ID:               p.ID,
		Name:             p.Name,
		Description:      p.Description,
		ProviderID:       p.ProviderID,
		ModelID:          p.ModelID,
		SystemPrompt:     p.SystemPrompt,
		Temperature:      p.Temperature,
		MaxTokens:        p.MaxTokens,
		Streaming:        p.Streaming,
		AllowedToolsJSON: string(toolsBytes),
		ContextRetention: p.ContextRetention,
		RoutingMode:      p.RoutingMode,
		PreferredASR:     p.PreferredASR,
		PreferredTTS:     p.PreferredTTS,
		VoiceJSON:        string(voiceBytes),
		LimitsJSON:       string(limitsBytes),
		IsDefault:        p.IsDefault,
		CreatedAt:        p.CreatedAt,
		UpdatedAt:        p.UpdatedAt,
	})
}

func (s *sqliteProfileStore) ListProfiles() ([]*ai.Profile, error) {
	if s.store == nil {
		return nil, nil
	}
	recs, err := s.store.ListAIProfiles()
	if err != nil {
		return nil, err
	}
	var out []*ai.Profile
	for _, r := range recs {
		var tools []string
		_ = json.Unmarshal([]byte(r.AllowedToolsJSON), &tools)
		var voice ai.VoiceProfile
		_ = json.Unmarshal([]byte(r.VoiceJSON), &voice)
		var limits ai.ProfileLimits
		_ = json.Unmarshal([]byte(r.LimitsJSON), &limits)

		out = append(out, &ai.Profile{
			ID:               r.ID,
			Name:             r.Name,
			Description:      r.Description,
			ProviderID:       r.ProviderID,
			ModelID:          r.ModelID,
			SystemPrompt:     r.SystemPrompt,
			Temperature:      r.Temperature,
			MaxTokens:        r.MaxTokens,
			Streaming:        r.Streaming,
			AllowedTools:     tools,
			ContextRetention: r.ContextRetention,
			RoutingMode:      r.RoutingMode,
			PreferredASR:     r.PreferredASR,
			PreferredTTS:     r.PreferredTTS,
			Voice:            voice,
			Limits:           limits,
			IsDefault:        r.IsDefault,
			CreatedAt:        r.CreatedAt,
			UpdatedAt:        r.UpdatedAt,
		})
	}
	return out, nil
}

func (s *sqliteProfileStore) DeleteProfile(id string) error {
	if s.store == nil {
		return nil
	}
	return s.store.DeleteAIProfile(id)
}
