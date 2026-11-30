package quasarcfg

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"openquasar/pkg/rootca"
)

func TestParseOriginalQuasarCfg(t *testing.T) {
	// Ищем оригинальный quasar.cfg в корне проекта или по переменной окружения
	candidates := []string{
		os.Getenv("QUASAR_CFG_PATH"),
		"../../quasar.cfg",
		"../../../quasar.cfg",
	}

	var path string
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			path = c
			break
		}
	}

	if path == "" {
		t.Skip("quasar.cfg not found locally, skipping")
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	// 1. aliced UniProxy
	if cfg.Aliced.UniProxyUrl != "wss://uniproxy.alice.yandex.net/uni.ws" {
		t.Errorf("uniProxyUrl: got %q", cfg.Aliced.UniProxyUrl)
	}
	if cfg.Aliced.UniProxyQuicUrl != "uniproxy-quic.alice.yandex.net:8443/uni.ws" {
		t.Errorf("uniProxyQuicUrl: got %q", cfg.Aliced.UniProxyQuicUrl)
	}

	// 2. arpc_client
	if cfg.ArpcClient.ServerUrl != "https://rpc.alice.yandex.net" {
		t.Errorf("arpc_client.server_url: got %q", cfg.ArpcClient.ServerUrl)
	}

	// 3. common backendUrl
	if cfg.Common.BackendUrl != "https://quasar.yandex.net" {
		t.Errorf("backendUrl: got %q", cfg.Common.BackendUrl)
	}

	// 4. authd
	if cfg.Authd.DeviceName != "Яндекс.Станция Лайт" {
		t.Errorf("deviceName: got %q", cfg.Authd.DeviceName)
	}
	if cfg.Authd.Port != 9878 {
		t.Errorf("authd port: got %d", cfg.Authd.Port)
	}
	if cfg.Authd.CodeUrl != "https://mobileproxy.passport.yandex.net" {
		t.Errorf("codeUrl: got %q", cfg.Authd.CodeUrl)
	}
	if cfg.Authd.LoginUrl != "https://login.yandex.ru" {
		t.Errorf("loginUrl: got %q", cfg.Authd.LoginUrl)
	}
	if cfg.Authd.PassportUrl != "https://oauth.yandex.ru" {
		t.Errorf("passportUrl: got %q", cfg.Authd.PassportUrl)
	}

	// 5. glagold
	if cfg.Glagold.ExternalPort != 1961 {
		t.Errorf("glagold externalPort: got %d", cfg.Glagold.ExternalPort)
	}
	if cfg.Glagold.Port != 9899 {
		t.Errorf("glagold internal port: got %d", cfg.Glagold.Port)
	}

	// 6. version
	if cfg.Common.SoftwareVersion != "0.369.1.24.4711827654.20260928.297" {
		t.Errorf("softwareVersion: got %q", cfg.Common.SoftwareVersion)
	}
}

func TestParseAccountStorage(t *testing.T) {
	tmpDir := t.TempDir()
	datPath := filepath.Join(tmpDir, "account_storage.dat")
	content := ">y0__testOAuthTokenSample000111222333444555\n$2:AAA:StationEmuFakeXToken:205743854\n"
	if err := os.WriteFile(datPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	info, err := ParseAccountStorage(datPath)
	if err != nil {
		t.Fatalf("ParseAccountStorage: %v", err)
	}
	if !info.Present {
		t.Fatal("expected present")
	}
	if info.XToken != "$2:AAA:StationEmuFakeXToken:205743854" {
		t.Errorf("XToken mismatch: %s", info.XToken)
	}
	if info.Token != ">y0__testOAuthTokenSample000111222333444555" {
		t.Errorf("Token mismatch: %s", info.Token)
	}
}

func TestParseAccountStorage_AdjacentFieldsNotCaptured(t *testing.T) {
	tmpDir := t.TempDir()
	datPath := filepath.Join(tmpDir, "json_account_storage.dat")
	content := `{"oauth_token":"y0__cleanOAuthToken12345","extra_field":"should_not_be_eaten"}`
	if err := os.WriteFile(datPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	info, err := ParseAccountStorage(datPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Token != "y0__cleanOAuthToken12345" {
		t.Fatalf("expected token y0__cleanOAuthToken12345, got %q", info.Token)
	}
}

func TestMaskIdentifier(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"a", "****"},
		{"abcd", "****"},
		{"abcde", "ab****de"},
		{"12345678", "12****78"},
		{"123456789", "1234****6789"},
		{"y0__cleanOAuthToken12345", "y0__****2345"},
	}
	for _, tc := range cases {
		got := MaskIdentifier(tc.in)
		if got != tc.want {
			t.Errorf("MaskIdentifier(%q) = %q; want %q", tc.in, got, tc.want)
		}
	}

	acc := &AccountInfo{Token: ">y0__cleanOAuthToken12345"}
	if acc.CleanToken() != "y0__cleanOAuthToken12345" {
		t.Fatalf("CleanToken failed: %s", acc.CleanToken())
	}
	if acc.MaskedToken() != "y0__****2345" {
		t.Fatalf("MaskedToken failed: %s", acc.MaskedToken())
	}
}

func TestParseAccountStorageDirectFields(t *testing.T) {
	if _, err := os.Stat("../../bin/test_acc.dat"); err != nil {
		t.Skip("test_acc.dat not found")
	}
	info, err := ParseAccountStorage("../../bin/test_acc.dat")
	if err != nil {
		t.Fatalf("ParseAccountStorage: %v", err)
	}
	if info.UID != "205743854" {
		t.Errorf("UID: got %q, want 205743854", info.UID)
	}
	if !strings.HasPrefix(info.Token, "y0__") {
		t.Errorf("Token: got %q", info.Token)
	}
	if !strings.HasPrefix(info.MusicToken, "y0__") {
		t.Errorf("MusicToken: got %q", info.MusicToken)
	}
	if !strings.HasPrefix(info.XToken, "2:AAA:") {
		t.Errorf("XToken: got %q", info.XToken)
	}
}

func TestDefaultRootCAs_CacheAndEnvOverride(t *testing.T) {
	t.Setenv("CA_CERTIFICATES", "")
	g1 := rootca.DefaultCache.Generation()
	p1 := DefaultRootCAs()
	g2 := rootca.DefaultCache.Generation()
	p2 := DefaultRootCAs()
	if p1 == nil || p2 == nil || !p1.Equal(p2) {
		t.Fatal("expected repeated DefaultRootCAs calls with identical env to return equal pools")
	}
	if rootca.DefaultCache.Generation() != g2 || g2 == 0 {
		t.Fatalf("expected cached DefaultRootCAs call to reuse pool without rebuilding (%d -> %d)", g2, rootca.DefaultCache.Generation())
	}
	_ = g1

	custom := filepath.Join(t.TempDir(), "custom-ca.pem")
	if err := os.WriteFile(custom, []byte{}, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CA_CERTIFICATES", custom)
	p3 := DefaultRootCAs()
	if p3 == nil || rootca.DefaultCache.Generation() == g2 {
		t.Fatal("expected changing CA_CERTIFICATES to rebuild cached root pool")
	}
}
