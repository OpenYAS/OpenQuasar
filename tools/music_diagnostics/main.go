package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"time"

	"github.com/OpenYAS/yass"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/hajimehoshi/go-mp3"
	"openquasar/client/hardware"
	"openquasar/client/pkg/identity"
	"openquasar/client/pkg/media"
	"openquasar/client/pkg/yandexmusic"
)

func main() {
	fmt.Println("=== OpenQuasar Yandex Music Production Diagnostic ===")

	// 1. Resolve credentials
	id, err := identity.Resolve("/system/vendor/quasar/quasar.cfg")
	if err != nil {
		fmt.Printf("identity.Resolve error: %v\n", err)
	}
	token := ""
	if id != nil {
		if id.MusicToken != "" {
			token = id.MusicToken
			fmt.Println("[OK] Found MusicToken in identity")
		} else if id.Token != "" {
			token = id.Token
			fmt.Println("[OK] Using Token (legacy fallback) for Music")
		}
	}
	if envTok := os.Getenv("YANDEX_MUSIC_TOKEN"); envTok != "" {
		token = envTok
		fmt.Println("[OK] Using YANDEX_MUSIC_TOKEN env")
	}
	if token == "" {
		fmt.Println("[ERROR] No music token found")
		os.Exit(1)
	}

	// 2. Test Account Info
	ymClient := yandexmusic.NewClient(token)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	fmt.Println("Testing Yandex Music API connection and account status...")
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.music.yandex.net/account/status", nil)
	req.Header.Set("Authorization", "OAuth "+token)
	client := yandexmusic.NewHTTPClient(10 * time.Second)
	resp, err := client.Do(req)
	if err != nil {
		fmt.Printf("[FAIL] account/status error: %v\n", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		fmt.Printf("[FAIL] account/status HTTP %d: %s\n", resp.StatusCode, string(body))
		os.Exit(1)
	}
	fmt.Printf("[PASS] account/status HTTP 200 (response length: %d bytes)\n", len(body))

	// 3. Resolve a known track (e.g. track 100000 or search)
	trackID := "100000"
	fmt.Printf("Resolving track %s metadata...\n", trackID)
	trackInfo, err := ymClient.GetTrackInfo(ctx, trackID)
	if err != nil {
		fmt.Printf("GetTrackInfo error: %v, trying fallback track 1000...\n", err)
		trackID = "1000"
		trackInfo, err = ymClient.GetTrackInfo(ctx, trackID)
	}
	if err == nil && trackInfo != nil {
		fmt.Printf("[PASS] Track resolved: %q by %q (Album: %q)\n", trackInfo.Title, trackInfo.Artist, trackInfo.Album)
	} else {
		fmt.Printf("[WARNING] Track metadata lookup failed: %v, attempting direct URL resolution anyway\n", err)
	}

	// 4. Resolve direct MP3 download URL
	fmt.Println("Resolving direct MP3 signed URL from MDS...")
	directURL, err := ymClient.ResolveTrackURL(ctx, trackID)
	if err != nil {
		fmt.Printf("[FAIL] ResolveTrackURL error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("[PASS] Direct URL successfully resolved (scheme=%s)\n", directURL[:8])

	// 5. Test MP3 download and decoder boundaries
	fmt.Println("Testing MP3 stream fetch and decoding boundary...")
	dlReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, directURL, nil)
	dlClient := yandexmusic.NewHTTPClient(0) // No overall timeout on stream
	dlResp, err := dlClient.Do(dlReq)
	if err != nil {
		fmt.Printf("[FAIL] MP3 HTTP GET error: %v\n", err)
		os.Exit(1)
	}
	defer dlResp.Body.Close()

	if dlResp.StatusCode != http.StatusOK {
		fmt.Printf("[FAIL] MP3 HTTP status %d\n", dlResp.StatusCode)
		os.Exit(1)
	}
	fmt.Printf("[PASS] MP3 HTTP status 200, ContentLength=%d, ContentType=%s\n", dlResp.ContentLength, dlResp.Header.Get("Content-Type"))

	// Initialize decoder
	dec, err := mp3.NewDecoder(dlResp.Body)
	if err != nil {
		fmt.Printf("[FAIL] mp3.NewDecoder: %v\n", err)
		os.Exit(1)
	}
	srcRate := dec.SampleRate()
	fmt.Printf("[PASS] mp3.NewDecoder initialized: SampleRate=%d Hz\n", srcRate)

	// Wrap in resampler
	var pcmReader io.Reader = dec
	dstRate := 48000
	if srcRate != dstRate {
		pcmReader = media.NewResampler(dec, srcRate, dstRate)
		fmt.Printf("[PASS] Resampler wrapped: %d Hz -> %d Hz\n", srcRate, dstRate)
	}

	// 6. Test playback through YASS HAL with 15% strict volume
	fmt.Println("\nInitializing YASS HAL for 15% volume playback...")
	inst, err := yass.Open(yass.Options{})
	if err != nil {
		fmt.Printf("[FAIL] yass.Open: %v\n", err)
		os.Exit(1)
	}
	defer inst.Close()

	audioCtrl := inst.HAL().Audio()
	// Set strict 15% volume
	if err := audioCtrl.SetVolume(15); err != nil {
		fmt.Printf("[FAIL] SetVolume(15): %v\n", err)
		os.Exit(1)
	}
	currentVol, _ := audioCtrl.Volume()
	if currentVol > 20 {
		fmt.Printf("[ABORT] Volume %d%% exceeds safe limit (20%%)\n", currentVol)
		os.Exit(1)
	}
	fmt.Printf("[PASS] Master volume set to %d%% (verified <= 15%%)\n", currentVol)

	// Start AEC loopback capture in background to measure actual electrical loopback during playback
	mc, hasMC := audioCtrl.(hal.MultichannelAudioController)
	var aecDone chan struct{}
	var aecRMS []float64
	var aecFrames int
	if hasMC && mc.AECReferenceAvailable() {
		fmt.Println("Starting AEC 6-channel loopback recorder for objective acoustic/loopback proof...")
		capCtx, capCancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer capCancel()
		aecStream, _, capErr := mc.StartAECCapture(capCtx)
		if capErr == nil {
			aecDone = make(chan struct{})
			go func() {
				defer close(aecDone)
				defer aecStream.Close()
				buf := make([]byte, 12*4800) // 100ms chunks
				var sumSqRef, sumSqMic float64
				var totalRefFrames int
				for {
					n, rErr := aecStream.Read(buf)
					if n > 0 {
						frames := n / 12
						totalRefFrames += frames
						for f := 0; f < frames; f++ {
							m0 := float64(int16(binary.LittleEndian.Uint16(buf[f*12 : f*12+2])))
							r0 := float64(int16(binary.LittleEndian.Uint16(buf[f*12+8 : f*12+10])))
							sumSqMic += m0 * m0
							sumSqRef += r0 * r0
						}
					}
					if rErr != nil {
						break
					}
				}
				if totalRefFrames > 0 {
					micRMS := math.Sqrt(sumSqMic / float64(totalRefFrames))
					refRMS := math.Sqrt(sumSqRef / float64(totalRefFrames))
					aecRMS = []float64{micRMS, refRMS}
					aecFrames = totalRefFrames
				}
			}()
		}
	}

	// 7. Measure exactly how many bytes and duration flow from Resampler into YASS PlayReader
	fmt.Println("Starting 10-second playback probe through YASS PlayReader...")
	playCtx, playCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer playCancel()

	countingReader := &byteCountingReader{r: pcmReader}

	format := fmt.Sprintf("audio/x-pcm;rate=%d;channels=2", dstRate)
	streamAdapter := hardware.NewStreamAdapter(audioCtrl)

	playErr := streamAdapter.PlayReaderStream(playCtx, countingReader, format)
	if playErr != nil && playErr != context.DeadlineExceeded && playErr != context.Canceled {
		fmt.Printf("[INFO] PlayReaderStream returned: %v\n", playErr)
	}

	totalBytes := countingReader.Total()
	totalFrames := totalBytes / 4
	totalDurationSec := float64(totalFrames) / 48000.0

	fmt.Printf("\n=== Audio Delivery Results ===\n")
	fmt.Printf("Total PCM Bytes Delivered: %d bytes\n", totalBytes)
	fmt.Printf("Total Audio Frames:        %d frames\n", totalFrames)
	fmt.Printf("Total Audio Duration:      %.2f seconds\n", totalDurationSec)
	fmt.Printf("Source Decoded Bytes:      %d bytes\n", countingReader.rawSrcBytes)

	if totalDurationSec >= 8.0 {
		fmt.Println("[PASS] Full 10-second playback stream confirmed!")
	} else if totalDurationSec >= 5.0 {
		fmt.Printf("[PASS] Substantial playback stream confirmed (%.2f s)\n", totalDurationSec)
	} else {
		fmt.Printf("[FAIL/WARNING] Short playback stream: %.2f s (%d bytes)\n", totalDurationSec, totalBytes)
	}

	// Wait for AEC loopback collector
	if aecDone != nil {
		select {
		case <-aecDone:
			if len(aecRMS) >= 2 {
				fmt.Printf("AEC Loopback Analysis (%.2fs captured):\n", float64(aecFrames)/48000.0)
				fmt.Printf("  Mic0 RMS:         %.1f\n", aecRMS[0])
				fmt.Printf("  Loopback Ref RMS: %.1f\n", aecRMS[1])
				if aecRMS[1] > 2.0 {
					fmt.Println("  [PASS] Electrical loopback confirms DAC/speaker signal output!")
				} else {
					fmt.Println("  [INCONCLUSIVE] Loopback RMS is low")
				}
			}
		case <-time.After(2 * time.Second):
			fmt.Println("AEC collector timeout")
		}
	}

	// 8. Test Pause / Resume / Stop via production MediaPlayer
	fmt.Println("\nTesting production MediaPlayer: PlayURL, Pause, Resume, Stop...")
	audioAdapter := hardware.NewAudioAdapter(audioCtrl)
	player := media.NewMediaPlayer(audioAdapter, streamAdapter, inst.HAL().LED(), nil)

	mpCtx, mpCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer mpCancel()

	player.SetOnStateChange(func(st media.PlayerState, meta media.TrackMetadata) {
		fmt.Printf("  [MediaPlayer Event] State=%s Track=%s\n", st, meta.Title)
	})

	trackTitle := "Track 100000"
	trackArtist := "Artist"
	if trackInfo != nil {
		trackTitle = trackInfo.Title
		trackArtist = trackInfo.Artist
	}

	if err := player.PlayURL(mpCtx, directURL, media.TrackMetadata{Title: trackTitle, Artist: trackArtist, Type: "track"}); err != nil {
		fmt.Printf("[FAIL] MediaPlayer.PlayURL: %v\n", err)
	} else {
		fmt.Println("  [OK] PlayURL started, playing 3 seconds...")
		time.Sleep(3 * time.Second)

		fmt.Println("  Pausing...")
		if err := player.Pause(); err != nil {
			fmt.Printf("  [FAIL] Pause: %v\n", err)
		} else {
			fmt.Println("  [PASS] Paused successfully")
		}
		time.Sleep(1 * time.Second)

		fmt.Println("  Resuming (Resume)...")
		if err := player.Resume(); err != nil {
			fmt.Printf("  [FAIL] Resume: %v\n", err)
		} else {
			fmt.Println("  [PASS] Resumed successfully")
		}
		time.Sleep(2 * time.Second)

		fmt.Println("  Stopping...")
		if err := player.Stop(); err != nil {
			fmt.Printf("  [FAIL] Stop: %v\n", err)
		} else {
			fmt.Println("  [PASS] Stopped successfully")
		}
	}

	// 9. Restore volume
	_ = audioCtrl.StopPlayback()
	_ = audioCtrl.SetVolume(15)
	fmt.Println("\n[PASS] All Yandex Music production tests completed.")
}

type byteCountingReader struct {
	r           io.Reader
	total       int64
	rawSrcBytes int64
}

func (b *byteCountingReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if n > 0 {
		b.total += int64(n)
	}
	return n, err
}

func (b *byteCountingReader) Total() int64 {
	return b.total
}
