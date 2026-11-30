// Package netguard provides shared SSRF protection with single-lookup DNS
// resolution, IP-pinned DialContext (closing TOCTOU DNS rebinding), bounded
// transport timeouts, proxy disabling, and redirect validation.
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ErrSSRFBlocked is returned (via fmt %w wrapping) whenever an IP, hostname,
// URL scheme, credentials, proxy, or redirect violates SSRF policy.
var ErrSSRFBlocked = errors.New("SSRF: connection blocked by SSRF protection")

// Resolver abstracts DNS lookup for production and deterministic SSRF tests.
type Resolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// IPOptions controls which non-public IP classes are allowed.
// Multicast, unspecified, link-local (cloud metadata 169.254.0.0/16, fe80::/10),
// and reserved/tunnel blocks are always rejected.
type IPOptions struct {
	AllowPrivateIPs bool
	AllowLoopback   bool
}

// URLOptions configures SSRF validation and pinned HTTP transport behavior.
type URLOptions struct {
	IP            IPOptions
	AllowedHosts  []string
	MaxRedirects  int
	Resolver      Resolver
	DialTimeout   time.Duration
	HeaderTimeout time.Duration
}

var (
	cidrsAlwaysBlocked []*net.IPNet
	cidrsPrivate       []*net.IPNet
)

func init() {
	mustAdd := func(target *[]*net.IPNet, list []string) {
		for _, s := range list {
			_, block, err := net.ParseCIDR(s)
			if err == nil {
				*target = append(*target, block)
			}
		}
	}
	mustAdd(&cidrsAlwaysBlocked, []string{
		"0.0.0.0/8",          // "This" network (RFC 1122)
		"169.254.0.0/16",     // Link-local / cloud metadata (RFC 3927)
		"192.0.0.0/24",       // IETF protocol assignments
		"192.0.2.0/24",       // TEST-NET-1
		"198.51.100.0/24",    // TEST-NET-2
		"203.0.113.0/24",     // TEST-NET-3
		"240.0.0.0/4",        // Reserved / Class E
		"255.255.255.255/32", // Limited broadcast
		"fe80::/10",          // IPv6 link-local
		"64:ff9b::/96",       // NAT64 (RFC 6052)
		"2001::/32",          // Teredo
		"2002::/16",          // 6to4 (may embed private/loopback v4)
		"2001:db8::/32",      // Documentation IPv6
	})
	mustAdd(&cidrsPrivate, []string{
		"10.0.0.0/8",     // RFC 1918
		"100.64.0.0/10",  // Carrier-Grade NAT (RFC 6598)
		"172.16.0.0/12",  // RFC 1918
		"192.168.0.0/16", // RFC 1918
		"198.18.0.0/15",  // Benchmarking (RFC 2544)
		"fc00::/7",       // IPv6 ULA
	})
}

func inCIDRs(ip net.IP, blocks []*net.IPNet) bool {
	for _, block := range blocks {
		if block.Contains(ip) {
			return true
		}
	}
	return false
}

// IsBlockedIP reports whether ip must be rejected under opts.
// IPv4-mapped IPv6 addresses (e.g. ::ffff:127.0.0.1) are unwrapped first.
func IsBlockedIP(ip net.IP, opts IPOptions) bool {
	if ip == nil || ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() || ip.IsLinkLocalMulticast() {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
	}
	if ip.IsLinkLocalUnicast() || inCIDRs(ip, cidrsAlwaysBlocked) {
		return true
	}
	if ip.IsLoopback() {
		return !opts.AllowLoopback
	}
	if ip.IsPrivate() || inCIDRs(ip, cidrsPrivate) {
		return !opts.AllowPrivateIPs
	}
	return false
}

// IsPrivateOrSpecialIP reports whether ip falls into loopback, private,
// link-local, multicast, or special-purpose reserved ranges.
func IsPrivateOrSpecialIP(ip net.IP) bool {
	return IsBlockedIP(ip, IPOptions{})
}

func normalizeHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

func hostAllowed(host string, allowedHosts []string) bool {
	if len(allowedHosts) == 0 {
		return true
	}
	h := normalizeHost(host)
	for _, entry := range allowedHosts {
		pat := normalizeHost(entry)
		if pat == "" {
			continue
		}
		if h == pat {
			return true
		}
		if strings.HasPrefix(pat, "*.") {
			suffix := strings.TrimPrefix(pat, "*")
			if len(h) > len(suffix) && strings.HasSuffix(h, suffix) {
				return true
			}
		}
	}
	return false
}

// ValidateURL parses rawURL, checks scheme/credentials/port/AllowedHosts,
// resolves DNS using opts.Resolver (or net.DefaultResolver), and verifies every
// returned IP passes !IsBlockedIP.
func ValidateURL(ctx context.Context, rawURL string, opts URLOptions) (*url.URL, []net.IP, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, nil, fmt.Errorf("%w: invalid URL: %v", ErrSSRFBlocked, err)
	}
	if !u.IsAbs() {
		return nil, nil, fmt.Errorf("%w: non-absolute URL rejected", ErrSSRFBlocked)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, nil, fmt.Errorf("%w: unsupported URL scheme %q (only http/https allowed)", ErrSSRFBlocked, u.Scheme)
	}
	if u.User != nil {
		return nil, nil, fmt.Errorf("%w: userinfo in URL is not allowed", ErrSSRFBlocked)
	}
	host := u.Hostname()
	if host == "" {
		return nil, nil, fmt.Errorf("%w: missing host", ErrSSRFBlocked)
	}
	if portStr := u.Port(); portStr != "" {
		p, err := strconv.Atoi(portStr)
		if err != nil || p < 1 || p > 65535 {
			return nil, nil, fmt.Errorf("%w: invalid port %q", ErrSSRFBlocked, portStr)
		}
	}
	ips, err := ResolveAndCheckHost(ctx, host, opts)
	if err != nil {
		return nil, nil, err
	}
	return u, ips, nil
}

// ResolveAndCheckHost validates host against AllowedHosts and resolves+checks
// every returned IP against opts.IP.
func ResolveAndCheckHost(ctx context.Context, host string, opts URLOptions) ([]net.IP, error) {
	host = strings.TrimSpace(host)
	if host == "" {
		return nil, fmt.Errorf("%w: missing host", ErrSSRFBlocked)
	}
	if !hostAllowed(host, opts.AllowedHosts) {
		return nil, fmt.Errorf("%w: host %q is not in AllowedHosts whitelist", ErrSSRFBlocked, host)
	}
	// Strip IPv6 zone if present on literal.
	cleanHost := host
	if i := strings.IndexByte(cleanHost, '%'); i >= 0 {
		cleanHost = cleanHost[:i]
	}
	if ip := net.ParseIP(cleanHost); ip != nil {
		if IsBlockedIP(ip, opts.IP) {
			return nil, fmt.Errorf("%w: access to private IP %s is denied", ErrSSRFBlocked, ip)
		}
		return []net.IP{ip}, nil
	}

	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
	}

	res := opts.Resolver
	if res == nil {
		res = net.DefaultResolver
	}
	addrs, err := res.LookupIPAddr(ctx, normalizeHost(host))
	if err != nil {
		return nil, fmt.Errorf("SSRF: DNS resolution failed for %q: %w", host, err)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("SSRF: host %q resolved to zero addresses", host)
	}

	valid := make([]net.IP, 0, len(addrs))
	for _, addr := range addrs {
		if IsBlockedIP(addr.IP, opts.IP) {
			return nil, fmt.Errorf("%w: host %q resolved to private IP %s", ErrSSRFBlocked, host, addr.IP)
		}
		valid = append(valid, addr.IP)
	}
	return valid, nil
}

// NewPinnedTransport returns an HTTP transport with proxies disabled, bounded
// handshake/header timeouts, and atomic DNS resolution + IP pinning in
// DialContext so TOCTOU DNS rebinding is impossible.
func NewPinnedTransport(opts URLOptions, clientTimeout time.Duration) *http.Transport {
	dialTimeout := opts.DialTimeout
	if dialTimeout <= 0 {
		dialTimeout = 5 * time.Second
	}
	headerTimeout := opts.HeaderTimeout
	if headerTimeout <= 0 {
		headerTimeout = 10 * time.Second
	}
	if clientTimeout > 0 {
		if clientTimeout < dialTimeout {
			dialTimeout = clientTimeout
		}
		if clientTimeout < headerTimeout {
			headerTimeout = clientTimeout
		}
	}

	dialer := &net.Dialer{
		Timeout:   dialTimeout,
		KeepAlive: 30 * time.Second,
	}

	return &http.Transport{
		Proxy:                 nil, // Never bypass SSRF controls via HTTP_PROXY/HTTPS_PROXY.
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   dialTimeout,
		ResponseHeaderTimeout: headerTimeout,
		ExpectContinueTimeout: 1 * time.Second,
		ForceAttemptHTTP2:     true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("ssrf invalid dial address %q: %w", addr, err)
			}
			ips, err := ResolveAndCheckHost(ctx, host, opts)
			if err != nil {
				return nil, err
			}
			var lastErr error
			for _, ip := range ips {
				pinned := net.JoinHostPort(ip.String(), port)
				conn, err := dialer.DialContext(ctx, network, pinned)
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			if lastErr == nil {
				lastErr = fmt.Errorf("no dialable IP for %s", host)
			}
			return nil, lastErr
		},
	}
}

// NewSafeHTTPClient builds an *http.Client backed by NewPinnedTransport and a
// CheckRedirect hook that re-validates every hop and strips sensitive headers
// across cross-origin redirects. When timeout == 0, transport handshake/header
// timeouts remain active while long-lived streaming bodies are not cut off.
func NewSafeHTTPClient(opts URLOptions, timeout time.Duration) *http.Client {
	maxRedirects := opts.MaxRedirects
	if maxRedirects <= 0 {
		maxRedirects = 3
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: NewPinnedTransport(opts, timeout),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects {
				return fmt.Errorf("ssrf too many redirects (%d > %d)", len(via), maxRedirects)
			}
			if _, _, err := ValidateURL(req.Context(), req.URL.String(), opts); err != nil {
				return fmt.Errorf("ssrf redirect blocked: %w", err)
			}
			if len(via) > 0 {
				prev := via[len(via)-1].URL
				if !strings.EqualFold(prev.Scheme, req.URL.Scheme) || !strings.EqualFold(prev.Host, req.URL.Host) {
					req.Header.Del("Authorization")
					req.Header.Del("Cookie")
				}
			}
			return nil
		},
	}
}
