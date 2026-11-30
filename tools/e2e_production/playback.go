package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"openquasar/client/hardware"
	"openquasar/client/pkg/alice"
	"openquasar/client/pkg/identity"
	"openquasar/client/pkg/media"
	"openquasar/client/pkg/spotter"
	"openquasar/client/pkg/yandexmusic"
	"openquasar/compatibility/uniproxy"
	"github.com/OpenYAS/yass/pkg/audio"
	"github.com/OpenYAS/yass/pkg/hal"
)

const litePlaybackStatus = "/proc/asound/card0/pcm0p/sub0/status"

type playbackProbe struct {
	*hardware.StreamAdapter
	completed atomic.Int64
}

type countedReader struct {
	io.Reader
	bytes atomic.Int64
}

func (r *countedReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.bytes.Add(int64(n))
	return n, err
}

func (p *playbackProbe) PlayReaderStream(ctx context.Context, input io.Reader, format string) error {
	counter := &countedReader{Reader: input}
	var reader io.Reader = counter
	if closer, ok := input.(io.Closer); ok {
		reader = struct {
			io.Reader
			io.Closer
		}{counter, closer}
	}
	return p.observe(format, counter.bytes.Load, func() error {
		return p.StreamAdapter.PlayReaderStream(ctx, reader, format)
	})
}

func (p *playbackProbe) PlayAudioStream(ctx context.Context, data []byte, format string) error {
	return p.observe(format, func() int64 { return int64(len(data)) }, func() error {
		return p.StreamAdapter.PlayAudioStream(ctx, data, format)
	})
}

func (p *playbackProbe) observe(format string, bytesRead func() int64, play func() error) error {
	start := time.Now()
	stop := make(chan struct{})
	done := make(chan struct{})
	running := time.Duration(-1)
	lastStatus, pid, command := "", "", ""
	go func() {
		defer close(done)
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				data, _ := os.ReadFile(litePlaybackStatus)
				if strings.HasPrefix(string(data), "closed") || len(data) == 0 {
					continue
				}
				lastStatus = string(data)
				if running < 0 && strings.HasPrefix(lastStatus, "state: RUNNING") {
					running = time.Since(start)
				}
				for _, line := range strings.Split(lastStatus, "\n") {
					label, value, _ := strings.Cut(line, ":")
					if strings.TrimSpace(label) == "owner_pid" && pid == "" {
						pid = strings.TrimSpace(value)
						raw, _ := os.ReadFile(filepath.Join("/proc", pid, "cmdline"))
						if args := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00"); filepath.Base(args[0]) == "aplay" {
							command = strings.Join(args, " ")
						}
					}
				}
			}
		}
	}()
	err := play()
	close(stop)
	<-done
	var pcmDuration time.Duration
	if pcm, parseErr := audio.ParseFormat(format, audio.PCMFormat{SampleRate: 48000, Channels: 2}); parseErr == nil {
		pcmDuration = time.Duration(bytesRead()) * time.Second / time.Duration(pcm.SampleRate*pcm.Channels*2)
	}
	_, statErr := os.Stat(filepath.Join("/proc", pid))
	runningAfter := "not_observed"
	if err == nil && running >= 0 {
		p.completed.Add(1)
	}
	if running >= 0 {
		runningAfter = running.Round(time.Microsecond).String()
	}
	fmt.Printf("[PCM PROBE] format=%q input_bytes=%d input_duration=%s running_after=%s elapsed=%s pid=%q reaped=%t err=%v args=%q last_status=%q\n",
		format, bytesRead(), pcmDuration.Round(time.Millisecond), runningAfter,
		time.Since(start).Round(time.Millisecond), pid, os.IsNotExist(statErr), err, command, lastStatus)
	return err
}

func runPlaybackProof(c *alice.Coordinator, probe *playbackProbe, player *media.MediaPlayer, source *injectableSpotter, mixer hal.AudioController, musicToken string) {
	const nativePCM = "audio/x-pcm;rate=48000;channels=2"
	tone := make([]byte, 48000*4/4)
	for frame := 0; frame < len(tone)/4; frame++ {
		sample := uint16(int16(4000 * math.Sin(2*math.Pi*600*float64(frame)/48000)))
		binary.LittleEndian.PutUint16(tone[frame*4:], sample)
		binary.LittleEndian.PutUint16(tone[frame*4+2:], sample)
	}
	safeVolume := func() bool {
		volume, err := mixer.Volume()
		if volume > 15 || err != nil {
			fmt.Printf("[FAIL] volume probe level=%d err=%v\n", volume, err)
			return false
		}
		return true
	}
	for i := range 10 {
		if !safeVolume() {
			return
		}
		before := probe.completed.Load()
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		err := probe.PlayAudioStream(ctx, tone, nativePCM)
		cancel()
		fmt.Printf("[LOCAL %d/10] observed=%t err=%v\n", i+1, probe.completed.Load() > before, err)
	}
	queries := []string{
		"Сколько будет дважды два?", "Который час?", "Сколько будет десять плюс пять?",
		"Что такое тихий океан?", "Расскажи короткий анекдот", "Что такое облака?",
		"Сколько дней в високосном году?", "Расскажи что-нибудь интересное про луну",
		"Объясни, почему небо голубое", "Расскажи короткую сказку",
	}
	for i, query := range queries {
		if !safeVolume() {
			return
		}
		before := probe.completed.Load()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		reply, err := c.Ask(ctx, query)
		cancel()
		fmt.Printf("[TTS %d/10] observed=%t reply_chars=%d err=%v\n", i+1, probe.completed.Load() > before, len([]rune(reply)), err)
	}
	if !safeVolume() {
		return
	}
	ttsVoice := func(name string) {
		before := probe.completed.Load()
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		pcm, err := parseWAVTo16kMono(wavMath)
		if err != nil {
			fmt.Printf("[FAIL] embedded fixture: %v\n", err)
			return
		}
		c.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa", Timestamp: time.Now()})
		go func() {
			source.FeedAudio(ctx, pcm)
			source.FeedSilence(ctx, 48000)
		}()
		err = c.WaitVoiceTurn(ctx)
		state, _ := player.GetState()
		fmt.Printf("[VOICE %s] observed=%t asr=%q reply=%q state=%s err=%v\n",
			name, probe.completed.Load() > before, c.LastUserQuery(), c.LastReply(), state, err)
	}
	ttsVoice("idle")
	if musicToken != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		music := yandexmusic.NewClient(musicToken)
		resolve := func(ctx context.Context, track media.TrackMetadata) (string, error) {
			return music.ResolveTrackURL(ctx, track.URL)
		}
		err := player.PlayQueue(ctx, []media.TrackMetadata{
			{Title: "first", URL: "100000", Type: "track"},
			{Title: "second", URL: "100001", Type: "track"},
		}, resolve)
		cancel()
		if err != nil {
			fmt.Printf("[FAIL] direct Music stream resolution: %T\n", err)
			return
		}
		fmt.Printf("[MUSIC] initial_pcm_running=%t\n", waitForPCM(context.Background(), 4*time.Second))
		ttsVoice("music")
		fmt.Printf("[MUSIC] resumed_pcm_running=%t\n", waitForPCM(context.Background(), 4*time.Second))
		_ = player.Pause()
		ttsVoice("paused")
		if err := player.Next(); err == nil {
			for i := 0; i < 40; i++ {
				state, track := player.GetState()
				if state == media.StatePlaying && track.Title == "second" &&
					waitForPCM(context.Background(), 150*time.Millisecond) {
					fmt.Println("[MUSIC NEXT] second track entered RUNNING")
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
		} else {
			fmt.Printf("[MUSIC NEXT] err=%v\n", err)
		}
		_ = player.Stop()
	}
	if safeVolume() {
		checkVoiceCancellation(c)
		checkAcousticOutput(probe, mixer, tone, nativePCM)
	}
}

func waitForPCM(ctx context.Context, limit time.Duration) bool {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
			status, _ := os.ReadFile(litePlaybackStatus)
			if strings.HasPrefix(string(status), "state: RUNNING") {
				return true
			}
		}
	}
}

func checkVoiceCancellation(c *alice.Coordinator) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	done := make(chan error, 1)
	go func() {
		_, err := c.Ask(ctx, "Расскажи подробно, зачем нужны деревья")
		done <- err
	}()
	started := waitForPCM(ctx, 8*time.Second)
	if started {
		c.SetMicMuted(true)
		time.Sleep(150 * time.Millisecond)
	}
	pcmDuringMute, _ := os.ReadFile(litePlaybackStatus)
	cancel()
	err := <-done
	c.SetMicMuted(false)
	var closed bool
	for range 40 {
		pcmAfter, _ := os.ReadFile(litePlaybackStatus)
		closed = strings.HasPrefix(string(pcmAfter), "closed")
		if closed {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	fmt.Printf("[CANCEL] started=%t mic_muted_pcm_running=%t canceled=%t pcm_closed=%t err=%v\n",
		started, strings.HasPrefix(string(pcmDuringMute), "state: RUNNING"),
		errors.Is(err, context.Canceled), closed, err)
}

func checkAcousticOutput(probe *playbackProbe, mixer hal.AudioController, tone []byte, format string) {
	multi, ok := mixer.(hal.MultichannelAudioController)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	stream, info, err := multi.StartAECCapture(ctx)
	if err != nil {
		fmt.Printf("[ACOUSTIC] capture unavailable: %v\n", err)
		return
	}
	defer stream.Close()
	if info.SampleRate != 48000 || info.Channels != 6 {
		fmt.Printf("[ACOUSTIC] unexpected capture format: %+v\n", info)
		return
	}

	block := make([]byte, 4800*6*2)
	measure := func() (float64, float64, error) {
		if _, err := io.ReadFull(stream, block); err != nil {
			return 0, 0, err
		}
		var re, im [2]float64
		for i := range 4800 {
			phase := 2 * math.Pi * float64(i) / 80 // 600 Hz at 48 kHz
			for j, channel := range [2]int{0, 4} {
				sample := float64(int16(binary.LittleEndian.Uint16(block[i*12+channel*2:])))
				re[j] += sample * math.Cos(phase)
				im[j] += sample * math.Sin(phase)
			}
		}
		return math.Hypot(re[0], im[0]) / 2400, math.Hypot(re[1], im[1]) / 2400, nil
	}
	baselineMic, baselineRef, err := measure()
	if err != nil {
		fmt.Printf("[ACOUSTIC] baseline: %v\n", err)
		return
	}
	play := make(chan error, 1)
	go func() { play <- probe.PlayAudioStream(ctx, tone, format) }()
	var maxMic, maxRef float64
	for range 7 {
		mic, ref, err := measure()
		if err != nil {
			break
		}
		maxMic, maxRef = max(maxMic, mic), max(maxRef, ref)
	}
	fmt.Printf("[ACOUSTIC] 600Hz amplitude mic_baseline=%.2f mic_peak=%.2f ref_baseline=%.2f ref_peak=%.2f playback_err=%v\n",
		baselineMic, maxMic, baselineRef, maxRef, <-play)
}

func compareVoiceIdentity(id *identity.DeviceIdentity, token, alias string) {
	fmt.Printf("[IDENTITY] original_id_present=%t differs_from_wire_alias=%t uid_present=%t separate_music_token=%t\n",
		id.DeviceID != "", id.DeviceID != alias, id.UID != "", id.MusicToken != "" && id.MusicToken != token)
	for _, variant := range []struct{ label, deviceID string }{{"wire", alias}, {"station", id.DeviceID}} {
		if variant.deviceID == "" {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
		client := uniproxy.NewClient(uniproxy.Config{
			URL: uniproxy.DefaultUniProxyURL, Token: token, UID: id.UID,
			DeviceID: variant.deviceID, Platform: id.Platform, Model: id.Model, Firmware: id.Version,
			Logger: log.New(io.Discard, "", 0),
		})
		var directives atomic.Int64
		client.SetOnDirective(func(d uniproxy.Directive) {
			if d.Name == "music_play" || d.Header.Name == "music_play" || d.Header.Namespace == "AudioPlayer" {
				directives.Add(1)
			}
		})
		client.Start(ctx)
		for i := 0; i < 50 && !client.IsConnected() && ctx.Err() == nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
		result, err := client.SendTextInputWithState(ctx, "Включи музыку", 1, false)
		if err != nil || result == nil {
			fmt.Printf("[IDENTITY %s] request_failed=true err_type=%T\n", variant.label, err)
		} else {
			text := strings.ToLower(result.Text)
			fmt.Printf("[IDENTITY %s] login_required=%t music_directives=%d\n", variant.label,
				strings.Contains(text, "войдите") || strings.Contains(text, "не авторизованы"), directives.Load())
		}
		_ = client.Close()
		cancel()
	}
}
