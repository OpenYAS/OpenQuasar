package yandexmusic

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/md5"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hajimehoshi/go-mp3"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newTestMusicClient(t *testing.T, token, apiURL string) *Client {
	t.Helper()
	target, err := url.Parse(apiURL)
	if err != nil {
		t.Fatal(err)
	}
	base := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			clone := req.Clone(req.Context())
			if clone.URL.Host == "api.music.yandex.net" {
				clone.URL.Scheme = target.Scheme
				clone.URL.Host = target.Host
			}
			return http.DefaultTransport.RoundTrip(clone)
		}),
	}
	return &Client{token: token, httpClient: base}
}

func TestClient_ResolveTrackURL(t *testing.T) {
	sMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		xmlBody := `<?xml version="1.0" encoding="utf-8"?>
<download-info>
<host>storage.test.net</host>
<path>/music/track123</path>
<ts>000123</ts>
<s>secret-hash</s>
</download-info>`
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(xmlBody))
	}))
	defer sMock.Close()

	apiMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tracks/123/download-info" {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Authorization"); got != "OAuth test-token" {
			t.Errorf("Authorization = %q, want %q", got, "OAuth test-token")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"result":[{"codec":"mp3","downloadInfoUrl":"%s"}]}`, sMock.URL)
	}))
	defer apiMock.Close()

	c := newTestMusicClient(t, "test-token", apiMock.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	gotURL, err := c.ResolveTrackURL(ctx, "123")
	if err != nil {
		t.Fatalf("ResolveTrackURL error: %v", err)
	}

	h := md5.Sum([]byte(MdsSecret + "music/track123" + "secret-hash"))
	wantURL := fmt.Sprintf("https://storage.test.net/get-mp3/%s/000123/music/track123", hex.EncodeToString(h[:]))
	if gotURL != wantURL {
		t.Fatalf("ResolveTrackURL = %q, want %q", gotURL, wantURL)
	}
}

func TestClient_ResolveSessionTrackList_ParsesAndSkipsNilIDs(t *testing.T) {
	apiMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/rotor/session/sess1/tracks" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result":{"sequence":[
			{"track":{"id":66804376,"title":"Num Track","artists":[{"name":"Artist 1"}],"albums":[{"title":"Album 1"}]}},
			{"track":{"id":null,"title":"Nil ID Track"}},
			{"track":{"id":" 777 ","title":"Str Track"}}
		]}}`))
	}))
	defer apiMock.Close()

	c := newTestMusicClient(t, "test-token", apiMock.URL)
	tracks, err := c.ResolveSessionTrackList(context.Background(), "sess1")
	if err != nil {
		t.Fatalf("ResolveSessionTrackList error: %v", err)
	}
	if len(tracks) != 2 {
		t.Fatalf("len(tracks) = %d, want 2 (nil ID must be skipped): %+v", len(tracks), tracks)
	}
	if tracks[0].ID != "66804376" || tracks[0].Title != "Num Track" || tracks[0].Artist != "Artist 1" || tracks[0].Album != "Album 1" {
		t.Fatalf("unexpected tracks[0]: %+v", tracks[0])
	}
	if tracks[1].ID != "777" || tracks[1].Title != "Str Track" {
		t.Fatalf("unexpected tracks[1]: %+v", tracks[1])
	}
}

func TestResolveTrackURL_IncompleteXML(t *testing.T) {
	sMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><download-info><ts>123</ts><s>sig</s></download-info>`))
	}))
	defer sMock.Close()

	apiMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"result":[{"codec":"mp3","downloadInfoUrl":"%s"}]}`, sMock.URL)
	}))
	defer apiMock.Close()

	c := newTestMusicClient(t, "test-token", apiMock.URL)
	if _, err := c.ResolveTrackURL(context.Background(), "123"); err == nil || !strings.Contains(err.Error(), "incomplete storage xml") {
		t.Fatalf("expected incomplete storage xml error, got %v", err)
	}
}

func TestMP3Decoder(t *testing.T) {
	if os.Getenv("OPENQUASAR_LIVE_TESTS") != "1" {
		t.Skip("live tests require OPENQUASAR_LIVE_TESTS=1")
	}
	url := "https://s144klg.storage.yandex.net/get-mp3/36e7e35bc986fcda7e0a45b6c2b5a107/00065efacf07b540/rmusic/U2FsdGVkX1-q3DXINElyDwwYY6LXwcI53nyJIhqJp5DphB56exAK2DtbbtyBamlS18q40SbDIL7J20WqeLG0ij3w-k8PSmg_Mt8LYIg-jZU/121dba9460d1a02a1fab44cfaa85cbf93a39f07709ad59e34f5bf25f9b2a4d14"
	client := NewHTTPClient(10 * time.Second)
	resp, err := client.Get(url)
	if err != nil {
		t.Skip("network unavailable:", err)
	}
	defer resp.Body.Close()

	dec, err := mp3.NewDecoder(resp.Body)
	if err != nil {
		t.Fatalf("mp3.NewDecoder error: %v", err)
	}
	t.Logf("sample rate: %d, length: %d", dec.SampleRate(), dec.Length())
	buf := make([]byte, 4096)
	n, err := dec.Read(buf)
	t.Logf("read %d bytes PCM, err: %v", n, err)
	if n == 0 {
		t.Fatalf("expected >0 bytes")
	}
}

// TestClient_FetchNextRotorBatch_Deduplication verifies OQ-A35:
// получение следующей пачки треков с отправкой history и фильтрацией уже проигранных.
func TestClient_FetchNextRotorBatch_Deduplication(t *testing.T) {
	var gotBody struct {
		History []string `json:"history"`
	}
	apiMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/rotor/session/sess-wave/tracks" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"result": {
				"sequence": [
					{"track": {"id": "track_1", "title": "Track 1", "artists": [{"name": "Artist A"}]}},
					{"track": {"id": "track_2", "title": "Track 2", "artists": [{"name": "Artist B"}]}},
					{"track": {"id": "track_3", "title": "Track 3", "artists": [{"name": "Artist C"}]}}
				]
			}
		}`))
	}))
	defer apiMock.Close()

	c := newTestMusicClient(t, "test-token", apiMock.URL)
	newTracks, err := c.FetchNextRotorBatch(context.Background(), "sess-wave", []string{"track_1"})
	if err != nil {
		t.Fatalf("FetchNextRotorBatch error: %v", err)
	}
	if len(gotBody.History) != 1 || gotBody.History[0] != "track_1" {
		t.Fatalf("history payload = %v, want [track_1]", gotBody.History)
	}
	if len(newTracks) != 2 {
		t.Fatalf("expected 2 new tracks after deduplication, got %d", len(newTracks))
	}
	if newTracks[0].ID != "track_2" || newTracks[0].Artist != "Artist B" || newTracks[1].ID != "track_3" {
		t.Errorf("unexpected tracks: %+v", newTracks)
	}
}

func TestNewHTTPClient_ReusesTransportAndRefreshesOnCAChange(t *testing.T) {
	newCA := func(cn string) ([]byte, tls.Certificate) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber:          big.NewInt(time.Now().UnixNano()),
			Subject:               pkix.Name{CommonName: cn},
			NotBefore:             time.Now().Add(-time.Hour),
			NotAfter:              time.Now().Add(time.Hour),
			KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
			ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			BasicConstraintsValid: true,
			IsCA:                  true,
			IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), tls.Certificate{
			Certificate: [][]byte{der},
			PrivateKey:  key,
		}
	}

	dir := t.TempDir()
	caPath := filepath.Join(dir, "ca.pem")
	pemA, certA := newCA("YandexMusic-CA-A")
	pemB, certB := newCA("YandexMusic-CA-B")
	if err := os.WriteFile(caPath, pemA, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CA_CERTIFICATES", caPath)

	srvA := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("okA"))
	}))
	srvA.TLS = &tls.Config{Certificates: []tls.Certificate{certA}}
	srvA.StartTLS()
	defer srvA.Close()

	srvB := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("okB"))
	}))
	srvB.TLS = &tls.Config{Certificates: []tls.Certificate{certB}}
	srvB.StartTLS()
	defer srvB.Close()

	c1 := NewHTTPClient(5 * time.Second)
	c2 := NewHTTPClient(10 * time.Second)
	if c1.Transport != c2.Transport {
		t.Fatalf("expected NewHTTPClient to reuse shared *http.Transport across calls")
	}

	resp, err := c1.Get(srvA.URL)
	if err != nil {
		t.Fatalf("GET srvA with CA-A: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	// Rotate CA file -> next NewHTTPClient must rebuild transport and stop trusting CA-A.
	if err := os.WriteFile(caPath, pemB, 0o600); err != nil {
		t.Fatal(err)
	}
	c3 := NewHTTPClient(5 * time.Second)
	if c3.Transport == c1.Transport {
		t.Fatal("expected rotated CA_CERTIFICATES to rebuild shared *http.Transport")
	}
	respB, err := c3.Get(srvB.URL)
	if err != nil {
		t.Fatalf("GET srvB with CA-B: %v", err)
	}
	_, _ = io.Copy(io.Discard, respB.Body)
	_ = respB.Body.Close()
	if _, err := c3.Get(srvA.URL); err == nil {
		t.Fatal("expected rotated transport to reject old CA-A")
	}
}

func BenchmarkNewHTTPClient(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = NewHTTPClient(10 * time.Second)
	}
}
