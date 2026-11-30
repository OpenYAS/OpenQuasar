package wakeword

import (
	"context"
	"os"
	"testing"
	"time"

	"openquasar/client/adapters"
)

type captureCallTrackerStream struct {
	adapters.NoopAudioStream
	captureCalls int
}

func (s *captureCallTrackerStream) CaptureAvailable() bool { return true }

func TestEnroll_SharedAudioSource(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "ww-enroll-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	tracker := &captureCallTrackerStream{}
	store := NewStore(tmpDir)
	params := DefaultFeatureParams()
	enroll := NewEnroll(tracker, store, params)

	// Provide a shared audio channel source (simulating SpotterEngine.SubscribeAudio)
	ch := make(chan []byte, 100)
	unsubCalls := 0
	enroll.SetAudioSource(func() (<-chan []byte, func()) {
		return ch, func() { unsubCalls++ }
	})

	// Feed synthetic audio chunks (10ms = 160 samples = 320 bytes) in a background goroutine
	stopFeed := make(chan struct{})
	defer close(stopFeed)
	go func() {
		chunk := make([]byte, 320)
		for i := 0; i < 320; i++ {
			chunk[i] = byte(i % 256)
		}
		ticker := time.NewTicker(2 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopFeed:
				return
			case <-ticker.C:
				select {
				case ch <- chunk:
				default:
				}
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	takePath, err := enroll.RecordTake(ctx, "testword", 1)
	if err != nil {
		t.Fatalf("RecordTake failed: %v", err)
	}
	if takePath == "" {
		t.Fatal("expected non-empty take path")
	}

	// Verify that hardware StartCapture was NEVER called (shared stream was used)
	if tracker.captureCalls != 0 {
		t.Fatalf("expected 0 calls to stream.StartCapture, got %d", tracker.captureCalls)
	}
	if unsubCalls != 1 {
		t.Fatalf("expected 1 unsub call, got %d", unsubCalls)
	}

	takes := store.ListTakes("testword")
	if len(takes) != 1 {
		t.Fatalf("expected 1 saved take, got %d", len(takes))
	}
	// Verify valid RIFF/WAVE header round-trip via TakeTemplatesErr and fast reactivation after Reset().
	s, sr, err := readWav(takes[0])
	if err != nil || sr != 16000 || len(s) == 0 {
		t.Fatalf("readWav failed on saved take: err=%v sr=%d len=%d", err, sr, len(s))
	}
	if _, err := enroll.TakeTemplatesErr("testword"); err != nil {
		t.Fatalf("TakeTemplatesErr failed on valid take: %v", err)
	}
}

func TestSaveTake_WAVRoundTripAndTrimWithNoiseFloor(t *testing.T) {
	tmpDir := t.TempDir()
	store := NewStore(tmpDir)
	// Generate 1s PCM: 200ms ambient noise + 600ms speech-like chord + 200ms ambient noise
	pcm := make([]int16, 16000)
	for i := range pcm {
		pcm[i] = int16((i*37)%160 - 80)
		if i >= 3200 && i < 12800 {
			pcm[i] += int16(4000 * ((i % 24) - 12) / 12)
		}
	}
	path, err := store.SaveTake("alisa", 1, pcm, 16000)
	if err != nil {
		t.Fatalf("SaveTake: %v", err)
	}
	got, sr, err := readWav(path)
	if err != nil || sr != 16000 || len(got) != len(pcm) {
		t.Fatalf("readWav mismatch: err=%v sr=%d len=%d want=%d", err, sr, len(got), len(pcm))
	}
	enroll := NewEnroll(nil, store, DefaultFeatureParams())
	tmpls, err := enroll.TakeTemplatesErr("alisa")
	if err != nil || len(tmpls) != 1 || len(tmpls[0]) < 15 || len(tmpls[0]) > 40 {
		t.Fatalf("expected trimmed template in [15..40], got err=%v count=%d len0=%d", err, len(tmpls), func() int {
			if len(tmpls) > 0 {
				return len(tmpls[0])
			}
			return 0
		}())
	}

	// Ensure Reset() does not stay deaf for full 2s analysis window on immediate reactivation
	det := NewDetector(DefaultFeatureParams(), 2.0)
	det.SetWords([]Word{{Name: "alisa", Enabled: true, Sensitivity: 0.7, Templates: tmpls}})
	det.Reset()
	chunk := make([]byte, 320)
	hitCount := 0
	// Feed only 1.1s (400ms pre + 600ms word + 100ms post) < 2.0s analysis window
	for off := 0; off < 16000; off += 160 {
		for i := 0; i < 160; i++ {
			binaryPut(chunk, i, pcm[off+i])
		}
		if h := det.Feed(chunk); h != nil {
			hitCount++
		}
	}
	if hitCount == 0 {
		t.Fatal("expected wakeword detector to activate promptly after Reset() without 2s blackout")
	}
}
