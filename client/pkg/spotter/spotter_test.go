package spotter

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"math"
	"openquasar/client/adapters"
	"openquasar/pkg/audiowav"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"openquasar/client/pkg/spotter/internal/testmodel"
	"testing/iotest"
	"testing/synctest"
	"time"
)

func TestMicMutePersistsAfterTTSSuppression(t *testing.T) {
	engine := NewEngine(DefaultConfig(), nil, nil)
	release := engine.AcquireSuppression()
	engine.SetMicMuted(true)
	engine.SetMicMuted(true)
	release()
	if !engine.MicMuted() || engine.State() != StateSuppressed {
		t.Fatal("ending TTS cleared microphone mute")
	}

	release = engine.AcquireSuppression()
	engine.SetMicMuted(false)
	if engine.State() != StateSuppressed {
		t.Fatal("unmuting released the active TTS suppression")
	}
	release()
	if engine.State() != StateListening {
		t.Fatal("spotter did not resume after both gates were cleared")
	}
}

func TestSpotter_ProcessChunkSilence(t *testing.T) {
	cfg := DefaultConfig()
	engine := NewEngine(cfg, nil, nil)

	// Engine must be in StateListening when enabled, so DSP pipeline actually runs
	if engine.State() != StateListening {
		t.Fatalf("expected initial state StateListening, got %v", engine.State())
	}

	// Подаем тишину (нули) — минимум 30 чанков (300 мс), чтобы заполнить кольцевой буфер (>=400 отсчетов)
	// и гарантированно пройти через полный тракт DSP: пре-эмфазис, окно Хэмминга, FFT, Mel-фильтры.
	silenceChunk := make([]byte, 320)
	for i := 0; i < 30; i++ {
		detected, score := engine.ProcessChunk(silenceChunk)
		if detected {
			t.Errorf("silence should not trigger wake-word")
		}
		if score > 0.4 {
			t.Errorf("silence score too high: %f", score)
		}
	}
	// Engine must remain in StateListening, not transition to StateDisabled
	if engine.State() != StateListening {
		t.Errorf("expected engine to remain in StateListening, got %v", engine.State())
	}
}

func TestSpotter_ThresholdAffectsDetection(t *testing.T) {
	cfg := DefaultConfig()
	engine := NewEngine(cfg, nil, nil)

	engine.SetThreshold(0.85)
	if engine.Config().Threshold != 0.85 {
		t.Fatalf("expected threshold 0.85, got %f", engine.Config().Threshold)
	}

	engine.SetThreshold(0.35)
	if engine.Config().Threshold != 0.35 {
		t.Fatalf("expected threshold 0.35, got %f", engine.Config().Threshold)
	}
}

func TestSpotter_Suppressed(t *testing.T) {
	cfg := DefaultConfig()
	engine := NewEngine(cfg, nil, nil)

	engine.SetSuppressed(true)
	if engine.State() != StateSuppressed {
		t.Errorf("expected state suppressed, got %v", engine.State())
	}

	chunk := make([]byte, 320)
	detected, score := engine.ProcessChunk(chunk)
	if detected || score != 0 {
		t.Errorf("suppressed engine must return 0 score")
	}

	engine.SetSuppressed(false)
	if engine.State() != StateListening {
		t.Errorf("expected state listening, got %v", engine.State())
	}
}

func BenchmarkFullPCMQueue(b *testing.B) {
	e := NewEngine(DefaultConfig(), nil, nil)
	e.SetSuppressed(true)
	_, unsubscribe := e.SubscribeAudio()
	defer unsubscribe()
	frame := make([]byte, 320)
	for range 64 {
		e.ProcessChunk(frame)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		e.ProcessChunk(frame)
	}
}

func TestInvalidFrameDoesNotReachWakeDetector(t *testing.T) {
	e := NewEngine(DefaultConfig(), nil, nil)
	e.AttachWakeWords(func([]byte) { t.Fatal("partial frame reached detector") })
	e.ProcessChunk([]byte{1})
}

type captureFixture struct {
	adapters.NoopAudioStream
	opened chan *io.PipeWriter
}

func (c *captureFixture) CaptureAvailable() bool { return true }
func (c *captureFixture) StartCapture(ctx context.Context, rate, channels int) (io.ReadCloser, error) {
	r, w := io.Pipe()
	c.opened <- w
	return r, nil
}
func TestCaptureRestartReleasesReader(t *testing.T) {
	c := &captureFixture{opened: make(chan *io.PipeWriter, 1)}
	e := NewEngine(DefaultConfig(), c, nil)
	defer e.Stop()
	for range 20 {
		if err := e.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
		select {
		case writer := <-c.opened:
			e.Stop()
			if e.State() != StateDisabled {
				t.Fatal("worker still active after Stop")
			}
			if _, err := writer.Write([]byte{0}); err != io.ErrClosedPipe {
				t.Fatalf("capture after stop: %v", err)
			}
			writer.Close()
		case <-time.After(time.Second):
			t.Fatal("capture did not start")
		}
	}
}

func TestMicMuteClosesCaptureUntilUnmuted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &captureFixture{opened: make(chan *io.PipeWriter, 1)}
		e := NewEngine(DefaultConfig(), c, nil)
		e.SetMicMuted(true)
		if err := e.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer e.Stop()
		synctest.Wait()
		select {
		case <-c.opened:
			t.Fatal("capture opened with microphone muted")
		default:
		}
		e.SetMicMuted(false)
		writer := <-c.opened
		defer writer.Close()
		e.SetMicMuted(true)
		synctest.Wait()
		if _, err := writer.Write([]byte{0}); err != io.ErrClosedPipe {
			t.Fatalf("capture after mute: %v", err)
		}
		select {
		case <-c.opened:
			t.Fatal("capture reopened with microphone muted")
		default:
		}
	})
}

// A synthesized spectral sequence exercises the real frontend and event path.
// It is not a recording or a measurement of recognition accuracy.
func TestSyntheticPCMActivationAfterMute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Backend = "phonetic"
		e := NewEngine(cfg, nil, nil)
		feed := func() {
			var frame [320]byte
			for range 24 {
				e.ProcessChunk(frame[:])
			}
			for _, segment := range []struct {
				hz     float64
				frames int
			}{{650, 8}, {1150, 5}, {2550, 10}, {5900, 12}, {650, 12}} {
				for n := range segment.frames {
					for i := range 160 {
						phase := 2 * math.Pi * segment.hz * float64(n*160+i) / 16000
						binary.LittleEndian.PutUint16(frame[2*i:], uint16(int16(10000*math.Sin(phase))))
					}
					e.ProcessChunk(frame[:])
				}
			}
		}
		e.SetMicMuted(true)
		feed()
		select {
		case <-e.Events():
			t.Fatal("activation while muted")
		default:
		}
		e.SetMicMuted(false)
		for range 2 {
			feed()
			select {
			case event := <-e.Events():
				if event.Keyword != "alisa" || len(event.PreRollAudio) != 16000 {
					t.Fatalf("invalid activation metadata: %q", event.Keyword)
				}
			default:
				t.Fatal("expected synthetic sequence to trigger")
			}
			release := e.AcquireSuppression()
			release()
			time.Sleep(2 * time.Second) // Advance the virtual clock beyond the production cooldown.
		}
	})
}

func TestSharedPCMReassemblesFragmentedReads(t *testing.T) {
	e := NewEngine(DefaultConfig(), nil, nil)
	frames, closeFrames := e.SubscribeAudio()
	defer closeFrames()
	// First 20 frames are capture warm-up. The trailing half-sample cannot
	// become part of a frame on a future connection.
	audio := make([]byte, 22*320+1)
	for i := range audio {
		audio[i] = byte(i % 251)
	}
	err := e.ProcessStream(context.Background(), iotest.OneByteReader(bytes.NewReader(audio)))
	if err != io.ErrUnexpectedEOF {
		t.Fatalf("partial frame: %v", err)
	}
	for i := 20; i < 22; i++ {
		select {
		case got := <-frames:
			if !bytes.Equal(got, audio[i*320:(i+1)*320]) {
				t.Fatal("changed PCM samples")
			}
		default:
			t.Fatal("missing complete frame")
		}
	}
	if len(frames) != 0 {
		t.Fatal("unexpected trailing frame")
	}
}

func TestEngineSetKeywordResetsState(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Keyword = "alisa"
	// Public builds have no embedded model. Use synthetic weights to exercise DSP state.
	cfg.ModelPath = filepath.Join(t.TempDir(), "synthetic.oqmw")
	if err := os.WriteFile(cfg.ModelPath, testmodel.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(cfg, nil, nil)
	if engine.Running() {
		t.Fatal("new engine should not report Running before Start")
	}

	// Feed speech-level frames to populate PCM ring, CMN estimate, and pre-roll.
	chunk := make([]byte, 320)
	for i := 0; i < len(chunk)/2; i++ {
		binary.LittleEndian.PutUint16(chunk[i*2:], uint16(int16(2000*math.Sin(float64(i)*0.4))))
	}
	for range 25 {
		engine.ProcessChunk(chunk)
	}
	engine.mu.RLock()
	hadRing := engine.samplesInRing > 0
	var nonZeroCMN bool
	for _, v := range engine.cmnMean {
		if v != 0 {
			nonZeroCMN = true
			break
		}
	}
	engine.mu.RUnlock()
	if !hadRing || !nonZeroCMN {
		t.Fatal("expected non-empty acoustic state after feeding PCM frames")
	}

	engine.SetKeyword("yandex")
	engine.mu.RLock()
	ringAfter := engine.samplesInRing
	preRollAfter := engine.preRollHead
	cmnAfter := float32(0)
	for _, v := range engine.cmnMean {
		if v < 0 {
			v = -v
		}
		if v > cmnAfter {
			cmnAfter = v
		}
	}
	kwAfter := engine.cfg.Keyword
	engine.mu.RUnlock()

	if kwAfter != "yandex" || ringAfter != 0 || preRollAfter != 0 || cmnAfter != 0 {
		t.Fatalf("SetKeyword left stale state: kw=%q ring=%d preRoll=%d cmnMax=%g", kwAfter, ringAfter, preRollAfter, cmnAfter)
	}

	// Verify Running transitions cleanly across Start and Stop on a shared stream.
	c := &captureFixture{opened: make(chan *io.PipeWriter, 1)}
	runCfg := DefaultConfig()
	runCfg.Enabled = true
	runEngine := NewEngine(runCfg, c, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := runEngine.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	writer := <-c.opened
	if !runEngine.Running() {
		t.Fatal("expected Running() == true after Start")
	}
	runEngine.Stop()
	_ = writer.Close()
	if runEngine.Running() {
		t.Fatal("expected Running() == false after Stop")
	}
}

func BenchmarkEngineProcessChunk(b *testing.B) {
	cfg := DefaultConfig()
	cfg.Enabled = true
	engine := NewEngine(cfg, nil, nil)
	chunk := make([]byte, 320)
	for i := 0; i < len(chunk)/2; i++ {
		binary.LittleEndian.PutUint16(chunk[i*2:], uint16(int16(1500*math.Sin(float64(i)*0.25))))
	}
	b.SetBytes(int64(len(chunk)))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		engine.ProcessChunk(chunk)
	}
}

func TestEngine_ThresholdGatesDetections(t *testing.T) {
	// With Threshold set to an unreachable value (0.99), even strong spectral triggers must not emit.
	cfg := DefaultConfig()
	cfg.Threshold = 0.99
	e := NewEngine(cfg, nil, nil)
	var frame [320]byte
	for range 24 {
		e.ProcessChunk(frame[:])
	}
	for _, segment := range []struct {
		hz     float64
		frames int
	}{{650, 8}, {1150, 5}, {2550, 10}, {5900, 12}, {650, 12}} {
		for n := range segment.frames {
			for i := range 160 {
				phase := 2 * math.Pi * segment.hz * float64(n*160+i) / 16000
				binary.LittleEndian.PutUint16(frame[2*i:], uint16(int16(10000*math.Sin(phase))))
			}
			det, _ := e.ProcessChunk(frame[:])
			if det {
				t.Fatal("expected threshold=0.99 to block detection")
			}
		}
	}
}

func TestEngine_RepoSpeechFixtures_NoFalseTriggersAlisa(t *testing.T) {
	// Use existing repo spoken command fixtures as clean-speech negative checks.
	fixtures, err := filepath.Glob(filepath.Join("..", "..", "..", "tools", "e2e_production", "testdata", "phrase_*.wav"))
	if err != nil || len(fixtures) == 0 {
		t.Skip("repo phrase_*.wav fixtures unavailable")
	}
	cfg := DefaultConfig()
	cfg.Keyword = "alisa"
	cfg.Sensitivity = "medium"
	eng := NewEngine(cfg, nil, nil)
	eng.SetSensitivity("medium")
	for _, p := range fixtures {
		raw, err := os.ReadFile(p)
		if err != nil || len(raw) < 44 {
			t.Fatalf("read %s: %v", p, err)
		}
		// Simple 22050Hz -> 16000Hz linear downsample for S16LE mono test check
		sr := int(binary.LittleEndian.Uint32(raw[24:28]))
		pcm := raw[44:]
		inN := len(pcm) / 2
		outN := inN * 16000 / sr
		mono := make([]byte, outN*2)
		for i := 0; i < outN; i++ {
			pos := float64(i) * float64(sr) / 16000.0
			idx := int(pos)
			if idx+1 >= inN {
				idx = inN - 2
			}
			f := pos - float64(idx)
			a := float64(int16(binary.LittleEndian.Uint16(pcm[idx*2:])))
			b := float64(int16(binary.LittleEndian.Uint16(pcm[(idx+1)*2:])))
			binary.LittleEndian.PutUint16(mono[i*2:], uint16(int16(a*(1-f)+b*f)))
		}
		eng.mu.Lock()
		eng.resetProcessingLocked()
		eng.mu.Unlock()
		for off := 0; off+320 <= len(mono); off += 320 {
			if det, sc := eng.ProcessChunk(mono[off : off+320]); det {
				t.Fatalf("false positive on negative fixture %s (score=%.3f)", filepath.Base(p), sc)
			}
		}
	}
}

func TestAECReaderAndSpotter_PlaybackRejectionAndBargeIn(t *testing.T) {
	// Simulate Station Lite ALSA multi_capture (48 kHz 6ch: 4 mics + 2 speaker loopback).
	// Phase 1 (0..1.0s): broadband playback converges the PFDAF filter.
	// Phase 2 (1.0..1.7s): loudspeaker plays the synthetic "alisa" spectral sequence, coupled into
	// mics at ~32ms acoustic lag — without AEC this triggers Spotter; with AEC it must be rejected.
	// Phase 3 (2.1..2.8s): near-end user says the synthetic sequence over active playback (barge-in) — must detect.
	const rate48 = 48000
	const totalSec = 3.0
	const total48 = int(rate48 * totalSec)
	const echoDelay = 1536 // 32 ms @ 48 kHz

	synthTone := func(dst []float64, start48 int) {
		segs := []struct {
			hz, hz2, f0 float64
			ms          int
			amp, f0Amp  float64
		}{
			{650, 0, 210, 80, 10000, 3200},
			{1150, 0, 0, 50, 10000, 0},
			{2550, 0, 210, 100, 10000, 3500},
			{4600, 5150, 0, 120, 11000, 0},
			{650, 0, 210, 120, 10000, 3200},
		}
		cur := start48
		for _, sg := range segs {
			n := rate48 * sg.ms / 1000
			for i := 0; i < n && cur+i < len(dst); i++ {
				v := math.Sin(2 * math.Pi * sg.hz * float64(i) / rate48)
				if sg.hz2 > 0 {
					v = 0.55*v + 0.45*math.Sin(2*math.Pi*sg.hz2*float64(i)/rate48)
				}
				sample := sg.amp * v
				if sg.f0 > 0 {
					sample += sg.f0Amp * math.Sin(2*math.Pi*sg.f0*float64(i)/rate48)
				}
				dst[cur+i] += sample
			}
			cur += n
		}
	}

	ref := make([]float64, total48)
	// Smooth low-mid broadband playback converges PFDAF before Phase 2/3 without stalling near-end sibilant detection.
	rng := uint32(0x9e3779b9)
	var lp float64
	for i := 0; i < total48; i++ {
		tf := float64(i) / rate48
		rng = rng*1664525 + 1013904223
		w := float64(rng>>16)/32768.0 - 1.0
		lp = 0.75*lp + 0.25*w
		ref[i] = 2400*(0.55*math.Sin(2*math.Pi*220*tf)+0.45*math.Sin(2*math.Pi*610*tf)) + 1600*lp
	}
	synthTone(ref, rate48*10/10) // 1.0s: loudspeaker self-echo test

	near := make([]float64, total48)
	synthTone(near, rate48*225/100) // 2.25s: user barge-in during active playback

	raw := make([]byte, total48*6*2)
	for i := 0; i < total48; i++ {
		var echo float64
		if i >= echoDelay+48 {
			echo = 0.50*ref[i-echoDelay] - 0.18*ref[i-echoDelay-24] + 0.10*ref[i-echoDelay-48]
		}
		micVal := int16(max(-32768, min(32767, echo+near[i])))
		refVal := int16(max(-32768, min(32767, ref[i])))
		base := i * 12
		for ch := 0; ch < 4; ch++ {
			binary.LittleEndian.PutUint16(raw[base+ch*2:], uint16(micVal))
		}
		binary.LittleEndian.PutUint16(raw[base+8:], uint16(refVal))
		binary.LittleEndian.PutUint16(raw[base+10:], uint16(refVal))
	}

	aecR, err := audiowav.NewAECReader(io.NopCloser(bytes.NewReader(raw)), 48000, 6, []int{0, 1, 2, 3}, []int{4, 5})
	if err != nil {
		t.Fatalf("NewAECReader: %v", err)
	}
	defer aecR.Close()
	pcm16, err := io.ReadAll(aecR)
	if err != nil {
		t.Fatalf("read AEC PCM: %v", err)
	}

	synctest.Test(t, func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Keyword = "alisa"
		cfg.Backend = "phonetic"
		cfg.Sensitivity = "medium"
		eng := NewEngine(cfg, nil, nil)
		eng.SetCooldown(500 * time.Millisecond)

		var echoFalseTriggers, bargeInTriggers int
		for off := 0; off+320 <= len(pcm16); off += 320 {
			det, _ := eng.ProcessChunk(pcm16[off : off+320])
			ms := off / 32
			if det {
				if ms < 2000 {
					echoFalseTriggers++
				} else {
					bargeInTriggers++
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		if echoFalseTriggers != 0 {
			t.Fatalf("playback self-echo should be cancelled by AEC, got %d false triggers", echoFalseTriggers)
		}
		if bargeInTriggers == 0 {
			t.Fatal("expected near-end barge-in over active playback to trigger spotter")
		}
	})
}

func TestSpotter_CooldownSensitivitiesAndReactivation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Backend = "phonetic"
		cfg.Sensitivity = "low"
		e := NewEngine(cfg, nil, nil)
		e.SetSensitivity("low")
		e.SetCooldown(600 * time.Millisecond)

		feedSynth := func() bool {
			var frame [320]byte
			for range 20 {
				e.ProcessChunk(frame[:])
				time.Sleep(10 * time.Millisecond)
			}
			triggered := false
			for _, segment := range []struct {
				hz     float64
				frames int
			}{{650, 8}, {1150, 5}, {2550, 10}, {5900, 12}, {650, 12}} {
				for n := range segment.frames {
					for i := range 160 {
						phase := 2 * math.Pi * segment.hz * float64(n*160+i) / 16000
						binary.LittleEndian.PutUint16(frame[2*i:], uint16(int16(10000*math.Sin(phase))))
					}
					if det, _ := e.ProcessChunk(frame[:]); det {
						triggered = true
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			return triggered
		}

		// Sensitivity transitions must update PhoneticSpotter margins & threshold monotonically.
		e.SetSensitivity("high")
		thHigh := e.cfg.Threshold
		e.SetSensitivity("medium")
		thMed := e.cfg.Threshold
		e.SetSensitivity("low")
		thLow := e.cfg.Threshold
		if !(thHigh < thMed && thMed < thLow) {
			t.Fatalf("expected sensitivity thresholds high<medium<low, got %.2f, %.2f, %.2f", thHigh, thMed, thLow)
		}

		if !feedSynth() {
			t.Fatal("first activation failed")
		}
		// Sequence inside 600ms cooldown window (~470ms < 600ms) is gated.
		e.phonetic.mu.Lock()
		withinCooldown := time.Since(e.phonetic.lastTrigger) < 600*time.Millisecond
		e.phonetic.mu.Unlock()
		if !withinCooldown {
			t.Fatal("test timing invalid: expected to still be within cooldown")
		}
		if feedSynth() {
			t.Fatal("expected cooldown to block immediate duplicate trigger")
		}
		// Simulate ASR/TTS reply suppression and reactivation after response + cooldown.
		rel := e.AcquireSuppression()
		if feedSynth() {
			t.Fatal("expected suppression to block detection during TTS reply")
		}
		rel()
		time.Sleep(700 * time.Millisecond)
		if !feedSynth() {
			t.Fatal("expected spotter to reactivate after TTS suppression release and cooldown")
		}
	})
}

func loadWAVData16k(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) < 44 {
		t.Fatalf("read wav %s: %v", path, err)
	}
	return raw[44:]
}

func TestEngine_NeuralAlisa_RealSpeechAndMuteCooldown(t *testing.T) {
	if selectAcousticModel("alisa", "", nil) == nil {
		t.Skip("trained weights are available only in the optional private build")
	}

	fixtures := []string{
		filepath.Join("testdata", "alisa_real_male.wav"),
		filepath.Join("testdata", "alisa_real_female.wav"),
	}
	for _, p := range fixtures {
		if _, err := os.Stat(p); err != nil {
			t.Skipf("missing real speech fixture %s: %v", p, err)
		}
	}

	synctest.Test(t, func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Keyword = "alisa"
		cfg.Sensitivity = "medium"
		e := NewEngine(cfg, nil, nil)
		e.SetCooldown(600 * time.Millisecond)

		silence := make([]byte, 320)
		feedWAV := func(pcm []byte) (bool, float32) {
			var best float32
			var hit bool
			for range 15 {
				_, sc := e.ProcessChunk(silence)
				if sc > best {
					best = sc
				}
				time.Sleep(10 * time.Millisecond)
			}
			for off := 0; off+320 <= len(pcm); off += 320 {
				det, sc := e.ProcessChunk(pcm[off : off+320])
				if sc > best {
					best = sc
				}
				if det {
					hit = true
				}
				time.Sleep(10 * time.Millisecond)
			}
			for range 25 {
				det, sc := e.ProcessChunk(silence)
				if sc > best {
					best = sc
				}
				if det {
					hit = true
				}
				time.Sleep(10 * time.Millisecond)
			}
			return hit, best
		}

		// 1. Muted speech must never detect or buffer pre-roll
		e.SetMicMuted(true)
		if hit, _ := feedWAV(loadWAVData16k(t, fixtures[0])); hit {
			t.Fatal("real speech triggered while mic muted")
		}
		e.SetMicMuted(false)

		// 2. Both unseen male and female real human voices trigger cleanly
		for _, p := range fixtures {
			hit, score := feedWAV(loadWAVData16k(t, p))
			if !hit {
				t.Fatalf("expected neural model to detect %s (best score=%.3f, threshold=%.2f)", p, score, e.Config().Threshold)
			}
			select {
			case ev := <-e.Events():
				if ev.Keyword != "alisa" || len(ev.PreRollAudio) != 16000 {
					t.Fatalf("unexpected wake event for %s: %+v", p, ev)
				}
			default:
				t.Fatalf("missing event on Events() channel for %s", p)
			}
			// Simulate TTS reply suppression then verify reactivation after cooldown
			rel := e.AcquireSuppression()
			if hitSup, _ := feedWAV(loadWAVData16k(t, p)); hitSup {
				t.Fatalf("detection occurred while TTS suppressed for %s", p)
			}
			rel()
			time.Sleep(700 * time.Millisecond)
		}

		// 3. Second activation on same speaker after suppression release succeeds
		if hit, sc := feedWAV(loadWAVData16k(t, fixtures[0])); !hit {
			t.Fatalf("failed to reactivate on %s after TTS response + cooldown (best=%.3f)", fixtures[0], sc)
		}
	})
}

func TestSelectAcousticModel_ModelPathFallback(t *testing.T) {
	badFile := filepath.Join(t.TempDir(), "not_oqmw.bin")
	if err := os.WriteFile(badFile, []byte("invalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{badFile, filepath.Join(t.TempDir(), "missing.oqmw")} {
		if got := selectAcousticModel("alisa", path, nil); (got == nil) != (selectAcousticModel("alisa", "", nil) == nil) {
			t.Fatal("invalid path changed the available fallback")
		}
	}

	customFile := filepath.Join(t.TempDir(), "custom.oqmw")
	if err := os.WriteFile(customFile, testmodel.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.ModelPath = customFile
	engine := NewEngine(cfg, nil, nil)
	if engine.model == nil || engine.model.Metadata().Kind != "trained" || !engine.model.ExpectsRawMel() {
		t.Fatal("custom OQMW did not activate the MixConvNet backend")
	}
	var pcm [320]byte
	for i := 0; i < len(pcm); i += 2 {
		pcm[i+1] = 0x10
	}
	var detected bool
	for range 10 {
		hit, _ := engine.ProcessChunk(pcm[:])
		detected = detected || hit
	}
	if !detected {
		t.Fatal("synthetic OQMW never reached detection")
	}
}

type dynamicAECReader struct {
	chunksBeforeFallback int
	reads                atomic.Int64
	active               atomic.Bool
}

func (r *dynamicAECReader) Read(p []byte) (int, error) {
	if r.reads.Load() >= int64(r.chunksBeforeFallback) {
		r.active.Store(false)
	}
	r.reads.Add(1)
	clear(p)
	return len(p), nil
}

func (r *dynamicAECReader) Close() error    { return nil }
func (r *dynamicAECReader) AECActive() bool { return r.active.Load() }

type dynamicAECStream struct {
	r *dynamicAECReader
}

func (s *dynamicAECStream) CaptureAvailable() bool  { return true }
func (s *dynamicAECStream) PlaybackAvailable() bool { return false }
func (s *dynamicAECStream) StartCapture(context.Context, int, int) (io.ReadCloser, error) {
	return s.r, nil
}
func (s *dynamicAECStream) PlayAudioStream(context.Context, []byte, string) error { return nil }
func (s *dynamicAECStream) PlayReaderStream(context.Context, io.Reader, string) error {
	return nil
}
func (s *dynamicAECStream) PlayEarcon(context.Context, string) error { return nil }
func (s *dynamicAECStream) StopPlayback() error                      { return nil }
func (s *dynamicAECStream) AECCaptureAvailable() bool                { return true }
func (s *dynamicAECStream) StartAECCapture(context.Context, int, int) (io.ReadCloser, bool, error) {
	s.r.active.Store(true)
	return s.r, true, nil
}

func TestEngine_AECActiveTracksDynamicFallback(t *testing.T) {
	dr := &dynamicAECReader{chunksBeforeFallback: 1}
	sa := &dynamicAECStream{r: dr}
	cfg := SpotterConfig{
		Enabled:     true,
		Keyword:     "alisa",
		Sensitivity: "medium",
		Threshold:   0.65,
	}
	e := NewEngine(cfg, sa, nil)
	var (
		mu      sync.Mutex
		changes []bool
	)
	e.SetOnAECStateChange(func(active bool) {
		mu.Lock()
		changes = append(changes, active)
		mu.Unlock()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := e.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer e.Stop()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if dr.reads.Load() >= 5 && !e.AECActive() {
			mu.Lock()
			got := append([]bool(nil), changes...)
			mu.Unlock()
			if len(got) < 2 || !got[0] || got[len(got)-1] {
				t.Fatalf("expected SetOnAECStateChange sequence [true, false], got %v", got)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("expected Engine.AECActive() to drop to false after dynamic fallback (reads=%d, aecActive=%v)", dr.reads.Load(), e.AECActive())
}
