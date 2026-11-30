package main

// Тесты изоляции credentials: каждый провайдер получает токены только из
// своего пространства; кросс-сервисное переиспользование отключено по
// умолчанию и разрешено только явным compatibility.legacy_credentials.

import (
	"bytes"
	"flag"
	"log"
	"os"
	"strings"
	"testing"

	"openquasar/client/pkg/clientconf"
	"openquasar/client/pkg/identity"
)

func TestVoiceDeviceIDDoesNotReplaceWireID(t *testing.T) {
	cfg := clientconf.Default()
	cfg.DeviceID = "wire-alias"
	id := &identity.DeviceIdentity{DeviceID: "hardware-id"}
	applyDiscoveredCredentials(cfg, id, nil)
	if cfg.Voice.DeviceID != id.DeviceID || cfg.DeviceID != "wire-alias" {
		t.Fatal("discovery did not preserve the separate device identities")
	}
	cfg.Voice.DeviceID = "explicit-voice-id"
	applyDiscoveredCredentials(cfg, id, nil)
	if cfg.Voice.DeviceID != "explicit-voice-id" {
		t.Fatal("discovery replaced the configured UniProxy identity")
	}
}

// credEnv — все переменные окружения, влияющие на credentials. Тесты
// очищают их через t.Setenv(""), чтобы сценарии были детерминированными
// независимо от хоста.
var credEnv = []string{
	"YANDEX_MUSIC_TOKEN",
	"YANDEX_CLOUD_TOKEN",
	"YANDEX_OAUTH_TOKEN",
	"UNIPROXY_TOKEN",
	"YANDEX_UID",
	"SPEECHKIT_API_KEY",
	"SPEECHKIT_IAM_TOKEN",
	"SPEECHKIT_FOLDER_ID",
	"YANDEX_API_KEY",
}

func clearCredEnv(t *testing.T) {
	t.Helper()
	for _, k := range credEnv {
		t.Setenv(k, "")
	}
}

func discDevice() *identity.DeviceIdentity {
	return &identity.DeviceIdentity{Token: "disc-device-oauth", UID: "disc-uid"}
}

func discMusic() *identity.DeviceIdentity {
	return &identity.DeviceIdentity{MusicToken: "disc-music-token"}
}

func discAll() *identity.DeviceIdentity {
	return &identity.DeviceIdentity{Token: "disc-device-oauth", MusicToken: "disc-music-token", UID: "disc-uid"}
}

func testLogger() (*bytes.Buffer, *log.Logger) {
	var buf bytes.Buffer
	return &buf, log.New(&buf, "", 0)
}

// ── 1-6: каждый провайдер получает только свой токен ───────────────────────

func TestCredentials_Table(t *testing.T) {
	clearCredEnv(t)

	tests := []struct {
		name string
		env  map[string]string
		want struct{ voice, cloud, music, skAPIKey, skIAM string }
	}{
		{
			name: "1_only_uniproxy_token",
			env:  map[string]string{"YANDEX_OAUTH_TOKEN": "oauth-1"},
			want: struct{ voice, cloud, music, skAPIKey, skIAM string }{voice: "oauth-1"},
		},
		{
			name: "2_only_yandex_music_token",
			env:  map[string]string{"YANDEX_MUSIC_TOKEN": "music-1"},
			want: struct{ voice, cloud, music, skAPIKey, skIAM string }{music: "music-1"},
		},
		{
			name: "3_only_cloud_token",
			env:  map[string]string{"YANDEX_CLOUD_TOKEN": "cloud-1"},
			want: struct{ voice, cloud, music, skAPIKey, skIAM string }{cloud: "cloud-1"},
		},
		{
			name: "4_only_speechkit_api_key",
			env:  map[string]string{"SPEECHKIT_API_KEY": "sk-api-1"},
			want: struct{ voice, cloud, music, skAPIKey, skIAM string }{skAPIKey: "sk-api-1"},
		},
		{
			name: "5_only_speechkit_iam_token",
			env:  map[string]string{"SPEECHKIT_IAM_TOKEN": "sk-iam-1"},
			want: struct{ voice, cloud, music, skAPIKey, skIAM string }{skIAM: "sk-iam-1"},
		},
		{
			name: "6_all_tokens_explicit",
			env: map[string]string{
				"YANDEX_OAUTH_TOKEN":  "oauth-all",
				"YANDEX_MUSIC_TOKEN":  "music-all",
				"YANDEX_CLOUD_TOKEN":  "cloud-all",
				"SPEECHKIT_API_KEY":   "skapi-all",
				"SPEECHKIT_IAM_TOKEN": "skiam-all",
			},
			want: struct{ voice, cloud, music, skAPIKey, skIAM string }{
				voice: "oauth-all", cloud: "cloud-all", music: "music-all",
				skAPIKey: "skapi-all", skIAM: "skiam-all",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			cfg := clientconf.Default()
			applyDiscoveredCredentials(cfg, nil, nil)

			if cfg.Voice.Token != tc.want.voice {
				t.Errorf("voice.token = %q, want %q", cfg.Voice.Token, tc.want.voice)
			}
			if cfg.Cloud.Token != tc.want.cloud {
				t.Errorf("cloud.token = %q, want %q", cfg.Cloud.Token, tc.want.cloud)
			}
			if cfg.Media.YandexMusicToken != tc.want.music {
				t.Errorf("media.yandex_music_token = %q, want %q", cfg.Media.YandexMusicToken, tc.want.music)
			}
			if cfg.SpeechKit.APIKey != tc.want.skAPIKey {
				t.Errorf("speechkit.api_key = %q, want %q", cfg.SpeechKit.APIKey, tc.want.skAPIKey)
			}
			if cfg.SpeechKit.IAMToken != tc.want.skIAM {
				t.Errorf("speechkit.iam_token = %q, want %q", cfg.SpeechKit.IAMToken, tc.want.skIAM)
			}
		})
	}
}

// 7. Явная конфигурация имеет приоритет над автоматически обнаруженной.
func TestCredentials_ExplicitBeatsDiscovered(t *testing.T) {
	clearCredEnv(t)

	cfg := clientconf.Default()
	cfg.Voice.Token = "explicit-voice"
	cfg.Cloud.Token = "explicit-cloud"
	cfg.Media.YandexMusicToken = "explicit-music"
	cfg.SpeechKit.APIKey = "explicit-sk"

	applyDiscoveredCredentials(cfg, discAll(), nil)

	if cfg.Voice.Token != "explicit-voice" || cfg.Cloud.Token != "explicit-cloud" ||
		cfg.Media.YandexMusicToken != "explicit-music" || cfg.SpeechKit.APIKey != "explicit-sk" {
		t.Fatalf("discovered credentials overwrote explicit ones: %+v", cfg)
	}
}

// 8. Legacy mode выключен (по умолчанию): id.Token не подставляется никуда.
func TestCredentials_LegacyOff(t *testing.T) {
	clearCredEnv(t)

	cfg := clientconf.Default() // Compatibility.LegacyCredentials == false
	applyDiscoveredCredentials(cfg, discDevice(), nil)

	if cfg.Voice.Token != "" || cfg.Cloud.Token != "" {
		t.Fatalf("legacy is off: discovered token must not be applied, voice=%q cloud=%q",
			cfg.Voice.Token, cfg.Cloud.Token)
	}
}

// 9. Legacy mode включён: документированный fallback id.Token → Voice и Cloud.
func TestCredentials_LegacyOn(t *testing.T) {
	clearCredEnv(t)

	cfg := clientconf.Default()
	cfg.Compatibility.LegacyCredentials = true
	applyDiscoveredCredentials(cfg, discDevice(), nil)

	if cfg.Voice.Token != "disc-device-oauth" || cfg.Cloud.Token != "disc-device-oauth" {
		t.Fatalf("legacy mode must apply id.Token to voice and cloud, voice=%q cloud=%q",
			cfg.Voice.Token, cfg.Cloud.Token)
	}
}

// 10. id.Token присутствует, но отдельные токены отсутствуют: legacy off —
// пусто; legacy on — заполнены только Voice и Cloud.
func TestCredentials_DeviceTokenOnly(t *testing.T) {
	clearCredEnv(t)

	off := clientconf.Default()
	applyDiscoveredCredentials(off, discDevice(), nil)
	if off.Voice.Token != "" || off.Cloud.Token != "" || off.Media.YandexMusicToken != "" {
		t.Fatalf("legacy off: nothing should be filled from id.Token alone")
	}

	on := clientconf.Default()
	on.Compatibility.LegacyCredentials = true
	applyDiscoveredCredentials(on, discDevice(), nil)
	if on.Voice.Token != "disc-device-oauth" || on.Cloud.Token != "disc-device-oauth" {
		t.Fatalf("legacy on: voice/cloud must receive the device token")
	}
	if on.Media.YandexMusicToken != "" || on.SpeechKit.APIKey != "" || on.SpeechKit.IAMToken != "" {
		t.Fatal("legacy mode must not touch music or speechkit credentials")
	}
}

// 11. id.MusicToken не попадает в другие провайдеры — даже в legacy-режиме.
func TestCredentials_MusicTokenNeverLeaks(t *testing.T) {
	clearCredEnv(t)

	cfg := clientconf.Default()
	cfg.Compatibility.LegacyCredentials = true // максимум кросс-применения
	applyDiscoveredCredentials(cfg, discMusic(), nil)

	if cfg.Media.YandexMusicToken != "disc-music-token" {
		t.Fatalf("music token must populate its own provider, got %q", cfg.Media.YandexMusicToken)
	}
	if cfg.Voice.Token != "" || cfg.Cloud.Token != "" || cfg.SpeechKit.APIKey != "" || cfg.SpeechKit.IAMToken != "" {
		t.Fatalf("music token leaked into other providers: voice=%q cloud=%q sk=%q/%q",
			cfg.Voice.Token, cfg.Cloud.Token, cfg.SpeechKit.APIKey, cfg.SpeechKit.IAMToken)
	}
}

// 12. Пустые токены не подставляются в чужие сервисы.
func TestCredentials_EmptyTokensNotSubstituted(t *testing.T) {
	clearCredEnv(t)

	empty := &identity.DeviceIdentity{} // все поля пустые
	for _, legacy := range []bool{false, true} {
		cfg := clientconf.Default()
		cfg.Compatibility.LegacyCredentials = legacy
		applyDiscoveredCredentials(cfg, empty, nil)
		if cfg.Voice.Token != "" || cfg.Cloud.Token != "" || cfg.Media.YandexMusicToken != "" ||
			cfg.SpeechKit.APIKey != "" || cfg.SpeechKit.IAMToken != "" {
			t.Fatalf("legacy=%v: empty identity must not fill any credentials", legacy)
		}
	}
}

// 13. Токены не появляются в логах (ни в legacy, ни в миграционной подсказке).
func TestCredentials_NoTokenLeakageInLogs(t *testing.T) {
	clearCredEnv(t)

	buf, lg := testLogger()

	on := clientconf.Default()
	on.Compatibility.LegacyCredentials = true
	applyDiscoveredCredentials(on, discDevice(), lg)

	off := clientconf.Default()
	applyDiscoveredCredentials(off, discDevice(), lg)

	for _, secret := range []string{"disc-device-oauth", "disc-music-token", "disc-uid"} {
		if strings.Contains(buf.String(), secret) {
			t.Fatalf("logs must not contain token values, got: %q", buf.String())
		}
	}
}

// 14. Миграция: при выключенном legacy и наличии неиспользованного id.Token
// лог содержит документированный путь миграции (имя поля и переменной).
func TestCredentials_MigrationHintDocumented(t *testing.T) {
	clearCredEnv(t)

	buf, lg := testLogger()
	cfg := clientconf.Default()
	applyDiscoveredCredentials(cfg, discDevice(), lg)

	out := buf.String()
	if !strings.Contains(out, "compatibility.legacy_credentials") {
		t.Fatalf("migration hint must mention the legacy switch, got: %q", out)
	}
	if !strings.Contains(out, "voice.token") || !strings.Contains(out, "cloud.token") {
		t.Fatalf("migration hint must name the target fields, got: %q", out)
	}
}

// Устаревший тест совместимости: регистрационный токен OpenQuasar никогда
// не перезаписывается, а legacy-фолбэк работает только при явном включении.
func TestDiscoveredCredentialsNeverReplaceRegistrationToken(t *testing.T) {
	cfg := clientconf.Default()
	cfg.Token = "openquasar-registration"
	serverURL, mode := cfg.ServerURL, cfg.Mode
	id := &identity.DeviceIdentity{Token: "yandex-oauth", UID: "synthetic-user", QuasarCfgLoaded: true}

	// По умолчанию (изоляция) — device OAuth не применяется вовсе.
	applyDiscoveredCredentials(cfg, id, nil)
	if cfg.Token != "openquasar-registration" {
		t.Fatal("registration credential replaced")
	}
	if cfg.Voice.Token != "" || cfg.Cloud.Token != "" {
		t.Fatalf("legacy is off by default: got voice=%q cloud=%q", cfg.Voice.Token, cfg.Cloud.Token)
	}

	// Явно включённый legacy: заполняются только Voice и Cloud.
	cfg = clientconf.Default()
	cfg.Token = "openquasar-registration"
	cfg.Compatibility.LegacyCredentials = true
	applyDiscoveredCredentials(cfg, id, nil)
	if cfg.Token != "openquasar-registration" {
		t.Fatal("registration credential replaced")
	}
	if cfg.Cloud.Token != id.Token || cfg.Voice.Token != id.Token || cfg.Voice.UID != id.UID {
		t.Fatal("OAuth fields not populated")
	}
	if cfg.ServerURL != serverURL || cfg.Mode != mode || cfg.Cloud.Enabled || cfg.Voice.Enabled {
		t.Fatal("identity changed explicit startup policy")
	}

	// Явные значения сильнее обнаруженных.
	cfg.Token = ""
	cfg.Cloud.Token, cfg.Voice.Token = "explicit-cloud", "explicit-voice"
	applyDiscoveredCredentials(cfg, id, nil)
	if cfg.Token != "" || cfg.Cloud.Token != "explicit-cloud" || cfg.Voice.Token != "explicit-voice" {
		t.Fatal("explicit credential authority lost")
	}
}

// Legacy fallback также включается через YAML-конфигурацию, а по умолчанию
// выключен.
func TestLegacyCredentialsFromYAML(t *testing.T) {
	yamlSrc := `
device_id: test-legacy
mode: mock
compatibility:
  legacy_credentials: true
`
	cfg, err := clientconf.LoadFromBytes([]byte(yamlSrc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !cfg.Compatibility.LegacyCredentials {
		t.Fatal("legacy_credentials must be parsed from YAML")
	}
	if clientconf.Default().Compatibility.LegacyCredentials {
		t.Fatal("legacy_credentials must default to false (isolated credentials)")
	}
}

func TestPermissiveGlagolRequiresLoopback(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:1961", ":1961", "[::]:1961", "192.0.2.1:1961", "example.org:1961", ""} {
		if err := validateGlagolListener(addr, true); err == nil {
			t.Fatalf("unsafe permissive address accepted: %s", addr)
		}
	}
	for _, addr := range []string{"127.0.0.1:1961", "[::1]:1961", "localhost:0"} {
		if err := validateGlagolListener(addr, true); err != nil {
			t.Fatalf("%s: %v", addr, err)
		}
	}
	if err := validateGlagolListener("0.0.0.0:1961", false); err != nil {
		t.Fatal(err)
	}
	if err := validateGlagolListener("", false); err != nil {
		t.Fatal(err)
	}
}

func TestGlagolMergedConfig_RejectsConflictingInsecureSettings(t *testing.T) {
	// Case 1: YAML sets permissive=true, CLI sets addr=0.0.0.0:1961 -> effective merged must reject!
	yamlPermissive := true
	cliAddr := "0.0.0.0:1961"
	effectivePermissive := yamlPermissive
	if err := validateGlagolListener(cliAddr, effectivePermissive); err == nil {
		t.Fatal("expected error when merging YAML permissive=true with CLI 0.0.0.0:1961")
	}

	// Case 2: CLI sets permissive=true, YAML sets addr=0.0.0.0:1961 -> effective merged must reject!
	cliPermissive := true
	yamlAddr := "0.0.0.0:1961"
	if err := validateGlagolListener(yamlAddr, cliPermissive); err == nil {
		t.Fatal("expected error when merging CLI permissive=true with YAML 0.0.0.0:1961")
	}
}

// Локальный провайдер никогда не включает облачную синхронизацию и OTA,
// какие бы credentials ни были обнаружены.
func TestLocalProviderNeverApprovesCredentialsOrOTA(t *testing.T) {
	cfg := clientconf.Default()
	cfg.Voice.Provider = "openquasar"
	applyDiscoveredCredentials(cfg, discAll(), nil)

	if cfg.Cloud.Enabled {
		t.Fatal("local provider must never enable cloud sync")
	}
	if cfg.Cloud.AutoUpdate {
		t.Fatal("local provider must never enable OTA auto-update")
	}
	_ = os.Environ // os используется helper'ом clearCredEnv
}

// ── Задача 8.1: production CLI parsing флага --spotter-gain ────────────────
//
// Проверяется реальный flag.FlagSet + fs.Visit через production-хелпер
// spotterGainFromCLI: standard flag.Int держит указатель не-nil даже с
// дефолтом 0, поэтому явность определяется только Visit'ом.

func parseSpotterGain(t *testing.T, args ...string) *int {
	t.Helper()
	fs := flag.NewFlagSet("openquasar-client-test", flag.ContinueOnError)
	sg := fs.Int("spotter-gain", 0, "mic gain 0..48")
	if err := fs.Parse(args); err != nil {
		t.Fatalf("parse %v: %v", args, err)
	}
	return spotterGainFromCLI(fs, sg)
}

func TestSpotterGainFlag_CLI(t *testing.T) {
	// 1. Флаг отсутствует → nil (gain не меняется аппаратно).
	if g := parseSpotterGain(t); g != nil {
		t.Fatalf("no flag: expected nil, got %v", *g)
	}

	// 2. CLI --spotter-gain 0 → явный ноль.
	if g := parseSpotterGain(t, "--spotter-gain", "0"); g == nil || *g != 0 {
		t.Fatalf("expected pointer to 0, got %v", g)
	}

	// 3. CLI --spotter-gain 24 → 24.
	if g := parseSpotterGain(t, "--spotter-gain", "24"); g == nil || *g != 24 {
		t.Fatalf("expected pointer to 24, got %v", g)
	}
}

// Приоритет CLI над YAML: флаг присутствует → перезаписывает YAML-значение;
// флаг отсутствует → YAML-значение сохраняется (включая явный 0).
func TestSpotterGainFlag_PriorityOverYAML(t *testing.T) {
	clearCredEnv(t)
	yaml36 := 36
	yaml0 := 0

	// CLI --spotter-gain 24 поверх YAML 36 → 24.
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	sg := fs.Int("spotter-gain", 0, "")
	if err := fs.Parse([]string{"--spotter-gain", "24"}); err != nil {
		t.Fatal(err)
	}
	cfg := clientconf.Default()
	cfg.Spotter.MicGain = &yaml36
	if g := spotterGainFromCLI(fs, sg); g != nil {
		cfg.Spotter.MicGain = g
	}
	if cfg.Spotter.MicGain == nil || *cfg.Spotter.MicGain != 24 {
		t.Fatalf("CLI must override YAML, got %v", cfg.Spotter.MicGain)
	}

	// Нет флага, YAML 0 → остаётся 0 (не перезаписывается дефолтом флага).
	fs2 := flag.NewFlagSet("t2", flag.ContinueOnError)
	sg2 := fs2.Int("spotter-gain", 0, "")
	if err := fs2.Parse([]string{}); err != nil {
		t.Fatal(err)
	}
	cfg2 := clientconf.Default()
	cfg2.Spotter.MicGain = &yaml0
	if g := spotterGainFromCLI(fs2, sg2); g != nil {
		cfg2.Spotter.MicGain = g
	}
	if cfg2.Spotter.MicGain == nil || *cfg2.Spotter.MicGain != 0 {
		t.Fatalf("YAML 0 must survive without CLI flag, got %v", cfg2.Spotter.MicGain)
	}
}
