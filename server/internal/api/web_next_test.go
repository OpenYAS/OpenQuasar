package api

import (
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

func TestEmbeddedPanelV2(t *testing.T) {
	server, _ := newStack(t)
	read := func(path string) (string, http.Header) {
		t.Helper()
		response, err := server.Client().Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("%s: HTTP %d %v", path, response.StatusCode, err)
		}
		return string(body), response.Header
	}
	for _, mount := range []string{"/panel/", "/panel/next"} {
		index, header := read(mount)
		if !strings.Contains(index, `href="/panel/source"`) {
			t.Fatalf("%s: missing source offer", mount)
		}
		if !strings.Contains(header.Get("Content-Security-Policy"), "script-src 'self'") ||
			strings.Contains(header.Get("Content-Security-Policy"), "'unsafe-inline'") {
			t.Fatalf("%s: missing strict panel CSP", mount)
		}
		script := regexp.MustCompile(`src="\./(assets/index-[^"]+\.js)"`).FindStringSubmatch(index)
		if len(script) != 2 {
			t.Fatalf("%s: missing versioned relative entry point", mount)
		}
		base := strings.TrimSuffix(mount, "/") + "/"
		asset, assetHeaders := read(base + script[1])
		if len(asset) < 1000 || !strings.Contains(assetHeaders.Get("Content-Type"), "javascript") {
			t.Fatalf("%s: invalid embedded application asset", mount)
		}
		for _, marker := range []string{
			"display.setText", "led.setRGB", "audio.setMute", "timers.set",
			"commands/batch", "integrations/homeassistant",
			"Управление и железо", "Будильники и таймеры", "Голос и Spotter",
			"AI-провайдеры", "Профили ассистента", "AI Chat Playground",
			"Серверные плагины", "Request Inspector", "Журнал событий", "Настройки сервера",
		} {
			if !strings.Contains(asset, marker) {
				t.Fatalf("%s: embedded Svelte bundle missing %q", mount, marker)
			}
		}
	}
	noRedirect := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	for _, legacyPath := range []string{"/panel/legacy", "/panel/legacy/", "/panel/legacy/app.js"} {
		resp, err := noRedirect.Get(server.URL + legacyPath)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusMovedPermanently || resp.Header.Get("Location") != "/panel/" {
			t.Fatalf("%s: expected 301 redirect to /panel/, got HTTP %d Location=%q", legacyPath, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
}

func TestPanelCorrespondingSource(t *testing.T) {
	const sourceURL = "https://example.org/releases/build-123/source.zip"
	for _, tc := range []struct {
		name string
		url  string
		code int
	}{
		{"configured", sourceURL, http.StatusFound},
		{"missing", "", http.StatusServiceUnavailable},
		{"unsafe scheme", "javascript:alert(1)", http.StatusServiceUnavailable},
		{"credentials", "https://user:secret@example.org/source.zip", http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("OPENQUASAR_CORRESPONDING_SOURCE_URL", tc.url)
			server, _ := newStack(t)
			client := server.Client()
			client.CheckRedirect = func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			}
			resp, err := client.Get(server.URL + "/panel/source")
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tc.code {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.code)
			}
			if tc.code == http.StatusFound && resp.Header.Get("Location") != sourceURL {
				t.Fatal("source redirect does not target the configured build archive")
			}
		})
	}
}
