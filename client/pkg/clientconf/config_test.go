package clientconf

import (
	"math"
	"os"
	"path/filepath"
	"testing"
)

func validConfig() *Config {
	cfg := Default()
	cfg.DeviceID, cfg.Token = "test-device", "openquasar-token"
	return cfg
}

func TestSafeDefaults(t *testing.T) {
	cfg := validConfig()
	if cfg.Cloud.Enabled || cfg.Voice.Enabled || cfg.Spotter.Enabled {
		t.Fatal("network or capture features enabled implicitly")
	}
	if cfg.SmartHome.GlagolAddr != "127.0.0.1:1961" || cfg.Wakeword.UIAddr != "127.0.0.1:8780" {
		t.Fatal("local service listened beyond loopback by default")
	}
	if cfg.Cloud.Token != "" || cfg.Voice.Token != "" {
		t.Fatal("registration token reused as OAuth")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestLocalOnlyConfigWithoutServerFields(t *testing.T) {
	cfg, err := LoadFromBytes([]byte("mode: native\ndevice_id: local-station\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ServerURL != "" || cfg.Token != "" {
		t.Fatal("local configuration implicitly set a Wire endpoint or token")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.ServerURL = "ws://127.0.0.1:8080/api/v1/ws"
	for _, token := range []string{"", " \t"} {
		cfg.Token = token
		if err := cfg.Validate(); err == nil {
			t.Fatal("managed configuration accepted without a registration token")
		}
	}
}

func TestValidateRejectsUnsafeOrInvalidConfiguration(t *testing.T) {
	cases := map[string]func(*Config){
		"empty_host":           func(c *Config) { c.ServerURL = "ws://" },
		"userinfo":             func(c *Config) { c.ServerURL = "ws://user:pass@localhost/ws" },
		"hello_timeout":        func(c *Config) { c.HelloTimeoutSec = 0 },
		"nan_backoff":          func(c *Config) { c.Reconnect.MinBackoffSec = math.NaN() },
		"multiplier":           func(c *Config) { c.Reconnect.Multiplier = .5 },
		"inf_events":           func(c *Config) { c.Mock.PeriodicEventSec = math.Inf(1) },
		"negative_events":      func(c *Config) { c.Mock.PeriodicEventSec = -1 },
		"ignored_hybrid":       func(c *Config) { c.Cloud.Mode = "hybrid" },
		"ota_without_executor": func(c *Config) { c.Cloud.Enabled, c.Cloud.AutoUpdate = true, true },
		"cleartext_oauth":      func(c *Config) { c.Cloud.Enabled = true; c.Cloud.BackendURL = "http://example.org" },
		"cleartext_voice":      func(c *Config) { c.Voice.Enabled = true; c.Voice.URL = "ws://example.org" },
		"nan_threshold":        func(c *Config) { c.Spotter.Enabled = true; c.Spotter.Threshold = math.NaN() },
		"wrong_keyword":        func(c *Config) { c.Spotter.Enabled = true; c.Spotter.Keyword = "anything" },
		"gain_overflow":        func(c *Config) { c.Spotter.Enabled = true; g := 49; c.Spotter.MicGain = &g },
	}
	for name, modify := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := validConfig()
			modify(cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
}

func TestLocalAndLoopbackConfiguration(t *testing.T) {
	cfg := validConfig()
	cfg.Cloud.Enabled = true
	cfg.Cloud.Mode = "local"
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.Cloud.Mode = "upstream"
	cfg.Cloud.BackendURL = "http://127.0.0.1:12345"
	cfg.Voice.Enabled, cfg.Voice.URL = true, "ws://[::1]:12345"
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestLoadKeepsCredentialAuthoritiesSeparate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "client.yaml")
	data := []byte("device_id: test\ntoken: registration-only\ncloud:\n  enabled: false\n  token: cloud-only\nvoice:\n  enabled: false\n  token: voice-only\n")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Token != "registration-only" || cfg.Cloud.Token != "cloud-only" || cfg.Voice.Token != "voice-only" {
		t.Fatal("credential configuration mixed authorities")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidate_GlagolPermissiveSecurity(t *testing.T) {
	// 1. YAML with 0.0.0.0:1961 and permissive=true -> MUST reject
	cfg := Default()
	cfg.DeviceID = "test-device"
	cfg.Token = "test-token"
	cfg.SmartHome.GlagolAddr = "0.0.0.0:1961"
	cfg.SmartHome.GlagolPermissive = true
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected Validate to reject 0.0.0.0:1961 with glagol_permissive=true")
	}

	// 2. IPv6 wildcard with permissive=true -> MUST reject
	cfg.SmartHome.GlagolAddr = "[::]:1961"
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected Validate to reject [::]:1961 with glagol_permissive=true")
	}

	// 3. Port only (:1961) with permissive=true -> MUST reject
	cfg.SmartHome.GlagolAddr = ":1961"
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected Validate to reject :1961 with glagol_permissive=true")
	}

	// 4. LAN IP with permissive=true -> MUST reject
	cfg.SmartHome.GlagolAddr = "192.168.1.100:1961"
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected Validate to reject LAN IP with glagol_permissive=true")
	}

	// 5. Loopback with permissive=true -> MUST accept
	cfg.SmartHome.GlagolAddr = "127.0.0.1:1961"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected loopback permissive to be accepted, got: %v", err)
	}

	// 6. LAN IP with permissive=false -> MUST accept
	cfg.SmartHome.GlagolAddr = "0.0.0.0:1961"
	cfg.SmartHome.GlagolPermissive = false
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected 0.0.0.0 with permissive=false to be accepted, got: %v", err)
	}
}

// mic_gain — *int: nil (отсутствует) не равен явному 0; значение
// парсится из YAML и валидируется по диапазону 0..48.
func TestSpotterMicGainPointerSemantics(t *testing.T) {
	cfg := Default()
	if cfg.Spotter.MicGain != nil {
		t.Fatal("mic_gain must default to nil (absent): gain stays untouched at startup")
	}

	parsed, err := LoadFromBytes([]byte("device_id: d\nmode: mock\ntoken: test-token\nspotter:\n  mic_gain: 0\n"))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Spotter.MicGain == nil || *parsed.Spotter.MicGain != 0 {
		t.Fatalf("explicit mic_gain: 0 must parse as pointer to 0, got %v", parsed.Spotter.MicGain)
	}
	if err := parsed.Validate(); err != nil {
		t.Fatalf("mic_gain: 0 is within 0..48 and must validate, got %v", err)
	}

	parsed36, err := LoadFromBytes([]byte("device_id: d\nmode: mock\ntoken: test-token\nspotter:\n  mic_gain: 36\n"))
	if err != nil {
		t.Fatal(err)
	}
	if parsed36.Spotter.MicGain == nil || *parsed36.Spotter.MicGain != 36 {
		t.Fatalf("mic_gain: 36 must parse, got %v", parsed36.Spotter.MicGain)
	}

	for _, bad := range []string{"-1", "49"} {
		badCfg, err := LoadFromBytes([]byte("device_id: d\nmode: mock\ntoken: test-token\nspotter:\n  enabled: true\n  mic_gain: " + bad + "\n"))
		if err != nil {
			t.Fatalf("parse %s: %v", bad, err)
		}
		if err := badCfg.Validate(); err == nil {
			t.Fatalf("mic_gain %s must fail validation", bad)
		}
	}
}

func TestSpotterSensitivityResolvesPresetUnlessOverridden(t *testing.T) {
	low, err := LoadFromBytes([]byte("device_id: d\ntoken: t\nspotter:\n  enabled: true\n  sensitivity: low\n"))
	if err != nil {
		t.Fatal(err)
	}
	if low.Spotter.Threshold != 0.52 || low.Spotter.MinAmplitude != 450 {
		t.Fatalf("low sensitivity preset not applied: threshold=%v min_amplitude=%d", low.Spotter.Threshold, low.Spotter.MinAmplitude)
	}

	custom, err := LoadFromBytes([]byte("device_id: d\ntoken: t\nspotter:\n  enabled: true\n  sensitivity: low\n  threshold: 0.61\n  min_amplitude: 180\n"))
	if err != nil {
		t.Fatal(err)
	}
	if custom.Spotter.Threshold != 0.61 || custom.Spotter.MinAmplitude != 180 {
		t.Fatalf("explicit overrides lost: threshold=%v min_amplitude=%d", custom.Spotter.Threshold, custom.Spotter.MinAmplitude)
	}
}

func TestVoiceProfilePresetsValid(t *testing.T) {
	profiles := []struct {
		file         string
		wantProvider string
		wantCloud    bool
	}{
		{"client-local-fast.yaml", "local", false},
		{"client-local-whisper-cpu.yaml", "local", false},
		{"client-local-whisper-gpu.yaml", "local", false},
		{"client-original-alice.yaml", "alice", true},
		{"client-custom-ai.yaml", "openquasar", false},
	}
	for _, tc := range profiles {
		t.Run(tc.file, func(t *testing.T) {
			p := filepath.Join("..", "..", "..", "deployments", "voice-profiles", tc.file)
			cfg, err := Load(p)
			if err != nil {
				t.Fatalf("Load(%s): %v", p, err)
			}
			if err := cfg.Validate(); err != nil {
				t.Fatalf("Validate(%s): %v", p, err)
			}
			if cfg.Voice.Provider != tc.wantProvider || cfg.Cloud.Enabled != tc.wantCloud {
				t.Fatalf("%s: provider=%q cloud=%v, want provider=%q cloud=%v",
					tc.file, cfg.Voice.Provider, cfg.Cloud.Enabled, tc.wantProvider, tc.wantCloud)
			}
			if tc.wantProvider == "local" && cfg.SpeechKit.Enabled {
				t.Fatalf("%s: local profile must not enable SpeechKit", tc.file)
			}
		})
	}
}
