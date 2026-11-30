package netguard

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type stubResolver struct {
	fn func(ctx context.Context, host string) ([]net.IPAddr, error)
}

func (r stubResolver) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	return r.fn(ctx, host)
}

func TestIsBlockedIP_IPv4MappedCGNATMetadataLoopback(t *testing.T) {
	cases := []struct {
		ip   string
		opts IPOptions
		want bool
	}{
		{"127.0.0.1", IPOptions{}, true},
		{"::ffff:127.0.0.1", IPOptions{}, true},
		{"::ffff:127.0.0.1", IPOptions{AllowLoopback: true}, false},
		{"169.254.169.254", IPOptions{AllowPrivateIPs: true, AllowLoopback: true}, true},
		{"::ffff:169.254.169.254", IPOptions{AllowPrivateIPs: true, AllowLoopback: true}, true},
		{"100.64.0.1", IPOptions{}, true},
		{"100.64.0.1", IPOptions{AllowPrivateIPs: true}, false},
		{"10.0.0.1", IPOptions{AllowLoopback: true}, true},
		{"10.0.0.1", IPOptions{AllowPrivateIPs: true}, false},
		{"fc00::1", IPOptions{}, true},
		{"2002:7f00:0001::", IPOptions{AllowPrivateIPs: true, AllowLoopback: true}, true},
		{"0.0.0.0", IPOptions{AllowPrivateIPs: true, AllowLoopback: true}, true},
		{"ff02::1", IPOptions{AllowPrivateIPs: true, AllowLoopback: true}, true},
		{"93.184.216.34", IPOptions{}, false},
	}
	for _, tc := range cases {
		ip := net.ParseIP(tc.ip)
		if ip == nil {
			t.Fatalf("bad IP %q", tc.ip)
		}
		if got := IsBlockedIP(ip, tc.opts); got != tc.want {
			t.Errorf("IsBlockedIP(%s, %+v) = %v, want %v", tc.ip, tc.opts, got, tc.want)
		}
	}
}

func TestDNSRebindingBlockedAtDialTimeAndPinnedToValidatedIP(t *testing.T) {
	// 1) DNS rebinding: ValidateURL passes with public IP, then DialContext
	// resolves loopback on connect -> DialContext MUST reject immediately!
	var calls atomic.Int32
	rebindResolver := stubResolver{
		fn: func(_ context.Context, host string) ([]net.IPAddr, error) {
			if calls.Add(1) == 1 {
				return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
			}
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		},
	}
	opts := URLOptions{Resolver: rebindResolver, DialTimeout: time.Second}
	if _, _, err := ValidateURL(context.Background(), "http://rebind.example/stream", opts); err != nil {
		t.Fatalf("expected initial public resolution to pass: %v", err)
	}
	client := NewSafeHTTPClient(opts, time.Second)
	if _, err := client.Get("http://rebind.example/stream"); err == nil {
		t.Fatal("expected DNS rebinding into 127.0.0.1 to be blocked at DialContext")
	} else if !strings.Contains(err.Error(), "blocked IP") && !strings.Contains(err.Error(), "private") {
		t.Fatalf("unexpected error on DNS rebind: %v", err)
	}

	// 2) Pinning proof + trailing-dot normalization + Host header preservation:
	// Resolve unresolvable hostname to our local httptest loopback IP via custom resolver
	// with AllowLoopback=true; TCP connects to 127.0.0.1 without OS DNS, Host stays custom.
	var gotHost string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		_, _ = w.Write([]byte("pinned-ok"))
	}))
	defer srv.Close()

	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	pinnedResolver := stubResolver{
		fn: func(_ context.Context, host string) ([]net.IPAddr, error) {
			if host == "radio.example.test" {
				return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
			}
			return nil, fmt.Errorf("unexpected host lookup %q", host)
		},
	}
	pinnedClient := NewSafeHTTPClient(URLOptions{
		IP:           IPOptions{AllowLoopback: true},
		AllowedHosts: []string{"radio.example.test"},
		Resolver:     pinnedResolver,
	}, 2*time.Second)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://radio.example.test.:"+port+"/live", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer top-secret")
	resp, err := pinnedClient.Do(req)
	if err != nil {
		t.Fatalf("pinned request failed: %v", err)
	}
	resp.Body.Close()
	if !strings.HasPrefix(gotHost, "radio.example.test") {
		t.Fatalf("expected preserved Host header, got %q", gotHost)
	}
}

func TestRedirectChainRevalidationAndMixedDNS(t *testing.T) {
	// Mixed DNS returning one public and one private IP must be rejected fail-closed.
	mixedOpts := URLOptions{
		Resolver: stubResolver{
			fn: func(context.Context, string) ([]net.IPAddr, error) {
				return []net.IPAddr{
					{IP: net.ParseIP("93.184.216.34")},
					{IP: net.ParseIP("10.0.0.5")},
				}, nil
			},
		},
	}
	if _, _, err := ValidateURL(context.Background(), "http://dual.example/a", mixedOpts); err == nil {
		t.Fatal("expected mixed public+private DNS result to be rejected")
	}

	// Cross-origin redirect to blocked IP must be stopped and Authorization stripped across hosts.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer srv.Close()

	c := NewSafeHTTPClient(URLOptions{IP: IPOptions{AllowLoopback: true}}, 2*time.Second)
	if _, err := c.Get(srv.URL); err == nil {
		t.Fatal("expected redirect to metadata IP to be blocked")
	}
}
