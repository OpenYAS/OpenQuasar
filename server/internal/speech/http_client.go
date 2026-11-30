package speech

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"time"

	"openquasar/server/internal/ai"
)

// newUpstreamClient validates an ASR/TTS endpoint URL, enforces SSRF protections,
// resolves optional API key env vars, and returns a hardened HTTP client.
func newUpstreamClient(
	baseURL, apiKeyEnv string,
	allowLoopback, allowPrivateIPs bool,
	allowedHosts []string,
	timeoutSec int,
	kind string,
) (endpoint *url.URL, key string, client *http.Client, err error) {
	endpoint, err = url.Parse(baseURL)
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil ||
		endpoint.RawQuery != "" || endpoint.Fragment != "" || endpoint.RawPath != "" {
		return nil, "", nil, errors.New("invalid " + kind + " upstream URL")
	}
	host := endpoint.Hostname()
	localLoopback := false
	if ip := net.ParseIP(host); ip != nil {
		localLoopback = ip.IsLoopback() && allowLoopback
	}
	allowExplicitHost := allowPrivateIPs && len(allowedHosts) > 0 && slices.Contains(allowedHosts, host)
	if endpoint.Scheme != "https" && !(endpoint.Scheme == "http" && localLoopback) {
		return nil, "", nil, errors.New(kind + " upstream requires HTTPS or explicit loopback HTTP")
	}
	if apiKeyEnv != "" {
		key = os.Getenv(apiKeyEnv)
		if key == "" {
			return nil, "", nil, errors.New("configured " + kind + " key environment variable is empty")
		}
	} else if !localLoopback && !allowExplicitHost {
		return nil, "", nil, errors.New(kind + " upstream key environment variable is required")
	}

	policy := ai.SSRFConfig{
		AllowPrivateIPs: allowPrivateIPs,
		AllowedHosts:    slices.Clone(allowedHosts),
	}
	if localLoopback && len(policy.AllowedHosts) == 0 {
		policy = ai.SSRFConfig{AllowPrivateIPs: true, AllowedHosts: []string{host}}
	}
	h := ai.NewSafeHTTPClient(policy, time.Duration(timeoutSec)*time.Second)
	if tr, ok := h.Transport.(*http.Transport); ok && tr != nil {
		tr.Proxy = nil
		if tr.MaxIdleConnsPerHost < 4 {
			tr.MaxIdleConnsPerHost = 4
		}
		if tr.IdleConnTimeout == 0 {
			tr.IdleConnTimeout = 90 * time.Second
		}
	}
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return endpoint, key, h, nil
}
