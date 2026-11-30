// Package config загружает и валидирует конфигурацию Quasar Server.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"openquasar/server/internal/speech"
)

// DefaultListen — адрес по умолчанию: только loopback (правило безопасности
// проекта: LAN-доступ включается явно и требует авторизации).
const DefaultListen = "127.0.0.1:8080"

// Config — конфигурация сервера. Интервалы задаются в секундах (int);
// преобразование в time.Duration — в методах Duration*().
type Config struct {
	Listen        string `yaml:"listen"`
	ServerVersion string `yaml:"server_version"`
	DatabasePath  string `yaml:"database_path"`
	EventHistory  int    `yaml:"event_history"`
	HelloTimeout  int    `yaml:"hello_timeout_sec"`
	ShutdownGrace int    `yaml:"shutdown_grace_sec"`
	TLSCert       string `yaml:"tls_cert"`
	TLSKey        string `yaml:"tls_key"`

	CompatListen       string `yaml:"compat_listen"`
	CompatMode         string `yaml:"compat_mode"` // local, upstream, hybrid
	UpstreamBackendURL string `yaml:"upstream_backend_url"`
	UpstreamScbhURL    string `yaml:"upstream_scbh_url"`
	UpstreamMetricsURL string `yaml:"upstream_metrics_url"`
	AccountStoragePath string `yaml:"account_storage_path"`

	AllowedOrigins []string `yaml:"allowed_origins"`
	Warnings       []string `yaml:"-"`

	Heartbeat struct {
		Interval int `yaml:"interval_sec"`
		Timeout  int `yaml:"timeout_sec"`
	} `yaml:"heartbeat"`

	Command struct {
		DefaultTimeout int `yaml:"default_timeout_sec"`
		MaxDedupSize   int `yaml:"max_dedup_entries"`
	} `yaml:"command"`

	Auth struct {
		AdminKey         string            `yaml:"admin_key"`
		OpenRegistration bool              `yaml:"open_registration"`
		Devices          map[string]string `yaml:"devices"`
	} `yaml:"auth"`

	Limits struct {
		MaxDevices    int   `yaml:"max_devices"`
		MaxWSSessions int   `yaml:"max_ws_sessions"`
		MaxBodyBytes  int64 `yaml:"max_body_bytes"`
	} `yaml:"limits"`

	Logging struct {
		Level string `yaml:"level"`
	} `yaml:"logging"`

	AI        AIConfig         `yaml:"ai"`
	TTS       speech.Config    `yaml:"tts"`
	ASR       speech.ASRConfig `yaml:"asr"`
	SmartHome SmartHomeConfig  `yaml:"smarthome"`
}

// SmartHomeConfig configures opt-in Home Assistant REST integration for
// server-mediated voice control with explicit allowlist and security exclusions.
type SmartHomeConfig struct {
	Enabled              bool                                 `yaml:"enabled"`
	Provider             string                               `yaml:"provider"` // "homeassistant"
	BaseURL              string                               `yaml:"base_url"`
	Token                string                               `yaml:"token"`
	TimeoutSec           int                                  `yaml:"timeout_sec"`
	AllowPrivateIPs      bool                                 `yaml:"allow_private_ips"`
	AllowSecurityDevices bool                                 `yaml:"allow_security_devices"`
	AllowedDomains       []string                             `yaml:"allowed_domains"`
	AllowedEntities      []string                             `yaml:"allowed_entities"`
	Aliases              map[string]string                    `yaml:"aliases"`
	DevicePermissions    map[string]SmartHomeDevicePermission `yaml:"device_permissions"`
	RequestsPerMinute    int                                  `yaml:"device_requests_per_minute"`
}

type SmartHomeDevicePermission struct {
	Entities []string `yaml:"entities"`
	Actions  []string `yaml:"actions"`
}

func (c SmartHomeConfig) DeviceRequestLimit() int {
	if c.RequestsPerMinute == 0 {
		return 12
	}
	return c.RequestsPerMinute
}

// AIConfig — конфигурация подсистемы AI Gateway.
type AIConfig struct {
	Enabled        bool                        `yaml:"enabled"`
	DefaultProfile string                      `yaml:"default_profile"`
	Providers      map[string]AIProviderConfig `yaml:"providers"`
	Profiles       map[string]AIProfileConfig  `yaml:"profiles"`
	Sessions       AISessionConfig             `yaml:"sessions"`
	Security       AISecurityConfig            `yaml:"security"`
	Tracing        AITracingConfig             `yaml:"tracing"`
}

// AIProviderConfig — конфигурация подключения к конкретному ИИ-провайдеру.
type AIProviderConfig struct {
	Type            string   `yaml:"type"` // openai, ollama
	Name            string   `yaml:"name"`
	BaseURL         string   `yaml:"base_url"`
	APIKey          string   `yaml:"api_key"`
	DefaultModel    string   `yaml:"default_model"`
	TimeoutSec      int      `yaml:"timeout_sec"`
	AllowPrivateIPs bool     `yaml:"allow_private_ips"`
	AllowedHosts    []string `yaml:"allowed_hosts"`
	MaxConcurrent   int      `yaml:"max_concurrent"`
}

// AIProfileConfig — конфигурация профиля ассистента.
type AIProfileConfig struct {
	Name             string         `yaml:"name"`
	Description      string         `yaml:"description"`
	Provider         string         `yaml:"provider"`
	Model            string         `yaml:"model"`
	SystemPrompt     string         `yaml:"system_prompt"`
	Temperature      *float64       `yaml:"temperature"`
	MaxTokens        int            `yaml:"max_tokens"`
	Streaming        bool           `yaml:"streaming"`
	AllowedTools     []string       `yaml:"allowed_tools"`
	ContextRetention int            `yaml:"context_retention"`
	RoutingMode      string         `yaml:"routing_mode"`  // custom_ai, original_alice, hybrid
	PreferredASR     string         `yaml:"preferred_asr"` // local, speechkit, cloud
	PreferredTTS     string         `yaml:"preferred_tts"` // local, speechkit, cloud
	Voice            AIVoiceConfig  `yaml:"voice"`
	Limits           AILimitsConfig `yaml:"limits"`
	IsDefault        bool           `yaml:"is_default"`
}

// AIVoiceConfig — настройки синтеза речи для профиля.
type AIVoiceConfig struct {
	Speaker string  `yaml:"speaker"`
	Speed   float64 `yaml:"speed"`
	Emotion string  `yaml:"emotion"`
	Pitch   float64 `yaml:"pitch"`
}

// AILimitsConfig — лимиты профиля.
type AILimitsConfig struct {
	MaxRequestsPerMinute int `yaml:"max_requests_per_minute"`
	MaxTokensPerRequest  int `yaml:"max_tokens_per_request"`
}

// AISessionConfig — настройки сессий диалога.
type AISessionConfig struct {
	DefaultTTLSec    int `yaml:"default_ttl_sec"`
	DefaultRetention int `yaml:"default_retention"`
}

// AISecurityConfig — настройки безопасности ИИ-шлюза.
type AISecurityConfig struct {
	AllowLocalInference bool     `yaml:"allow_local_inference"`
	AllowedLocalHosts   []string `yaml:"allowed_local_hosts"`
	RateLimitPerMinute  int      `yaml:"rate_limit_per_minute"`
}

// AITracingConfig — настройки трассировки запросов ИИ.
type AITracingConfig struct {
	Capacity int `yaml:"capacity"`
}

func Default() *Config {
	c := &Config{
		Listen:        DefaultListen,
		CompatListen:  "127.0.0.1:8081",
		CompatMode:    "hybrid",
		ServerVersion: "1.0.0",
		DatabasePath:  "openquasar.db",
		EventHistory:  1000,
		HelloTimeout:  10,
		ShutdownGrace: 10,
	}
	c.Heartbeat.Interval = 30
	c.Heartbeat.Timeout = 90
	c.Command.DefaultTimeout = 10
	c.Command.MaxDedupSize = 16384
	c.Auth.Devices = map[string]string{}
	c.Limits.MaxDevices = 1024
	c.Limits.MaxWSSessions = 256
	c.Limits.MaxBodyBytes = 16 << 10
	c.Logging.Level = "info"

	c.AI.Enabled = false
	c.AI.DefaultProfile = "fast"
	c.AI.Providers = map[string]AIProviderConfig{}
	c.AI.Profiles = map[string]AIProfileConfig{}
	c.AI.Sessions.DefaultTTLSec = 1800
	c.AI.Sessions.DefaultRetention = 10
	c.AI.Security.AllowLocalInference = true
	c.AI.Security.AllowedLocalHosts = []string{"127.0.0.1", "localhost"}
	c.AI.Security.RateLimitPerMinute = 60
	c.AI.Tracing.Capacity = 500
	return c
}

func (c *Config) HelloTimeoutDur() time.Duration { return time.Duration(c.HelloTimeout) * time.Second }
func (c *Config) ShutdownGraceDur() time.Duration {
	return time.Duration(c.ShutdownGrace) * time.Second
}
func (c *Config) HeartbeatIntervalDur() time.Duration {
	return time.Duration(c.Heartbeat.Interval) * time.Second
}
func (c *Config) HeartbeatTimeoutDur() time.Duration {
	return time.Duration(c.Heartbeat.Timeout) * time.Second
}
func (c *Config) CommandTimeoutDur() time.Duration {
	return time.Duration(c.Command.DefaultTimeout) * time.Second
}

// Load читает YAML-файл (путь может быть пустым — используются значения по
// умолчанию), применяет их поверх дефолтов и валидирует результат.
func Load(path string) (*Config, error) {
	c := Default()
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("config: read %s: %w", path, err)
		}
		dec := yaml.NewDecoder(strings.NewReader(string(b)))
		dec.KnownFields(true)
		if err := dec.Decode(c); err != nil {
			return nil, fmt.Errorf("config: parse %s: %w", path, err)
		}
	}

	// OQ-A23: переопределение параметров через переменные окружения
	if env := os.Getenv("OPENQUASAR_LISTEN"); env != "" {
		c.Listen = env
	}
	if env := os.Getenv("OPENQUASAR_COMPAT_LISTEN"); env != "" {
		c.CompatListen = env
	}
	if env := os.Getenv("OPENQUASAR_ADMIN_KEY"); env != "" {
		c.Auth.AdminKey = env
	} else if c.Auth.AdminKey != "" {
		expanded, err := expandEnvSecret(c.Auth.AdminKey)
		if err != nil {
			return nil, fmt.Errorf("config: auth.admin_key: %w", err)
		}
		c.Auth.AdminKey = expanded
	}
	for devID, tok := range c.Auth.Devices {
		expanded, err := expandEnvSecret(tok)
		if err != nil {
			return nil, fmt.Errorf("config: auth.devices[%q]: %w", devID, err)
		}
		c.Auth.Devices[devID] = expanded
	}
	if env := os.Getenv("OPENQUASAR_DATABASE_PATH"); env != "" {
		c.DatabasePath = env
	}
	if env := os.Getenv("OPENQUASAR_SERVER_VERSION"); env != "" {
		c.ServerVersion = env
	}
	if env := os.Getenv("OPENQUASAR_OPEN_REGISTRATION"); env != "" {
		c.Auth.OpenRegistration = env == "true" || env == "1"
	}
	if env := os.Getenv("OPENQUASAR_ACCOUNT_STORAGE_PATH"); env != "" {
		c.AccountStoragePath = env
	} else if env := os.Getenv("ACCOUNT_STORAGE_PATH"); env != "" {
		c.AccountStoragePath = env
	}

	if env := os.Getenv("OPENQUASAR_AI_ENABLED"); env != "" {
		c.AI.Enabled = env == "true" || env == "1"
	}
	if env := os.Getenv("OPENQUASAR_AI_DEFAULT_PROFILE"); env != "" {
		c.AI.DefaultProfile = env
	}
	for id, p := range c.AI.Providers {
		if strings.HasPrefix(p.APIKey, "${") || strings.HasPrefix(p.APIKey, "$") {
			expanded, err := expandEnvSecret(p.APIKey)
			if err != nil {
				return nil, fmt.Errorf("config: ai.providers[%q].api_key: %w", id, err)
			}
			p.APIKey = expanded
		}
		if p.Type == "openai" && p.APIKey == "" {
			if envKey := os.Getenv("OPENAI_API_KEY"); envKey != "" {
				p.APIKey = envKey
			}
		}
		if p.Type == "ollama" && p.BaseURL == "" {
			if envURL := os.Getenv("OLLAMA_BASE_URL"); envURL != "" {
				p.BaseURL = envURL
			}
		}
		c.AI.Providers[id] = p
	}

	if c.Listen == "" {
		c.Listen = DefaultListen
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

func isLoopbackListen(addr string) bool {
	if addr == "" {
		return false
	}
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

func expandEnvSecret(s string) (string, error) {
	if strings.HasPrefix(s, "${") && strings.HasSuffix(s, "}") {
		envVar := strings.TrimSuffix(strings.TrimPrefix(s, "${"), "}")
		val, ok := os.LookupEnv(envVar)
		if !ok || strings.TrimSpace(val) == "" {
			return "", fmt.Errorf("required environment variable %q is not set", envVar)
		}
		return val, nil
	} else if strings.HasPrefix(s, "$") {
		envVar := strings.TrimPrefix(s, "$")
		val, ok := os.LookupEnv(envVar)
		if !ok || strings.TrimSpace(val) == "" {
			return "", fmt.Errorf("required environment variable %q is not set", envVar)
		}
		return val, nil
	}
	return s, nil
}

func isPlaceholderSecret(s string) bool {
	parts := strings.Split(s, ",")
	for _, part := range parts {
		lower := strings.ToLower(strings.TrimSpace(part))
		if lower == "" {
			continue
		}
		if strings.HasPrefix(lower, "change-me") || lower == "device-token-1" || lower == "admin" || lower == "secret" || lower == "password" {
			return true
		}
	}
	return false
}

func (c *Config) Validate() error {
	if c.Listen == "" {
		return errors.New("config: listen must not be empty")
	}
	if _, err := net.ResolveTCPAddr("tcp", c.Listen); err != nil {
		return fmt.Errorf("config: invalid listen %q: %w", c.Listen, err)
	}
	if c.CompatListen != "" {
		if _, err := net.ResolveTCPAddr("tcp", c.CompatListen); err != nil {
			return fmt.Errorf("config: invalid compat_listen %q: %w", c.CompatListen, err)
		}
	}
	if c.Heartbeat.Interval <= 0 {
		return errors.New("config: heartbeat.interval_sec must be positive")
	}
	if c.Heartbeat.Timeout < c.Heartbeat.Interval {
		return errors.New("config: heartbeat.timeout_sec must be >= interval_sec")
	}
	if c.Command.DefaultTimeout <= 0 {
		return errors.New("config: command.default_timeout_sec must be positive")
	}
	if c.Command.MaxDedupSize < 16 {
		return errors.New("config: command.max_dedup_entries too small")
	}
	if c.EventHistory < 16 {
		return errors.New("config: event_history too small")
	}
	for id := range c.Auth.Devices {
		if id == "" || len(id) > 128 {
			return errors.New("config: auth.devices contains invalid device id")
		}
	}

	// Проверка на нераскрытые переменные окружения
	if strings.HasPrefix(c.Auth.AdminKey, "${") || strings.HasPrefix(c.Auth.AdminKey, "$") {
		return fmt.Errorf("config: auth.admin_key contains unexpanded environment variable %q", c.Auth.AdminKey)
	}
	for devID, tok := range c.Auth.Devices {
		if strings.HasPrefix(tok, "${") || strings.HasPrefix(tok, "$") {
			return fmt.Errorf("config: auth.devices[%q] contains unexpanded environment variable %q", devID, tok)
		}
	}

	// Валидация TLS конфигурации
	if (c.TLSCert != "" && c.TLSKey == "") || (c.TLSCert == "" && c.TLSKey != "") {
		return errors.New("config: both tls_cert and tls_key must be configured together")
	}
	if c.TLSCert != "" && c.TLSKey != "" {
		if _, err := os.Stat(c.TLSCert); err != nil {
			return fmt.Errorf("config: tls_cert file %q not found: %w", c.TLSCert, err)
		}
		if _, err := os.Stat(c.TLSKey); err != nil {
			return fmt.Errorf("config: tls_key file %q not found: %w", c.TLSKey, err)
		}
	}

	// Проверка заведомо известных заглушек (change-me, device-token-1)
	var placeholderReasons []string
	if isPlaceholderSecret(c.Auth.AdminKey) {
		placeholderReasons = append(placeholderReasons, "auth.admin_key contains a placeholder secret")
	}
	for devID, tok := range c.Auth.Devices {
		if isPlaceholderSecret(tok) {
			placeholderReasons = append(placeholderReasons, fmt.Sprintf("auth.devices[%q] contains a placeholder token", devID))
		}
	}

	// OQ-A05: проверка loopback для всех listeners, включая compatibility API
	isPublic := !isLoopbackListen(c.Listen) || (c.CompatListen != "" && !isLoopbackListen(c.CompatListen))

	if len(placeholderReasons) > 0 {
		if isPublic {
			return fmt.Errorf("config: insecure placeholder secrets are prohibited on non-loopback listen (listen %q, compat_listen %q): %s",
				c.Listen, c.CompatListen, strings.Join(placeholderReasons, "; "))
		}
		for _, r := range placeholderReasons {
			c.Warnings = append(c.Warnings, "WARNING: loopback listen with insecure placeholder: "+r)
		}
	}

	// Правило LAN-доступа: не-loopback listener требует явно заданный admin_key
	// и явно включённую регистрацию/список устройств.
	if isPublic {
		if strings.TrimSpace(c.Auth.AdminKey) == "" {
			return errors.New("config: admin_key is REQUIRED when listening beyond loopback")
		}
		if !c.Auth.OpenRegistration && len(c.Auth.Devices) == 0 {
			return errors.New("config: non-loopback listen requires auth.open_registration or auth.devices")
		}
		for devID, tok := range c.Auth.Devices {
			if strings.TrimSpace(tok) == "" {
				return fmt.Errorf("config: auth.devices[%q] token must not be empty on non-loopback listen", devID)
			}
		}
	}

	// Валидация конфигурации AI Gateway (если включён)
	if c.AI.Enabled {
		for pID, pCfg := range c.AI.Providers {
			if strings.TrimSpace(pID) == "" {
				return errors.New("config: ai.providers contains empty provider id")
			}
			switch pCfg.Type {
			case "openai", "ollama":
			default:
				return fmt.Errorf("config: ai.providers[%q] has unsupported type %q (supported: openai, ollama)", pID, pCfg.Type)
			}
		}
		for profID, profCfg := range c.AI.Profiles {
			if strings.TrimSpace(profID) == "" {
				return errors.New("config: ai.profiles contains empty profile id")
			}
			if profCfg.Provider != "" {
				if _, ok := c.AI.Providers[profCfg.Provider]; !ok {
					return fmt.Errorf("config: ai.profiles[%q] references unknown provider %q", profID, profCfg.Provider)
				}
			}
		}
		if c.AI.DefaultProfile != "" && len(c.AI.Profiles) > 0 {
			if _, ok := c.AI.Profiles[c.AI.DefaultProfile]; !ok {
				return fmt.Errorf("config: ai.default_profile %q does not exist in ai.profiles", c.AI.DefaultProfile)
			}
		}
	}

	if c.SmartHome.Enabled {
		if c.SmartHome.RequestsPerMinute < 0 || c.SmartHome.RequestsPerMinute > 120 {
			return errors.New("config: smarthome.device_requests_per_minute must be between 0 and 120")
		}
		for id, permission := range c.SmartHome.DevicePermissions {
			if id == "" || strings.TrimSpace(id) != id || len(permission.Entities) == 0 || len(permission.Actions) == 0 {
				return errors.New("config: smarthome.device_permissions requires device IDs, entities and actions")
			}
			for _, action := range permission.Actions {
				switch action {
				case "turn_on", "turn_off", "set_temperature":
				default:
					return fmt.Errorf("config: unsupported smarthome action %q for device %q", action, id)
				}
			}
		}
		if c.SmartHome.Provider != "" && c.SmartHome.Provider != "homeassistant" {
			return fmt.Errorf("config: unsupported smarthome.provider %q", c.SmartHome.Provider)
		}
		if strings.TrimSpace(c.SmartHome.BaseURL) == "" {
			return errors.New("config: smarthome.base_url is required when smarthome.enabled=true")
		}
		if strings.TrimSpace(c.SmartHome.Token) == "" {
			return errors.New("config: smarthome.token is required when smarthome.enabled=true")
		}
		if isPlaceholderSecret(c.SmartHome.Token) {
			if isPublic {
				return errors.New("config: placeholder smarthome.token is prohibited on non-loopback listen")
			}
			c.Warnings = append(c.Warnings, "WARNING: loopback listen with placeholder smarthome.token")
		}
	}
	return nil
}

// EnsureAdminKey генерирует эфемерный ключ, если он не задан, и возвращает
// признак того, что ключ был сгенерирован (для предупреждения в лог).
func (c *Config) EnsureAdminKey() (generated bool, err error) {
	if c.Auth.AdminKey != "" {
		return false, nil
	}
	b := make([]byte, 24)
	if _, err = rand.Read(b); err != nil {
		return false, err
	}
	c.Auth.AdminKey = hex.EncodeToString(b)
	return true, nil
}
