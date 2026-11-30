package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"openquasar/server/internal/speech"
)

func TestPlaceholderSecretRejectedOnNonLoopback(t *testing.T) {
	// Non-loopback with placeholder admin key must fail
	c1 := Default()
	c1.Listen = "0.0.0.0:8080"
	c1.Auth.AdminKey = "change-me-to-a-long-random-string"
	c1.Auth.OpenRegistration = true
	err := c1.Validate()
	if err == nil {
		t.Fatalf("expected validation error for placeholder admin key on 0.0.0.0, got nil")
	}
	if !strings.Contains(err.Error(), "insecure placeholder secrets") {
		t.Errorf("unexpected error message: %v", err)
	}

	// Non-loopback with placeholder device token must fail
	c2 := Default()
	c2.Listen = "192.168.1.100:8080"
	c2.Auth.AdminKey = "a-real-secure-production-key-here-12345"
	c2.Auth.Devices["dev1"] = "device-token-1"
	err = c2.Validate()
	if err == nil {
		t.Fatalf("expected validation error for placeholder device token on 192.168.1.100, got nil")
	}
	if !strings.Contains(err.Error(), "insecure placeholder secrets") {
		t.Errorf("unexpected error message: %v", err)
	}
}

func TestLoopbackDetection(t *testing.T) {
	// OQ-A05: :8080, 0.0.0.0:8080, [::]:8080 не являются loopback
	nonLoopback := []string{
		":8080",
		"0.0.0.0:8080",
		"[::]:8080",
		"::8080",
		"192.168.1.50:8080",
		"10.0.0.1:8080",
		"",
	}
	for _, addr := range nonLoopback {
		if isLoopbackListen(addr) {
			t.Errorf("isLoopbackListen(%q) = true, want false", addr)
		}
	}

	loopback := []string{
		"127.0.0.1:8080",
		"127.0.0.2:8080",
		"[::1]:8080",
		"localhost:8080",
	}
	for _, addr := range loopback {
		if !isLoopbackListen(addr) {
			t.Errorf("isLoopbackListen(%q) = false, want true", addr)
		}
	}
}

func TestCompatListenPublicValidation(t *testing.T) {
	// Listen loopback, но CompatListen 0.0.0.0:8081 или :8081 — не loopback!
	c := Default()
	c.Listen = "127.0.0.1:8080"
	c.CompatListen = ":8081"
	c.Auth.AdminKey = "change-me-placeholder"

	err := c.Validate()
	if err == nil {
		t.Fatalf("expected error for public compat_listen with placeholder secret")
	}
	if !strings.Contains(err.Error(), "insecure placeholder secrets are prohibited") {
		t.Errorf("unexpected error: %v", err)
	}

	// С правильным ключом, но без auth.devices/open_registration на публичном compat
	c.Auth.AdminKey = "real-secure-production-key-here-12345"
	c.Auth.OpenRegistration = false
	c.Auth.Devices = nil
	err = c.Validate()
	if err == nil {
		t.Fatalf("expected error for non-loopback compat_listen without open_registration/devices")
	}
}

func TestTLSValidation(t *testing.T) {
	c := Default()
	c.TLSCert = "cert.pem"
	c.TLSKey = ""
	if err := c.Validate(); err == nil {
		t.Fatalf("expected error when only tls_cert is provided")
	}

	tmpDir := t.TempDir()
	certFile := filepath.Join(tmpDir, "cert.pem")
	keyFile := filepath.Join(tmpDir, "key.pem")
	os.WriteFile(certFile, []byte("cert"), 0644)
	os.WriteFile(keyFile, []byte("key"), 0644)

	c.TLSCert = certFile
	c.TLSKey = keyFile
	if err := c.Validate(); err != nil {
		t.Errorf("expected valid TLS config to pass, got: %v", err)
	}
}

func TestExpandEnvSecret(t *testing.T) {
	t.Setenv("TEST_OPENQUASAR_KEY", "secret-admin-key-xyz")
	t.Setenv("TEST_DEV_TOKEN", "secret-token-abc")

	if got, err := expandEnvSecret("${TEST_OPENQUASAR_KEY}"); err != nil || got != "secret-admin-key-xyz" {
		t.Errorf("expandEnvSecret(${TEST_OPENQUASAR_KEY}) = %q, %v, want secret-admin-key-xyz, nil", got, err)
	}
	if got, err := expandEnvSecret("$TEST_DEV_TOKEN"); err != nil || got != "secret-token-abc" {
		t.Errorf("expandEnvSecret($TEST_DEV_TOKEN) = %q, %v, want secret-token-abc, nil", got, err)
	}
	if got, err := expandEnvSecret("literal-value"); err != nil || got != "literal-value" {
		t.Errorf("expandEnvSecret(literal-value) = %q, %v, want literal-value, nil", got, err)
	}

	// Missing env var must return error
	if _, err := expandEnvSecret("${NON_EXISTENT_VAR_123}"); err == nil {
		t.Errorf("expandEnvSecret for missing var expected error, got nil")
	}
	if _, err := expandEnvSecret("$NON_EXISTENT_VAR_456"); err == nil {
		t.Errorf("expandEnvSecret for missing var expected error, got nil")
	}
}

func TestMissingEnvSecretOnLoad(t *testing.T) {
	tmpDir := t.TempDir()

	// Missing admin key env var
	cfgPath1 := filepath.Join(tmpDir, "server1.yaml")
	os.WriteFile(cfgPath1, []byte("auth:\n  admin_key: \"${MISSING_ADMIN_KEY_1234}\"\n"), 0644)
	if _, err := Load(cfgPath1); err == nil {
		t.Fatalf("expected Load to fail when admin_key references missing env var")
	} else if !strings.Contains(err.Error(), "MISSING_ADMIN_KEY_1234") {
		t.Errorf("unexpected error message: %v", err)
	}

	// Missing device token env var
	cfgPath2 := filepath.Join(tmpDir, "server2.yaml")
	os.WriteFile(cfgPath2, []byte("auth:\n  devices:\n    dev1: \"${MISSING_DEVICE_TOKEN_5678}\"\n"), 0644)
	if _, err := Load(cfgPath2); err == nil {
		t.Fatalf("expected Load to fail when device token references missing env var")
	} else if !strings.Contains(err.Error(), "MISSING_DEVICE_TOKEN_5678") {
		t.Errorf("unexpected error message: %v", err)
	}
}

func TestPublicListenerRejectsEmptySecrets(t *testing.T) {
	// Public listener with empty admin_key must fail
	c1 := Default()
	c1.Listen = "0.0.0.0:8080"
	c1.Auth.AdminKey = ""
	c1.Auth.OpenRegistration = true
	if err := c1.Validate(); err == nil {
		t.Fatalf("expected validation error for empty admin_key on public listener")
	}

	// Public listener with whitespace admin_key must fail
	c2 := Default()
	c2.Listen = "192.168.1.50:8080"
	c2.Auth.AdminKey = "   "
	c2.Auth.OpenRegistration = true
	if err := c2.Validate(); err == nil {
		t.Fatalf("expected validation error for whitespace admin_key on public listener")
	}

	// Public listener with empty device token must fail
	c3 := Default()
	c3.Listen = "0.0.0.0:8080"
	c3.Auth.AdminKey = "secure-random-admin-key-999"
	c3.Auth.Devices["dev1"] = ""
	if err := c3.Validate(); err == nil {
		t.Fatalf("expected validation error for empty device token on public listener")
	}

	// Public listener with unexpanded env var must fail
	c4 := Default()
	c4.Listen = "0.0.0.0:8080"
	c4.Auth.AdminKey = "${STILL_UNEXPANDED_KEY}"
	if err := c4.Validate(); err == nil {
		t.Fatalf("expected validation error for unexpanded admin_key on public listener")
	}

	// Public listener with valid keys passes
	c5 := Default()
	c5.Listen = "0.0.0.0:8080"
	c5.Auth.AdminKey = "secure-random-admin-key-999"
	c5.Auth.Devices["dev1"] = "secure-device-token-111"
	if err := c5.Validate(); err != nil {
		t.Fatalf("expected valid public config to pass, got: %v", err)
	}
}

func TestVoiceProfileServerPresetsValid(t *testing.T) {
	profiles := []struct {
		file       string
		wantAI     bool
		asrBackend string
	}{
		{"server-local-fast.yaml", false, "vosk_local"},
		{"server-local-whisper-cpu.yaml", false, "whisper_cpp"},
		{"server-local-whisper-gpu.yaml", false, "whisper_cpp"},
		{"server-custom-ai.yaml", true, "vosk_local"},
	}
	for _, tc := range profiles {
		t.Run(tc.file, func(t *testing.T) {
			p := filepath.Join("..", "..", "..", "deployments", "voice-profiles", tc.file)
			cfg, err := Load(p)
			if err != nil {
				t.Fatalf("Load(%s): %v", p, err)
			}
			if cfg.AI.Enabled != tc.wantAI || cfg.ASR.Backend != tc.asrBackend {
				t.Fatalf("%s: ai=%v asr_backend=%q", tc.file, cfg.AI.Enabled, cfg.ASR.Backend)
			}
			if _, err := speech.NewASR(cfg.ASR); err != nil {
				t.Fatalf("%s: NewASR failed: %v", tc.file, err)
			}
			if _, err := speech.New(cfg.TTS); err != nil {
				t.Fatalf("%s: New TTS failed: %v", tc.file, err)
			}
		})
	}
}
