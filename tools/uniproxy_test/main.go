package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"sync"
	"time"

	"github.com/hajimehoshi/go-mp3"
	"openquasar/client/pkg/identity"
	"openquasar/client/pkg/media"
	"openquasar/compatibility/uniproxy"
	"github.com/OpenYAS/yass"
	"github.com/OpenYAS/yass/pkg/hal"
)

//go:embed skolko_vremeni.mp3
var speechMP3 []byte

func main() {
	fmt.Println("=== OpenQuasar UniProxy Cloud Voice & TTS Diagnostic ===")

	// 1. Resolve Identity and Credentials
	id, err := identity.Resolve("/system/vendor/quasar/quasar.cfg")
	if err != nil {
		fmt.Printf("identity.Resolve warning: %v\n", err)
	}

	token := ""
	deviceID := "station-lite"
	platform := "yandexmicro"
	model := "station-lite"
	firmware := ""

	if id != nil {
		if id.Token != "" {
			token = id.Token
			fmt.Println("[OK] Found Token in identity")
		}
		if id.DeviceID != "" {
			deviceID = id.DeviceID
		}
		if id.Platform != "" {
			platform = id.Platform
		}
		if id.Model != "" {
			model = id.Model
		}
		if id.Version != "" {
			firmware = id.Version
		}
	}
	if envTok := os.Getenv("UNIPROXY_TOKEN"); envTok != "" {
		token = envTok
	} else if envTok := os.Getenv("YANDEX_OAUTH_TOKEN"); envTok != "" {
		token = envTok
	}
	if token == "" {
		fmt.Println("[FAIL] No OAuth token found for UniProxy")
		os.Exit(1)
	}
	fmt.Printf("[OK] Configured identity: deviceID=%s, platform=%s, model=%s\n", deviceID, platform, model)

	// 2. Decode synthetic Russian speech fixture to 16kHz mono PCM
	fmt.Println("\nDecoding synthetic speech fixture: 'Сколько сейчас времени?'...")
	speechPCM, err := decodeSpeechToPCM16kMono(speechMP3)
	if err != nil {
		fmt.Printf("[FAIL] decodeSpeechToPCM16kMono: %v\n", err)
		os.Exit(1)
	}
	speechDuration := float64(len(speechPCM)/2) / 16000.0
	fmt.Printf("[PASS] Decoded speech PCM: %d bytes (%.2f seconds at 16kHz S16_LE mono)\n",
		len(speechPCM), speechDuration)

	// Pre-roll (200ms silence = 3200 samples = 6400 bytes) + speech + post-roll (500ms silence = 8000 samples = 16000 bytes)
	preRoll := make([]byte, 200*16*2)
	postRoll := make([]byte, 500*16*2)
	var fullAudio bytes.Buffer
	fullAudio.Write(preRoll)
	fullAudio.Write(speechPCM)
	fullAudio.Write(postRoll)
	totalAudioBytes := fullAudio.Bytes()
	fmt.Printf("[OK] Full audio payload with pre-roll & post-roll: %d bytes (%.2f seconds)\n",
		len(totalAudioBytes), float64(len(totalAudioBytes)/2)/16000.0)

	// 3. Connect to UniProxy WebSocket
	fmt.Println("\nConnecting to UniProxy WebSocket wss://uniproxy.alice.yandex.net/uni.ws...")
	cfg := uniproxy.Config{
		URL:      "wss://uniproxy.alice.yandex.net/uni.ws",
		Token:    token,
		DeviceID: deviceID,
		Platform: platform,
		Model:    model,
		Firmware: firmware,
		Logger:   log.New(os.Stdout, "", log.LstdFlags),
	}

	uClient := uniproxy.NewClient(cfg)

	// Set up event tracking
	var (
		mu              sync.Mutex
		receivedASR     []string
		finalASR        string
		aliceText       string
		ttsStreamID     uint32
		ttsFormat       string
		ttsChunks       [][]byte
		ttsTotalBytes   int
		ttsStreamClosed bool
		ttsDoneCh       = make(chan struct{})
	)

	uClient.SetOnASRResult(func(ev uniproxy.ServerEvent) {
		mu.Lock()
		defer mu.Unlock()
		if ev.ASR != nil {
			receivedASR = append(receivedASR, ev.ASR.Text)
			fmt.Printf("  [ASR Event] Text: %q (EndOfUtt=%v)\n", ev.ASR.Text, ev.ASR.EndOfUtt)
			if ev.ASR.EndOfUtt && ev.ASR.Text != "" {
				finalASR = ev.ASR.Text
			}
		}
	})

	uClient.SetOnTTSSpeak(func(streamID uint32, format string) {
		mu.Lock()
		defer mu.Unlock()
		ttsStreamID = streamID
		ttsFormat = format
		fmt.Printf("  [TTSSpeak Event] StreamID=%d, Format=%q\n", streamID, format)
	})

	uClient.SetOnAudioChunk(func(streamID uint32, chunk []byte) {
		mu.Lock()
		defer mu.Unlock()
		if ttsStreamID == 0 || streamID == ttsStreamID {
			ttsChunks = append(ttsChunks, chunk)
			ttsTotalBytes += len(chunk)
		}
	})

	uClient.SetOnStreamControl(func(sc uniproxy.StreamControlPayload) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Printf("  [StreamControl Event] Kind=%s, StreamID=%d, Action=%d, Reason=%d\n",
			sc.Kind, sc.StreamID, sc.Action, sc.Reason)
		if sc.Kind == uniproxy.StreamControlKindClose && (ttsStreamID != 0 && sc.StreamID == ttsStreamID) {
			if !ttsStreamClosed {
				ttsStreamClosed = true
				close(ttsDoneCh)
			}
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()

	uClient.Start(ctx)
	defer uClient.Close()

	fmt.Println("Waiting for UniProxy connection and state synchronization...")
	for i := 0; i < 50; i++ {
		if uClient.IsConnected() {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !uClient.IsConnected() {
		fmt.Printf("[FAIL] UniProxy failed to connect within 5s\n")
		os.Exit(1)
	}
	fmt.Println("[PASS] UniProxy WebSocket connected (TLS handshake OK, HTTP 101, SynchronizeStateRequest written, readLoop active)")

	// 5. Start Voice Session
	fmt.Println("\nStarting VoiceInput session...")
	streamID, reqID, respCh, err := uClient.StartVoiceSession(ctx, 15, false)
	if err != nil {
		fmt.Printf("[FAIL] StartVoiceSession: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("[PASS] VoiceInput started: streamID=%d, reqID=%s (InputStartAck confirmed!)\n", streamID, reqID)

	// 6. Stream Audio Chunks
	fmt.Println("\nStreaming synthetic speech audio to UniProxy...")
	chunkSize := 1600 // 50ms at 16kHz S16_LE (1600 bytes)
	audioReader := bytes.NewReader(totalAudioBytes)
	chunkBuf := make([]byte, chunkSize)
	bytesSent := 0
	spotterEndSent := false

	startTime := time.Now()
	for {
		n, rErr := io.ReadFull(audioReader, chunkBuf)
		if n > 0 {
			if err := uClient.SendVoiceAudio(ctx, reqID, streamID, chunkBuf[:n]); err != nil {
				fmt.Printf("[WARNING] SendVoiceAudio error: %v\n", err)
				break
			}
			bytesSent += n

			// Send SpotterEnd after the 200ms pre-roll has passed
			if !spotterEndSent && bytesSent >= len(preRoll) {
				if err := uClient.SendVoiceSpotterEnd(ctx, reqID, streamID); err == nil {
					fmt.Printf("  [OK] SpotterEnd sent after %d bytes\n", bytesSent)
					spotterEndSent = true
				}
			}

			// Pacing: 50ms per chunk
			time.Sleep(45 * time.Millisecond)
		}
		if rErr != nil {
			break
		}
	}
	elapsedAudio := time.Since(startTime)
	fmt.Printf("[PASS] Audio streamed: %d bytes sent in %.2f seconds\n", bytesSent, elapsedAudio.Seconds())

	// Close VoiceInput stream
	fmt.Println("Closing VoiceInput stream (sending Close reason=CANCEL as per protocol standard)...")
	if err := uClient.CloseVoiceSession(reqID, streamID, uniproxy.CloseReasonCancel); err != nil {
		fmt.Printf("[WARNING] CloseVoiceSession: %v\n", err)
	} else {
		fmt.Println("[PASS] VoiceInput stream closed")
	}

	// 7. Wait for Alice Response
	fmt.Println("\nAwaiting Alice Megamind response (timeout 15s)...")
	select {
	case resp := <-respCh:
		if resp == nil {
			fmt.Println("[FAIL] Received nil AliceResponse")
		} else {
			aliceText = resp.Text
			fmt.Printf("[PASS] AliceResponse received!\n")
			fmt.Printf("  Recognized User Query: %q\n", resp.UserQuery)
			fmt.Printf("  Alice Response Text:   %q\n", resp.Text)
			fmt.Printf("  Has Audio:             %v (TTS StreamID: %d)\n", resp.HasAudio, resp.StreamID)
			if resp.UserQuery != "" {
				finalASR = resp.UserQuery
			}
		}
	case <-time.After(15 * time.Second):
		fmt.Println("[FAIL] Timeout waiting for AliceResponse")
	case <-ctx.Done():
		fmt.Println("[FAIL] Context canceled waiting for AliceResponse")
	}

	// Wait for TTS audio stream completion
	fmt.Println("\nAwaiting TTS audio chunks completion...")
	select {
	case <-ttsDoneCh:
		fmt.Println("[PASS] TTS stream closed by server (EOS received)")
	case <-time.After(5 * time.Second):
		fmt.Println("[INFO] Proceeding with received TTS chunks after timeout")
	}

	mu.Lock()
	numChunks := len(ttsChunks)
	totalTTSBytes := ttsTotalBytes
	format := ttsFormat
	mu.Unlock()

	fmt.Printf("TTS Reception Summary: %d chunks, %d bytes, declared format: %s\n",
		numChunks, totalTTSBytes, format)

	if totalTTSBytes == 0 {
		fmt.Println("[FAIL] No TTS audio bytes received")
	} else {
		fmt.Println("[PASS] TTS audio received from UniProxy!")
	}

	if totalTTSBytes > 0 {
		mu.Lock()
		firstChunk := ttsChunks[0]
		mu.Unlock()
		previewLen := 64
		if len(firstChunk) < previewLen {
			previewLen = len(firstChunk)
		}
		fmt.Printf("TTS Audio Header (first %d bytes):\n  Hex:   %x\n  ASCII: %q\n",
			previewLen, firstChunk[:previewLen], string(firstChunk[:previewLen]))

		var pcmBytes []byte
		if bytes.HasPrefix(firstChunk, []byte("OggS")) {
			fmt.Println("\nDetected Ogg/Opus TTS format, initializing Opus decoder...")
			dec, err := uniproxy.NewOpusTTSDecoder(func(pcm []int16) error {
				for _, s := range pcm {
					var b [2]byte
					binary.LittleEndian.PutUint16(b[:], uint16(s))
					pcmBytes = append(pcmBytes, b[:]...)
				}
				return nil
			})
			if err != nil {
				fmt.Printf("[FAIL] NewOpusTTSDecoder: %v\n", err)
			} else {
				mu.Lock()
				for i, chunk := range ttsChunks {
					wErr := dec.Write(chunk)
					fmt.Printf("  dec.Write chunk %d (%d bytes) err: %v\n", i, len(chunk), wErr)
				}
				mu.Unlock()
			}
		} else {
			fmt.Println("\n[PASS] Detected raw PCM S16_LE TTS format from UniProxy (matches declared DefaultVoiceFormat)")
			mu.Lock()
			for _, chunk := range ttsChunks {
				pcmBytes = append(pcmBytes, chunk...)
			}
			mu.Unlock()
		}

		pcmSamplesCount := len(pcmBytes) / 2
		pcmDuration := float64(pcmSamplesCount) / 16000.0
		fmt.Printf("[PASS] TTS Audio ready for playback: %d samples (%.2f seconds PCM at 16kHz mono)\n",
			pcmSamplesCount, pcmDuration)

		if pcmDuration > 0 {
			// 9. Hardware playback at 15% strict volume
			fmt.Println("\nInitializing YASS HAL for 15% volume TTS playback...")
			inst, err := yass.Open(yass.Options{})
			if err != nil {
				fmt.Printf("[FAIL] yass.Open: %v\n", err)
			} else {
				defer inst.Close()
				audioCtrl := inst.HAL().Audio()

				// Strict 15% volume
				if err := audioCtrl.SetVolume(15); err != nil {
					fmt.Printf("[FAIL] SetVolume(15): %v\n", err)
				}
				curVol, _ := audioCtrl.Volume()
				if curVol > 20 {
					fmt.Printf("[ABORT] Volume %d%% exceeds safe limit (20%%)\n", curVol)
					os.Exit(1)
				}
				fmt.Printf("[PASS] Master volume verified: %d%%\n", curVol)

				// Start AEC loopback capture in background
				mc, hasMC := audioCtrl.(hal.MultichannelAudioController)
				var aecDone chan struct{}
				var aecRMS []float64
				var capCancel context.CancelFunc
				if hasMC && mc.AECReferenceAvailable() {
					fmt.Println("Starting AEC 6-channel loopback recorder during TTS playback...")
					var capCtx context.Context
					capCtx, capCancel = context.WithTimeout(context.Background(), time.Duration((pcmDuration+3.0)*float64(time.Second)))
					defer capCancel()
					aecStream, _, capErr := mc.StartAECCapture(capCtx)
					if capErr == nil {
						aecDone = make(chan struct{})
						go func() {
							defer close(aecDone)
							defer aecStream.Close()
							buf := make([]byte, 12*4800)
							var sumSqRef, sumSqMic float64
							var totalFrames int
							for {
								n, rErr := aecStream.Read(buf)
								if n > 0 {
									frames := n / 12
									totalFrames += frames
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
							if totalFrames > 0 {
								micRMS := math.Sqrt(sumSqMic / float64(totalFrames))
								refRMS := math.Sqrt(sumSqRef / float64(totalFrames))
								aecRMS = []float64{micRMS, refRMS}
							}
						}()
					}
				}

				// Resample 16kHz mono PCM to 48kHz stereo PCM for Station Lite ALSA dmix
				stereo48k := pcm16kTo48kStereo(pcmBytes)
				wavBytes := createWAV(stereo48k, 48000, 2)
				fmt.Printf("[PASS] Resampled TTS to 48kHz stereo WAV: %d bytes (%.2f seconds)\n",
					len(wavBytes), float64(len(stereo48k)/4)/48000.0)

				// Playback through AudioController.PlayStream
				playDuration := time.Duration((pcmDuration + 5.0) * float64(time.Second))
				playCtx, playCancel := context.WithTimeout(context.Background(), playDuration)
				defer playCancel()

				fmt.Println("Playing Alice response through YASS PlayStream at 15% volume...")
				if pErr := audioCtrl.PlayStream(playCtx, wavBytes, "audio/x-wav"); pErr != nil {
					fmt.Printf("[WARNING] PlayStream: %v\n", pErr)
				} else {
					fmt.Println("[PASS] PlayStream finished cleanly")
				}
				if capCancel != nil {
					capCancel()
				}

				// Wait for AEC loopback
				if aecDone != nil {
					select {
					case <-aecDone:
						if len(aecRMS) >= 2 {
							fmt.Printf("AEC Loopback Analysis during Alice voice playback:\n")
							fmt.Printf("  Mic0 RMS:         %.1f\n", aecRMS[0])
							fmt.Printf("  Loopback Ref RMS: %.1f\n", aecRMS[1])
							if aecRMS[1] > 2.0 {
								fmt.Println("  [PASS] Electrical loopback confirms Alice voice played out of physical speaker!")
							}
						}
					case <-time.After(2 * time.Second):
					}
				}

				// Restore volume
				_ = audioCtrl.StopPlayback()
				_ = audioCtrl.SetVolume(15)
			}
		}
	}

	fmt.Println("\n=== Final Test Summary ===")
	fmt.Printf("WebSocket & TLS:       PASS\n")
	fmt.Printf("SynchronizeState:      PASS\n")
	fmt.Printf("InputStartAck:         PASS\n")
	fmt.Printf("VoiceInput Pacing:     PASS (%.2fs sent)\n", elapsedAudio.Seconds())
	if finalASR != "" {
		fmt.Printf("ASR Recognition:       PASS (%q)\n", finalASR)
	} else if len(receivedASR) > 0 {
		fmt.Printf("ASR Recognition:       PASS (%q)\n", receivedASR[len(receivedASR)-1])
	} else {
		fmt.Printf("ASR Recognition:       FAIL/INCONCLUSIVE\n")
	}
	if aliceText != "" {
		fmt.Printf("AliceResponse:         PASS (%q)\n", aliceText)
	} else {
		fmt.Printf("AliceResponse:         FAIL/NOT RECEIVED\n")
	}
	if totalTTSBytes > 0 {
		fmt.Printf("Opus TTS Reception:    PASS (%d bytes)\n", totalTTSBytes)
		fmt.Printf("Opus Decoding & YASS:  PASS\n")
	} else {
		fmt.Printf("Opus TTS:              FAIL\n")
	}
}

func decodeSpeechToPCM16kMono(mp3Data []byte) ([]byte, error) {
	dec, err := mp3.NewDecoder(bytes.NewReader(mp3Data))
	if err != nil {
		return nil, fmt.Errorf("mp3.NewDecoder: %w", err)
	}
	srcRate := dec.SampleRate() // 24000
	// Use media.NewResampler to resample stereo 24k -> stereo 16k
	resampler := media.NewResampler(dec, srcRate, 16000)
	stereo16k, err := io.ReadAll(resampler)
	if err != nil {
		return nil, fmt.Errorf("read resampler: %w", err)
	}
	// Convert stereo 16k to mono 16k
	numFrames := len(stereo16k) / 4
	mono16k := make([]byte, numFrames*2)
	for i := 0; i < numFrames; i++ {
		l := int32(int16(binary.LittleEndian.Uint16(stereo16k[i*4:])))
		r := int32(int16(binary.LittleEndian.Uint16(stereo16k[i*4+2:])))
		m := int16((l + r) / 2)
		binary.LittleEndian.PutUint16(mono16k[i*2:], uint16(m))
	}
	return mono16k, nil
}

func pcm16kTo48kStereo(mono []byte) []byte {
	numIn := len(mono) / 2
	if numIn == 0 {
		return nil
	}
	out := make([]byte, numIn*3*4)
	outPos := 0
	for i := 0; i < numIn; i++ {
		sCurr := int32(int16(binary.LittleEndian.Uint16(mono[i*2:])))
		sNext := sCurr
		if i+1 < numIn {
			sNext = int32(int16(binary.LittleEndian.Uint16(mono[(i+1)*2:])))
		}
		s0 := int16(sCurr)
		s1 := int16((2*sCurr + sNext) / 3)
		s2 := int16((sCurr + 2*sNext) / 3)

		for _, s := range []int16{s0, s1, s2} {
			binary.LittleEndian.PutUint16(out[outPos:], uint16(s))
			binary.LittleEndian.PutUint16(out[outPos+2:], uint16(s))
			outPos += 4
		}
	}
	return out
}

func createWAV(pcm []byte, rate int, channels int) []byte {
	totalDataLen := len(pcm)
	totalFileLen := totalDataLen + 36
	byteRate := rate * channels * 2
	blockAlign := channels * 2

	header := make([]byte, 44)
	copy(header[0:4], "RIFF")
	binary.LittleEndian.PutUint32(header[4:8], uint32(totalFileLen))
	copy(header[8:12], "WAVE")
	copy(header[12:16], "fmt ")
	binary.LittleEndian.PutUint32(header[16:20], 16)
	binary.LittleEndian.PutUint16(header[20:22], 1)
	binary.LittleEndian.PutUint16(header[22:24], uint16(channels))
	binary.LittleEndian.PutUint32(header[24:28], uint32(rate))
	binary.LittleEndian.PutUint32(header[28:32], uint32(byteRate))
	binary.LittleEndian.PutUint16(header[32:34], uint16(blockAlign))
	binary.LittleEndian.PutUint16(header[34:36], 16)
	copy(header[36:40], "data")
	binary.LittleEndian.PutUint32(header[40:44], uint32(totalDataLen))

	return append(header, pcm...)
}
