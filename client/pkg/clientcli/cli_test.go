package clientcli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"openquasar/client/adapters"
	"openquasar/client/pkg/clientconf"
	"openquasar/client/pkg/media"
	"openquasar/client/pkg/mock"
	"openquasar/client/pkg/spotter"
)

type testAudio struct {
	vol     int
	playing bool
}

func (t *testAudio) AudioAvailable() bool   { return true }
func (t *testAudio) SetVolume(v int) error  { t.vol = v; return nil }
func (t *testAudio) Volume() (int, error)   { return t.vol, nil }
func (t *testAudio) Play() error            { t.playing = true; return nil }
func (t *testAudio) Pause() error           { t.playing = false; return nil }
func (t *testAudio) Stop() error            { t.playing = false; return nil }
func (t *testAudio) Next() error            { return nil }
func (t *testAudio) Prev() error            { return nil }
func (t *testAudio) Playing() (bool, error) { return t.playing, nil }

func setupTestCLI() (*CLI, *testAudio, *bytes.Buffer) {
	cfg := clientconf.Default()
	dev := mock.New(cfg, nil)
	ta := &testAudio{vol: 40}
	out := &bytes.Buffer{}

	cli := New(dev, ta, 1961, nil, nil)
	cli.Out = out
	return cli, ta, out
}

func TestCLIVolumeCommands(t *testing.T) {
	cli, ta, out := setupTestCLI()

	// 1. set volume
	exit, err := cli.Execute("volume 75")
	if err != nil || exit {
		t.Fatalf("unexpected result: exit=%v err=%v", exit, err)
	}
	if ta.vol != 75 {
		t.Fatalf("audio vol mismatch: %d", ta.vol)
	}
	if !strings.Contains(out.String(), "Volume set to 75%") {
		t.Fatalf("output mismatch: %s", out.String())
	}

	// 2. vol shortcut '+' (+5%)
	out.Reset()
	cli.Execute("+")
	if ta.vol != 80 {
		t.Fatalf("audio vol after + mismatch: %d", ta.vol)
	}

	// 3. vol shortcut '-' (-5%)
	cli.Execute("-")
	if ta.vol != 75 {
		t.Fatalf("audio vol after - mismatch: %d", ta.vol)
	}

	// 4. print volume
	out.Reset()
	cli.Execute("vol")
	if !strings.Contains(out.String(), "Current volume: 75%") {
		t.Fatalf("print vol output: %s", out.String())
	}
}

func TestCLIPlaybackCommands(t *testing.T) {
	cli, ta, out := setupTestCLI()

	// 1. play
	cli.Execute("play")
	if !ta.playing {
		t.Fatal("audio not playing")
	}
	if !strings.Contains(out.String(), "PLAYING") {
		t.Fatalf("output: %s", out.String())
	}

	// 2. toggle shortcut 'p' -> pause
	out.Reset()
	cli.Execute("p")
	if ta.playing {
		t.Fatal("audio still playing after toggle")
	}
	if !strings.Contains(out.String(), "PAUSED") {
		t.Fatalf("output: %s", out.String())
	}

	// 3. stop
	out.Reset()
	cli.Execute("stop")
	if !strings.Contains(out.String(), "STOPPED") {
		t.Fatalf("output: %s", out.String())
	}
}

func TestCLIStateAndHelp(t *testing.T) {
	cli, _, out := setupTestCLI()

	// 1. state
	cli.Execute("state")
	if !strings.Contains(out.String(), `"volume"`) {
		t.Fatalf("state output missing volume: %s", out.String())
	}

	// 2. help
	out.Reset()
	cli.Execute("help")
	if !strings.Contains(out.String(), "Commands:") {
		t.Fatalf("help output: %s", out.String())
	}

	// 3. exit
	exit, _ := cli.Execute("exit")
	if !exit {
		t.Fatal("expected exit=true")
	}
	exit, _ = cli.Execute("x")
	if !exit {
		t.Fatal("expected exit=true for x shortcut")
	}
}

func TestCLIRunInteractive(t *testing.T) {
	cli, ta, out := setupTestCLI()
	input := "vol 60\nplay\npause\nx\n"
	cli.In = strings.NewReader(input)

	err := cli.RunInteractive(context.Background())
	if err != nil {
		t.Fatalf("RunInteractive error: %v", err)
	}
	if ta.vol != 60 {
		t.Fatalf("final vol mismatch: %d", ta.vol)
	}
	if !strings.Contains(out.String(), "Volume set to 60%") || !strings.Contains(out.String(), "Goodbye!") {
		t.Fatalf("output mismatch: %s", out.String())
	}
}

func TestCLIRunCommand(t *testing.T) {
	cli, ta, _ := setupTestCLI()
	err := cli.RunCommand([]string{"volume", "88"})
	if err != nil {
		t.Fatal(err)
	}
	if ta.vol != 88 {
		t.Fatalf("RunCommand vol mismatch: %d", ta.vol)
	}

	err = cli.RunCommand([]string{})
	if err == nil {
		t.Fatal("expected error on empty args")
	}
}

func TestCLIStopCancelsActiveMedia(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		close(started)
		<-req.Context().Done()
		close(stopped)
	}))
	defer server.Close()
	cli, _, _ := setupTestCLI()
	player := media.NewMediaPlayer(nil, nil, nil, nil)
	defer player.Stop()
	cli.SetMedia(player)
	if err := player.PlayURL(context.Background(), server.URL, media.TrackMetadata{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("media HTTP request did not start")
	}
	if _, err := cli.Execute("stop"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("stop did not cancel the media HTTP request")
	}
}

func TestCLIPlayTrackRequiresMusicToken(t *testing.T) {
	t.Setenv("YANDEX_MUSIC_TOKEN", "")
	cli, _, _ := setupTestCLI()
	if _, err := cli.Execute("play-track 123"); err == nil || !strings.Contains(err.Error(), "music token is required") {
		t.Fatalf("expected a provider-specific credential error, got %v", err)
	}
}

type singleCaptureStream struct {
	adapters.NoopAudioStream
	starts atomic.Int32
	reader io.ReadCloser
}

func (s *singleCaptureStream) CaptureAvailable() bool { return true }

func (s *singleCaptureStream) StartCapture(_ context.Context, sampleRate, channels int) (io.ReadCloser, error) {
	if sampleRate != 16000 || channels != 1 {
		return nil, errors.New("unexpected capture format")
	}
	if s.starts.Add(1) > 1 {
		return nil, io.ErrUnexpectedEOF
	}
	return s.reader, nil
}

func TestCLISpotterTestUsesRunningSpotterSubscription(t *testing.T) {
	pr, pw := io.Pipe()
	stream := &singleCaptureStream{reader: pr}
	cfg := spotter.DefaultConfig()
	cfg.Enabled = true
	sp := spotter.NewEngine(cfg, stream, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := sp.Start(ctx); err != nil {
		t.Fatalf("spotter Start: %v", err)
	}
	defer func() {
		_ = pw.Close()
		sp.Stop()
	}()

	cli, _, out := setupTestCLI()
	cli.AudioStream = stream
	cli.SetSpotterEngine(sp)

	go func() {
		chunk := make([]byte, 320)
		for i := 0; i < len(chunk); i += 2 {
			chunk[i], chunk[i+1] = 0x20, 0x03 // amplitude ~800
		}
		for i := 0; i < 30; i++ {
			if _, err := pw.Write(chunk); err != nil {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	if _, err := cli.Execute("spotter test 1"); err != nil {
		t.Fatalf("spotter test via running engine failed: %v", err)
	}
	if got := stream.starts.Load(); got != 1 {
		t.Fatalf("expected single shared StartCapture call, got %d", got)
	}
	if !strings.Contains(out.String(), "max amplitude=800") {
		t.Fatalf("expected PCM from shared subscription in output, got: %s", out.String())
	}
}
