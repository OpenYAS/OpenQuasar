// Package clientconf — конфигурация Quasar Client.
package clientconf

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"openquasar/client/pkg/paths"
	"openquasar/client/pkg/spotter/scoring"

	"gopkg.in/yaml.v3"
)

type Config struct {
	SettingsWireWrite   bool   `yaml:"settings_wire_write"`
	LiteVolumeStatePath string `yaml:"lite_volume_state_path"`
	LiteMuteStatePath   string `yaml:"lite_mute_state_path"`
	TimersPath          string `yaml:"timers_path"` // optional path for timers and alarms
	ServerURL           string `yaml:"server_url"`  // ws://host:port/api/v1/ws (пусто для standalone-облака)
	DeviceID            string `yaml:"device_id"`
	Token               string `yaml:"token"`
	Mode                string `yaml:"mode"` // mock | native | quasar

	Device struct {
		Name     string `yaml:"name"`
		Model    string `yaml:"model"`
		Platform string `yaml:"platform"`
		Firmware string `yaml:"firmware"`
	} `yaml:"device"`

	Cloud struct {
		Enabled              bool          `yaml:"enabled"`
		Token                string        `yaml:"token"`
		UserConfigCachePath  string        `yaml:"user_config_cache_path"`
		OTAScriptPath        string        `yaml:"ota_script_path"`
		BackendURL           string        `yaml:"backend_url"`
		ScbhURL              string        `yaml:"scbh_url"`
		MetricsURL           string        `yaml:"metrics_url"`
		Mode                 string        `yaml:"mode"` // upstream | local | hybrid
		AutoUpdate           bool          `yaml:"auto_update"`
		ConnectivityInterval time.Duration `yaml:"connectivity_interval"`
		SyncInterval         time.Duration `yaml:"sync_interval"`
		MetricsInterval      time.Duration `yaml:"metrics_interval"`
		OTAInterval          time.Duration `yaml:"ota_interval"`
	} `yaml:"cloud"`

	Voice struct {
		Enabled       bool              `yaml:"enabled"`
		Provider      string            `yaml:"provider"`     // "alice" | "openquasar" | "local" | "none"
		ASRProvider   string            `yaml:"asr_provider"` // "uniproxy" | "none" | "openquasar-server"
		ASRURL        string            `yaml:"asr_url"`      // полный URL ASR-эндпоинта (для openquasar-server)
		ASRProfile    string            `yaml:"asr_profile"`
		AIURL         string            `yaml:"ai_url"`         // HTTPS base URL for the explicit Custom AI route
		PluginPhrases map[string]string `yaml:"plugin_phrases"` // exact normalized phrase → trusted plugin command
		TTSProvider   string            `yaml:"tts_provider"`   // "uniproxy" | "speechkit" | "openquasar-server" | "earcon" | "none"
		URL           string            `yaml:"url"`
		Token         string            `yaml:"token"`
		DeviceID      string            `yaml:"device_id"` // идентификатор станции в UniProxy
		UID           string            `yaml:"uid"`
	} `yaml:"voice"`

	SpeechKit struct {
		Enabled  bool    `yaml:"enabled"`
		APIKey   string  `yaml:"api_key"`
		IAMToken string  `yaml:"iam_token"`
		FolderID string  `yaml:"folder_id"`
		Voice    string  `yaml:"voice"`
		Speed    float64 `yaml:"speed"`
		Endpoint string  `yaml:"endpoint"`
	} `yaml:"speechkit"`

	Spotter struct {
		Enabled      bool    `yaml:"enabled"`
		Keyword      string  `yaml:"keyword"`       // "alisa" | "yandex"
		Threshold    float64 `yaml:"threshold"`     // 0.0..1.0
		SubThreshold float64 `yaml:"sub_threshold"` // 0.0..1.0
		CooldownSec  float64 `yaml:"cooldown_sec"`
		Sensitivity  string  `yaml:"sensitivity"` // "low" | "medium" | "high"
		// MicGain — ЯВНОЕ аппаратное усиление микрофонов (Station Lite PDM
		// Gain, 0..48). Указатель различает "поле отсутствует" (nil: gain не
		// изменяется при старте) и явный mic_gain: 0. Значение применяется
		// через YASS MicrophoneGainController.
		MicGain      *int   `yaml:"mic_gain"`
		MinAmplitude int    `yaml:"min_amplitude"`
		Debug        bool   `yaml:"debug"`
		Backend      string `yaml:"backend"` // "builtin" or "phonetic"
		ModelPath    string `yaml:"model_path"`
		// AEC включает аппаратно-опорный захват (multi_capture) при его доступности.
		// nil (по умолчанию) = авто-включение при поддержке драйвера; false = принудительно стандартный захват.
		AEC *bool `yaml:"aec"`
	} `yaml:"spotter"`

	Spotify struct {
		Enabled          bool   `yaml:"enabled"`
		RuntimeDir       string `yaml:"runtime_dir"` // домашний каталог дополнения: bin/, lib64/, data/, cache/
		BinaryPath       string `yaml:"binary_path"`
		LoaderPath       string `yaml:"loader_path"` // bundled динамический загрузчик (для сборок со своим glibc)
		LibDir           string `yaml:"lib_dir"`     // каталог bundled-библиотек (lib64)
		DeviceName       string `yaml:"device_name"`
		APIKey           string `yaml:"api_key"`
		ClientID         string `yaml:"client_id"`
		ClientSecret     string `yaml:"client_secret"`
		SearchProxy      string `yaml:"search_proxy"`
		ExtractDir       string `yaml:"extract_dir"`
		UserRefreshToken string `yaml:"user_refresh_token"`
		DataDir          string `yaml:"data_dir"`
		CacheDir         string `yaml:"cache_dir"`
		WSPort           int    `yaml:"ws_port"`
		CacheLimitMB     int    `yaml:"cache_limit_mb"`
		InitialVol       int    `yaml:"initial_volume"`
		AutoStart        bool   `yaml:"auto_start"`
		EnableZram       bool   `yaml:"enable_zram"`
	} `yaml:"spotify"`

	Media struct {
		DefaultProvider  string `yaml:"default_provider"`   // "yandex" | "spotify" | "local"
		YandexMusicToken string `yaml:"yandex_music_token"` // отдельный токен Яндекс Музыки
	} `yaml:"media"`

	SmartHome struct {
		Provider         string   `yaml:"provider"` // "glagol" | "openquasar" | "none"
		GlagolAddr       string   `yaml:"glagol_addr"`
		GlagolTLS        bool     `yaml:"glagol_tls"`
		GlagolPermissive bool     `yaml:"glagol_permissive"`
		AllowedTokens    []string `yaml:"allowed_tokens"`
	} `yaml:"smart_home"`

	Wakeword struct {
		Enabled  bool   `yaml:"enabled"`
		UIAddr   string `yaml:"ui_addr"`    // web-панель записи (default :8780)
		StoreDir string `yaml:"store_dir"`  // /data/openquasar/wakeword
		OnHitURL string `yaml:"on_hit_url"` // webhook POST {word,score,at}
	} `yaml:"wakeword"`

	Bluetooth struct {
		Enabled bool `yaml:"enabled"`
	} `yaml:"bluetooth"`

	Compatibility struct {
		// LegacyCredentials разрешает задокументированные fallback'и
		// обнаруженного device OAuth-токена (id.Token из account_storage.dat)
		// в Voice.Token и Cloud.Token — для конфигураций, унаследованных от
		// оригинального Quasar. По умолчанию false: каждый провайдер
		// использует только собственные credentials. Яндекс Музыка и
		// SpeechKit в legacy-режиме не участвуют.
		LegacyCredentials bool `yaml:"legacy_credentials"`
	} `yaml:"compatibility"`

	HeartbeatIntervalSec int `yaml:"heartbeat_interval_sec"`
	HelloTimeoutSec      int `yaml:"hello_timeout_sec"`

	Reconnect struct {
		MinBackoffSec  float64 `yaml:"min_backoff_sec"`
		MaxBackoffSec  float64 `yaml:"max_backoff_sec"`
		Multiplier     float64 `yaml:"multiplier"`
		StableAfterSec float64 `yaml:"stable_after_sec"`
	} `yaml:"reconnect"`

	Mock struct {
		InitialVolume    int     `yaml:"initial_volume"`
		Chaos            bool    `yaml:"chaos"`
		ChaosMinSec      float64 `yaml:"chaos_min_sec"`
		ChaosMaxSec      float64 `yaml:"chaos_max_sec"`
		PeriodicEventSec float64 `yaml:"periodic_event_sec"`
	} `yaml:"mock"`

	Capabilities map[string]bool `yaml:"capabilities"`
}

func Default() *Config {
	c := &Config{
		Mode:                 "mock",
		HeartbeatIntervalSec: 30,
		HelloTimeoutSec:      10,
		Capabilities: map[string]bool{
			"audio.playback": true,
			"audio.volume":   true,
			"led.rgb":        false,
			"device.state":   true,
		},
	}
	c.Device.Model = "openquasar-reference"
	c.Reconnect.MinBackoffSec = 1
	c.Reconnect.MaxBackoffSec = 60
	c.Reconnect.Multiplier = 2
	c.Reconnect.StableAfterSec = 30
	c.Mock.InitialVolume = 35
	c.Mock.ChaosMinSec = 20
	c.Mock.ChaosMaxSec = 60

	// Облачные параметры по умолчанию
	c.Cloud.BackendURL = "https://quasar.yandex.net"
	c.Cloud.ScbhURL = "http://scbh.yandex.net"
	c.Cloud.MetricsURL = "https://clck.yandex.net"
	c.Cloud.Mode = "upstream"
	c.Cloud.ConnectivityInterval = 60 * time.Second
	c.Cloud.SyncInterval = 300 * time.Second
	c.Cloud.MetricsInterval = 30 * time.Second
	c.Cloud.OTAInterval = 600 * time.Second

	// Параметры нейросетевого споттера по умолчанию
	c.Spotter.Enabled = false
	c.Spotter.Keyword = "alisa"
	c.Spotter.SubThreshold = 0.22
	c.Spotter.CooldownSec = 1.2
	// MicGain остаётся nil: отсутствующая настройка не меняет аппаратный gain.
	c.Spotter.Sensitivity, c.Spotter.Threshold, c.Spotter.MinAmplitude = scoring.SensitivityPreset("medium")
	c.Spotter.Debug = false
	c.Spotter.Backend = "builtin"

	// Параметры Spotify Soloist по умолчанию
	c.Spotify.Enabled = false
	c.Spotify.RuntimeDir = "/tmp/openquasar/spotify"
	c.Spotify.ExtractDir = "/data/openquasar/spotify/bin"
	c.Spotify.CacheDir = "/data/openquasar/spotify/cache"
	c.Spotify.DeviceName = "OpenQuasar (Spotify)"
	c.Spotify.WSPort = paths.SoloistWSPort
	c.Spotify.CacheLimitMB = 100
	c.Spotify.InitialVol = 25
	c.Spotify.AutoStart = true
	c.Media.DefaultProvider = "yandex"

	// Параметры голосового ассистента, ASR и TTS по умолчанию
	c.Voice.Provider = "alice"
	c.Voice.ASRProvider = "uniproxy"
	c.Voice.TTSProvider = "uniproxy"

	// Параметры Yandex Cloud SpeechKit по умолчанию
	c.SpeechKit.Voice = "shitova"
	c.SpeechKit.Speed = 1.0
	c.SpeechKit.Endpoint = "https://tts.api.cloud.yandex.net/speech/v1/tts:synthesize"

	// Параметры умного дома по умолчанию
	c.SmartHome.Provider = "glagol"
	c.SmartHome.GlagolAddr = "127.0.0.1:1961"
	c.SmartHome.GlagolTLS = true

	// Параметры своих слов активации по умолчанию
	c.Wakeword.Enabled = false
	c.Wakeword.UIAddr = "127.0.0.1:8780"
	c.Wakeword.StoreDir = "/data/openquasar/wakeword"

	return c
}

// Load применяет YAML поверх дефолтов. Пустой путь — только дефолты.
func Load(path string) (*Config, error) {
	if path == "" {
		return Default(), nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("client config: read %s: %w", path, err)
	}
	return LoadFromBytes(b)
}

// LoadFromBytes парсит YAML-конфигурацию поверх дефолтов (для тестов и
// встроенных конфигураций).
func LoadFromBytes(b []byte) (*Config, error) {
	c := Default()
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(c); err != nil {
		return nil, fmt.Errorf("client config: parse: %w", err)
	}
	var explicit struct {
		Spotter struct {
			Threshold    *float64 `yaml:"threshold"`
			MinAmplitude *int     `yaml:"min_amplitude"`
		} `yaml:"spotter"`
	}
	if err := yaml.Unmarshal(b, &explicit); err == nil {
		_, defThreshold, defMinAmp := scoring.SensitivityPreset(c.Spotter.Sensitivity)
		if explicit.Spotter.Threshold == nil {
			c.Spotter.Threshold = defThreshold
		}
		if explicit.Spotter.MinAmplitude == nil {
			c.Spotter.MinAmplitude = defMinAmp
		}
	}
	return c, nil
}

func (c *Config) Validate() error {
	if c.ServerURL != "" {
		u, err := url.Parse(c.ServerURL)
		if err != nil || (u.Scheme != "ws" && u.Scheme != "wss") || u.Hostname() == "" || u.User != nil {
			return errors.New("client config: server_url must be an absolute ws:// or wss:// URL without userinfo")
		}
	}

	if c.Voice.Provider != "" && c.Voice.Provider != "alice" && c.Voice.Provider != "openquasar" && c.Voice.Provider != "local" && c.Voice.Provider != "none" {
		return errors.New("client config: voice.provider must be alice, openquasar, local or none")
	}
	if c.Voice.ASRProvider != "" && c.Voice.ASRProvider != "uniproxy" && c.Voice.ASRProvider != "none" && c.Voice.ASRProvider != "openquasar-server" {
		return errors.New("client config: voice.asr_provider must be uniproxy, none or openquasar-server")
	}
	if c.Voice.ASRProvider == "openquasar-server" {
		if c.Voice.ASRURL == "" {
			return errors.New("client config: voice.asr_provider=openquasar-server requires voice.asr_url")
		}
		if err := validateCredentialURL(c.Voice.ASRURL, "https", "http"); err != nil {
			return fmt.Errorf("client config: voice.asr_url: %w", err)
		}
	}
	if c.Voice.TTSProvider != "" && c.Voice.TTSProvider != "uniproxy" && c.Voice.TTSProvider != "speechkit" &&
		c.Voice.TTSProvider != "openquasar-server" && c.Voice.TTSProvider != "earcon" && c.Voice.TTSProvider != "none" {
		return errors.New("client config: voice.tts_provider must be uniproxy, speechkit, openquasar-server, earcon or none")
	}
	if c.Voice.TTSProvider == "openquasar-server" && c.Voice.AIURL == "" {
		return errors.New("client config: voice.tts_provider=openquasar-server requires voice.ai_url")
	}
	if c.SmartHome.Provider != "" && c.SmartHome.Provider != "glagol" && c.SmartHome.Provider != "openquasar" && c.SmartHome.Provider != "none" {
		return errors.New("client config: smart_home.provider must be glagol, openquasar or none")
	}
	if c.SmartHome.GlagolAddr != "" || c.SmartHome.GlagolPermissive {
		if err := validateGlagolAddress(c.SmartHome.GlagolAddr, c.SmartHome.GlagolPermissive); err != nil {
			return fmt.Errorf("client config: smart_home: %w", err)
		}
	}

	if c.DeviceID == "" {
		return errors.New("client config: device_id is required")
	}
	if len(c.DeviceID) > 128 {
		return errors.New("client config: device_id too long (max 128)")
	}
	if strings.TrimSpace(c.Token) == "" && c.ServerURL != "" {
		return errors.New("client config: token is required when server_url is configured")
	}
	if c.Mode != "mock" && c.Mode != "native" && c.Mode != "quasar" {
		return errors.New("client config: mode must be mock, native or quasar")
	}
	if c.HeartbeatIntervalSec <= 0 || c.HeartbeatIntervalSec > 86400 || c.HelloTimeoutSec <= 0 || c.HelloTimeoutSec > 86400 {
		return errors.New("client config: heartbeat_interval_sec and hello_timeout_sec must be 1..86400")
	}
	if !finite(c.Reconnect.MinBackoffSec) || !finite(c.Reconnect.MaxBackoffSec) || !finite(c.Reconnect.Multiplier) || !finite(c.Reconnect.StableAfterSec) || c.Reconnect.Multiplier < 1 || c.Reconnect.StableAfterSec < 0 || c.Reconnect.MaxBackoffSec > 86400 {
		return errors.New("client config: invalid reconnect multiplier or duration")
	}
	if c.Reconnect.MinBackoffSec <= 0 || c.Reconnect.MaxBackoffSec < c.Reconnect.MinBackoffSec {
		return errors.New("client config: invalid reconnect backoff settings")
	}
	if c.Mock.InitialVolume < 0 || c.Mock.InitialVolume > 100 {
		return errors.New("client config: mock.initial_volume must be 0..100")
	}
	if !finite(c.Mock.PeriodicEventSec) || c.Mock.PeriodicEventSec < 0 || c.Mock.PeriodicEventSec > 86400 || !finite(c.Mock.ChaosMinSec) || !finite(c.Mock.ChaosMaxSec) || c.Mock.ChaosMinSec < 0 || c.Mock.ChaosMaxSec < c.Mock.ChaosMinSec || c.Mock.ChaosMaxSec > 86400 {
		return errors.New("client config: invalid mock event or chaos interval")
	}
	if c.Cloud.Mode != "upstream" && c.Cloud.Mode != "local" {
		return errors.New("client config: direct cloud mode must be upstream or local; hybrid is not supported by the daemon")
	}
	if c.Cloud.AutoUpdate && (!c.Cloud.Enabled || c.Cloud.Mode != "upstream" || c.Cloud.OTAScriptPath == "") {
		return errors.New("client config: auto_update requires upstream cloud.enabled and an explicit ota_script_path")
	}
	if c.Cloud.Enabled && c.Cloud.Mode == "upstream" {
		if err := validateCredentialURL(c.Cloud.BackendURL, "https", "http"); err != nil {
			return fmt.Errorf("client config: cloud.backend_url: %w", err)
		}
		if err := validateCredentialURL(c.Cloud.MetricsURL, "https", "http"); err != nil {
			return fmt.Errorf("client config: cloud.metrics_url: %w", err)
		}
	}
	if c.Voice.Enabled && c.Voice.URL != "" {
		if err := validateCredentialURL(c.Voice.URL, "wss", "ws"); err != nil {
			return fmt.Errorf("client config: voice.url: %w", err)
		}
	}
	if c.Spotter.Enabled {
		if !finite(c.Spotter.Threshold) || c.Spotter.Threshold <= 0 || c.Spotter.Threshold > 1 || !finite(c.Spotter.SubThreshold) || c.Spotter.SubThreshold < 0 || c.Spotter.SubThreshold > 1 {
			return errors.New("client config: spotter thresholds must be finite and within 0..1")
		}
		if c.Spotter.Keyword != "alisa" && c.Spotter.Keyword != "yandex" {
			return errors.New("client config: spotter.keyword must be alisa or yandex")
		}
		if (c.Spotter.Backend != "builtin" && c.Spotter.Backend != "phonetic") || (c.Spotter.Sensitivity != "low" && c.Spotter.Sensitivity != "medium" && c.Spotter.Sensitivity != "high") {
			return errors.New("client config: unsupported spotter backend or sensitivity")
		}
		if c.Spotter.MicGain != nil && (*c.Spotter.MicGain < 0 || *c.Spotter.MicGain > 48) {
			return errors.New("client config: spotter.mic_gain must be within 0..48")
		}
		if !finite(c.Spotter.CooldownSec) || c.Spotter.CooldownSec < 0 || c.Spotter.CooldownSec > 86400 || c.Spotter.MinAmplitude < 0 || c.Spotter.MinAmplitude > 32767 {
			return errors.New("client config: invalid spotter cooldown or amplitude")
		}
	}
	return nil
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func validateCredentialURL(raw, secureScheme, localScheme string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return errors.New("absolute URL without userinfo required")
	}
	if u.Scheme == secureScheme {
		return nil
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme == localScheme && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()) {
		return nil
	}
	return fmt.Errorf("%s required except for loopback test endpoints", secureScheme)
}

func validateGlagolAddress(addr string, permissive bool) error {
	if addr == "" {
		if permissive {
			return errors.New("glagol_permissive cannot be enabled without an explicit loopback glagol_addr")
		}
		return nil
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid glagol_addr %q: %w", addr, err)
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 0 || p > 65535 {
		return errors.New("glagol port must be 0..65535")
	}
	if permissive {
		if host == "" || host == "0.0.0.0" || host == "::" || host == "[::]" {
			return fmt.Errorf("glagol_permissive is forbidden on wildcard address %q; must be loopback (127.0.0.1, ::1, localhost)", addr)
		}
		ip := net.ParseIP(host)
		if ip == nil {
			if !strings.EqualFold(host, "localhost") {
				return fmt.Errorf("glagol_permissive is allowed only on loopback, got %q", host)
			}
		} else if !ip.IsLoopback() {
			return fmt.Errorf("glagol_permissive is forbidden on non-loopback IP %s", ip.String())
		}
	}
	return nil
}
