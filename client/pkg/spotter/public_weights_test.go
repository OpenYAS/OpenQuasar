//go:build !openquasar_embedded_spotter

package spotter

import (
	"bytes"
	"log"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublicNoModelKeepsCaptureAndMute(t *testing.T) {
	for _, path := range []string{"", filepath.Join(t.TempDir(), "missing.oqmw")} {
		cfg := DefaultConfig()
		cfg.ModelPath = path
		var messages bytes.Buffer
		engine := NewEngine(cfg, nil, log.New(&messages, "", 0))
		if engine.model != nil || !strings.Contains(messages.String(), "no OQMW model available") {
			t.Fatal("missing weights should leave capture-only mode with a diagnostic")
		}
		watcher := &publicPCMObserver{}
		engine.AttachWakeDetector(watcher)
		audio, unsub := engine.SubscribeAudio()
		defer unsub()
		pcm := bytes.Repeat([]byte{0, 32}, 160)
		for range 8 {
			if hit, score := engine.ProcessChunk(pcm); hit || score != 0 {
				t.Fatal("keyword scoring should be inactive")
			}
		}
		if len(audio) != 8 || watcher.chunks != 8 {
			t.Fatal("manual capture and opt-in DTW must receive PCM")
		}
		for len(audio) > 0 {
			<-audio
		}
		engine.SetMicMuted(true)
		engine.ProcessChunk(pcm)
		if len(audio) != 0 || watcher.chunks != 8 {
			t.Fatal("mic mute leaked PCM to manual capture or DTW")
		}
		engine.SetKeyword("yandex")
		engine.SetKeyword("alisa")
		engine.SetMicMuted(false)
		engine.ProcessChunk(pcm)
		if watcher.chunks != 9 {
			t.Fatal("PCM did not resume after mic unmute and keyword reset")
		}
	}
}

type publicPCMObserver struct{ chunks int }

func (o *publicPCMObserver) Feed([]byte) { o.chunks++ }
func (o *publicPCMObserver) Reset()      {}
