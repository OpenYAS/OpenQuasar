// Package speech implements the opt-in Server TTS service.
package speech

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"openquasar/pkg/audiowav"
)

var (
	ErrInvalidText = errors.New("invalid TTS text")
	ErrBusy        = errors.New("TTS concurrency limit reached")
	ErrUpstream    = errors.New("TTS upstream failed")
	ErrConfig      = errors.New("TTS requires an endpoint, model, voice, allowed profiles and allowed devices")
)

type Config struct {
	Enabled         bool     `yaml:"enabled"`
	BaseURL         string   `yaml:"base_url"`
	APIKeyEnv       string   `yaml:"api_key_env"`
	Model           string   `yaml:"model"`
	Voice           string   `yaml:"voice"`
	Speed           float64  `yaml:"speed"`
	NormalizeRU     *bool    `yaml:"normalize_ru"`
	AllowLoopback   bool     `yaml:"allow_loopback"`
	AllowPrivateIPs bool     `yaml:"allow_private_ips"`
	AllowedHosts    []string `yaml:"allowed_hosts"`
	AllowedProfiles []string `yaml:"allowed_profiles"`
	AllowedDevices  []string `yaml:"allowed_devices"`
	DefaultProfile  string   `yaml:"default_profile"`
	TimeoutSec      int      `yaml:"timeout_sec"`
	MaxConcurrent   int      `yaml:"max_concurrent"`
}

type Audio struct {
	Format audiowav.Format
	WAV    []byte
}

type Provider interface {
	Synthesize(context.Context, string) (Audio, error)
}

type Service struct {
	provider       Provider
	model          string
	voice          string
	normalizeRU    bool
	profiles       []string
	defaultProfile string
	devices        []string
	inFlight       chan struct{}
	tracker        callTracker
}

func New(cfg Config) (*Service, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	if strings.TrimSpace(cfg.Model) == "" || strings.TrimSpace(cfg.Voice) == "" ||
		len(cfg.AllowedProfiles) == 0 || len(cfg.AllowedDevices) == 0 ||
		(cfg.DefaultProfile != "" && !slices.Contains(cfg.AllowedProfiles, cfg.DefaultProfile)) {
		return nil, ErrConfig
	}
	if math.IsNaN(cfg.Speed) || (cfg.Speed != 0 && (cfg.Speed < 0.25 || cfg.Speed > 4)) {
		return nil, errors.New("invalid configured TTS speed")
	}
	if cfg.TimeoutSec == 0 {
		cfg.TimeoutSec = 30
	}
	if cfg.MaxConcurrent == 0 {
		cfg.MaxConcurrent = 2
	}
	if cfg.TimeoutSec < 1 || cfg.TimeoutSec > 120 || cfg.MaxConcurrent < 1 || cfg.MaxConcurrent > 8 {
		return nil, errors.New("invalid configured TTS resource limits")
	}
	endpoint, apiKey, h, err := newUpstreamClient(
		cfg.BaseURL, cfg.APIKeyEnv, cfg.AllowLoopback, cfg.AllowPrivateIPs, cfg.AllowedHosts, cfg.TimeoutSec, "TTS",
	)
	if err != nil {
		return nil, err
	}
	base := strings.TrimRight(endpoint.Path, "/")
	healthURL := *endpoint
	healthURL.Path = strings.TrimSuffix(base, "/v1") + "/health"
	modelsURL := *endpoint
	modelsURL.Path = base + "/models"
	endpoint.Path = base + "/audio/speech"
	normalizeRU := cfg.NormalizeRU == nil || *cfg.NormalizeRU
	return &Service{
		provider: &openAISpeech{
			endpoint:       endpoint.String(),
			healthEndpoint: healthURL.String(),
			modelsEndpoint: modelsURL.String(),
			model:          cfg.Model,
			voice:          cfg.Voice,
			apiKey:         apiKey,
			speed:          cfg.Speed,
			http:           h,
		},
		model: cfg.Model, voice: cfg.Voice, normalizeRU: normalizeRU,
		profiles: slices.Clone(cfg.AllowedProfiles), defaultProfile: cfg.DefaultProfile,
		devices: slices.Clone(cfg.AllowedDevices), inFlight: make(chan struct{}, cfg.MaxConcurrent),
	}, nil
}

func (s *Service) Model() string          { return s.model }
func (s *Service) Voice() string          { return s.voice }
func (s *Service) DefaultProfile() string { return s.defaultProfile }

func (s *Service) AllowsDevice(id string) bool {
	return id != "" && slices.Contains(s.devices, id)
}

func (s *Service) AllowsProfile(id string) bool {
	if id == "" {
		id = s.defaultProfile
	}
	return id != "" && slices.Contains(s.profiles, id)
}

func (s *Service) Synthesize(ctx context.Context, text string) (Audio, error) {
	if len(text) > 12000 || !utf8.ValidString(text) || utf8.RuneCountInString(text) > 3000 || strings.TrimSpace(text) == "" {
		return Audio{}, ErrInvalidText
	}
	if s.normalizeRU {
		text = NormalizeTextRU(text)
		if len(text) > 12000 || utf8.RuneCountInString(text) > 3000 || strings.TrimSpace(text) == "" {
			return Audio{}, ErrInvalidText
		}
	}
	select {
	case s.inFlight <- struct{}{}:
		defer func() { <-s.inFlight }()
	default:
		return Audio{}, ErrBusy
	}
	started := time.Now()
	audio, err := s.provider.Synthesize(ctx, text)
	s.tracker.recordCall(time.Since(started), err, "wav", nil)
	return audio, err
}

// Telemetry returns observed runtime latency and execution counters.
func (s *Service) Telemetry() (RuntimeTelemetry, bool) {
	if s == nil {
		return RuntimeTelemetry{}, false
	}
	return s.tracker.snapshot()
}

// CheckHealth probes configured upstream TTS availability.
func (s *Service) CheckHealth(ctx context.Context) HealthStatus {
	if s == nil {
		return HealthStatus{Configured: false, Status: "not_configured"}
	}
	return checkProviderHealth(ctx, s.provider, HealthStatus{
		Model: s.model,
		Voice: s.voice,
	})
}

type openAISpeech struct {
	endpoint, healthEndpoint, modelsEndpoint, model, voice, apiKey string
	speed                                                          float64
	http                                                           *http.Client
}

func (p *openAISpeech) checkHealth(ctx context.Context) error {
	return probeHealthPaths(ctx, p.http, p.apiKey, p.healthEndpoint, p.modelsEndpoint)
}

func (p *openAISpeech) Synthesize(ctx context.Context, text string) (Audio, error) {
	body, err := json.Marshal(struct {
		Model  string  `json:"model"`
		Voice  string  `json:"voice"`
		Input  string  `json:"input"`
		Format string  `json:"response_format"`
		Speed  float64 `json:"speed,omitempty"`
	}{Model: p.model, Voice: p.voice, Input: text, Format: "wav", Speed: p.speed})
	if err != nil {
		return Audio{}, ErrUpstream
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(body))
	if err != nil {
		return Audio{}, ErrUpstream
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "audio/wav")
	if p.apiKey != "" {
		request.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
	response, err := p.http.Do(request)
	if err != nil {
		return Audio{}, ErrUpstream
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return Audio{}, ErrUpstream
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, audiowav.MaxBytes+1))
	if err != nil {
		return Audio{}, ErrUpstream
	}
	format, err := audiowav.Parse(raw)
	if err != nil {
		return Audio{}, ErrUpstream
	}
	return Audio{Format: format, WAV: raw}, nil
}
