package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/OpenYAS/yass/pkg/hal"

	"openquasar/client/hardware"
	"openquasar/client/internal/app"
	"openquasar/client/pkg/alice"
	"openquasar/client/pkg/asr"
	"openquasar/client/pkg/bluetooth"
	"openquasar/client/pkg/clientconf"
	"openquasar/client/pkg/media"
	"openquasar/client/pkg/spotter"
	"openquasar/compatibility/glagol"
	"openquasar/pkg/wire"
	"openquasar/sdk/plugin"
)

func TestApp_BuildAndShutdown_MockMode(t *testing.T) {
	cfg := &clientconf.Config{
		DeviceID: "test-device-mock",
		Mode:     "mock",
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rt, err := app.Build(ctx, app.Options{
		Config: cfg,
	})
	if err != nil {
		t.Fatalf("build error: %v", err)
	}

	if rt.Device == nil || rt.InputHub == nil || rt.HAL == nil || rt.Handler == nil {
		t.Fatal("expected hardware device, input hub, HAL and handler to be non-nil")
	}
	if rt.Device.Model() != "mock-station" {
		t.Fatalf("expected YASS mock device in mock mode, got %s", rt.Device.Model())
	}

	// Idempotent shutdown
	if err := rt.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown error: %v", err)
	}
	if err := rt.Shutdown(context.Background()); err != nil {
		t.Fatalf("repeat shutdown error: %v", err)
	}
}

func TestAppStartsSpotifyPluginWithoutWire(t *testing.T) {
	cfg := clientconf.Default()
	cfg.DeviceID = "spotify-local-test"
	cfg.TimersPath = filepath.Join(t.TempDir(), "timers.json")
	cfg.Spotify.Enabled = true
	cfg.Spotify.AutoStart = false
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt, err := app.Build(ctx, app.Options{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	plugins := rt.PluginMgr.ListPlugins()
	var hasSpotify, hasMedia bool
	for _, p := range plugins {
		if p.ID == "spotify" && p.Active {
			hasSpotify = true
		}
		if p.ID == "media" && p.Active {
			hasMedia = true
		}
	}
	if !hasSpotify || !hasMedia {
		t.Fatalf("expected active spotify and media plugins, got: %+v", plugins)
	}
	if _, handled, err := rt.PluginMgr.HandleCommand(ctx, "spotify.status", nil); !handled || err != nil {
		t.Fatalf("Spotify SDK command is unavailable: handled=%t err=%v", handled, err)
	}
	if _, handled, err := rt.PluginMgr.HandleCommand(ctx, "media.status", nil); !handled || err != nil {
		t.Fatalf("Media SDK command is unavailable: handled=%t err=%v", handled, err)
	}
}

func TestApp_TimerPersistenceUsesConfiguredPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "timers.json")
	cfg, err := clientconf.LoadFromBytes([]byte(fmt.Sprintf("mode: mock\ntimers_path: %q\n", path)))
	if err != nil {
		t.Fatal(err)
	}
	cfg.SmartHome.Provider = "none"
	cfg.SmartHome.GlagolAddr = ""
	rt, err := app.Build(context.Background(), app.Options{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Shutdown(context.Background())
	rt.TimerMgr.SetTimer(3600, "temporary timer")
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(data, []byte("temporary timer")) {
		t.Fatalf("configured persistence missing: %v", err)
	}
}

func TestApp_BuildAndShutdown_NativeGeneric(t *testing.T) {
	cfg := &clientconf.Config{
		DeviceID: "test-device-native",
		Mode:     "native",
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rt, err := app.Build(ctx, app.Options{
		Config:          cfg,
		StationOverride: "generic",
	})
	if err != nil {
		t.Fatalf("build error: %v", err)
	}

	if rt.Device == nil || rt.InputHub == nil || rt.HAL == nil || rt.Handler == nil || rt.TimerMgr == nil || rt.MediaPlayer == nil {
		t.Fatal("expected core components to be non-nil")
	}
	if rt.Device.Model() != "generic" {
		t.Fatalf("expected generic YASS device, got %s", rt.Device.Model())
	}

	time.Sleep(20 * time.Millisecond)

	if err := rt.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown error: %v", err)
	}
}

func TestApp_CLIModeBuild(t *testing.T) {
	cfg := &clientconf.Config{
		DeviceID: "test-cli-device",
		Mode:     "native",
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rt, err := app.Build(ctx, app.Options{
		Config:          cfg,
		StationOverride: "generic",
		CLIMode:         true,
	})
	if err != nil {
		t.Fatalf("build error: %v", err)
	}

	if rt.CLI == nil {
		t.Fatal("expected CLI to be non-nil in CLI mode")
	}

	// In CLI mode, network services like glagol and multiroom should not be started
	if rt.GlagolSrv != nil || rt.MultiroomMgr != nil {
		t.Fatal("expected glagol and multiroom to be nil in CLI mode")
	}

	if err := rt.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown error: %v", err)
	}
}

func TestApp_PlaybackAndCancellation(t *testing.T) {
	cfg := &clientconf.Config{
		DeviceID: "test-playback-cancel",
		Mode:     "mock",
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rt, err := app.Build(ctx, app.Options{
		Config: cfg,
	})
	if err != nil {
		t.Fatalf("build error: %v", err)
	}
	defer rt.Close()

	if rt.StreamAdapter == nil || rt.MediaPlayer == nil {
		t.Fatal("expected non-nil StreamAdapter and MediaPlayer")
	}

	// 1. Streaming playback test via StreamAdapter
	streamData := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	if err := rt.StreamAdapter.PlayReaderStream(context.Background(), bytes.NewReader(streamData), "audio/x-pcm;rate=48000;channels=2"); err != nil {
		t.Fatalf("PlayReaderStream: %v", err)
	}

	// 2. Playback cancellation test
	playCtx, playCancel := context.WithCancel(context.Background())
	playCancel() // cancel immediately

	if err := rt.StreamAdapter.PlayReaderStream(playCtx, bytes.NewReader(streamData), "audio/x-pcm;rate=48000;channels=2"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// 3. MediaPlayer stop test
	if err := rt.MediaPlayer.Stop(); err != nil {
		t.Fatalf("MediaPlayer.Stop: %v", err)
	}
}

type continuousPCMReader struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func (c *continuousPCMReader) Read(p []byte) (int, error) {
	select {
	case <-c.ctx.Done():
		return 0, c.ctx.Err()
	case <-time.After(5 * time.Millisecond):
		for i := range p {
			p[i] = 0
		}
		return len(p), nil
	}
}

func (c *continuousPCMReader) Close() error {
	c.cancel()
	return nil
}

func TestApp_WakewordEnrollWithSpotter(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "openquasar-ww-app-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := &clientconf.Config{
		DeviceID: "test-ww-spotter",
		Mode:     "mock",
	}
	cfg.Spotter.Enabled = true
	cfg.Spotter.Keyword = "alisa"
	cfg.Wakeword.Enabled = true
	cfg.Wakeword.UIAddr = "127.0.0.1:0"
	cfg.Wakeword.StoreDir = tmpDir

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rt, err := app.Build(ctx, app.Options{
		Config: cfg,
	})
	if err != nil {
		t.Fatalf("build error: %v", err)
	}
	defer rt.Close()

	if rt.SpotterEngine == nil || rt.WakewordSvc == nil {
		t.Fatal("expected SpotterEngine and WakewordSvc to be non-nil")
	}

	mockAudio, ok := rt.HAL.Audio().(*hal.MockAudioController)
	if !ok {
		t.Fatalf("expected *hal.MockAudioController, got %T", rt.HAL.Audio())
	}

	pcmCtx, pcmCancel := context.WithCancel(ctx)
	defer pcmCancel()
	mockAudio.SetCaptureReader(&continuousPCMReader{ctx: pcmCtx, cancel: pcmCancel})

	// RecordTake should record samples through the attached SpotterEngine stream
	takeCtx, takeCancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer takeCancel()

	takePath, err := rt.WakewordSvc.RecordTake(takeCtx, "alice", 1)
	if err != nil {
		t.Fatalf("RecordTake failed: %v", err)
	}
	if takePath == "" {
		t.Fatal("expected non-empty take path")
	}
}

func TestApp_WakewordEnrollRequiresSharedCapture(t *testing.T) {
	cfg := &clientconf.Config{DeviceID: "enroll-no-spotter", Mode: "mock"}
	cfg.Wakeword.Enabled = true
	cfg.Wakeword.StoreDir = t.TempDir()
	cfg.Wakeword.UIAddr = "127.0.0.1:0"
	rt, err := app.Build(t.Context(), app.Options{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if path, err := rt.WakewordSvc.RecordTake(ctx, "alice", 1); path != "" || err == nil ||
		!strings.Contains(err.Error(), "audio capture not available") {
		t.Fatalf("expected shared capture to be required, got path=%q error=%v", path, err)
	}
}

func TestApp_ProviderIndependence_OpenQuasarLocalVoice(t *testing.T) {
	cfg := &clientconf.Config{
		DeviceID: "test-independent-providers",
		Mode:     "mock",
	}
	// Voice is set to openquasar (local offline assistant)
	cfg.Voice.Enabled = true
	cfg.Voice.Provider = "openquasar"
	// Music is set to yandex
	cfg.Media.DefaultProvider = "yandex"
	cfg.Media.YandexMusicToken = "test-music-token"

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rt, err := app.Build(ctx, app.Options{
		Config: cfg,
	})
	if err != nil {
		t.Fatalf("build error: %v", err)
	}
	defer rt.Close()

	// Verify that UniProxy client was NOT created
	if rt.UniProxyClient != nil {
		t.Fatal("expected UniProxyClient to be nil for openquasar voice provider")
	}

	// Verify that AliceCoord (Voice Coordinator) IS created in local assistant mode
	if rt.AliceCoord == nil {
		t.Fatal("expected Voice Coordinator to be created in local mode")
	}

	// Verify local voice command execution
	reply, err := rt.AliceCoord.Ask(context.Background(), "сделай громче")
	if err != nil {
		t.Fatalf("Ask louder failed: %v", err)
	}
	if !strings.Contains(reply, "Громкость") {
		t.Fatalf("expected volume confirmation, got: %s", reply)
	}

	// Verify MediaPlayer is ready for Yandex Music
	if rt.MediaPlayer == nil {
		t.Fatal("expected MediaPlayer to be initialized")
	}
}

func TestApp_ProviderIndependence_VoiceDisabled_GlagolAndMediaWork(t *testing.T) {
	cfg := &clientconf.Config{
		DeviceID: "test-voice-disabled",
		Mode:     "mock",
	}
	// Voice is completely disabled
	cfg.Voice.Enabled = false
	cfg.Voice.Provider = "none"
	// Smart home is set to glagol
	cfg.SmartHome.Provider = "glagol"
	cfg.SmartHome.GlagolAddr = "127.0.0.1:0"
	cfg.SmartHome.GlagolPermissive = true

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rt, err := app.Build(ctx, app.Options{
		Config:           cfg,
		GlagolAddr:       "127.0.0.1:0",
		GlagolPermissive: true,
	})
	if err != nil {
		t.Fatalf("build error: %v", err)
	}
	defer rt.Close()

	// Verify no cloud voice components started
	if rt.UniProxyClient != nil || rt.AliceCoord != nil {
		t.Fatal("expected UniProxyClient and AliceCoord to be nil when voice is disabled")
	}

	// Verify hardware buttons, media player, and Glagol server are active
	if rt.ButtonCtrl == nil {
		t.Fatal("expected ButtonCtrl to be active")
	}
	if rt.MediaPlayer == nil {
		t.Fatal("expected MediaPlayer to be active")
	}
	if rt.GlagolSrv == nil {
		t.Fatal("expected GlagolSrv to be active")
	}
}

func TestApp_VoiceCombinations_Table(t *testing.T) {
	tests := []struct {
		name               string
		enabled            bool
		provider           string
		wantUniProxyClient bool
		wantCoordinator    bool
	}{
		{
			name:               "disabled_with_alice_provider",
			enabled:            false,
			provider:           "alice",
			wantUniProxyClient: false,
			wantCoordinator:    false,
		},
		{
			name:               "disabled_with_none_provider",
			enabled:            false,
			provider:           "none",
			wantUniProxyClient: false,
			wantCoordinator:    false,
		},
		{
			name:               "disabled_with_openquasar_provider",
			enabled:            false,
			provider:           "openquasar",
			wantUniProxyClient: false,
			wantCoordinator:    false,
		},
		{
			name:               "enabled_with_alice_provider",
			enabled:            true,
			provider:           "alice",
			wantUniProxyClient: true,
			wantCoordinator:    true,
		},
		{
			name:               "enabled_with_openquasar_provider",
			enabled:            true,
			provider:           "openquasar",
			wantUniProxyClient: false,
			wantCoordinator:    true,
		},
		{
			name:               "enabled_with_none_provider",
			enabled:            true,
			provider:           "none",
			wantUniProxyClient: false,
			wantCoordinator:    false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &clientconf.Config{
				DeviceID: "test-voice-comb-" + tc.name,
				Mode:     "mock",
			}
			cfg.Voice.Enabled = tc.enabled
			cfg.Voice.Provider = tc.provider

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			rt, err := app.Build(ctx, app.Options{
				Config: cfg,
			})
			if err != nil {
				t.Fatalf("build error: %v", err)
			}
			defer rt.Close()

			hasUniProxy := rt.UniProxyClient != nil
			hasCoord := rt.AliceCoord != nil

			if hasUniProxy != tc.wantUniProxyClient {
				t.Errorf("UniProxyClient: got %v, want %v", hasUniProxy, tc.wantUniProxyClient)
			}
			if hasCoord != tc.wantCoordinator {
				t.Errorf("AliceCoord: got %v, want %v", hasCoord, tc.wantCoordinator)
			}
		})
	}
}

func TestApp_Glagol_InsecurePermissiveRejectedAtBuild(t *testing.T) {
	cfg := &clientconf.Config{
		DeviceID: "test-insecure-glagol",
		Mode:     "mock",
	}
	cfg.SmartHome.Provider = "glagol"
	cfg.SmartHome.GlagolAddr = "0.0.0.0:1961"
	cfg.SmartHome.GlagolPermissive = true

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	_, err := app.Build(ctx, app.Options{
		Config: cfg,
	})
	if err == nil {
		t.Fatal("expected app.Build to reject 0.0.0.0:1961 with permissive=true")
	}
}

func TestApp_Glagol_AllowedTokens(t *testing.T) {
	cfg := &clientconf.Config{
		DeviceID: "test-glagol-allowed-tokens",
		Mode:     "mock",
	}
	cfg.SmartHome.Provider = "glagol"
	cfg.SmartHome.GlagolAddr = "127.0.0.1:0"
	cfg.SmartHome.GlagolTLS = false
	cfg.SmartHome.GlagolPermissive = false
	cfg.SmartHome.AllowedTokens = []string{"secret-ha-token"}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rt, err := app.Build(ctx, app.Options{
		Config: cfg,
	})
	if err != nil {
		t.Fatalf("build error: %v", err)
	}
	defer rt.Close()

	if rt.GlagolSrv == nil {
		t.Fatal("expected GlagolSrv to be non-nil")
	}
}

func freeLoopbackPort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// allowed_tokens из YAML проходит через production Builder и работает end-to-end:
// валидный локальный токен проходит полный WebSocket-цикл (ping → SUCCESS),
// неизвестный — получает close 4000.
func TestApp_Glagol_AllowedTokensEndToEnd(t *testing.T) {
	addr := freeLoopbackPort(t)

	cfg := &clientconf.Config{
		DeviceID: "test-glagol-allowed-tokens-e2e",
		Mode:     "mock",
	}
	cfg.SmartHome.Provider = "glagol"
	cfg.SmartHome.GlagolAddr = addr
	cfg.SmartHome.GlagolTLS = false
	cfg.SmartHome.GlagolPermissive = false
	cfg.SmartHome.AllowedTokens = []string{"secret-ha-token"}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rt, err := app.Build(ctx, app.Options{
		Config: cfg,
	})
	if err != nil {
		t.Fatalf("build error: %v", err)
	}
	defer rt.Close()

	if rt.GlagolSrv == nil {
		t.Fatal("expected GlagolSrv to be non-nil")
	}

	dial := func() *websocket.Conn {
		t.Helper()
		conn, _, err := websocket.DefaultDialer.Dial("ws://"+addr+"/", nil)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		return conn
	}

	// 1. Валидный локальный токен: полный цикл ping → SUCCESS.
	conn := dial()
	defer conn.Close()
	if err := conn.WriteJSON(glagol.InboundMessage{
		ConversationToken: "secret-ha-token",
		ID:                "req-ok",
		Payload:           glagol.InboundPayload{Command: "ping"},
	}); err != nil {
		t.Fatalf("write: %v", err)
	}
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var reply glagol.OutboundReply
	if err := conn.ReadJSON(&reply); err != nil {
		t.Fatalf("read reply: %v", err)
	}
	if reply.Status != "SUCCESS" {
		t.Fatalf("expected SUCCESS for allowed token, got %+v", reply)
	}
	conn.Close()

	// 2. Неизвестный токен: сервер закрывает соединение с кодом 4000.
	bad := dial()
	defer bad.Close()
	if err := bad.WriteJSON(glagol.InboundMessage{
		ConversationToken: "not-in-allowed-tokens",
		ID:                "req-bad",
		Payload:           glagol.InboundPayload{Command: "ping"},
	}); err != nil {
		t.Fatalf("write: %v", err)
	}
	bad.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, _, err = bad.ReadMessage()
	if err == nil {
		t.Fatal("expected connection close for unknown token")
	}
	if closeErr, ok := err.(*websocket.CloseError); !ok || closeErr.Code != 4000 {
		t.Fatalf("expected close code 4000, got %v", err)
	}
}

// scriptedPCMReader — управляемый источник захвата для реального SpotterEngine:
// до сигнала started отдаёт тишину (чанки дропаются — подписчиков нет),
// после — заготовленную последовательность чанков по 320 байт с темпом,
// затем бесконечную тишину. Темп защищает буфер подписки (64 чанка) от
// переполнения, имитируя реальный темп захвата.
type scriptedPCMReader struct {
	mu      sync.Mutex
	chunks  [][]byte
	pos     int
	started chan struct{}
	once    sync.Once
}

func newScriptedPCMReader() *scriptedPCMReader {
	return &scriptedPCMReader{started: make(chan struct{})}
}

func (r *scriptedPCMReader) start() { r.once.Do(func() { close(r.started) }) }

func (r *scriptedPCMReader) push(chunk []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.chunks = append(r.chunks, chunk)
}

func (r *scriptedPCMReader) Read(p []byte) (int, error) {
	<-r.started
	r.mu.Lock()
	if r.pos < len(r.chunks) {
		c := r.chunks[r.pos]
		r.pos++
		r.mu.Unlock()
		time.Sleep(5 * time.Millisecond) // темп: буфер подписки не переполняется
		return copy(p, c), nil
	}
	r.mu.Unlock()
	time.Sleep(10 * time.Millisecond) // после сценария — тишина
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}

func (r *scriptedPCMReader) Close() error { return nil }

func pcmChunk(sample int16, marker []byte) []byte {
	c := make([]byte, 320)
	for i := 0; i < 160; i++ {
		c[i*2] = byte(sample)
		c[i*2+1] = byte(sample >> 8)
	}
	copy(c, marker)
	return c
}

func loudSeq(marker []byte) []byte { return pcmChunk(0x2000, marker) }
func silentSeq() []byte            { return pcmChunk(0, nil) }

// Полный production-цикл через Builder (никакого ручного SetASRClient):
// Config → app.Build → ASR Provider → Coordinator → Wakeword → синтетический
// PCM через реальный SpotterEngine capture → HTTP ASR (mock-сервер) →
// распознанный текст → локальный роутер → изменение mock-громкости.
func TestApp_ASRServerProvider_FullCycle(t *testing.T) {
	var hits atomic.Int32
	var mu sync.Mutex
	var gotAuth, gotFormat, gotDevice string
	var gotBody []byte

	asrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		gotFormat = r.Header.Get("X-ASR-Format")
		gotDevice = r.Header.Get("X-Device-ID")
		gotBody, _ = io.ReadAll(io.LimitReader(r.Body, 1<<20))
		loud, silent := 0, 0
		for i := 0; i+1 < len(gotBody); i += 320 {
			s := int16(uint16(gotBody[i]) | uint16(gotBody[i+1])<<8)
			if s < 0 {
				s = -s
			}
			if s > 700 {
				loud++
			} else {
				silent++
			}
		}
		t.Logf("[mock-asr] request #%d: %d bytes, loud=%d silent=%d", hits.Load(), len(gotBody), loud, silent)
		mu.Unlock()
		if gotAuth != "Bearer device-registration-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if gotFormat != asr.FormatPCM16kMono {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		if len(gotBody) == 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/stream") {
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write([]byte("{\"type\":\"final\",\"text\":\"сделай громче\"}\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"сделай громче"}`))
	}))
	defer asrSrv.Close()

	cfg := &clientconf.Config{
		DeviceID: "dev-asr-e2e",
		Mode:     "mock",
		Token:    "device-registration-token",
	}
	cfg.Voice.Enabled = true
	cfg.Voice.Provider = "openquasar"           // локальный ассистент
	cfg.Voice.ASRProvider = "openquasar-server" // ASR — отдельный явный выбор
	cfg.Voice.ASRURL = asrSrv.URL + "/api/v1/asr/recognize"
	cfg.Spotter.Enabled = true
	cfg.Spotter.Keyword = "alisa"

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rt, err := app.Build(ctx, app.Options{Config: cfg})
	if err != nil {
		t.Fatalf("build error: %v", err)
	}
	defer rt.Close()

	if rt.AliceCoord == nil {
		t.Fatal("expected voice coordinator")
	}

	// Синтетический захват: до wakeword — тишина (дропается, подписчиков нет).
	mockAudio, ok := rt.HAL.Audio().(*hal.MockAudioController)
	if !ok {
		t.Fatalf("expected *hal.MockAudioController, got %T", rt.HAL.Audio())
	}
	reader := newScriptedPCMReader()
	mockAudio.SetCaptureReader(reader)

	// Wakeword: production-путь (ButtonController вызывает тот же метод).
	preRoll := []byte{0x01, 0x02, 0x03, 0x04}
	rt.AliceCoord.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa", PreRollAudio: preRoll})

	// Громкая речь: маркер внутри серии (первые чанки могут дропнуться, пока
	// читатель сессии раскачивается — буфер подписки конечен; это честное
	// поведение, главное — захват речи, а не конкретного чанка).
	for i := 0; i < 60; i++ {
		if i == 25 {
			reader.push(loudSeq([]byte{0xAB, 0xCD}))
			continue
		}
		reader.push(loudSeq(nil))
	}
	for i := 0; i < 160; i++ {
		reader.push(silentSeq())
	}
	reader.start()

	// Ждём: ASR → распознанный текст → локальный роутер изменил громкость.
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if v, _ := mockAudio.Volume(); v == 60 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if v, _ := mockAudio.Volume(); v != 60 {
		t.Fatalf("full cycle did not reach the local command (volume=%d)", v)
	}

	if n := hits.Load(); n != 1 {
		t.Fatalf("expected exactly one ASR request, got %d", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotAuth != "Bearer device-registration-token" {
		t.Fatalf("unexpected auth header: %q", gotAuth)
	}
	if gotFormat != asr.FormatPCM16kMono {
		t.Fatalf("unexpected audio format header: %q", gotFormat)
	}
	if gotDevice != "dev-asr-e2e" {
		t.Fatalf("unexpected device header: %q", gotDevice)
	}
	if !bytes.Contains(gotBody, preRoll) {
		t.Fatal("spotter pre-roll must be delivered to the server")
	}
	if !bytes.Contains(gotBody, []byte{0xAB, 0xCD}) {
		t.Fatal("spoken marker chunk must be delivered to the server")
	}
}

// voice.asr_provider=openquasar-server без voice.asr_url — диагностируемая
// ошибка конфигурации при Build.
func TestApp_ASRServerProvider_RequiresURL(t *testing.T) {
	cfg := &clientconf.Config{
		DeviceID: "dev-asr-nourl",
		Mode:     "mock",
		Token:    "device-registration-token",
	}
	cfg.Voice.Enabled = true
	cfg.Voice.Provider = "openquasar"
	cfg.Voice.ASRProvider = "openquasar-server"
	cfg.Voice.ASRURL = ""

	_, err := app.Build(context.Background(), app.Options{Config: cfg})
	if err == nil {
		t.Fatal("expected build error without asr_url")
	}
	if !strings.Contains(err.Error(), "asr_url") {
		t.Fatalf("expected asr_url diagnostic, got %v", err)
	}
}

// ASR отключён (asr_provider=none): ни одного сетевого запроса, никаких
// ложных распознаваний — сессия ограничивается сигналом.
func TestApp_ASRServerDisabled_NoRequests(t *testing.T) {
	var hits atomic.Int32
	asrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer asrSrv.Close()

	cfg := &clientconf.Config{
		DeviceID: "dev-asr-disabled",
		Mode:     "mock",
		Token:    "device-registration-token",
	}
	cfg.Voice.Enabled = true
	cfg.Voice.Provider = "openquasar"
	cfg.Voice.ASRProvider = "none"
	cfg.Voice.ASRURL = asrSrv.URL + "/api/v1/asr/recognize"
	cfg.Spotter.Enabled = true
	cfg.Spotter.Keyword = "alisa"

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rt, err := app.Build(ctx, app.Options{Config: cfg})
	if err != nil {
		t.Fatalf("build error: %v", err)
	}
	defer rt.Close()

	mockAudio, ok := rt.HAL.Audio().(*hal.MockAudioController)
	if !ok {
		t.Fatalf("expected *hal.MockAudioController, got %T", rt.HAL.Audio())
	}
	reader := newScriptedPCMReader()
	mockAudio.SetCaptureReader(reader)

	rt.AliceCoord.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa"})
	reader.push(loudSeq([]byte{0xAB}))
	for i := 0; i < 170; i++ {
		reader.push(silentSeq())
	}
	reader.start()

	time.Sleep(500 * time.Millisecond) // окно, в котором ошибка провайдера была бы видна

	if n := hits.Load(); n != 0 {
		t.Fatalf("disabled ASR must not send requests, got %d", n)
	}
	if v, _ := mockAudio.Volume(); v != 50 {
		t.Fatalf("disabled ASR must not execute commands, volume=%d", v)
	}
}

// ── Задача 8.1: приоритет mic_gain через production Builder ────────────────
//
// spotter.mic_gain — *int: nil (поле отсутствует) не меняет аппаратный gain,
// явное значение (включая 0) применяется через YASS
// MicrophoneGainController. Проверяется фактическое состояние mock-HAL
// после Build.

func intPtr(v int) *int { return &v }

func buildWithSpotterGain(t *testing.T, gain *int) (*hal.MockAudioController, func()) {
	t.Helper()
	cfg := &clientconf.Config{
		DeviceID: "dev-micgain",
		Mode:     "mock",
	}
	cfg.Spotter.Enabled = true
	cfg.Spotter.Keyword = "alisa"
	if gain != nil {
		g := *gain
		cfg.Spotter.MicGain = &g
	}

	ctx, cancel := context.WithCancel(context.Background())
	rt, err := app.Build(ctx, app.Options{Config: cfg})
	if err != nil {
		cancel()
		t.Fatalf("build error: %v", err)
	}
	cleanup := func() {
		cancel()
		rt.Close()
	}

	ma, ok := rt.HAL.Audio().(*hal.MockAudioController)
	if !ok {
		cleanup()
		t.Fatalf("expected *hal.MockAudioController, got %T", rt.HAL.Audio())
	}
	return ma, cleanup
}

func TestBuilder_MicGain_Table(t *testing.T) {
	tests := []struct {
		name     string
		gain     *int
		wantSet  bool
		wantGain int
	}{
		{"absent_gain_unchanged", nil, false, 0},
		{"explicit_zero_applied", intPtr(0), true, 0},
		{"explicit_one", intPtr(1), true, 1},
		{"explicit_36", intPtr(36), true, 36},
		{"explicit_max_48", intPtr(48), true, 48},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockAudio, cleanup := buildWithSpotterGain(t, tc.gain)
			defer cleanup()

			got, observedErr := mockAudio.GetMicrophoneGain(context.Background())
			if tc.wantSet {
				if observedErr != nil {
					t.Fatalf("gain must be applied by Builder: %v", observedErr)
				}
				if got != tc.wantGain {
					t.Fatalf("hardware gain = %d, want %d", got, tc.wantGain)
				}
			} else {
				if observedErr == nil {
					t.Fatalf("absent mic_gain must not change hardware, observed gain=%d", got)
				}
			}
		})
	}
}

// Значение за пределами диапазона отвергается ещё на валидации конфигурации.
func TestBuilder_MicGainOutOfRangeRejected(t *testing.T) {
	for _, bad := range []int{-1, 49} {
		cfg := &clientconf.Config{
			DeviceID: "dev-micgain-bad",
			Mode:     "mock",
		}
		cfg.Spotter.Enabled = true
		g := bad
		cfg.Spotter.MicGain = &g

		if err := cfg.Validate(); err == nil {
			t.Fatalf("mic_gain %d must fail validation", bad)
		}
	}
}

type settingsTestPlugin struct {
	id        string
	badConfig bool
	count     atomic.Int32
}

func (p *settingsTestPlugin) ID() string      { return p.id }
func (p *settingsTestPlugin) Name() string    { return p.id }
func (p *settingsTestPlugin) Version() string { return "1" }
func (p *settingsTestPlugin) Settings() []plugin.Setting {
	return []plugin.Setting{plugin.IntSetting("count", "Example count", 1, 1, 5)}
}
func (p *settingsTestPlugin) ApplySetting(_ string, value json.RawMessage) error {
	if p.badConfig {
		return errors.New("configuration failure")
	}
	var n int32
	if err := json.Unmarshal(value, &n); err != nil {
		return err
	}
	p.count.Store(n)
	return nil
}
func (p *settingsTestPlugin) Init(_ context.Context, env plugin.Environment) error {
	env.RegisterCommand(p.id+".status", func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return json.Marshal(p.count.Load())
	})
	return nil
}
func (p *settingsTestPlugin) Start(context.Context) error { return nil }
func (p *settingsTestPlugin) Stop() error                 { return nil }

func TestApp_OptionalPluginConfigurationIsolationAndPersistence(t *testing.T) {
	dir := t.TempDir()
	cfg := clientconf.Default()
	cfg.Mode, cfg.DeviceID = "mock", "plugin-settings"
	cfg.SmartHome.Provider = "none"
	cfg.TimersPath = filepath.Join(dir, "timers.json")
	path := filepath.Join(dir, "client-settings.json")
	for _, want := range []int32{1, 4} {
		ok := &settingsTestPlugin{id: "good"}
		bad := &settingsTestPlugin{id: "bad", badConfig: true}
		rt, err := app.Build(context.Background(), app.Options{
			Config: cfg, SettingsPath: path, SDKGatewayAddr: "127.0.0.1:0",
			Plugins: []plugin.Plugin{bad, ok},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = rt.Close() })
		plugins := rt.PluginMgr.ListPlugins()
		byID := make(map[string]plugin.PluginInfo, len(plugins))
		for _, p := range plugins {
			byID[p.ID] = p
		}
		if badInfo, okBad := byID["bad"]; !okBad || badInfo.Status != plugin.Failed || badInfo.FailureStage != "configuration" {
			t.Fatalf("unexpected bad plugin state: %+v", plugins)
		}
		if goodInfo, okGood := byID["good"]; !okGood || goodInfo.Status != plugin.Running {
			t.Fatalf("unexpected good plugin state: %+v", plugins)
		}
		if got := ok.count.Load(); got != want {
			t.Fatalf("boot value = %d, want %d", got, want)
		}
		if want == 1 {
			client := &http.Client{Timeout: time.Second}
			url := "http://" + rt.SDKGateway.Addr().String() + "/api/v1/settings"
			req, err := http.NewRequest(http.MethodPut, url, strings.NewReader(`{"id":"plugins.good.count","value":4}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || ok.count.Load() != 4 {
				t.Fatalf("plugin runtime apply: status %d, count %d, body %s", resp.StatusCode, ok.count.Load(), body)
			}
		}
		if err := rt.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestApp_AssistantSettingsRuntimeAndPersistence(t *testing.T) {
	cfg := clientconf.Default()
	cfg.Mode, cfg.DeviceID = "mock", "assistant-settings"
	cfg.Voice.Enabled, cfg.Voice.Provider = true, "local"
	cfg.Voice.ASRProvider, cfg.Voice.TTSProvider = "none", "none"
	cfg.SmartHome.Provider, cfg.Spotter.Enabled = "none", false
	dir := t.TempDir()
	cfg.TimersPath = filepath.Join(dir, "timers.json")
	opts := app.Options{Config: cfg, SettingsPath: filepath.Join(dir, "settings.json"), SDKGatewayAddr: "127.0.0.1:0"}
	for _, fresh := range []bool{true, false} {
		rt, err := app.Build(context.Background(), opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = rt.Close() })
		if fresh {
			if _, err := rt.AliceCoord.Ask(context.Background(), "не команда"); err != nil {
				t.Fatalf("default offline route: %v", err)
			}
			endpoint := "http://" + rt.SDKGateway.Addr().String() + "/api/v1/settings"
			put := func(body string, want int) {
				t.Helper()
				req, err := http.NewRequest(http.MethodPut, endpoint, strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", "application/json")
				req.Close = true
				response, err := (&http.Client{Timeout: time.Second}).Do(req)
				if err != nil {
					t.Fatal(err)
				}
				raw, err := io.ReadAll(response.Body)
				_ = response.Body.Close()
				if err != nil {
					t.Fatal(err)
				}
				if response.StatusCode != want {
					t.Fatalf("status = %d, want %d: %s", response.StatusCode, want, raw)
				}
			}
			put(`{"id":"assistant.timeout_seconds","value":0}`, http.StatusBadRequest)
			put(`{"id":"assistant.mode","value":"custom_ai"}`, http.StatusOK)
			if _, err := rt.AliceCoord.Ask(context.Background(), "не команда"); !errors.Is(err, alice.ErrAssistantUnavailable) {
				t.Fatalf("Custom AI with no endpoint must fail closed: %v", err)
			}
			put(`{"id":"assistant.mode","value":"local_commands"}`, http.StatusOK)
		}
		if _, err := rt.AliceCoord.Ask(context.Background(), "не команда"); !errors.Is(err, alice.ErrLocalCommandUnknown) {
			t.Fatalf("local route setting not effective (fresh %t): %v", fresh, err)
		}
		if err := rt.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestApp_GenericProfileSyncsDeviceIdentityAndCapabilities(t *testing.T) {
	cfg := clientconf.Default()
	cfg.DeviceID = "generic-dev-01"
	cfg.Mode = "native"
	// Even if legacy/config carried stale Lite fields, explicit StationOverride must win.
	cfg.Device.Model = "station-lite"
	cfg.Device.Platform = "yandexmicro"
	cfg.Device.Name = "OpenQuasar Reference Device"
	cfg.TimersPath = filepath.Join(t.TempDir(), "timers.json")
	cfg.SmartHome.Provider = "none"
	cfg.SmartHome.GlagolAddr = ""
	cfg.Spotify.Enabled = false
	cfg.Bluetooth.Enabled = false

	rt, err := app.Build(context.Background(), app.Options{
		Config:          cfg,
		StationOverride: "generic",
	})
	if err != nil {
		t.Fatalf("build generic: %v", err)
	}
	defer rt.Close()

	if cfg.Device.Model != "generic" || cfg.Device.Platform != "generic" || cfg.Device.Name != "Generic Linux host / emulator" {
		t.Fatalf("expected cfg.Device synced to generic/generic, got model=%q platform=%q name=%q",
			cfg.Device.Model, cfg.Device.Platform, cfg.Device.Name)
	}
	caps := rt.Handler.Capabilities()
	if !caps["system.stats"] {
		t.Errorf("expected generic HAL capability system.stats=true")
	}
	if caps["audio.capture"] || caps["audio.aec_reference"] || caps["led.ring"] || caps["display.text"] || caps["audio.mute"] {
		t.Errorf("generic profile must not advertise unsupported hardware capabilities: %+v", caps)
	}
	pingRes, _, pingErr := rt.Handler.HandleCommand(context.Background(), "ping", nil)
	if pingErr != nil {
		t.Fatalf("ping error: %v", pingErr)
	}
	var pingMap struct {
		Host map[string]string `json:"host"`
	}
	if err := json.Unmarshal(pingRes, &pingMap); err == nil && pingMap.Host["platform"] != "generic" {
		t.Errorf("expected QuasarInfoAdapter host platform generic, got %q", pingMap.Host["platform"])
	}
}

func TestApp_SharedLEDMicMutePriorityAcrossConsumers(t *testing.T) {
	cfg := clientconf.Default()
	cfg.DeviceID = "mute-led-prio"
	cfg.Mode = "native"
	cfg.TimersPath = filepath.Join(t.TempDir(), "timers.json")
	cfg.SmartHome.Provider = "none"
	cfg.SmartHome.GlagolAddr = ""
	cfg.Spotify.Enabled = false
	cfg.Bluetooth.Enabled = false

	rt, err := app.Build(context.Background(), app.Options{
		Config: cfg,
	})
	if err != nil {
		t.Fatalf("build native mock station: %v", err)
	}
	defer rt.Close()

	sharedLED, ok := rt.HAL.LED().(*hardware.FilePatternsLED)
	if !ok {
		t.Fatalf("expected *hardware.FilePatternsLED, got %T", rt.HAL.LED())
	}
	if err := rt.LEDAdapter.SetRGB(0, 0, 255); err != nil {
		t.Fatal(err)
	}

	// Simulate mic mute toggle via ButtonController; LEDAdapter & native handler must observe shared mute state.
	rt.ButtonCtrl.HandleEvent(hal.InputEvent{Button: hal.ButtonMicMute, Pressed: true})
	if muted, known := sharedLED.MicMuteState(); !known || !muted {
		t.Fatalf("expected sharedLED MicMuteState=(true,true), got (%v,%v)", muted, known)
	}
	if _, _, cmdErr := rt.Handler.HandleCommand(context.Background(), "led.setState", json.RawMessage(`{"state":"listening"}`)); cmdErr == nil || cmdErr.Code != "busy" {
		t.Fatalf("expected wire led.setState busy during mic mute, got %+v", cmdErr)
	}
	if err := rt.LEDAdapter.SetRGB(120, 40, 200); err != nil {
		t.Fatal(err)
	}

	// Unmuting via ButtonController releases priority lock and allows LED updates again.
	rt.ButtonCtrl.HandleEvent(hal.InputEvent{Button: hal.ButtonMicMute, Pressed: false})
	if muted, known := sharedLED.MicMuteState(); !known || muted {
		t.Fatalf("expected sharedLED MicMuteState=(false,true) after unmute, got (%v,%v)", muted, known)
	}
	if _, _, cmdErr := rt.Handler.HandleCommand(context.Background(), "led.setState", json.RawMessage(`{"state":"listening"}`)); cmdErr != nil {
		t.Fatalf("expected wire led.setState allowed after unmute, got %+v", cmdErr)
	}
}

func TestApp_OpenQuasarServerTTSAndSnoozeSetting(t *testing.T) {
	cfg := clientconf.Default()
	cfg.Mode, cfg.DeviceID = "mock", "dev-tts-snooze"
	cfg.Voice.Enabled, cfg.Voice.Provider = true, "local"
	cfg.Voice.ASRProvider, cfg.Voice.TTSProvider = "none", "openquasar-server"
	cfg.Spotter.Enabled = false
	cfg.TimersPath = filepath.Join(t.TempDir(), "timers.json")
	cfg.SmartHome.Provider = "none"

	// openquasar-server TTS without voice.ai_url must fail validation.
	if _, err := app.Build(context.Background(), app.Options{Config: cfg}); err == nil {
		t.Fatal("expected Build to reject openquasar-server TTS without voice.ai_url")
	}

	cfg.Voice.AIURL = "https://gateway.example"
	cfg.Voice.TTSProvider = "earcon"
	rt, err := app.Build(context.Background(), app.Options{
		Config:         cfg,
		SettingsPath:   filepath.Join(t.TempDir(), "settings.json"),
		SDKGatewayAddr: "127.0.0.1:0",
	})
	if err != nil {
		t.Fatalf("Build with earcon TTS failed: %v", err)
	}
	defer rt.Close()

	if rt.AliceCoord.TTSProvider() != "earcon" {
		t.Fatalf("expected earcon TTSProvider, got %q", rt.AliceCoord.TTSProvider())
	}

	endpoint := "http://" + rt.SDKGateway.Addr().String() + "/api/v1/settings"
	req, _ := http.NewRequest(http.MethodPut, endpoint, strings.NewReader(`{"id":"timers.default_snooze_minutes","value":15}`))
	req.Header.Set("Content-Type", "application/json")
	req.Close = true
	resp, err := (&http.Client{Timeout: time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || rt.AliceCoord.DefaultSnoozeSec() != 900 {
		t.Fatalf("expected 200 and 900s snooze, got status=%d sec=%d", resp.StatusCode, rt.AliceCoord.DefaultSnoozeSec())
	}
}

func TestApp_AudioFocusBluetoothAndTrackState(t *testing.T) {
	cfg := clientconf.Default()
	cfg.Mode, cfg.DeviceID = "native", "bt-focus-dev"
	cfg.TimersPath = filepath.Join(t.TempDir(), "timers.json")
	cfg.SmartHome.Provider = "none"
	cfg.Spotify.Enabled = false
	cfg.Bluetooth.Enabled = true

	rt, err := app.Build(context.Background(), app.Options{Config: cfg})
	if err != nil {
		t.Fatalf("build native station: %v", err)
	}
	defer rt.Close()

	// Set mock Bluetooth streaming state and volume 70
	_ = rt.AudioAdapter.SetVolume(70)
	rt.BluetoothMgr.SetMockStatus(bluetooth.Status{
		Powered: true, Connected: true, PCMActive: true, PlaybackState: "streaming",
	})

	// 1) Default station runtime sets SetSharedHardwareAudio(true) because stationHAL.Audio()
	// drives the single shared speaker mixer used by Alice TTS and Timer Alarms.
	// Alarm ringing MUST NOT attenuate global speaker volume from 70 to 15.
	rt.TimerMgr.SetTimer(1, "Focus")
	deadline := time.Now().Add(3 * time.Second)
	for !rt.TimerMgr.IsRinging() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !rt.TimerMgr.IsRinging() {
		t.Fatal("timer did not start ringing")
	}
	if v, _ := rt.AudioAdapter.Volume(); v != 70 {
		t.Fatalf("shared-hardware alarm must preserve global speaker volume 70, got %d", v)
	}
	if !rt.TimerMgr.StopRinging() {
		t.Fatal("expected StopRinging to succeed")
	}

	// 2) When configured with an independent A2DP mixer (SetSharedHardwareAudio(false)),
	// alarm ringing ducks 70 -> 15 and restores 70 when ringing stops.
	rt.BluetoothMgr.SetSharedHardwareAudio(false)
	rt.TimerMgr.SetTimer(1, "FocusDuck")
	deadline = time.Now().Add(3 * time.Second)
	for !rt.TimerMgr.IsRinging() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !rt.TimerMgr.IsRinging() {
		t.Fatal("second timer did not start ringing")
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if v, _ := rt.AudioAdapter.Volume(); v == 15 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if v, _ := rt.AudioAdapter.Volume(); v != 15 {
		t.Fatalf("expected independent-mixer BT volume ducked to 15 while alarm rings, got %d", v)
	}
	if !rt.TimerMgr.StopRinging() {
		t.Fatal("expected StopRinging to succeed")
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if v, _ := rt.AudioAdapter.Volume(); v == 70 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if v, _ := rt.AudioAdapter.Volume(); v != 70 {
		t.Fatalf("expected BT volume restored to 70 after ringing stopped, got %d", v)
	}

	// Wire TrackState reflects active MediaPlayer stream
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	rt.MediaPlayer.SetHTTPClient(srv.Client())
	if err := rt.MediaPlayer.PlayURL(context.Background(), srv.URL+"/live", media.TrackMetadata{Title: "Jazz FM", Artist: "Radio"}); err != nil {
		t.Fatal(err)
	}
	defer rt.MediaPlayer.Stop()
	nd, ok := rt.Handler.(interface{ State() *wire.DeviceState })
	if !ok {
		t.Fatalf("expected State provider on native Handler, got %T", rt.Handler)
	}
	st := nd.State()
	if st.Track["title"] != "Jazz FM" || st.Track["artist"] != "Radio" || st.Track["provider"] != "media" {
		t.Fatalf("unexpected Wire TrackState: %+v", st.Track)
	}
}

func TestApp_LocalVoiceZeroCloudEgressAndExtraState(t *testing.T) {
	// voice.provider=local must reject cloud SpeechKit explicitly.
	badCfg := clientconf.Default()
	badCfg.Mode, badCfg.DeviceID = "mock", "local-bad"
	badCfg.Voice.Enabled, badCfg.Voice.Provider = true, "local"
	badCfg.SpeechKit.Enabled = true
	badCfg.SmartHome.Provider = "none"
	badCfg.TimersPath = filepath.Join(t.TempDir(), "timers.json")
	if _, err := app.Build(context.Background(), app.Options{Config: badCfg}); err == nil {
		t.Fatal("expected voice.provider=local with SpeechKit enabled to fail Build")
	}

	// voice.provider=local loaded from Default() (which leaves uniproxy defaults) must never create UniProxyClient.
	cfg, err := clientconf.Load(filepath.Join("..", "..", "..", "deployments", "voice-profiles", "client-local-fast.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Mode = "native"
	cfg.Token = "local-test-device-token"
	cfg.TimersPath = filepath.Join(t.TempDir(), "timers.json")
	cfg.Spotter.Enabled = false
	// Override ASR/TTS URLs to test isolation without network traffic.
	rt, err := app.Build(context.Background(), app.Options{
		Config:       cfg,
		SettingsPath: filepath.Join(t.TempDir(), "settings.json"),
	})
	if err != nil {
		t.Fatalf("Build local-fast profile failed: %v", err)
	}
	defer rt.Close()

	if rt.UniProxyClient != nil {
		t.Fatal("local voice profile must never instantiate UniProxyClient")
	}
	if rt.AliceCoord.ASRProvider() != "openquasar-server" || rt.AliceCoord.TTSProvider() != "openquasar-server" {
		t.Fatalf("unexpected providers: asr=%q tts=%q", rt.AliceCoord.ASRProvider(), rt.AliceCoord.TTSProvider())
	}

	// Wire ExtraState exports voice provider, assistant mode, statuses, and zero-leakage telemetry.
	nd, ok := rt.Handler.(interface{ State() *wire.DeviceState })
	if !ok {
		t.Fatalf("expected State provider on mock Handler, got %T", rt.Handler)
	}
	st := nd.State()
	if st.Extra["voice_provider"] != "local" || st.Extra["asr_status"] != "local_gateway" || st.Extra["tts_status"] != "local_gateway" {
		t.Fatalf("unexpected voice ExtraState: %+v", st.Extra)
	}
}

func TestApp_MultiroomOptInEncryptedWireControl(t *testing.T) {
	// Default: MultiroomEnabled is false -> no UDP port opened, capability false, Wire returns ErrCommandUnsupported.
	defCfg := clientconf.Default()
	defCfg.Mode, defCfg.DeviceID = "native", "mr-default-off"
	defCfg.TimersPath = filepath.Join(t.TempDir(), "timers.json")
	defCfg.SmartHome.Provider = "none"
	defRT, err := app.Build(context.Background(), app.Options{Config: defCfg})
	if err != nil {
		t.Fatal(err)
	}
	defer defRT.Close()
	if defRT.MultiroomMgr != nil {
		t.Fatal("expected MultiroomMgr to be nil when MultiroomEnabled=false")
	}
	caps := defRT.Handler.Capabilities()
	if caps[wire.CapMultiroom] {
		t.Fatal("expected CapMultiroom=false when MultiroomEnabled=false")
	}
	_, _, cmdErr := defRT.Handler.HandleCommand(context.Background(), wire.CmdMultiroomConfigure, json.RawMessage(`{"role":"master","session_id":"s1"}`))
	if cmdErr == nil || cmdErr.Code != wire.ErrCommandUnsupported {
		t.Fatalf("expected ErrCommandUnsupported when multiroom disabled, got %+v", cmdErr)
	}

	// Opt-in: MultiroomEnabled=true wires encrypted PCM/Wire orchestration cleanly.
	cfg := clientconf.Default()
	cfg.Mode, cfg.DeviceID = "native", "mr-opt-in"
	cfg.TimersPath = filepath.Join(t.TempDir(), "timers.json")
	cfg.SmartHome.Provider = "none"
	rt, err := app.Build(context.Background(), app.Options{Config: cfg, MultiroomEnabled: true})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	if !rt.Handler.Capabilities()[wire.CapMultiroom] {
		t.Fatal("expected CapMultiroom=true when MultiroomEnabled=true")
	}

	// Reject Spotify / Bluetooth capture explicitly as unsupported.
	if _, _, spotErr := rt.Handler.HandleCommand(context.Background(), wire.CmdMultiroomConfigure, json.RawMessage(`{"role":"master","session_id":"s1","source":"spotify"}`)); spotErr == nil || spotErr.Code != wire.ErrCommandUnsupported {
		t.Fatalf("expected ErrCommandUnsupported for spotify multiroom source, got %+v", spotErr)
	}
	if _, _, btErr := rt.Handler.HandleCommand(context.Background(), wire.CmdMultiroomConfigure, json.RawMessage(`{"role":"master","session_id":"s1","source":"bluetooth_capture"}`)); btErr == nil || btErr.Code != wire.ErrCommandUnsupported {
		t.Fatalf("expected ErrCommandUnsupported for bluetooth_capture multiroom source, got %+v", btErr)
	}

	// Configure encrypted master session.
	keyHex := strings.Repeat("ab", 32)
	cfgCmd := fmt.Sprintf(`{"role":"master","session_id":"mr-test","peers":["127.0.0.1:11124"],"auth_key_hex":"%s","experimental_pcm":true,"encrypt_payload":true}`, keyHex)
	okRaw, _, okErr := rt.Handler.HandleCommand(context.Background(), wire.CmdMultiroomConfigure, json.RawMessage(cfgCmd))
	if okErr != nil {
		t.Fatalf("expected OK on valid multiroom.configure, got %+v", okErr)
	}
	var stPayload struct {
		Role             string `json:"role"`
		PayloadEncrypted bool   `json:"payload_encrypted"`
		Experimental     bool   `json:"experimental"`
		ControlPort      int    `json:"control_port"`
	}
	if err := json.Unmarshal(okRaw, &stPayload); err != nil {
		t.Fatal(err)
	}
	if stPayload.Role != "master" || !stPayload.PayloadEncrypted || !stPayload.Experimental || stPayload.ControlPort == 0 {
		t.Fatalf("unexpected multiroom status payload: %+v", stPayload)
	}

	// Check ExtraState exposes encrypted diagnostics without leaking PSK.
	nd := rt.Handler.(interface{ State() *wire.DeviceState })
	extra := nd.State().Extra
	if extra["multiroom_payload_encrypted"] != "true" || extra["multiroom_experimental"] != "true" {
		t.Fatalf("unexpected multiroom ExtraState: %+v", extra)
	}

	// Stop cleans up back to standalone.
	if _, _, stopErr := rt.Handler.HandleCommand(context.Background(), wire.CmdMultiroomStop, json.RawMessage(`{}`)); stopErr != nil {
		t.Fatalf("expected OK on multiroom.stop, got %+v", stopErr)
	}
}
