package media

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"openquasar/sdk/plugin"
	"github.com/OpenYAS/yass/pkg/hal"
)

func TestLocalPlaylistAndQueueResumeAfterRestart(t *testing.T) {
	root, state := t.TempDir(), t.TempDir()
	for _, name := range []string{"first.wav", "second.wav"} {
		if err := os.WriteFile(filepath.Join(root, name), buildTestWAV(3*48000), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "list.m3u8"), []byte("\xef\xbb\xbffirst.wav\nsecond.wav\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "hls.m3u8"), []byte("#EXTM3U\n#EXT-X-TARGETDURATION:1\nfirst.wav\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseLocalPlaylist(root, "hls.m3u8"); err == nil {
		t.Fatal("HLS playlist must not become a local file queue")
	}
	lg := log.New(io.Discard, "", 0)
	newInstance := func(play func(context.Context, io.Reader, int) error) (*MediaPlayer, *plugin.Manager) {
		t.Helper()
		h := hal.NewMockStationHAL("local", "mock", "Local media fixture")
		t.Cleanup(func() { _ = h.Close() })
		player := NewMediaPlayer(nil, nil, nil, lg)
		player.SetLocalMediaRoot(root)
		player.SetPlayPCM(play)
		m := plugin.NewManager(h, lg)
		if err := m.Register(NewPlugin(player, filepath.Join(state, "radio.json"))); err != nil {
			t.Fatal(err)
		}
		if err := m.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.Stop() })
		return player, m
	}
	call := func(m *plugin.Manager, name, payload string) {
		t.Helper()
		_, handled, err := m.HandleCommand(t.Context(), name, json.RawMessage(payload))
		if err != nil || !handled {
			t.Fatalf("%s: handled=%t err=%v", name, handled, err)
		}
	}
	p, first := newInstance(func(ctx context.Context, _ io.Reader, _ int) error {
		<-ctx.Done()
		return ctx.Err()
	})
	call(first, "media.local", `{"action":"play_m3u","playlist":"list.m3u8"}`)
	if err := p.PlayAt(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if err := p.Seek(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	call(first, "media.queue", `{"action":"save_local"}`)
	if err := first.Stop(); err != nil {
		t.Fatal(err)
	}

	gotBytes := make(chan int64, 1)
	reopened, second := newInstance(func(ctx context.Context, pcm io.Reader, _ int) error {
		count, err := io.Copy(io.Discard, pcm)
		gotBytes <- count
		<-ctx.Done()
		return err
	})
	call(second, "media.queue", `{"action":"resume_local"}`)
	queue, index := reopened.QueueSnapshot()
	if len(queue) != 2 || index != 1 || queue[index].LocalPath != "second.wav" {
		t.Fatalf("unexpected restored queue: index=%d, tracks=%+v", index, queue)
	}
	select {
	case count := <-gotBytes:
		if count != 48000*4 {
			t.Fatalf("expected one second of stereo PCM after resuming at 2s, got %d bytes", count)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("resumed playback did not deliver PCM")
	}
}
