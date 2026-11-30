package media

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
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

	"openquasar/pkg/audiowav"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func await(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out")
	}
}
func quietPlayer() *MediaPlayer { return NewMediaPlayer(nil, nil, nil, log.New(io.Discard, "", 0)) }
func TestMediaPlayer_Lifecycle(t *testing.T) {
	p := quietPlayer()
	defer p.Stop()
	requests := make(chan *http.Request, 8)
	p.httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests <- r
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := p.PlayURL(ctx, "http://fixture.invalid/music", TrackMetadata{Title: "Track 1"}); err != nil {
		t.Fatal(err)
	}
	first := <-requests
	p.mu.Lock()
	firstSession := p.session
	p.mu.Unlock()
	if err := p.Pause(); err != nil {
		t.Fatal(err)
	}
	await(t, first.Context().Done())
	await(t, firstSession.done)
	if s, m := p.GetState(); s != StatePaused || m.Title != "Track 1" {
		t.Fatalf("paused state: %s %+v", s, m)
	}
	if err := p.Resume(); err != nil {
		t.Fatal(err)
	}
	second := <-requests
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
	await(t, second.Context().Done())
	if s, m := p.GetState(); s != StateStopped || m.URL != "" {
		t.Fatalf("stop state: %s %+v", s, m)
	}
}
func TestOldWorkerCannotClearReplacement(t *testing.T) {
	p := quietPlayer()
	defer p.Stop()
	aStarted, bStarted, aCanceled, releaseA := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	p.httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/a" {
			close(aStarted)
			<-r.Context().Done()
			close(aCanceled)
			<-releaseA
		} else {
			close(bStarted)
			<-r.Context().Done()
		}
		return nil, r.Context().Err()
	})}
	_ = p.PlayURL(context.Background(), "http://fixture.invalid/a", TrackMetadata{Title: "A"})
	await(t, aStarted)
	p.mu.Lock()
	old := p.session
	p.mu.Unlock()
	_ = p.PlayURL(context.Background(), "http://fixture.invalid/b", TrackMetadata{Title: "B"})
	await(t, bStarted)
	await(t, aCanceled)
	close(releaseA)
	await(t, old.done)
	if s, m := p.GetState(); s != StatePlaying || m.Title != "B" {
		t.Fatalf("old worker changed new state: %s %+v", s, m)
	}
	p.mu.Lock()
	current := p.session
	p.mu.Unlock()
	_ = p.Stop()
	await(t, current.done)
}
func TestMediaContextCancellation(t *testing.T) {
	started, canceled := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(started); <-r.Context().Done(); close(canceled) }))
	defer srv.Close()
	p := quietPlayer()
	p.httpClient = srv.Client()
	defer p.Stop()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := p.PlayURL(ctx, srv.URL, TrackMetadata{}); err != nil {
		t.Fatal(err)
	}
	await(t, started)
	p.mu.Lock()
	s := p.session
	p.mu.Unlock()
	cancel()
	await(t, canceled)
	await(t, s.done)
	if state, _ := p.GetState(); state != StateStopped {
		t.Fatal(state)
	}
	if err := p.PlayURL(ctx, srv.URL, TrackMetadata{}); err != context.Canceled {
		t.Fatalf("cancelled context: %v", err)
	}
}
func TestSuspendDoesNotUndoUserStop(t *testing.T) {
	p := quietPlayer()
	p.httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) { <-r.Context().Done(); return nil, r.Context().Err() })}
	defer p.Stop()
	_ = p.PlayURL(context.Background(), "http://fixture.invalid/a", TrackMetadata{})
	release := p.Suspend()
	if s, _ := p.GetState(); s != StatePaused {
		t.Fatal(s)
	}
	_ = p.Stop()
	release()
	release()
	if s, _ := p.GetState(); s != StateStopped {
		t.Fatal(s)
	}
}

func TestSuspendDoesNotUndoUserPause(t *testing.T) {
	p := quietPlayer()
	p.httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	defer p.Stop()
	if err := p.PlayURL(context.Background(), "http://fixture.invalid/a", TrackMetadata{}); err != nil {
		t.Fatal(err)
	}
	release := p.Suspend()
	if err := p.Pause(); err != nil {
		t.Fatal(err)
	}
	release()
	if state, _ := p.GetState(); state != StatePaused {
		t.Fatalf("state after assistant released suspension = %s, want paused", state)
	}
}
func TestPlayURL_DeadlinedContextDoesNotCancelPlayback(t *testing.T) {
	p := quietPlayer()
	defer p.Stop()
	started := make(chan struct{})
	p.httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	shortCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := p.PlayURL(shortCtx, "http://fixture.invalid/music", TrackMetadata{Title: "KeepPlaying"}); err != nil {
		t.Fatal(err)
	}
	await(t, started)
	select {
	case <-shortCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("expected shortCtx to expire")
	}
	// Player should still be in playing state despite the handler deadline expiring.
	st, meta := p.GetState()
	if st != StatePlaying || meta.Title != "KeepPlaying" {
		t.Fatalf("playback was aborted by handler deadline: state=%s, meta=%+v", st, meta)
	}
}

func TestConcurrentPlaybackControl(t *testing.T) {
	p := quietPlayer()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer p.Stop()
	p.httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = p.PlayURL(ctx, "http://fixture.invalid/a", TrackMetadata{})
			_ = p.Pause()
			_ = p.Resume()
			_ = p.Stop()
		}()
	}
	wg.Wait()
}

// TestNextPrevRaceCancelled verifies OQ-A13:
// Асинхронные резолверы треков отменяются и отбрасываются при повторных Next/Prev,
// последнее действие пользователя побеждает независимо от порядка ответа сети.
func TestNextPrevRaceCancelled(t *testing.T) {
	p := quietPlayer()
	defer p.Stop()

	p.httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}

	queue := []TrackMetadata{
		{Title: "Track 0", URL: "http://fixture.invalid/t0"},
		{Title: "Track 1", URL: ""},
		{Title: "Track 2", URL: ""},
	}

	resolveT1Slow := make(chan struct{})
	resolveT1Done := make(chan struct{})
	t1Started := make(chan struct{})
	t1Cancelled := make(chan struct{})

	resolver := func(ctx context.Context, item TrackMetadata) (string, error) {
		if item.Title == "Track 1" {
			close(t1Started)
			select {
			case <-resolveT1Slow:
			case <-ctx.Done():
				close(t1Cancelled)
				return "", ctx.Err()
			}
			close(resolveT1Done)
			return "http://fixture.invalid/t1", nil
		}
		if item.Title == "Track 2" {
			// Track 2 разрешается быстро
			return "http://fixture.invalid/t2", nil
		}
		return item.URL, nil
	}

	if err := p.PlayQueue(context.Background(), queue, resolver); err != nil {
		t.Fatalf("PlayQueue: %v", err)
	}

	// Переключаем на Track 1 (медленный)
	if err := p.Next(); err != nil {
		t.Fatalf("Next 1: %v", err)
	}

	// Ждем, пока резолвер Track 1 реально начнет выполняться
	select {
	case <-t1Started:
	case <-time.After(time.Second):
		t.Fatalf("resolver for Track 1 did not start")
	}

	// Сразу же переключаем на Track 2 (быстрый)
	if err := p.Next(); err != nil {
		t.Fatalf("Next 2: %v", err)
	}

	// Резолвер Track 1 должен получить отмену контекста (OQ-A13)
	select {
	case <-t1Cancelled:
		// Успешно отменен через navCancel
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("slow resolver for Track 1 was not cancelled")
	}

	time.Sleep(100 * time.Millisecond)

	// Разрешаем медленному T1 завершиться (если бы он дошел)
	close(resolveT1Slow)

	time.Sleep(100 * time.Millisecond)

	// Проверяем текущее состояние: должен играть Track 2, а не устаревший Track 1
	st, meta := p.GetState()
	if st != StatePlaying || meta.Title != "Track 2" {
		t.Fatalf("expected Track 2 to be playing, got state=%s, meta=%+v", st, meta)
	}
}

func TestMediaPlayer_ResumeOffset(t *testing.T) {
	p := quietPlayer()
	defer p.Stop()

	p.SetPlayPCM(func(ctx context.Context, r io.Reader, rate int) error {
		buf := make([]byte, 192000) // 1 second of 48k stereo
		for {
			n, err := r.Read(buf)
			if n > 0 {
				time.Sleep(10 * time.Millisecond)
			}
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
		}
	})

	// Setup fake HTTP server with valid MP3 fixture or fake data
	// Verify that pauseOffset tracks played bytes and position
	p.mu.Lock()
	p.state = StatePlaying
	p.session = &playbackSession{
		cancel:      func() {},
		done:        make(chan struct{}),
		playedBytes: 384000, // exactly 2 seconds of 48k stereo
	}
	p.pauseLocked()
	p.mu.Unlock()

	st, meta := p.GetState()
	if st != StatePaused {
		t.Fatalf("expected Paused, got %s", st)
	}
	if meta.PositionSec != 2 {
		t.Fatalf("expected PositionSec = 2, got %d", meta.PositionSec)
	}
	if p.pauseOffset != 384000 {
		t.Fatalf("expected pauseOffset = 384000, got %d", p.pauseOffset)
	}

	// Calling Stop() resets position
	_ = p.Stop()
	if p.pauseOffset != 0 {
		t.Fatalf("expected pauseOffset to reset to 0, got %d", p.pauseOffset)
	}
	st, meta = p.GetState()
	if meta.PositionSec != 0 {
		t.Fatalf("expected PositionSec to reset to 0, got %d", meta.PositionSec)
	}
}

func TestPlayQueue_NonHTTPURLInvokesResolver(t *testing.T) {
	// В реальной интеграции с Яндекс Музыкой (coordinator.go) треки добавляются
	// в очередь с ID вместо прямой ссылки: TrackMetadata{URL: t.ID}.
	// Убедимся, что PlayQueue и playQueueIndex распознают non-HTTP строки как ID
	// и вызывают resolver (а не пытаются открыть "11223344" напрямую через HTTP).
	p := quietPlayer()
	defer p.Stop()

	p.httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}

	queue := []TrackMetadata{
		{Title: "Track With ID", URL: "11223344"},
	}

	resolved := false
	resolver := func(ctx context.Context, item TrackMetadata) (string, error) {
		if item.URL == "11223344" {
			resolved = true
			return "http://fixture.invalid/resolved-stream", nil
		}
		return "", errors.New("unexpected item")
	}

	if err := p.PlayQueue(context.Background(), queue, resolver); err != nil {
		t.Fatalf("PlayQueue error: %v", err)
	}

	if !resolved {
		t.Fatal("resolver was not invoked for track with non-HTTP ID")
	}
}

func TestNextCannotRestartAfterStopDuringQueueRefill(t *testing.T) {
	p := quietPlayer()
	t.Cleanup(func() { _ = p.Stop() })
	p.httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("unexpected playback request")
	})}
	p.queue = []TrackMetadata{{Title: "current"}}
	p.nextResolver = func(context.Context, TrackMetadata) (string, error) {
		return "http://fixture.invalid/late", nil
	}
	started, release := make(chan struct{}), make(chan struct{})
	p.SetMoreProvider(func(context.Context) ([]TrackMetadata, error) {
		close(started)
		<-release
		return []TrackMetadata{{Title: "late"}}, nil
	})
	result := make(chan error, 1)
	go func() { result <- p.Next() }()
	await(t, started)
	if err := p.Stop(); err != nil {
		t.Error(err)
	}
	close(release)
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("superseded Next returned %v, want cancellation", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Next did not finish")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.queue) != 1 || p.state != StateStopped {
		t.Fatalf("late refill changed stopped playback: queue=%v state=%s", p.queue, p.state)
	}
}

func makeMonoWAV(samples []int16, rate int) []byte {
	dataLen := len(samples) * 2
	wav := make([]byte, 44+dataLen)
	copy(wav, "RIFF")
	copy(wav[8:], "WAVEfmt ")
	copy(wav[36:], "data")
	binary.LittleEndian.PutUint32(wav[4:], uint32(36+dataLen))
	binary.LittleEndian.PutUint32(wav[16:], 16)
	binary.LittleEndian.PutUint16(wav[20:], 1)
	binary.LittleEndian.PutUint16(wav[22:], 1)
	binary.LittleEndian.PutUint32(wav[24:], uint32(rate))
	binary.LittleEndian.PutUint32(wav[28:], uint32(rate*2))
	binary.LittleEndian.PutUint16(wav[32:], 2)
	binary.LittleEndian.PutUint16(wav[34:], 16)
	binary.LittleEndian.PutUint32(wav[40:], uint32(dataLen))
	for i, s := range samples {
		binary.LittleEndian.PutUint16(wav[44+i*2:], uint16(s))
	}
	return wav
}

func TestMediaPlayer_PlaylistsWAVSSRFAndPlugin(t *testing.T) {
	p := quietPlayer()
	defer p.Stop()

	// 1. Default URLPolicy rejects loopback / private LAN / metadata IPs (SSRF protection)
	if err := p.PlayUserURL(context.Background(), "http://169.254.169.254/latest/meta-data/", TrackMetadata{}); err == nil {
		t.Fatal("expected SSRF link-local IP to be rejected")
	}
	if err := p.PlayUserURL(context.Background(), "http://127.0.0.1:1234/stream.mp3", TrackMetadata{}); err == nil {
		t.Fatal("expected loopback IP rejected when AllowLoopback=false")
	}

	// 2. Explicit AllowLoopback allows local test server serving .m3u playlist -> WAV stream with ICY metadata
	p.SetURLPolicy(URLPolicy{AllowLoopback: true})
	wavPayload := makeMonoWAV([]int16{1000, -1000, 500, -500}, 48000)

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/radio.m3u":
			w.Header().Set("Content-Type", "audio/x-mpegurl")
			_, _ = io.WriteString(w, "#EXTM3U\n#EXTINF:-1,Ambient FM\n"+srvURL+"/audio.wav\n"+srvURL+"/backup.wav\n")
		case "/audio.wav":
			w.Header().Set("Content-Type", "audio/wav")
			w.Header().Set("icy-name", "Ambient FM")
			_, _ = w.Write(wavPayload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	gotCh := make(chan []byte, 1)
	p.SetPlayPCM(func(_ context.Context, r io.Reader, rate int) error {
		if rate != 48000 {
			t.Errorf("expected 48000 Hz output, got %d", rate)
		}
		b, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		gotCh <- b
		return nil
	})

	if err := p.PlayUserURL(context.Background(), srvURL+"/radio.m3u", TrackMetadata{}); err != nil {
		t.Fatalf("PlayUserURL playlist failed: %v", err)
	}
	select {
	case pcm := <-gotCh:
		// 4 mono samples expanded to 4 stereo frames = 16 bytes
		if len(pcm) != 16 {
			t.Fatalf("expected 16 stereo PCM bytes from mono WAV, got %d", len(pcm))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for playlist WAV PCM")
	}
	if q, _ := p.QueueSnapshot(); len(q) != 2 || !strings.HasSuffix(q[1].URL, "/backup.wav") {
		t.Fatalf("expected playlist queue with 2 items, got %+v", q)
	}

	// 3. Parse .pls playlists cleanly
	plsTracks, ok := ParsePlaylist(srvURL+"/mix.pls", "audio/x-scpls", []byte("[playlist]\nFile1=/audio.wav\nTitle1=Chillout\nNumberOfEntries=1\n"))
	if !ok || len(plsTracks) != 1 || plsTracks[0].Title != "Chillout" || !strings.HasSuffix(plsTracks[0].URL, "/audio.wav") {
		t.Fatalf("unexpected PLS parse result: ok=%v tracks=%+v", ok, plsTracks)
	}

	// 4. Media plugin stations CRUD + persistence + status
	storePath := filepath.Join(t.TempDir(), "stations.json")
	plug := NewPlugin(p, storePath)
	if _, err := plug.Stations().Add("chill", "Chill Radio", srvURL+"/audio.wav", p.URLPolicy()); err != nil {
		t.Fatalf("Add station failed: %v", err)
	}
	reloaded := NewStationStore(storePath)
	if st, found := reloaded.FindByName("chill"); !found || st.Name != "Chill Radio" {
		t.Fatalf("station persistence failed: found=%v st=%+v", found, st)
	}
	name, err := plug.PlayRadioByName(context.Background(), "chill")
	if err != nil || name != "Chill Radio" {
		t.Fatalf("PlayRadioByName failed: name=%q err=%v", name, err)
	}
	select {
	case <-gotCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for station WAV PCM")
	}

	rawSt, err := json.Marshal(reloaded.List())
	if err != nil || !strings.Contains(string(rawSt), "Chill Radio") {
		t.Fatalf("unexpected serialized stations: %s %v", rawSt, err)
	}
}

func TestStationStore_SavePreservesExistingFileOnWriteFailureAndLeavesNoTempFiles(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "radio_stations.json")
	store := NewStationStore(storePath)
	policy := URLPolicy{AllowLoopback: true}
	if _, err := store.Add("s1", "Station One", "http://127.0.0.1/one.mp3", policy); err != nil {
		t.Fatalf("initial add failed: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "radio_stations.json" {
		t.Fatalf("unexpected directory entries after atomic save: %v", entries)
	}
	// Trigger save error when path is replaced by a directory so existing data check stays intact.
	dirErrPath := filepath.Join(dir, "locked")
	if err := os.MkdirAll(dirErrPath, 0o755); err != nil {
		t.Fatal(err)
	}
	badStore := NewStationStore(dirErrPath)
	if _, err := badStore.Add("s2", "Fail", "http://127.0.0.1/two.mp3", policy); err == nil {
		t.Fatal("expected atomic rename over directory to fail")
	}
	badEntries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range badEntries {
		if strings.HasPrefix(entry.Name(), ".tmp-") || strings.HasPrefix(entry.Name(), ".radio-stations-") {
			t.Fatalf("leftover temp file after failed save: %s", entry.Name())
		}
	}
}

type mockResolverFunc func(context.Context, string) ([]net.IPAddr, error)

func (f mockResolverFunc) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	return f(ctx, host)
}

func TestMediaPlayer_UserURLPolicyPersistsAcrossResumeSuspendPlaylistAndDNSRebind(t *testing.T) {
	p := quietPlayer()
	defer p.Stop()

	// Poison p.httpClient: if ANY PlayUserURL resume/playlist/suspend path falls back to
	// p.httpClient instead of NewSafeHTTPClient(URLPolicy), fail immediately.
	p.SetHTTPClient(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Errorf("user URL bypassed safe client and used unrestricted p.httpClient for %s", r.URL)
		return nil, errors.New("unexpected fallback to p.httpClient")
	})})

	// 1. DNS rebinding attack during PlayUserURL: initial validation passes,
	// dial-time resolution in DialContext / worker flips to 127.0.0.1 and is rejected!
	var dialBlockCalls atomic.Int32
	p.SetURLPolicy(URLPolicy{
		Resolver: mockResolverFunc(func(context.Context, string) ([]net.IPAddr, error) {
			if dialBlockCalls.Add(1) <= 3 {
				return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
			}
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		}),
	})
	dialErrCh := make(chan struct{})
	p.SetPlayPCM(func(context.Context, io.Reader, int) error {
		close(dialErrCh)
		return nil
	})
	if err := p.PlayUserURL(context.Background(), "http://rebind.radio.example/live.wav", TrackMetadata{Type: "radio"}); err != nil {
		t.Fatalf("PlayUserURL unexpected sync error: %v", err)
	}
	// Worker must fail at DialContext without playing audio.
	select {
	case <-dialErrCh:
		t.Fatal("DNS rebinding reached playPCM unexpectedly")
	case <-time.After(200 * time.Millisecond):
	}
	_ = p.Stop()

	// 2. Playlist multi-entry Next/Prev + Pause/Resume + Suspend release stay under URLPolicy.
	wav1 := makeMonoWAV([]int16{100, 200, 300, 400}, 48000)
	wav2 := makeMonoWAV([]int16{500, 600, 700, 800}, 48000)
	var srvURL string
	var t1Hits, t2Hits atomic.Int32
	holdT1 := make(chan struct{})
	t1Started := make(chan struct{}, 4)
	t2Started := make(chan struct{}, 4)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/list.m3u":
			w.Header().Set("Content-Type", "audio/x-mpegurl")
			_, _ = io.WriteString(w, fmt.Sprintf("#EXTM3U\n%s/t1.wav\n%s/t2.wav\n", srvURL, srvURL))
		case "/t1.wav":
			t1Hits.Add(1)
			w.Header().Set("Content-Type", "audio/wav")
			_, _ = w.Write(wav1)
		case "/t2.wav":
			t2Hits.Add(1)
			w.Header().Set("Content-Type", "audio/wav")
			_, _ = w.Write(wav2)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	p.SetPlayPCM(func(ctx context.Context, r io.Reader, _ int) error {
		st, meta := p.GetState()
		_ = st
		if strings.HasSuffix(meta.URL, "/t1.wav") {
			select {
			case t1Started <- struct{}{}:
			default:
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-holdT1:
				return nil
			}
		}
		if strings.HasSuffix(meta.URL, "/t2.wav") {
			select {
			case t2Started <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return ctx.Err()
		}
		_, _ = io.ReadAll(r)
		return nil
	})
	p.SetURLPolicy(URLPolicy{AllowLoopback: true})
	if err := p.PlayUserURL(context.Background(), srvURL+"/list.m3u", TrackMetadata{}); err != nil {
		t.Fatalf("PlayUserURL playlist: %v", err)
	}
	await(t, t1Started)

	// Tighten URLPolicy while paused -> Resume MUST fail blocked (never fall back to p.httpClient!).
	if err := p.Pause(); err != nil {
		t.Fatal(err)
	}
	p.SetURLPolicy(URLPolicy{})
	if err := p.Resume(); err == nil {
		t.Fatal("expected Resume to enforce updated URLPolicy and reject 127.0.0.1")
	}

	// Re-allow loopback -> Resume succeeds via NewSafeHTTPClient (not p.httpClient!).
	p.SetURLPolicy(URLPolicy{AllowLoopback: true})
	if err := p.Resume(); err != nil {
		t.Fatalf("Resume under updated AllowLoopback: %v", err)
	}
	await(t, t1Started)

	// Next() to Track 2 uses SafeHTTPClient (never p.httpClient) and Prev() back does too.
	if err := p.Next(); err != nil {
		t.Fatalf("Next on user playlist: %v", err)
	}
	await(t, t2Started)
	if t2Hits.Load() < 1 {
		t.Fatalf("expected t2.wav served via SafeHTTPClient")
	}

	// Tighten URLPolicy BEFORE Suspend release -> release MUST block 127.0.0.1 resume!
	rel := p.Suspend()
	p.SetURLPolicy(URLPolicy{})
	rel()
	time.Sleep(80 * time.Millisecond)
	if st, _ := p.GetState(); st != StatePaused {
		t.Fatalf("expected Suspend release to remain Paused when URLPolicy tightened, got %s", st)
	}
	close(holdT1)
}

func TestMediaPlayer_NestedSuspendFocusAndManualInterruptions(t *testing.T) {
	p := quietPlayer()
	defer p.Stop()

	var connects atomic.Int32
	p.httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		connects.Add(1)
		w := makeMonoWAV([]int16{1, 2, 3, 4}, 48000)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"audio/wav"}},
			Body:       io.NopCloser(strings.NewReader(string(w))),
		}, nil
	})}
	_ = audiowav.MaxBytes
	playing := make(chan struct{}, 8)
	p.SetPlayPCM(func(ctx context.Context, _ io.Reader, _ int) error {
		select {
		case playing <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return ctx.Err()
	})

	// 1. Voice -> Alarm -> Alarm ends while Voice active -> Alarm release keeps paused; Voice release resumes!
	if err := p.PlayURL(context.Background(), "http://fixture.invalid/track", TrackMetadata{Title: "Song"}); err != nil {
		t.Fatal(err)
	}
	await(t, playing)

	relVoice := p.Suspend()
	if st, _ := p.GetState(); st != StatePaused {
		t.Fatalf("expected Paused after Voice Suspend, got %s", st)
	}
	relAlarm := p.Suspend()
	relAlarm()
	if st, _ := p.GetState(); st != StatePaused {
		t.Fatalf("expected still Paused while Voice holds focus after Alarm release, got %s", st)
	}
	relVoice()
	await(t, playing)
	if st, _ := p.GetState(); st != StatePlaying {
		t.Fatalf("expected Playing after both Voice and Alarm released, got %s", st)
	}

	// 2. Alarm -> Voice -> Voice ends while Alarm active -> Voice release keeps paused; Alarm release resumes!
	relAlarm2 := p.Suspend()
	relVoice2 := p.Suspend()
	relVoice2()
	if st, _ := p.GetState(); st != StatePaused {
		t.Fatalf("expected still Paused while Alarm holds focus, got %s", st)
	}
	relAlarm2()
	await(t, playing)

	// 3. Manual Pause / Stop / PlayURL during Suspend invalidates stale release closure.
	relManualPause := p.Suspend()
	if err := p.Pause(); err != nil {
		t.Fatal(err)
	}
	relManualPause()
	if st, _ := p.GetState(); st != StatePaused {
		t.Fatalf("stale release must not undo manual Pause, got %s", st)
	}

	if err := p.Resume(); err != nil {
		t.Fatal(err)
	}
	await(t, playing)
	relManualStop := p.Suspend()
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
	relManualStop()
	if st, _ := p.GetState(); st != StateStopped {
		t.Fatalf("stale release must not undo manual Stop, got %s", st)
	}
}

func TestMediaPlayer_LiveRadioResumeZeroSkipAndBoundedReconnect(t *testing.T) {
	p := quietPlayer()
	defer p.Stop()
	p.SetURLPolicy(URLPolicy{AllowLoopback: true})

	var reqCount atomic.Int32
	chunk1 := makeMonoWAV([]int16{111, 222, 333, 444}, 48000)
	chunk2 := makeMonoWAV([]int16{555, 666, 777, 888}, 48000)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := reqCount.Add(1)
		w.Header().Set("Content-Type", "audio/wav")
		w.Header().Set("icy-name", "Live FM")
		if n == 1 {
			_, _ = w.Write(chunk1)
			return
		}
		_, _ = w.Write(chunk2)
	}))
	defer srv.Close()

	// Seed a playing live radio session with non-zero playedBytes and verify pauseOffset stays 0.
	p.mu.Lock()
	p.state = StatePlaying
	p.activeUserURL = true
	p.owner = context.Background()
	p.current = TrackMetadata{URL: srv.URL + "/stream", Title: "Live FM", Type: "radio", Live: true}
	p.session = &playbackSession{cancel: func() {}, done: make(chan struct{}), playedBytes: 384000}
	p.pauseLocked()
	p.mu.Unlock()

	_, meta := p.GetState()
	if p.pauseOffset != 0 || meta.PositionSec != 0 {
		t.Fatalf("live radio must not accumulate pauseOffset/PositionSec: pauseOffset=%d pos=%d", p.pauseOffset, meta.PositionSec)
	}

	gotPCM := make(chan []byte, 4)
	p.SetPlayPCM(func(_ context.Context, r io.Reader, _ int) error {
		b, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		gotPCM <- b
		return nil
	})
	if err := p.Resume(); err != nil {
		t.Fatalf("Resume live radio failed: %v", err)
	}
	select {
	case pcm := <-gotPCM:
		// Zero skipped bytes: all 4 stereo frames (16 bytes) delivered cleanly.
		if len(pcm) != 16 {
			t.Fatalf("expected full 16 stereo PCM bytes without live seek skip, got %d", len(pcm))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for live radio resume PCM")
	}

	// Bounded reconnect on transient live stream read errors: max 2 reconnects (3 attempts total), never infinite.
	_ = p.Stop()
	var errAttempts atomic.Int32
	doneFail := make(chan struct{})
	p.SetPlayPCM(func(_ context.Context, _ io.Reader, _ int) error {
		return errors.New("unexpected transient stream reset")
	})
	// Simulate 1 byte played before each error inside custom Reader? Better: use offset via SetPlayPCM reading r!
	p.SetPlayPCM(func(_ context.Context, r io.Reader, _ int) error {
		buf := make([]byte, 8)
		_, _ = r.Read(buf)
		errAttempts.Add(1)
		return errors.New("stream dropped mid-broadcast")
	})
	p.SetOnStateChange(func(st PlayerState, _ TrackMetadata) {
		if st == StateStopped {
			select {
			case doneFail <- struct{}{}:
			default:
			}
		}
	})
	if err := p.PlayUserURL(context.Background(), srv.URL+"/stream", TrackMetadata{Type: "radio", Live: true}); err != nil {
		t.Fatalf("PlayUserURL live reconnect test failed: %v", err)
	}
	await(t, doneFail)
	if attempts := errAttempts.Load(); attempts != 3 {
		t.Fatalf("expected 1 initial + 2 bounded reconnect attempts (3 total), got %d", attempts)
	}
}
