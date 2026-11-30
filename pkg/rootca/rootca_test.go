package rootca

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func mustTestCA(t *testing.T, cn string) ([]byte, *x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return pemBytes, cert, key
}

func startTLSServerWithCA(t *testing.T, cert *x509.Certificate, key *ecdsa.PrivateKey) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{{
			Certificate: [][]byte{cert.Raw},
			PrivateKey:  key,
		}},
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func canVerifyTLS(url string, roots *x509.CertPool) error {
	cli := &http.Client{
		Timeout: time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: roots},
		},
	}
	resp, err := cli.Get(url)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

func TestCache_LifecycleContentEditDeleteCorruptAndConsumerIsolation(t *testing.T) {
	caPath := filepath.Join(t.TempDir(), "custom-ca.pem")
	t.Setenv("CA_CERTIFICATES", "")
	cache := NewCache("CA_CERTIFICATES")

	// 1. Baseline system CAs
	sys1 := cache.Pool()
	g1 := cache.Generation()
	sys2 := cache.Pool()
	if cache.Generation() != g1 || !sys1.Equal(sys2) {
		t.Fatalf("expected cache hit with identical pool")
	}

	// 2. Consumer mutation isolation: adding a cert to returned pool must NOT alter cache!
	pemA, certA, keyA := mustTestCA(t, "OpenQuasar-Test-CA-A")
	srvA := startTLSServerWithCA(t, certA, keyA)
	sys1.AddCert(certA)
	if err := canVerifyTLS(srvA.URL, cache.Pool()); err == nil {
		t.Fatal("consumer AddCert mutated cached root pool!")
	}

	// 3. Set CA_CERTIFICATES -> CA-A trusted
	if err := os.WriteFile(caPath, pemA, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CA_CERTIFICATES", caPath)
	poolA := cache.Pool()
	if err := canVerifyTLS(srvA.URL, poolA); err != nil {
		t.Fatalf("expected TLS verification to succeed with CA-A: %v", err)
	}

	// 4. Overwrite file at SAME path immediately (sub-second!) with CA-B -> must invalidate, trust CA-B, reject CA-A!
	pemB, certB, keyB := mustTestCA(t, "OpenQuasar-Test-CA-B")
	srvB := startTLSServerWithCA(t, certB, keyB)
	if err := os.WriteFile(caPath, pemB, 0o600); err != nil {
		t.Fatal(err)
	}
	poolB := cache.Pool()
	if err := canVerifyTLS(srvB.URL, poolB); err != nil {
		t.Fatalf("expected updated same-path file CA-B to succeed: %v", err)
	}
	if err := canVerifyTLS(srvA.URL, poolB); err == nil {
		t.Fatal("stale CA-A still trusted after same-path overwrite")
	}

	// 5. Corrupt PEM at same path -> must not crash, must drop CA-B cleanly (TLS verification still strict!)
	if err := os.WriteFile(caPath, []byte("-----BEGIN CERTIFICATE-----\ncorrupt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	poolCorrupt := cache.Pool()
	if poolCorrupt == nil {
		t.Fatal("expected non-nil pool on corrupt PEM")
	}
	if err := canVerifyTLS(srvB.URL, poolCorrupt); err == nil {
		t.Fatal("corrupt PEM file must not relax TLS verification or retain stale CA-B")
	}

	// 6. Restore valid CA-A then delete file -> revert to system CAs!
	if err := os.WriteFile(caPath, pemA, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := canVerifyTLS(srvA.URL, cache.Pool()); err != nil {
		t.Fatalf("restore CA-A: %v", err)
	}
	if err := os.Remove(caPath); err != nil {
		t.Fatal(err)
	}
	poolDeleted := cache.Pool()
	if err := canVerifyTLS(srvA.URL, poolDeleted); err == nil {
		t.Fatal("deleted CA file must invalidate cache and revert to system CAs")
	}
}

func TestCache_ConcurrentAccessAndReload(t *testing.T) {
	caPath := filepath.Join(t.TempDir(), "race-ca.pem")
	pemA, _, _ := mustTestCA(t, "Race-CA-A")
	pemB, _, _ := mustTestCA(t, "Race-CA-B")
	_ = os.WriteFile(caPath, pemA, 0o600)
	t.Setenv("CA_CERTIFICATES", caPath)
	cache := NewCache("CA_CERTIFICATES")

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				p := cache.Pool()
				if p == nil {
					t.Error("nil pool")
				}
				if id == 0 && i%10 == 0 {
					if i%20 == 0 {
						_ = os.WriteFile(caPath, pemB, 0o600)
					} else {
						_ = os.WriteFile(caPath, pemA, 0o600)
					}
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestCache_FailClosedOnExplicitInvalidCACertificates(t *testing.T) {
	dir := t.TempDir()
	vendorCA := filepath.Join(dir, "vendor.pem")
	pemVendor, certVendor, keyVendor := mustTestCA(t, "Vendor-CA")
	srvVendor := startTLSServerWithCA(t, certVendor, keyVendor)
	if err := os.WriteFile(vendorCA, pemVendor, 0o600); err != nil {
		t.Fatal(err)
	}

	cache := NewCache("CA_CERTIFICATES", vendorCA)

	// Unset env loads vendor CA.
	t.Setenv("CA_CERTIFICATES", "")
	if err := canVerifyTLS(srvVendor.URL, cache.Pool()); err != nil {
		t.Fatalf("expected vendor CA verification with empty env: %v", err)
	}

	// Missing CA_CERTIFICATES path must fail closed (must NOT fall back to vendor or system roots).
	missingPath := filepath.Join(dir, "missing.pem")
	t.Setenv("CA_CERTIFICATES", missingPath)
	if err := canVerifyTLS(srvVendor.URL, cache.Pool()); err == nil {
		t.Fatal("missing CA_CERTIFICATES fell back to vendor/system roots instead of failing closed")
	}

	// Empty CA_CERTIFICATES file must fail closed.
	emptyPath := filepath.Join(dir, "empty.pem")
	if err := os.WriteFile(emptyPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CA_CERTIFICATES", emptyPath)
	if err := canVerifyTLS(srvVendor.URL, cache.Pool()); err == nil {
		t.Fatal("empty CA_CERTIFICATES fell back to vendor/system roots instead of failing closed")
	}

	// Corrupt CA_CERTIFICATES file must fail closed.
	corruptPath := filepath.Join(dir, "corrupt.pem")
	if err := os.WriteFile(corruptPath, []byte("not a valid certificate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CA_CERTIFICATES", corruptPath)
	if err := canVerifyTLS(srvVendor.URL, cache.Pool()); err == nil {
		t.Fatal("corrupt CA_CERTIFICATES fell back to vendor/system roots instead of failing closed")
	}

	// PoolIfChanged avoids unnecessary cloning when generation is unchanged.
	p1, gen1 := cache.PoolIfChanged(0)
	if p1 == nil || gen1 == 0 {
		t.Fatalf("expected initial PoolIfChanged to return pool and non-zero generation")
	}
	p2, gen2 := cache.PoolIfChanged(gen1)
	if p2 != nil || gen2 != gen1 {
		t.Fatalf("expected unchanged PoolIfChanged to return nil pool (p=%v, %d vs %d)", p2, gen2, gen1)
	}
}
