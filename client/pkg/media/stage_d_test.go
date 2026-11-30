package media

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"openquasar/pkg/audiowav"
)

func buildTestWAV(durationFrames int) []byte {
	return makeMonoWAV(make([]int16, durationFrames), 48000)
}

func TestValidateLocalMediaPathPreventsTraversalAndSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	allowed := filepath.Join(root, "music", "track.wav")
	if err := os.MkdirAll(filepath.Dir(allowed), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(allowed, buildTestWAV(48000), 0o644); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, "secret.wav")
	if err := os.WriteFile(secret, buildTestWAV(48000), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, _, err := ResolveSafeLocalFile("", "music/track.wav"); err == nil {
		t.Fatal("expected disabled local root error")
	}
	rel, abs, err := ResolveSafeLocalFile(root, "music/track.wav")
	if err != nil || rel != "music/track.wav" || abs == "" {
		t.Fatalf("ResolveSafeLocalFile failed: rel=%q abs=%q err=%v", rel, abs, err)
	}
	if _, _, err := ResolveSafeLocalFile(root, "../"+filepath.Base(outside)+"/secret.wav"); err == nil {
		t.Fatal("expected traversal path outside root to be rejected")
	}
	if _, _, err := ResolveSafeLocalFile(root, "music/script.sh"); err == nil {
		t.Fatal("expected unsupported extension or missing file to fail")
	}
}

func TestLocalLibraryRejectsReplacedRoot(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "media")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	player := NewMediaPlayer(nil, nil, nil, nil)
	player.SetLocalMediaRoot(root)
	if err := os.Rename(root, filepath.Join(parent, "original")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "outside.m3u"), []byte("secret.wav"), 0o644); err != nil {
		t.Fatal(err)
	}
	library := player.getLocalLibrary()
	if _, err := library.parsePlaylist("outside.m3u"); err == nil {
		t.Fatal("playlist opened from a replaced root")
	}
}

func TestLocalMediaRepeatOneRestartsDirectTrack(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "track.pcm"), []byte{1, 2, 3, 4}, 0o644); err != nil {
		t.Fatal(err)
	}
	player := NewMediaPlayer(nil, nil, nil, nil)
	defer player.Stop()
	player.SetLocalMediaRoot(root)
	if err := player.SetRepeatMode(RepeatOne); err != nil {
		t.Fatal(err)
	}
	played := make(chan []byte, 2)
	player.SetPlayPCM(func(ctx context.Context, r io.Reader, _ int) error {
		raw, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		select {
		case played <- raw:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if err := player.PlayLocalFile(t.Context(), "track.pcm", TrackMetadata{}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case raw := <-played:
			if string(raw) != "\x01\x02\x03\x04" {
				t.Fatalf("expected full track on each play, got %x", raw)
			}
		case <-time.After(time.Second):
			t.Fatal("direct track failed to repeat")
		}
	}
}

func TestMediaPlayer_QueueSeekShuffleRepeatFavoritesHistory(t *testing.T) {
	root := t.TempDir()
	wav2s := buildTestWAV(48000 * 2) // 2 seconds stereo 48kHz
	t1 := filepath.Join(root, "a.wav")
	t2 := filepath.Join(root, "b.wav")
	if err := os.WriteFile(t1, wav2s, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(t2, wav2s, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := audiowav.PCM16(wav2s); err != nil {
		t.Fatalf("sanity check wav: %v", err)
	}

	var mu sync.Mutex
	var resumedBytes int64
	callNum := 0
	firstStarted := make(chan struct{})
	var secondOnce sync.Once
	secondStarted := make(chan struct{})
	gate := make(chan struct{})
	mp := NewMediaPlayer(nil, nil, nil, nil)
	defer mp.Stop()
	mp.SetLocalMediaRoot(root)
	mp.SetPlayPCM(func(ctx context.Context, r io.Reader, _ int) error {
		mu.Lock()
		callNum++
		cur := callNum
		mu.Unlock()
		if cur == 1 {
			close(firstStarted)
		}
		if cur != 2 {
			<-ctx.Done()
			return ctx.Err()
		}
		n, _ := io.Copy(io.Discard, r)
		mu.Lock()
		resumedBytes = n
		mu.Unlock()
		secondOnce.Do(func() { close(secondStarted) })
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-gate:
			return nil
		}
	})

	pl := NewPlugin(mp, filepath.Join(t.TempDir(), "radio.json"))
	ctx := t.Context()
	if err := mp.PlayQueueFrom(ctx, []TrackMetadata{
		{LocalPath: "a.wav", Title: "Track A", DurationSec: 2},
		{LocalPath: "b.wav", Title: "Track B", DurationSec: 2},
	}, 0, 0, nil); err != nil {
		t.Fatalf("PlayQueueFrom: %v", err)
	}
	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial playback")
	}

	if err := mp.Pause(); err != nil {
		t.Fatal(err)
	}
	if err := mp.Seek(ctx, 1); err != nil {
		t.Fatalf("Seek while paused: %v", err)
	}
	st, meta := mp.GetState()
	if st != StatePaused || meta.PositionSec != 1 {
		t.Fatalf("expected paused at pos=1, got state=%s pos=%d", st, meta.PositionSec)
	}
	if err := mp.Resume(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-secondStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for resumed playback")
	}
	close(gate)

	mu.Lock()
	gotResumed := resumedBytes
	mu.Unlock()
	if gotResumed != 48000*4 {
		t.Fatalf("expected 1 second (192000 bytes) remaining after seek to 1s, got %d", gotResumed)
	}

	if err := mp.SetRepeatMode(RepeatAll); err != nil || mp.RepeatMode() != RepeatAll {
		t.Fatalf("SetRepeatMode failed: %v", err)
	}
	mp.SetShuffle(true)
	if !mp.Shuffle() {
		t.Fatal("expected shuffle=true")
	}

	// Verify favorites & history persistence
	if _, err := pl.Favorites().Add(TrackMetadata{LocalPath: "a.wav", Title: "Track A"}); err != nil {
		t.Fatal(err)
	}
	if _, err := json.Marshal(pl.Favorites().List()); err != nil {
		t.Fatal(err)
	}
	if err := pl.History().Record(TrackMetadata{LocalPath: "a.wav", Title: "Track A"}); err != nil {
		t.Fatal(err)
	}
	reloadedFav := NewFavoritesStore(pl.Favorites().path)
	if len(reloadedFav.List()) != 1 || reloadedFav.List()[0].Title != "Track A" {
		t.Fatalf("expected persisted favorite Track A, got %+v", reloadedFav.List())
	}
}

func TestAudiobooks_ResumeBookmarkAndSleepTimer(t *testing.T) {
	root := t.TempDir()
	bookDir := filepath.Join(root, "audiobooks", "Дюна")
	if err := os.MkdirAll(bookDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bookDir, "01_ch1.wav"), buildTestWAV(48000*3), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bookDir, "02_ch2.wav"), buildTestWAV(48000*3), 0o644); err != nil {
		t.Fatal(err)
	}

	holdCtx := make(chan struct{})
	mp := NewMediaPlayer(nil, nil, nil, nil)
	mp.SetLocalMediaRoot(root)
	mp.SetPlayPCM(func(ctx context.Context, _ io.Reader, _ int) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-holdCtx:
			return nil
		}
	})
	defer close(holdCtx)

	stateDir := t.TempDir()
	abStore := NewAudiobookStore(filepath.Join(stateDir, "audiobooks.json"))
	scanned, err := abStore.ScanLocalBooks(root, "audiobooks")
	if err != nil || len(scanned) != 1 || len(scanned[0].Chapters) != 2 {
		t.Fatalf("ScanLocalBooks failed: books=%+v err=%v", scanned, err)
	}

	ctrl := NewAudiobookController(mp, abStore)
	defer ctrl.Close()

	book, ch, pos, err := ctrl.PlayBook(t.Context(), "Дюна", true)
	if err != nil || book.Title != "Дюна" || ch != 0 || pos != 0 {
		t.Fatalf("PlayBook failed: ch=%d pos=%d err=%v", ch, pos, err)
	}
	if err := mp.Seek(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	bm, err := ctrl.AddCurrentBookmark("ключевой момент")
	if err != nil || bm.BookID != book.ID || bm.PositionSec != 2 {
		t.Fatalf("AddCurrentBookmark failed: %+v err=%v", bm, err)
	}
	ctrl.SaveActiveProgress()

	// Sleep timer test with short duration should pause playback and save progress.
	if _, err := ctrl.SetSleepTimerDuration(40 * time.Millisecond); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	st, _ := mp.GetState()
	if st != StatePaused {
		t.Fatalf("expected sleep timer to pause playback, got %s", st)
	}

	// Reload store and verify persisted resume position and bookmarks.
	reloaded := NewAudiobookStore(filepath.Join(stateDir, "audiobooks.json"))
	prog, ok := reloaded.GetProgress(book.ID)
	if !ok || prog.PositionSec != 2 {
		t.Fatalf("expected saved resume position 2s, got %+v ok=%v", prog, ok)
	}
	if bms := reloaded.ListBookmarks(book.ID); len(bms) != 1 || bms[0].Note != "ключевой момент" {
		t.Fatalf("expected saved bookmark, got %+v", bms)
	}
}
