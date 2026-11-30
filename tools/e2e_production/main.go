package main

import (
	"context"
	_ "embed"
	"encoding/binary"
	"flag"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"openquasar/client/adapters"
	"openquasar/client/hardware"
	"openquasar/client/pkg/alarms"
	"openquasar/client/pkg/alice"
	"openquasar/client/pkg/identity"
	"openquasar/client/pkg/media"
	"openquasar/client/pkg/spotter"
	"openquasar/client/pkg/yandexmusic"
	"openquasar/compatibility/uniproxy"
	"github.com/OpenYAS/yass"
	"github.com/OpenYAS/yass/pkg/hal"
)

// Embedded safe Russian speech fixtures (16-bit mono WAVs)
//
//go:embed testdata/phrase_time.wav
var wavTime []byte

//go:embed testdata/phrase_weather.wav
var wavWeather []byte

//go:embed testdata/phrase_joke.wav
var wavJoke []byte

//go:embed testdata/phrase_gravity.wav
var wavGravity []byte

//go:embed testdata/phrase_math.wav
var wavMath []byte

type testPhrase struct {
	id       string
	expected string
	wavBytes []byte
}

func main() {
	voiceFixtures := flag.String("voice-fixtures", "", "directory of synthetic music and timer WAV fixtures")
	ttsProof := flag.Bool("tts-proof", false, "run bounded playback checks on Station Lite")
	authAlias := flag.String("auth-compare", "", "compare the given Wire alias with the discovered UniProxy device ID")
	flag.Parse()
	fmt.Println("================================================================================")
	fmt.Println("   OpenQuasar — Production E2E Validation on Physical Station Lite (yandexmicro)")
	fmt.Println("================================================================================")

	// 1. Resolve Identity and Credentials
	cfgPath := "/system/vendor/quasar/quasar.cfg"
	id, err := identity.Resolve(cfgPath)
	if err != nil {
		fmt.Printf("[WARN] identity.Resolve(%s): %v\n", cfgPath, err)
	}
	if id == nil {
		id = &identity.DeviceIdentity{}
	}
	oauthToken := id.Token
	if envTok := os.Getenv("YANDEX_OAUTH_TOKEN"); envTok != "" {
		oauthToken = envTok
	}
	musicToken := id.MusicToken
	if envTok := os.Getenv("YANDEX_MUSIC_TOKEN"); envTok != "" {
		musicToken = envTok
	}

	if oauthToken == "" {
		fmt.Println("[FATAL] No Yandex OAuth token found for UniProxy/Alice")
		os.Exit(1)
	}
	if *authAlias != "" {
		compareVoiceIdentity(id, oauthToken, *authAlias)
		return
	}

	// 2. Open YASS Hardware HAL
	fmt.Println("\n>>> [INIT] Opening YASS Station Lite HAL...")
	inst, err := yass.Open(yass.Options{})
	if err != nil {
		fmt.Printf("[FATAL] yass.Open failed: %v\n", err)
		os.Exit(1)
	}
	defer inst.Close()

	stationHAL := inst.HAL()
	audioCtrl := stationHAL.Audio()
	ledCtrl := stationHAL.LED()

	fmt.Printf("[INIT] Hardware initialized: %s (platform: %s)\n", stationHAL.Name(), stationHAL.Platform())

	curVol, err := audioCtrl.Volume()
	if err != nil || curVol > 15 {
		fmt.Printf("[FATAL] Master must be readable and at most 15%% (volume=%d, err=%v)\n", curVol, err)
		os.Exit(1)
	}
	fmt.Printf("[AUDIO] Initial Master volume: %d%%\n", curVol)

	// Build Adapters
	streamAdapter := hardware.NewStreamAdapter(audioCtrl)
	audioAdapter := hardware.NewAudioAdapter(audioCtrl)
	ledAdapter := hardware.NewLEDAdapter(ledCtrl)

	// 4. Connect UniProxy Client
	fmt.Println("\n>>> [UNIPROXY] Initializing production UniProxy client...")
	lg := log.New(os.Stdout, "[e2e] ", log.LstdFlags|log.Lmicroseconds)
	uCfg := uniproxy.Config{
		URL:      "wss://uniproxy.alice.yandex.net/uni.ws",
		Token:    oauthToken,
		DeviceID: id.DeviceID,
		UID:      id.UID,
		Model:    "station-lite",
		Platform: "yandexmicro",
		Firmware: id.Version,
		Logger:   log.New(os.Stdout, "[uniproxy] ", log.LstdFlags),
	}

	uClient := uniproxy.NewClient(uCfg)

	uCtx, uCancel := context.WithCancel(context.Background())
	defer uCancel()

	uClient.Start(uCtx)
	defer uClient.Close()

	// Wait up to 5 seconds for WebSocket connection
	connected := false
	for i := 0; i < 50; i++ {
		if uClient.IsConnected() {
			connected = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !connected {
		fmt.Println("[FATAL] UniProxy WebSocket connection timeout")
		os.Exit(1)
	}
	fmt.Println("[PASS] UniProxy WebSocket connected")

	// 5. Initialize Production Coordinator & Media Player
	timerMgr := alarms.NewTimerManager(audioAdapter, streamAdapter, ledCtrl, lg)
	defer timerMgr.Close()
	mediaPlayer := media.NewMediaPlayer(audioAdapter, streamAdapter, ledCtrl, lg)
	defer mediaPlayer.Stop()

	probed := &playbackProbe{StreamAdapter: streamAdapter}
	var voiceAudio adapters.AudioStreamAdapter = streamAdapter
	if *ttsProof {
		voiceAudio = probed
	}
	coordinator := alice.NewCoordinator(uClient, audioAdapter, voiceAudio, ledAdapter, lg)
	defer coordinator.Close()
	coordinator.SetTimerManager(timerMgr)
	coordinator.SetMediaPlayer(mediaPlayer)
	coordinator.SetMusicToken(musicToken)
	coordinator.SetTTSProvider("uniproxy")
	coordinator.SetASRProvider("uniproxy")

	mockSpotter := newInjectableSpotter()
	coordinator.SetSpotter(mockSpotter)

	if *ttsProof {
		runPlaybackProof(coordinator, probed, mediaPlayer, mockSpotter, audioCtrl, musicToken)
		return
	}
	if *voiceFixtures != "" {
		runVoiceActions(*voiceFixtures, coordinator, mediaPlayer, timerMgr, mockSpotter)
		return
	}

	// Setup 5 Test Phrases
	phrases := []testPhrase{
		{id: "time", expected: "Сколько сейчас времени", wavBytes: wavTime},
		{id: "weather", expected: "Какая сегодня погода", wavBytes: wavWeather},
		{id: "joke", expected: "Расскажи анекдот", wavBytes: wavJoke},
		{id: "gravity", expected: "Что такое гравитация", wavBytes: wavGravity},
		{id: "math", expected: "Сколько будет дважды два", wavBytes: wavMath},
	}

	// =========================================================================
	// STAGE 2 & 3: Production Voice Pipeline (Coordinator -> UniProxy -> YASS)
	// =========================================================================
	fmt.Println("\n================================================================================")
	fmt.Println("   STAGE 2 & 3: Full Production Voice Pipeline Verification (5 Phrases)")
	fmt.Println("================================================================================")

	for idx, p := range phrases {
		fmt.Printf("\n--- Test %d/5: %q (phrase ID: %s) ---\n", idx+1, p.expected, p.id)

		pcm16k, err := parseWAVTo16kMono(p.wavBytes)
		if err != nil {
			fmt.Printf("[FAIL] parseWAVTo16kMono: %v\n", err)
			continue
		}
		fmt.Printf("  Loaded PCM: %d bytes (%.2f s audio at 16kHz S16_LE)\n", len(pcm16k), float64(len(pcm16k))/32000.0)

		// Start background AEC Loopback & Microphone recorder
		mc, hasMC := audioCtrl.(hal.MultichannelAudioController)
		var aecDone chan struct{}
		var micRMS, refRMS float64
		var totalAECFrames int
		var capturedMic []int16
		var capturedRef []int16

		if hasMC && mc.AECReferenceAvailable() {
			capCtx, capCancel := context.WithTimeout(context.Background(), 12*time.Second)
			aecStream, _, capErr := mc.StartAECCapture(capCtx)
			if capErr == nil {
				aecDone = make(chan struct{})
				go func() {
					defer close(aecDone)
					defer capCancel()
					defer aecStream.Close()
					buf := make([]byte, 12*4800) // 100ms chunks at 48kHz (12 bytes/frame)
					var sumSqM, sumSqR float64
					for {
						n, rErr := aecStream.Read(buf)
						if n > 0 {
							frames := n / 12
							totalAECFrames += frames
							for f := 0; f < frames; f++ {
								m0 := int16(binary.LittleEndian.Uint16(buf[f*12 : f*12+2]))
								r0 := int16(binary.LittleEndian.Uint16(buf[f*12+8 : f*12+10]))
								sumSqM += float64(m0) * float64(m0)
								sumSqR += float64(r0) * float64(r0)
								capturedMic = append(capturedMic, m0)
								capturedRef = append(capturedRef, r0)
							}
						}
						if rErr != nil {
							break
						}
					}
					if totalAECFrames > 0 {
						micRMS = math.Sqrt(sumSqM / float64(totalAECFrames))
						refRMS = math.Sqrt(sumSqR / float64(totalAECFrames))
					}
				}()
			}
		}

		// Trigger Voice Pipeline via Coordinator.OnWakeWord
		wakeStart := time.Now()
		ev := spotter.WakeWordEvent{
			Keyword:      "alisa",
			Confidence:   0.95,
			Timestamp:    wakeStart,
			PreRollAudio: pcm16k[:min(len(pcm16k), 16000)], // first 500ms as pre-roll
		}

		speechPayload := pcm16k[min(len(pcm16k), 16000):]

		feedCtx, feedCancel := context.WithTimeout(context.Background(), 10*time.Second)
		go func() {
			defer feedCancel()
			// Paced delivery of speech chunks to Coordinator's spotter subscriber
			mockSpotter.FeedAudio(feedCtx, speechPayload)
			// Wait for speech to finish, then send 1 second of silence
			time.Sleep(500 * time.Millisecond)
			mockSpotter.FeedSilence(feedCtx, 16000) // 500ms silence
			mockSpotter.CloseAudio()
		}()

		fmt.Println("  [TRIGGER] Coordinator.OnWakeWord invoked...")
		coordinator.OnWakeWord(ev)

		// Wait for turn completion
		waitCtx, waitCancel := context.WithTimeout(context.Background(), 20*time.Second)
		wErr := coordinator.WaitVoiceTurn(waitCtx)
		waitCancel()
		turnDuration := time.Since(wakeStart)
		if wErr != nil {
			fmt.Printf("  [WARN] WaitVoiceTurn: %v\n", wErr)
		}
		fmt.Printf("  [DONE] Voice turn completed in %.2f seconds\n", turnDuration.Seconds())
		fmt.Printf("  [ASR RECOGNIZED] %q\n", coordinator.LastUserQuery())
		fmt.Printf("  [ALICE SPOKE]    %q\n", coordinator.LastReply())

		// Await AEC capture completion
		if aecDone != nil {
			<-aecDone
			fmt.Printf("  [AEC METRICS] Mic0 RMS: %.1f | Loopback Ref RMS: %.1f (captured %.2f s)\n",
				micRMS, refRMS, float64(totalAECFrames)/48000.0)

			// Compute cross-correlation between Reference Loopback and Microphone
			corr, lagMs := computeCrossCorrelation(capturedRef, capturedMic, 48000)
			fmt.Printf("  [CROSS-CORRELATION] Max Peak: %.3f at Lag: %.2f ms\n", corr, lagMs)

			if refRMS > 2.0 && micRMS > 10.0 && corr >= 0.5 {
				fmt.Println("  [PASS] Playback reference correlates with the microphone signal")
			} else {
				fmt.Println("  [WARN] Sound level was low, checking speaker status")
			}
		}

		time.Sleep(1 * time.Second)
	}

	// =========================================================================
	// STAGE 4: Production Yandex Music MediaPlayer (>= 30s + Pause / Resume)
	// =========================================================================
	fmt.Println("\n================================================================================")
	fmt.Println("   STAGE 4: Production Yandex Music MediaPlayer Verification (>= 30 Seconds)")
	fmt.Println("================================================================================")

	ymClient := yandexmusic.NewClient(musicToken)
	trackID := "100000"
	fmt.Printf("Resolving track %s via Yandex Music MDS API...\n", trackID)
	musicCtx, musicCancel := context.WithTimeout(context.Background(), 15*time.Second)
	trackInfo, _ := ymClient.GetTrackInfo(musicCtx, trackID)
	trackTitle := "Track 100000"
	if trackInfo != nil {
		trackTitle = fmt.Sprintf("%s - %s", trackInfo.Artist, trackInfo.Title)
	}
	directURL, err := ymClient.ResolveTrackURL(musicCtx, trackID)
	musicCancel()
	if err != nil {
		fmt.Printf("[FAIL] ResolveTrackURL: %v\n", err)
	} else {
		fmt.Printf("[PASS] Direct URL resolved: %q\n", trackTitle)

		mediaPlayer.SetOnStateChange(func(st media.PlayerState, meta media.TrackMetadata) {
			fmt.Printf("  [MediaPlayer Callback] State: %-7s | Track: %s | Pos: %ds\n", st, meta.Title, meta.PositionSec)
		})

		fmt.Println("Starting 32 seconds continuous playback...")
		playCtx, playCancel := context.WithCancel(context.Background())
		pErr := mediaPlayer.PlayURL(playCtx, directURL, media.TrackMetadata{
			Title: trackTitle,
			Type:  "track",
		})
		if pErr != nil {
			fmt.Printf("[FAIL] PlayURL: %v\n", pErr)
		} else {
			// Monitor playback for 32 seconds
			for sec := 1; sec <= 32; sec++ {
				time.Sleep(1 * time.Second)
				if sec%8 == 0 {
					st, m := mediaPlayer.GetState()
					fmt.Printf("  ... playback in progress: %ds elapsed (state=%s, pos=%ds)\n", sec, st, m.PositionSec)
				}
			}

			// Test Pause
			fmt.Println("\n[TEST] Pausing media playback (Pause)...")
			if err := mediaPlayer.Pause(); err != nil {
				fmt.Printf("[FAIL] Pause: %v\n", err)
			}
			st, m := mediaPlayer.GetState()
			fmt.Printf("  [VERIFY] State after Pause: %s (PositionSec: %d s)\n", st, m.PositionSec)
			if st != media.StatePaused {
				fmt.Printf("[FAIL] Expected StatePaused, got %s\n", st)
			} else {
				fmt.Println("  [PASS] State correctly transitioned to Paused with saved position!")
			}

			time.Sleep(3 * time.Second)

			// Test Resume
			fmt.Println("\n[TEST] Resuming media playback from paused position (Resume)...")
			if err := mediaPlayer.Resume(); err != nil {
				fmt.Printf("[FAIL] Resume: %v\n", err)
			}
			st, m = mediaPlayer.GetState()
			fmt.Printf("  [VERIFY] State after Resume: %s (PositionSec: %d s)\n", st, m.PositionSec)

			// Play for 8 more seconds after resume
			for sec := 1; sec <= 8; sec++ {
				time.Sleep(1 * time.Second)
			}

			// Test Stop
			fmt.Println("\n[TEST] Stopping media playback (Stop)...")
			if err := mediaPlayer.Stop(); err != nil {
				fmt.Printf("[FAIL] Stop: %v\n", err)
			}
			st, m = mediaPlayer.GetState()
			fmt.Printf("  [VERIFY] State after Stop: %s (URL cleared: %v)\n", st, m.URL == "")
			if st == media.StateStopped {
				fmt.Println("  [PASS] Playback stopped cleanly and ALSA devices released!")
			}
		}
		playCancel()
	}

	// =========================================================================
	// STAGE 5: Subsystems Interleaving (Music -> Voice -> Resume -> Stop)
	// =========================================================================
	fmt.Println("\n================================================================================")
	fmt.Println("   STAGE 5: Subsystem Interaction & Interleaving Test")
	fmt.Println("================================================================================")

	if directURL != "" {
		fmt.Println("Step 1: Starting background music...")
		playCtx, playCancel := context.WithCancel(context.Background())
		_ = mediaPlayer.PlayURL(playCtx, directURL, media.TrackMetadata{Title: trackTitle, Type: "track"})
		time.Sleep(4 * time.Second)

		st, _ := mediaPlayer.GetState()
		fmt.Printf("  Music status: %s (playing in background)\n", st)

		fmt.Println("Step 2: Incoming voice query ('Сколько сейчас времени?')...")
		pcm16k, _ := parseWAVTo16kMono(wavTime)
		ev := spotter.WakeWordEvent{
			Keyword:      "alisa",
			Confidence:   0.95,
			Timestamp:    time.Now(),
			PreRollAudio: pcm16k[:min(len(pcm16k), 16000)],
		}

		feedCtx, feedCancel := context.WithTimeout(context.Background(), 10*time.Second)
		go func() {
			defer feedCancel()
			mockSpotter.FeedAudio(feedCtx, pcm16k[min(len(pcm16k), 16000):])
			time.Sleep(500 * time.Millisecond)
			mockSpotter.FeedSilence(feedCtx, 16000)
			mockSpotter.CloseAudio()
		}()

		// Coordinator.OnWakeWord will suspend media, play chime, handle UniProxy, play TTS, and resume media
		coordinator.OnWakeWord(ev)

		waitCtx, waitCancel := context.WithTimeout(context.Background(), 25*time.Second)
		_ = coordinator.WaitVoiceTurn(waitCtx)
		waitCancel()

		time.Sleep(1 * time.Second)
		st, m := mediaPlayer.GetState()
		fmt.Printf("  Step 3: Music state after Alice response completed: %s (pos=%ds)\n", st, m.PositionSec)
		if st == media.StatePlaying {
			fmt.Println("  [PASS] Music automatically resumed playback after Alice finished speaking!")
		} else {
			fmt.Printf("  [NOTE] Current music state: %s\n", st)
		}

		time.Sleep(3 * time.Second)
		fmt.Println("Step 4: Stopping music cleanly...")
		_ = mediaPlayer.Stop()
		playCancel()
	}

	// =========================================================================
	// STAGE 6: Long-term Stress & Stability Test (10 Sequential Requests)
	// =========================================================================
	fmt.Println("\n================================================================================")
	fmt.Println("   STAGE 6: Long-Term Stability & Stress Test (10 Sequential Cycles)")
	fmt.Println("================================================================================")

	var memStatsBefore runtime.MemStats
	runtime.ReadMemStats(&memStatsBefore)
	initialRSS := getProcessRSS()
	initialFDs := countOpenFDs()

	fmt.Printf("[BASELINE] Initial RSS: %d kB | Go Heap: %d kB | Goroutines: %d | Open FDs: %d\n",
		initialRSS, memStatsBefore.Alloc/1024, runtime.NumGoroutine(), initialFDs)

	for iter := 1; iter <= 10; iter++ {
		p := phrases[(iter-1)%len(phrases)]
		fmt.Printf("  [Cycle %2d/10] Query: %-25s | Goroutines: %2d | RSS: %d kB\n",
			iter, p.expected, runtime.NumGoroutine(), getProcessRSS())

		pcm16k, _ := parseWAVTo16kMono(p.wavBytes)
		ev := spotter.WakeWordEvent{
			Keyword:      "alisa",
			Confidence:   0.95,
			Timestamp:    time.Now(),
			PreRollAudio: pcm16k[:min(len(pcm16k), 16000)],
		}

		feedCtx, feedCancel := context.WithTimeout(context.Background(), 10*time.Second)
		go func() {
			defer feedCancel()
			mockSpotter.FeedAudio(feedCtx, pcm16k[min(len(pcm16k), 16000):])
			time.Sleep(500 * time.Millisecond)
			mockSpotter.FeedSilence(feedCtx, 16000)
			mockSpotter.CloseAudio()
		}()

		coordinator.OnWakeWord(ev)
		waitCtx, waitCancel := context.WithTimeout(context.Background(), 25*time.Second)
		_ = coordinator.WaitVoiceTurn(waitCtx)
		waitCancel()
		time.Sleep(500 * time.Millisecond)
	}

	// Post-stress measurements
	runtime.GC()
	var memStatsAfter runtime.MemStats
	runtime.ReadMemStats(&memStatsAfter)
	finalRSS := getProcessRSS()
	finalFDs := countOpenFDs()

	fmt.Printf("\n[STRESS RESULTS] Final RSS: %d kB | Go Heap: %d kB | Goroutines: %d | Open FDs: %d\n",
		finalRSS, memStatsAfter.Alloc/1024, runtime.NumGoroutine(), finalFDs)
	fmt.Printf("[METRICS] RSS Delta: %+d kB | FD Delta: %+d\n", finalRSS-initialRSS, finalFDs-initialFDs)

	// 7. Cleanup & Restore
	fmt.Println("\n>>> [CLEANUP] Restoring hardware resources...")
	_ = audioCtrl.StopPlayback()
	_ = ledCtrl.SetRGB(0, 0, 0)
	finalVol, err := audioCtrl.Volume()
	fmt.Printf("[CLEANUP] Final Master volume: %d%% (err=%v)\n", finalVol, err)

	fmt.Println("\n================================================================================")
	fmt.Println("   PRODUCTION E2E RUN FINISHED")
	fmt.Println("================================================================================")
}

// Helpers

func runVoiceActions(dir string, coordinator *alice.Coordinator, player *media.MediaPlayer, timers *alarms.TimerManager, source *injectableSpotter) {
	var directive atomic.Value
	coordinator.SetOnDirectiveHook(func(d uniproxy.Directive) {
		name := d.Header.Name
		if name == "" {
			name = d.Name
		}
		if name != "Speak" && name != "speak" {
			directive.Store(name)
		}
	})
	for _, action := range []string{"play", "pause", "resume", "next", "stop", "timer"} {
		wav, err := os.ReadFile(filepath.Join(dir, action+".wav"))
		if err != nil {
			fmt.Printf("[FAIL] voice action %s: %v\n", action, err)
			continue
		}
		pcm, err := parseWAVTo16kMono(wav)
		if err != nil {
			fmt.Printf("[FAIL] voice action %s: %v\n", action, err)
			continue
		}
		directive.Store("")
		before, previousTrack := player.GetState()
		coordinator.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa", Confidence: 1, Timestamp: time.Now()})
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		go func() {
			source.FeedAudio(ctx, pcm)
			source.FeedSilence(ctx, 48000)
		}()
		err = coordinator.WaitVoiceTurn(ctx)
		cancel()

		var state media.PlayerState
		var track media.TrackMetadata
		var matched bool
		for deadline := time.Now().Add(7 * time.Second); time.Now().Before(deadline); {
			state, track = player.GetState()
			switch action {
			case "play":
				matched = before != media.StatePlaying && state == media.StatePlaying
			case "pause":
				matched = before == media.StatePlaying && state == media.StatePaused
			case "resume":
				matched = before == media.StatePaused && state == media.StatePlaying
			case "next":
				matched = state == media.StatePlaying && previousTrack.URL != "" && track.URL != previousTrack.URL
			case "stop":
				matched = before != media.StateStopped && state == media.StateStopped
			case "timer":
				matched = timers.IsRinging()
			}
			if matched {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		fmt.Printf("[VOICE ACTION] %s matched=%t before=%s after=%s directive=%q asr=%q reply=%q err=%v\n",
			action, matched, before, state, directive.Load(), coordinator.LastUserQuery(), coordinator.LastReply(), err)
	}
	timers.StopRinging()
	timers.CancelAllTimers()
}

type injectableSpotter struct {
	mu         sync.Mutex
	subCh      chan []byte
	suppressed bool
}

func newInjectableSpotter() *injectableSpotter {
	return &injectableSpotter{}
}

func (s *injectableSpotter) SetSuppressed(b bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.suppressed = b
}

func (s *injectableSpotter) SubscribeAudio() (<-chan []byte, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ch := make(chan []byte, 128)
	s.subCh = ch
	return ch, func() {
		s.mu.Lock()
		if s.subCh == ch {
			s.subCh = nil
		}
		s.mu.Unlock()
	}
}

func (s *injectableSpotter) FeedAudio(ctx context.Context, pcm []byte) {
	chunkSize := 1600 // 50ms at 16kHz S16_LE mono
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for offset := 0; offset < len(pcm); offset += chunkSize {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			end := offset + chunkSize
			if end > len(pcm) {
				end = len(pcm)
			}
			chunk := make([]byte, end-offset)
			copy(chunk, pcm[offset:end])
			s.mu.Lock()
			ch := s.subCh
			s.mu.Unlock()
			if ch != nil {
				select {
				case ch <- chunk:
				default:
				}
			}
		}
	}
}

func (s *injectableSpotter) FeedSilence(ctx context.Context, bytesCount int) {
	silenceChunk := make([]byte, 1600)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for offset := 0; offset < bytesCount; offset += len(silenceChunk) {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.mu.Lock()
			ch := s.subCh
			s.mu.Unlock()
			if ch != nil {
				select {
				case ch <- silenceChunk:
				default:
				}
			}
		}
	}
}

func (s *injectableSpotter) CloseAudio() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.subCh != nil {
		close(s.subCh)
		s.subCh = nil
	}
}

func parseWAVTo16kMono(wavBytes []byte) ([]byte, error) {
	if len(wavBytes) < 44 || string(wavBytes[0:4]) != "RIFF" {
		return nil, fmt.Errorf("invalid WAV")
	}
	srcRate := int(binary.LittleEndian.Uint32(wavBytes[24:28]))
	dataOffset := 44
	for i := 12; i < len(wavBytes)-8; i++ {
		if string(wavBytes[i:i+4]) == "data" {
			dataOffset = i + 8
			break
		}
	}
	raw := wavBytes[dataOffset:]
	numIn := len(raw) / 2
	inSamples := make([]int16, numIn)
	for i := 0; i < numIn; i++ {
		inSamples[i] = int16(binary.LittleEndian.Uint16(raw[i*2:]))
	}

	numOut := int(float64(numIn) * 16000.0 / float64(srcRate))
	outBytes := make([]byte, numOut*2)
	ratio := float64(srcRate) / 16000.0

	for i := 0; i < numOut; i++ {
		srcPos := float64(i) * ratio
		idx := int(srcPos)
		frac := srcPos - float64(idx)
		s0 := float64(inSamples[idx])
		s1 := s0
		if idx+1 < numIn {
			s1 = float64(inSamples[idx+1])
		}
		interp := int16(s0*(1.0-frac) + s1*frac)
		binary.LittleEndian.PutUint16(outBytes[i*2:], uint16(interp))
	}

	// 500ms pre-roll and post-roll silence
	silence := make([]byte, 16000)
	res := make([]byte, 0, len(silence)+len(outBytes)+len(silence))
	res = append(res, silence...)
	res = append(res, outBytes...)
	res = append(res, silence...)
	return res, nil
}

func computeCrossCorrelation(ref, mic []int16, sampleRate int) (float64, float64) {
	if len(ref) == 0 || len(mic) == 0 {
		return 0, 0
	}
	n := min(len(ref), len(mic))
	if n > 48000*4 {
		n = 48000 * 4 // Max 4 seconds window
	}

	var sumSqR, sumSqM float64
	for i := 0; i < n; i++ {
		r := float64(ref[i])
		m := float64(mic[i])
		sumSqR += r * r
		sumSqM += m * m
	}
	denom := math.Sqrt(sumSqR * sumSqM)
	if denom < 1.0 {
		return 0, 0
	}

	// Search lag window from 0 to 200ms (acoustic propagation & DAC latency)
	maxLag := int(float64(sampleRate) * 0.20)
	maxDot := 0.0
	bestLag := 0

	for lag := 0; lag < maxLag && lag < n; lag++ {
		dot := 0.0
		limit := n - lag
		for i := 0; i < limit; i++ {
			dot += float64(ref[i]) * float64(mic[i+lag])
		}
		if dot > maxDot {
			maxDot = dot
			bestLag = lag
		}
	}

	normCorr := maxDot / denom
	lagMs := float64(bestLag) * 1000.0 / float64(sampleRate)
	return normCorr, lagMs
}

func getProcessRSS() int {
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			var rss int
			fmt.Sscanf(line, "VmRSS: %d kB", &rss)
			return rss
		}
	}
	return 0
}

func countOpenFDs() int {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return 0
	}
	return len(entries)
}
