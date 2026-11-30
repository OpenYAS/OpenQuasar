package api

import (
	"crypto/tls"
	"net/http/httptest"
	"testing"
)

func TestSettingsTransportIgnoresForwardedHeaders(t *testing.T) {
	r := httptest.NewRequest("GET", "http://test/api/v1/ws", nil)
	r.RemoteAddr = "192.0.2.1:4444"
	r.Header.Set("X-Forwarded-For", "127.0.0.1")
	r.Header.Set("X-Forwarded-Proto", "https")
	if settingsTrustedConnection(r) {
		t.Fatal("untrusted headers enabled settings writes")
	}
	r.TLS = &tls.ConnectionState{}
	if !settingsTrustedConnection(r) {
		t.Fatal("TLS transport denied")
	}
	r.TLS = nil
	r.RemoteAddr = "[::1]:4444"
	if !settingsTrustedConnection(r) {
		t.Fatal("loopback denied")
	}
}
