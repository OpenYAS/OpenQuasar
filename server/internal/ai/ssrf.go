package ai

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"openquasar/pkg/netguard"
)

// SSRFConfig configures outbound AI/speech HTTP SSRF safeguards.
type SSRFConfig struct {
	AllowPrivateIPs bool     // permit RFC1918/loopback hosts when explicitly allowed
	AllowedHosts    []string // optional whitelist of allowed hostnames/wildcards
}

// NewSafeHTTPClient creates a bounded *http.Client using single-lookup DNS
// resolution + IP-pinned DialContext, disabled proxies, and redirect checks.
func NewSafeHTTPClient(cfg SSRFConfig, timeout time.Duration) *http.Client {
	return netguard.NewSafeHTTPClient(netguard.URLOptions{
		IP: netguard.IPOptions{
			AllowPrivateIPs: cfg.AllowPrivateIPs,
			AllowLoopback:   cfg.AllowPrivateIPs,
		},
		AllowedHosts: cfg.AllowedHosts,
		MaxRedirects: 5,
	}, timeout)
}

// ValidateEndpointURL checks provider URL syntax and protocol scheme.
func ValidateEndpointURL(rawURL string) (*url.URL, error) {
	if strings.TrimSpace(rawURL) == "" {
		return nil, fmt.Errorf("URL cannot be empty")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("unsupported protocol scheme %q (only http and https allowed)", u.Scheme)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("URL host cannot be empty")
	}
	return u, nil
}
