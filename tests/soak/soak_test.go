package soak

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/input"

	"openquasar/client/adapters"
	"openquasar/client/pkg/clientconf"
	"openquasar/client/pkg/mock"
	"openquasar/client/pkg/session"
	"openquasar/client/pkg/spotter"
	"openquasar/pkg/audiowav"
	"openquasar/pkg/rootca"
	"openquasar/sdk/ipc"
	"openquasar/sdk/plugin"
	"openquasar/server/pkg/teststack"
)

func waitUntil(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func settledGoroutines() int {
	for i := 0; i < 6; i++ {
		runtime.GC()
		time.Sleep(15 * time.Millisecond)
	}
	return runtime.NumGoroutine()
}

func heapAllocAfterGC() uint64 {
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc
}

func TestSoak_Wire500Reconnects(t *testing.T) {
	const targetReconnects = 500
	cycles := targetReconnects
	if testing.Short() {
		cycles = 50
	}

	st := teststack.Start(t, teststack.Options{
		AdminKey: "soak-admin-key",
		Devices:  map[string]string{"soak-speaker-01": "soak-token-01"},
	})
	lg := log.New(io.Discard, "", 0)

	cfg := clientconf.Default()
	cfg.ServerURL = st.WSURL()
	cfg.DeviceID = "soak-speaker-01"
	cfg.Token = "soak-token-01"
	cfg.Device.Name = "Soak Speaker"
	cfg.Reconnect.MinBackoffSec = 0.001
	cfg.Reconnect.MaxBackoffSec = 0.002
	cfg.Reconnect.StableAfterSec = 0.001
	cfg.HeartbeatIntervalSec = 10
	cfg.HelloTimeoutSec = 5

	mockDev := mock.New(cfg, lg)
	sess := session.New(cfg, mockDev, lg)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- sess.Run(ctx) }()

	waitUntil(t, 5*time.Second, "initial session online", func() bool {
		return sess.State() == session.StateOnline
	})
	baseGoroutines := settledGoroutines()
	baseHeap := heapAllocAfterGC()

	for i := 0; i < cycles; i++ {
		wantConnects := i + 2
		sess.TestDrop()
		waitUntil(t, 5*time.Second, fmt.Sprintf("reconnect %d/%d online", i+1, cycles), func() bool {
			return sess.State() == session.StateOnline && sess.Stats().Connects >= wantConnects
		})
	}

	// Verify server command dispatch still works cleanly after 500 drops/reconnects.
	code, body, err := st.AdminPostJSON("/api/v1/devices/soak-speaker-01/commands", `{"request_id":"soak-ping","command":"ping"}`)
	if err != nil || code != http.StatusOK || !strings.Contains(body, `"ok"`) {
		t.Fatalf("post-soak ping failed: code=%d err=%v body=%s", code, err, body)
	}

	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("session.Run returned unexpected error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout stopping session")
	}

	afterGoroutines := settledGoroutines()
	afterHeap := heapAllocAfterGC()
	t.Logf("Wire soak (%d reconnects): goroutines %d -> %d, heap %d -> %d bytes",
		cycles, baseGoroutines, afterGoroutines, baseHeap, afterHeap)
	if afterGoroutines > baseGoroutines+6 {
		t.Fatalf("goroutine leak after %d Wire reconnects: base=%d after=%d", cycles, baseGoroutines, afterGoroutines)
	}
	// Bound heap growth well under 32 MiB after GC.
	if afterHeap > baseHeap+(32<<20) {
		t.Fatalf("excessive heap growth after Wire soak: base=%d after=%d", baseHeap, afterHeap)
	}
}

func TestSoak_SSE500Reconnects(t *testing.T) {
	const targetReconnects = 500
	cycles := targetReconnects
	if testing.Short() {
		cycles = 50
	}

	h := hal.NewMockStationHAL("generic", "generic", "Soak Station")
	pm := plugin.NewManager(h, nil)
	if err := pm.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := pm.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	hub := input.NewHub(context.Background(), h.Input())
	gw := ipc.NewGateway(ipc.GatewayConfig{ListenAddr: "127.0.0.1:0", Hub: hub}, h, pm)
	if err := gw.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = gw.Close()
		_ = pm.Stop()
		_ = hub.Close()
		_ = h.Close()
	}()

	sseURL := fmt.Sprintf("http://%s/api/v1/input/events", gw.Addr().String())
	tr := &http.Transport{DisableKeepAlives: true, MaxIdleConnsPerHost: 8}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 3 * time.Second}

	baseGoroutines := settledGoroutines()
	baseHeap := heapAllocAfterGC()

	for i := 0; i < cycles; i++ {
		var resp *http.Response
		var reqCancel context.CancelFunc
		var err error
		// Server-side connReader removes sseSubs asynchronously after TCP FIN; under -race
		// a fast client loop can transiently observe 503 if >=32 prior sockets are still draining.
		deadline := time.Now().Add(200 * time.Millisecond)
		for {
			var reqCtx context.Context
			reqCtx, reqCancel = context.WithTimeout(context.Background(), 2*time.Second)
			req, rErr := http.NewRequestWithContext(reqCtx, http.MethodGet, sseURL, nil)
			if rErr != nil {
				reqCancel()
				t.Fatal(rErr)
			}
			resp, err = client.Do(req)
			if err != nil {
				reqCancel()
				t.Fatalf("SSE connect cycle %d failed: %v", i, err)
			}
			if resp.StatusCode != http.StatusServiceUnavailable {
				break
			}
			reqCancel()
			_ = resp.Body.Close()
			if time.Now().After(deadline) {
				t.Fatalf("SSE connect cycle %d status=503 persisted >200ms (leaked sseSubs?)", i)
			}
			time.Sleep(2 * time.Millisecond)
		}
		if resp.StatusCode != http.StatusOK {
			reqCancel()
			_ = resp.Body.Close()
			t.Fatalf("SSE connect cycle %d status=%d", i, resp.StatusCode)
		}
		sc := bufio.NewScanner(resp.Body)
		gotConnected := false
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "event: connected") {
				gotConnected = true
				break
			}
		}
		reqCancel()
		_ = resp.Body.Close()
		if !gotConnected {
			t.Fatalf("SSE cycle %d did not deliver connected event (scan err=%v)", i, sc.Err())
		}
	}

	// Allow in-flight TCP FIN tear-downs to settle, then verify direct 200 OK without retries.
	waitUntil(t, 2*time.Second, "SSE subscribers drained before final check", func() bool {
		return runtime.NumGoroutine() <= baseGoroutines+12
	})

	// Verify live input event delivery still works on connection #cycles+1.
	reqCtx, reqCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer reqCancel()
	req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, sseURL, nil)
	resp, err := client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("final SSE connect failed: status=%v err=%v", resp, err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "event: connected") {
			break
		}
	}
	h.Input().(*hal.MockInputController).Emit(hal.InputEvent{Button: hal.ButtonVolumeUp, Pressed: true, Time: time.Now()})
	gotInput := false
	for sc.Scan() {
		if strings.Contains(sc.Text(), `"button"`) || strings.HasPrefix(sc.Text(), "event: input") {
			gotInput = true
			break
		}
	}
	if !gotInput {
		t.Fatalf("SSE did not deliver live input event after %d reconnects", cycles)
	}

	reqCancel()
	tr.CloseIdleConnections()
	afterGoroutines := settledGoroutines()
	afterHeap := heapAllocAfterGC()
	t.Logf("SSE soak (%d reconnects): goroutines %d -> %d, heap %d -> %d bytes",
		cycles, baseGoroutines, afterGoroutines, baseHeap, afterHeap)
	if afterGoroutines > baseGoroutines+6 {
		t.Fatalf("goroutine leak after %d SSE reconnects: base=%d after=%d", cycles, baseGoroutines, afterGoroutines)
	}
	if afterHeap > baseHeap+(32<<20) {
		t.Fatalf("excessive heap growth after SSE soak: base=%d after=%d", baseHeap, afterHeap)
	}
}

type flakyAudioStream struct {
	adapters.NoopAudioStream
	calls atomic.Int64
}

func (f *flakyAudioStream) CaptureAvailable() bool { return true }
func (f *flakyAudioStream) StartCapture(ctx context.Context, sampleRate, channels int) (io.ReadCloser, error) {
	n := f.calls.Add(1)
	if n%2 == 1 {
		return nil, errors.New("injected capture open failure")
	}
	// Supply warm-up + brief valid PCM then EOF to exercise clean recovery without sleep stalls.
	pcm := make([]byte, 24*320)
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write(pcm)
		_ = pw.Close()
	}()
	return pr, nil
}

func TestSoak_ErrorRecoveryAndResourceBounds(t *testing.T) {
	const iters = 200
	baseGoroutines := settledGoroutines()

	// 1. Resampler Reset across 200 short & partial-read streams.
	srcPCM := make([]byte, 4410*4)
	r := audiowav.NewResampler(bytes.NewReader(srcPCM), 44100, 48000).(*audiowav.Resampler)
	for i := 0; i < iters; i++ {
		r.Reset(bytes.NewReader(srcPCM))
		if out, err := io.ReadAll(r); err != nil || len(out) == 0 {
			t.Fatalf("resampler iter %d: err=%v len=%d", i, err, len(out))
		}
	}

	// 2. Spotter start/stop + mute/unmute transitions.
	st := &flakyAudioStream{}
	cfg := spotter.DefaultConfig()
	cfg.Enabled = true
	eng := spotter.NewEngine(cfg, st, log.New(io.Discard, "", 0))
	for i := 0; i < 10; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		if err := eng.Start(ctx); err != nil {
			cancel()
			t.Fatalf("spotter Start %d: %v", i, err)
		}
		eng.SetMicMuted(i%2 == 0)
		rel := eng.AcquireSuppression()
		rel()
		cancel()
		eng.Stop()
	}

	// 3. RootCA repeated reads/writes & deletion.
	tmpCA := filepath.Join(t.TempDir(), "soak-ca.pem")
	t.Setenv("CA_CERTIFICATES", tmpCA)
	for i := 0; i < iters; i++ {
		if i%50 == 0 {
			_ = os.WriteFile(tmpCA, []byte("invalid pem\n"), 0o600)
		} else if i%50 == 25 {
			_ = os.Remove(tmpCA)
		}
		if p := rootca.DefaultCache.Pool(); p == nil {
			t.Fatalf("nil RootCA pool at iter %d", i)
		}
	}

	afterGoroutines := settledGoroutines()
	t.Logf("Error recovery soak: goroutines %d -> %d", baseGoroutines, afterGoroutines)
	if afterGoroutines > baseGoroutines+4 {
		t.Fatalf("goroutine leak after error recovery soak: base=%d after=%d", baseGoroutines, afterGoroutines)
	}
}

func TestDeploy_InstallerAndRollbackContract(t *testing.T) {
	root := filepath.Clean(filepath.Join("..", ".."))
	releaseSh, err := os.ReadFile(filepath.Join(root, "deployments", "station-release.sh"))
	if err != nil {
		t.Fatalf("read station-release.sh: %v", err)
	}
	rollbackSh, err := os.ReadFile(filepath.Join(root, "deployments", "rollback-client.sh"))
	if err != nil {
		t.Fatalf("read rollback-client.sh: %v", err)
	}
	testSh, err := os.ReadFile(filepath.Join(root, "tests", "deploy", "station-release-test.sh"))
	if err != nil {
		t.Fatalf("read station-release-test.sh: %v", err)
	}

	releaseText := string(releaseSh)
	for _, required := range []string{
		"set -eu",
		"sha256sum",
		".openquasar-client-*.stage",
		"/api/v1/system/info",
		"restore_client",
		"client.yaml",
		"BACKUP=\"$TARGET.backup\"",
		"trap 'rm -f \"$LOCK/backup\" \"$LOCK/hash\"; rmdir \"$LOCK\"' EXIT",
	} {
		if !strings.Contains(releaseText, required) {
			t.Fatalf("station-release.sh missing safety requirement %q", required)
		}
	}
	if !strings.Contains(string(rollbackSh), "station-release.sh") || !strings.Contains(string(rollbackSh), "rollback") {
		t.Fatal("rollback-client.sh must delegate to station-release.sh rollback")
	}
	if !strings.Contains(string(testSh), "previous binary restored and healthy") {
		t.Fatal("station-release-test.sh missing rollback verification assertion")
	}

	// If POSIX sh + sha256sum exist (Linux/CI), actually execute the shell installer test!
	shPath, shErr := exec.LookPath("sh")
	shaPath, shaErr := exec.LookPath("sha256sum")
	if shErr != nil || shaErr != nil || shPath == "" || shaPath == "" {
		t.Skip("POSIX sh or sha256sum unavailable on host; shell execution skipped after verifying script contracts")
	}
	cmd := exec.Command(shPath, filepath.Join("tests", "deploy", "station-release-test.sh"))
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("station-release-test.sh failed: %v\n%s", err, out)
	}
}
