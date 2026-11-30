package soak

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/input"
	"github.com/gorilla/websocket"

	"openquasar/client/pkg/bluetooth"
	"openquasar/client/pkg/clientconf"
	"openquasar/client/pkg/mock"
	"openquasar/client/pkg/session"
	"openquasar/client/pkg/spotify"
	"openquasar/client/pkg/spotter"
	"openquasar/client/pkg/yandexmusic"
	"openquasar/pkg/audiowav"
	"openquasar/pkg/rootca"
	"openquasar/sdk/ipc"
	"openquasar/sdk/plugin"
	"openquasar/server/pkg/teststack"
)

// continuous6ChSource streams deterministic 48 kHz 6-ch (4 mic + 2 ref) audio for long soak
// without growing memory buffers; speaker echo is coupled into all 4 mics with 32ms lag.
type continuous6ChSource struct {
	mu     sync.Mutex
	closed bool
	idx    int64
	ring   [2048]float64
	lp     float64
	rng    uint32
}

func newContinuous6ChSource() *continuous6ChSource {
	return &continuous6ChSource{rng: 0x9e3779b9}
}

func (s *continuous6ChSource) Read(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, io.EOF
	}
	frames := len(p) / 12
	if frames == 0 {
		return 0, nil
	}
	const echoDelay = 1536 // 32 ms @ 48 kHz
	for f := 0; f < frames; f++ {
		i := s.idx
		tf := float64(i) / 48000.0
		s.rng = s.rng*1664525 + 1013904223
		w := float64(s.rng>>16)/32768.0 - 1.0
		s.lp = 0.78*s.lp + 0.22*w
		ref := 1800*(0.55*math.Sin(2*math.Pi*220*tf)+0.45*math.Sin(2*math.Pi*610*tf)) + 900*s.lp

		s.ring[i&2047] = ref
		d0 := s.ring[(i-echoDelay)&2047]
		d1 := s.ring[(i-echoDelay-24)&2047]
		echo := 0.50*d0 - 0.16*d1

		var near float64
		// Inject periodic clean synthetic voiced barge-in pulse far below saturation.
		if s.idx%480000 >= 240000 && s.idx%480000 < 262560 {
			pos := int((s.idx % 480000) - 240000)
			near = synthSoakNearEnd(pos)
		}

		micVal := int16(max(-32768, min(32767, echo+near)))
		refVal := int16(max(-32768, min(32767, ref)))
		base := f * 12
		for ch := 0; ch < 4; ch++ {
			binary.LittleEndian.PutUint16(p[base+ch*2:], uint16(micVal))
		}
		binary.LittleEndian.PutUint16(p[base+8:], uint16(refVal))
		binary.LittleEndian.PutUint16(p[base+10:], uint16(refVal))
		s.idx++
	}
	return frames * 12, nil
}

func (s *continuous6ChSource) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

func synthSoakNearEnd(pos48 int) float64 {
	// 470ms synthetic spectral envelope (80ms A1, 50ms L, 100ms I, 120ms S, 120ms A2) @ 48 kHz.
	ms := pos48 / 48
	t := float64(pos48) / 48000.0
	switch {
	case ms < 80:
		return 8500*math.Sin(2*math.Pi*650*t) + 2600*math.Sin(2*math.Pi*210*t)
	case ms < 130:
		return 8500 * math.Sin(2*math.Pi*1150*t)
	case ms < 230:
		return 8500*math.Sin(2*math.Pi*2550*t) + 2800*math.Sin(2*math.Pi*210*t)
	case ms < 350:
		return 9500 * math.Sin(2*math.Pi*4800*t)
	default:
		return 8500*math.Sin(2*math.Pi*650*t) + 2600*math.Sin(2*math.Pi*210*t)
	}
}

// TestSoak_LongRealistic exercises Wire/WS reconnects, IPC SSE churn, continuous 6-ch AEC + Spotter
// processing, mute/suppression transitions, Bluetooth/Spotify lifecycle transitions, RootCA/TLS
// keep-alive reuse, and reports settled RSS, HeapAlloc, goroutines, handles/FDs, and CPU usage.
//
// Gated behind OPENQUASAR_LONG_SOAK=1 (default duration 30m, override via OPENQUASAR_SOAK_DURATION).
func TestSoak_LongRealistic(t *testing.T) {
	if os.Getenv("OPENQUASAR_LONG_SOAK") != "1" {
		t.Skip("set OPENQUASAR_LONG_SOAK=1 to run sustained multi-subsystem soak test (OPENQUASAR_SOAK_DURATION=30m)")
	}
	duration := 30 * time.Minute
	if raw := strings.TrimSpace(os.Getenv("OPENQUASAR_SOAK_DURATION")); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil || parsed <= 0 {
			t.Fatalf("invalid OPENQUASAR_SOAK_DURATION=%q: %v", raw, err)
		}
		duration = parsed
	}

	lg := log.New(io.Discard, "", 0)

	// 1. Local Wire server + client session backed by on-disk SQLite (matches production storage,
	// avoiding conflating :memory: DB event/command growth with Go heap leaks).
	st := teststack.Start(t, teststack.Options{
		AdminKey:     "long-soak-admin-key",
		Devices:      map[string]string{"long-soak-01": "long-soak-token"},
		DatabasePath: filepath.Join(t.TempDir(), "soak-server.db"),
	})
	cfg := clientconf.Default()
	cfg.ServerURL = st.WSURL()
	cfg.DeviceID = "long-soak-01"
	cfg.Token = "long-soak-token"
	cfg.Device.Name = "Long Soak Station"
	cfg.Reconnect.MinBackoffSec = 0.005
	cfg.Reconnect.MaxBackoffSec = 0.02
	cfg.Reconnect.StableAfterSec = 0.01
	cfg.HeartbeatIntervalSec = 5
	cfg.HelloTimeoutSec = 5

	mockDev := mock.New(cfg, lg)
	sess := session.New(cfg, mockDev, lg)
	sessCtx, sessCancel := context.WithCancel(context.Background())
	defer sessCancel()
	sessDone := make(chan error, 1)
	go func() { sessDone <- sess.Run(sessCtx) }()
	waitUntil(t, 5*time.Second, "session initial online", func() bool {
		return sess.State() == session.StateOnline
	})

	// 2. HAL + Plugin Manager + Input Hub + IPC Gateway (SSE).
	h := hal.NewMockStationHAL("generic", "generic", "Long Soak Station")
	pm := plugin.NewManager(h, lg)
	if err := pm.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := pm.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	hub := input.NewHub(context.Background(), h.Input())
	gw := ipc.NewGateway(ipc.GatewayConfig{ListenAddr: "127.0.0.1:0", Hub: hub, Logger: lg}, h, pm)
	if err := gw.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		sessCancel()
		<-sessDone
		_ = gw.Close()
		_ = pm.Stop()
		_ = hub.Close()
		_ = h.Close()
	}()

	// 3. Continuous 6-ch 48 kHz AEC -> 16 kHz Spotter pipeline.
	aecR, err := audiowav.NewAECReader(newContinuous6ChSource(), 48000, 6, []int{0, 1, 2, 3}, []int{4, 5})
	if err != nil {
		t.Fatalf("NewAECReader: %v", err)
	}
	defer aecR.Close()
	scfg := spotter.DefaultConfig()
	scfg.Keyword = "alisa"
	scfg.Sensitivity = "medium"
	eng := spotter.NewEngine(scfg, nil, lg)
	eng.SetCooldown(500 * time.Millisecond)

	// 4. Local mock Soloist WebSocket server + Spotify Manager.
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, uErr := upgrader.Upgrade(w, r, nil)
		if uErr != nil {
			return
		}
		defer c.Close()
		_ = c.WriteJSON(map[string]any{"status": "playing", "volume": 40, "is_active": true})
		for {
			if _, _, rErr := c.ReadMessage(); rErr != nil {
				return
			}
		}
	}))
	defer wsSrv.Close()
	wsParsed, err := url.Parse(wsSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var wsPort int
	_, _ = fmt.Sscanf(wsParsed.Port(), "%d", &wsPort)
	spMgr := spotify.NewManager(spotify.Config{
		Enabled:    true,
		AutoStart:  false,
		RuntimeDir: t.TempDir(),
		ExtractDir: t.TempDir(),
		WSPort:     wsPort,
		DeviceName: "Soak-Spotify",
	}, lg)
	if err := spMgr.Start(context.Background()); err != nil {
		t.Fatalf("spotify.Manager.Start: %v", err)
	}
	defer spMgr.Stop()

	// 5. Bluetooth Manager in mock mode.
	btMgr := bluetooth.NewManager(filepath.Join(t.TempDir(), "bt.json"), nil, h.LED(), lg)
	btMgr.SetMockMode(true)
	defer btMgr.Close()

	// 6. Local TLS server + CA_CERTIFICATES + shared yandexmusic keep-alive HTTP client.
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Long-Soak-CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(48 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caPath := filepath.Join(t.TempDir(), "soak-ca.pem")
	if err := os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CA_CERTIFICATES", caPath)
	tlsSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	tlsSrv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{caDER}, PrivateKey: caKey}}}
	tlsSrv.StartTLS()
	defer tlsSrv.Close()

	sseURL := fmt.Sprintf("http://%s/api/v1/input/events", gw.Addr().String())
	sseTr := &http.Transport{DisableKeepAlives: true, MaxIdleConnsPerHost: 4}
	defer sseTr.CloseIdleConnections()
	sseClient := &http.Client{Transport: sseTr, Timeout: 3 * time.Second}
	musicClient := yandexmusic.NewHTTPClient(3 * time.Second)

	pcmBuf := make([]byte, 8000) // 250ms @ 16 kHz mono (25 x 10ms frames)
	runCycle := func(cycle int) error {
		// a) Stream 250ms of 6ch AEC -> Spotter chunks.
		if _, err := io.ReadFull(aecR, pcmBuf); err != nil {
			return fmt.Errorf("read AEC PCM: %w", err)
		}
		if cycle%12 == 0 {
			rel := eng.AcquireSuppression()
			for off := 0; off+320 <= len(pcmBuf); off += 320 {
				eng.ProcessChunk(pcmBuf[off : off+320])
			}
			rel()
		} else {
			if cycle%16 == 0 {
				eng.SetMicMuted(true)
				eng.SetMicMuted(false)
			}
			for off := 0; off+320 <= len(pcmBuf); off += 320 {
				eng.ProcessChunk(pcmBuf[off : off+320])
			}
		}
		for drained := false; !drained; {
			select {
			case <-eng.Events():
			default:
				drained = true
			}
		}

		// b) SSE connect -> live button event -> disconnect.
		reqCtx, reqCancel := context.WithTimeout(context.Background(), 2*time.Second)
		req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, sseURL, nil)
		resp, err := sseClient.Do(req)
		if err != nil {
			reqCancel()
			return fmt.Errorf("SSE connect: %w", err)
		}
		if resp.StatusCode == http.StatusOK {
			sc := bufio.NewScanner(resp.Body)
			for sc.Scan() {
				if strings.HasPrefix(sc.Text(), "event: connected") {
					break
				}
			}
			h.Input().(*hal.MockInputController).Emit(hal.InputEvent{Button: hal.ButtonVolumeUp, Pressed: true, Time: time.Now()})
			for sc.Scan() {
				if strings.HasPrefix(sc.Text(), "event: input") {
					break
				}
			}
		} else if resp.StatusCode != http.StatusServiceUnavailable {
			reqCancel()
			_ = resp.Body.Close()
			return fmt.Errorf("unexpected SSE status %d", resp.StatusCode)
		}
		reqCancel()
		_ = resp.Body.Close()

		// c) Wire session ping + periodic drop/reconnect + HTTP keep-alive TLS + RootCA cache + BT.
		if cycle%4 == 0 {
			code, _, err := st.AdminPostJSON("/api/v1/devices/long-soak-01/commands", `{"request_id":"long-ping","command":"ping"}`)
			if err != nil || code != http.StatusOK {
				return fmt.Errorf("wire ping failed: code=%d err=%v", code, err)
			}
		}
		if cycle%8 == 0 {
			sess.TestDrop()
			waitUntil(t, 5*time.Second, "wire reconnect online", func() bool {
				return sess.State() == session.StateOnline
			})
		}
		if r, err := musicClient.Get(tlsSrv.URL); err != nil {
			return fmt.Errorf("TLS GET: %w", err)
		} else {
			_, _ = io.Copy(io.Discard, r.Body)
			_ = r.Body.Close()
		}
		_ = rootca.DefaultCache.Pool()
		if cycle%6 == 0 {
			_ = btMgr.SetPower(true)
			_ = btMgr.StartPairing(10 * time.Second)
			_ = btMgr.StopPairing()
		}
		if cycle%25 == 0 {
			_ = spMgr.Stop()
			if err := spMgr.Start(context.Background()); err != nil {
				return fmt.Errorf("spotify restart: %w", err)
			}
		}
		return nil
	}

	// Warm up one full rotation (including BT pairing, WS reconnect, Spotify restart, HTTP keep-alive)
	// so lazy Go runtime worker threads, net/http idle conns, and OS IOCP/handle pools stabilize before baseline.
	for w := 0; w <= 25; w++ {
		if err := runCycle(w); err != nil {
			t.Fatalf("warmup cycle %d failed: %v", w, err)
		}
	}
	baseGoroutines := settledGoroutines()
	baseHeap := heapAllocAfterGC()
	var baseMS runtime.MemStats
	runtime.ReadMemStats(&baseMS)
	baseProc := readProcStats()

	logInterval := time.Minute
	if duration < 2*time.Minute {
		logInterval = 5 * time.Second
	}

	t.Logf("long soak baseline (target=%s): rss=%dB heapAlloc=%dB heapInuse=%dB goroutines=%d handles/fds=%d cpu=%s numGC=%d",
		duration, baseProc.rssBytes, baseHeap, baseMS.HeapInuse, baseGoroutines, baseProc.fdCount, baseProc.cpuTime, baseMS.NumGC)

	start := time.Now()
	endAt := start.Add(duration)
	nextLog := start.Add(logInterval)
	steadyAt := start.Add(duration / 3)
	var midCaptured bool
	var midProc procStats
	var midHeap uint64
	cycle := 26
	for time.Now().Before(endAt) {
		if err := runCycle(cycle); err != nil {
			t.Fatalf("long soak failed at cycle %d (%s): %v", cycle, time.Since(start).Round(time.Second), err)
		}
		cycle++
		now := time.Now()
		if !midCaptured && !now.Before(steadyAt) {
			midHeap = heapAllocAfterGC()
			midProc = readProcStats()
			midCaptured = true
			t.Logf("long soak steady checkpoint t=%s cycles=%d: rss=%dB heapAlloc=%dB handles/fds=%d cpu=%s",
				now.Sub(start).Round(time.Second), cycle, midProc.rssBytes, midHeap, midProc.fdCount, midProc.cpuTime)
		}
		if now.After(nextLog) {
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			ps := readProcStats()
			t.Logf("long soak progress t=%s cycles=%d: rss=%dB heapAlloc=%dB heapInuse=%dB goroutines=%d handles/fds=%d cpu=%s numGC=%d",
				now.Sub(start).Round(time.Second), cycle, ps.rssBytes, ms.HeapAlloc, ms.HeapInuse, runtime.NumGoroutine(), ps.fdCount, ps.cpuTime, ms.NumGC)
			nextLog = now.Add(logInterval)
		}
		time.Sleep(100 * time.Millisecond)
	}

	waitUntil(t, 5*time.Second, "SSE subscribers drained", func() bool {
		return runtime.NumGoroutine() <= baseGoroutines+12
	})
	afterGoroutines := settledGoroutines()
	afterHeap := heapAllocAfterGC()
	var afterMS runtime.MemStats
	runtime.ReadMemStats(&afterMS)
	afterProc := readProcStats()
	elapsed := time.Since(start)
	cpuDelta := afterProc.cpuTime - baseProc.cpuTime

	t.Logf("long soak settled (elapsed=%s cycles=%d): rss=%d->%dB heapAlloc=%d->%dB heapInuse=%d->%dB goroutines=%d->%d handles/fds=%d->%d cpuDelta=%s numGC=%d->%d",
		elapsed.Round(time.Millisecond), cycle,
		baseProc.rssBytes, afterProc.rssBytes,
		baseHeap, afterHeap,
		baseMS.HeapInuse, afterMS.HeapInuse,
		baseGoroutines, afterGoroutines,
		baseProc.fdCount, afterProc.fdCount,
		cpuDelta,
		baseMS.NumGC, afterMS.NumGC)

	if afterGoroutines > baseGoroutines+8 {
		t.Fatalf("goroutine leak in long soak: base=%d after=%d", baseGoroutines, afterGoroutines)
	}
	if midCaptured && baseProc.fdCount > 0 && afterProc.fdCount > midProc.fdCount+16 {
		t.Fatalf("steady-state handle/FD leak after warmup ramp: mid=%d after=%d", midProc.fdCount, afterProc.fdCount)
	}
	if baseProc.fdCount > 0 && afterProc.fdCount > baseProc.fdCount+64 {
		t.Fatalf("excessive total handle/FD growth in long soak: base=%d after=%d", baseProc.fdCount, afterProc.fdCount)
	}
	if midCaptured && afterHeap > midHeap+(16<<20) {
		t.Fatalf("steady-state heap growth after warmup: mid=%d after=%d", midHeap, afterHeap)
	}
	if afterHeap > baseHeap+(24<<20) {
		t.Fatalf("excessive settled heap growth in long soak: base=%d after=%d", baseHeap, afterHeap)
	}
}
