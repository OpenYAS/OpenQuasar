package alice

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"openquasar/client/pkg/aigateway"
	"openquasar/client/pkg/alarms"
	"openquasar/client/pkg/asr"
	"openquasar/client/pkg/media"
	"openquasar/client/pkg/skills"
	"openquasar/client/pkg/spotter"
	"openquasar/pkg/audiowav"
)

type measuredASR struct {
	StreamingASRProvider
	elapsed        time.Duration
	ttfp           time.Duration
	postSpeechWait time.Duration
	partialCount   int
	streamUsed     bool
	text           string
	err            error
}

type eofTrackingReader struct {
	r     io.Reader
	mu    sync.Mutex
	eofAt time.Time
}

func (e *eofTrackingReader) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err == io.EOF {
		e.mu.Lock()
		if e.eofAt.IsZero() {
			e.eofAt = time.Now()
		}
		e.mu.Unlock()
	}
	return n, err
}

func (e *eofTrackingReader) eofTime() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.eofAt
}

func (m *measuredASR) Recognize(ctx context.Context, pcm []byte) (string, error) {
	start := time.Now()
	m.streamUsed = false
	m.text, m.err = m.StreamingASRProvider.Recognize(ctx, pcm)
	m.elapsed = time.Since(start)
	m.postSpeechWait = m.elapsed
	return m.text, m.err
}

func (m *measuredASR) RecognizeStream(ctx context.Context, pcm io.Reader, onPartial func(string)) (string, error) {
	start := time.Now()
	m.streamUsed = true
	tracker := &eofTrackingReader{r: pcm}
	var mu sync.Mutex
	var firstPartial time.Time
	var partials int
	text, err := m.StreamingASRProvider.RecognizeStream(ctx, tracker, func(p string) {
		mu.Lock()
		if firstPartial.IsZero() {
			firstPartial = time.Now()
		}
		partials++
		mu.Unlock()
		if onPartial != nil {
			onPartial(p)
		}
	})
	doneAt := time.Now()
	mu.Lock()
	m.partialCount = partials
	if !firstPartial.IsZero() {
		m.ttfp = firstPartial.Sub(start)
	}
	mu.Unlock()
	if eofAt := tracker.eofTime(); !eofAt.IsZero() {
		m.postSpeechWait = max(doneAt.Sub(eofAt), 0)
	}
	m.elapsed = doneAt.Sub(start)
	m.text, m.err = text, err
	return text, err
}

type measuredTTS struct {
	*aigateway.Client
	elapsed time.Duration
	text    string
	wav     []byte
	err     error
}

func (m *measuredTTS) Synthesize(ctx context.Context, profile, text string) ([]byte, audiowav.Format, error) {
	start := time.Now()
	wav, format, err := m.Client.Synthesize(ctx, profile, text)
	m.elapsed, m.text, m.wav, m.err = time.Since(start), text, wav, err
	return wav, format, err
}

// Run via tools/local_voice/Invoke-LocalVoice.ps1 with real local backends.
// The capture source and speaker are fixtures, while ASR/TTS use the server.
func TestLocalVoiceWithWhisperAndPiper(t *testing.T) {
	baseURL := os.Getenv("OQ_LOCAL_VOICE_URL")
	if baseURL == "" {
		t.Skip("run the local voice runtime script")
	}
	devID, token := "voice-lab", os.Getenv("OQ_LOCAL_VOICE_TOKEN")
	inputs, outputs := os.Getenv("OQ_LOCAL_VOICE_INPUTS"), os.Getenv("OQ_LOCAL_VOICE_OUTPUTS")
	if token == "" || inputs == "" || outputs == "" {
		t.Fatal("voice lab requires its isolated token and input/output directories")
	}
	client, err := aigateway.New(aigateway.Config{BaseURL: baseURL, DeviceID: devID, Token: token, Timeout: 20 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	asrProbe := &measuredASR{StreamingASRProvider: asr.NewServerProvider(asr.Config{
		URL: baseURL + "/api/v1/asr/recognize", DeviceID: devID, Token: token, Profile: "local_ru",
	})}
	ttsProbe := &measuredTTS{Client: client}
	stream := newFakeVoiceStream()
	close(stream.releaseEarcon)
	var playback []byte
	stream.playReaderStreamFunc = func(_ context.Context, r io.Reader, _ string) error {
		var err error
		playback, err = io.ReadAll(r)
		return err
	}
	audio := &testAudio{vol: 50}
	lg := discardLoggerForTest()
	timers := alarms.NewTimerManager(audio, stream, nil, lg)
	defer timers.Close()
	c := NewCoordinator(nil, audio, stream, nil, lg)
	defer c.Close()
	c.SetTimerManager(timers)
	skillsPlugin := skills.NewPlugin(filepath.Join(t.TempDir(), "skills.json"))
	c.SetSkillHandler(skillsPlugin)
	c.ConfigureAssistant(ttsProbe, nil, nil)
	c.SetASRProvider("openquasar-server")
	c.SetASRClient(asrProbe)
	c.SetTTSProvider("openquasar-server")
	c.SetAssistantPolicy(AssistantPolicy{Mode: LocalCommands, Profile: "local_ru", Speak: true})

	for _, tc := range []struct{ name, expected string }{
		{"clock", "Сейчас "},
		{"timer", "Таймер"},
		{"shopping", "молок"},
		{"calc", "Получится 4"},
		{"repeat", "Получится 4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(inputs, tc.name+".wav"))
			if err != nil {
				t.Fatal(err)
			}
			format, pcm, err := audiowav.PCM16(raw)
			if err != nil || format.Channels != 1 {
				t.Fatalf("expected mono PCM16 WAV, got %v: %v", format, err)
			}
			if format.SampleRate != 16000 {
				pcm, err = io.ReadAll(media.NewChannelResampler(bytes.NewReader(pcm), format.SampleRate, 16000, 1))
				if err != nil {
					t.Fatal(err)
				}
			}
			if len(pcm) == 0 || len(pcm) > localUtteranceMaxBytes {
				t.Fatalf("expected 0 < PCM <= %d bytes, got %d", localUtteranceMaxBytes, len(pcm))
			}
			asrProbe.text, asrProbe.err = "", nil
			asrProbe.elapsed, asrProbe.ttfp, asrProbe.postSpeechWait, asrProbe.partialCount = 0, 0, 0, 0
			ttsProbe.wav, ttsProbe.text, ttsProbe.err = nil, "", nil
			ttsProbe.elapsed = 0
			playback = nil
			sp := newFakeSpotter()
			c.SetSpotter(sp)
			c.OnWakeWord(spotter.WakeWordEvent{Keyword: "local-voice-lab"})
			sp.mu.Lock()
			ch := sp.ch
			sp.mu.Unlock()
			if ch == nil {
				t.Fatal("no PCM subscription")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
			defer cancel()
			for len(pcm) > 0 {
				n := min(320, len(pcm))
				select {
				case ch <- pcm[:n]:
					pcm = pcm[n:]
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			sp.closeStream()
			if err := c.WaitVoiceTurn(ctx); err != nil {
				t.Fatal(err)
			}
			t.Logf("stream=%v partials=%d TTFP=%s postEOF=%s ASR=%s transcript=%q TTS=%s reply=%q WAV=%d bytes",
				asrProbe.streamUsed, asrProbe.partialCount,
				asrProbe.ttfp.Round(time.Millisecond), asrProbe.postSpeechWait.Round(time.Millisecond),
				asrProbe.elapsed.Round(time.Millisecond), asrProbe.text,
				ttsProbe.elapsed.Round(time.Millisecond), ttsProbe.text, len(ttsProbe.wav))
			if !asrProbe.streamUsed {
				t.Fatal("expected local voice runtime test to exercise RecognizeStream")
			}
			if asrProbe.err != nil || ttsProbe.err != nil || !strings.Contains(ttsProbe.text, tc.expected) {
				t.Fatalf("expected spoken reply containing %q, ASR error=%v, TTS error=%v", tc.expected, asrProbe.err, ttsProbe.err)
			}
			_, rendered, err := audiowav.PCM16(ttsProbe.wav)
			if err != nil || len(rendered) == 0 || !bytes.Equal(rendered, playback) {
				t.Fatalf("playback did not receive the synthesized PCM: %v", err)
			}
			if err := os.WriteFile(filepath.Join(outputs, tc.name+".wav"), ttsProbe.wav, 0o600); err != nil {
				t.Fatal(err)
			}
			switch tc.name {
			case "timer":
				active := timers.ActiveTimers()
				if len(active) != 1 || active[0].DurationSec != 10 {
					t.Fatalf("expected one 10s timer, got %+v", active)
				}
				timers.CancelAllTimers()
			case "shopping":
				items := skillsPlugin.Store().ListShopping()
				if len(items) != 1 || !strings.HasPrefix(strings.ToLower(items[0].Text), "молок") {
					t.Fatalf("expected milk in shopping list, got %+v", items)
				}
			}
		})
	}
}

type benchRuntimeAudio struct {
	*testAudio
	muteMu    sync.Mutex
	muted     bool
	stopCalls int
}

func (a *benchRuntimeAudio) IsMuted() (bool, error) {
	a.muteMu.Lock()
	defer a.muteMu.Unlock()
	return a.muted, nil
}

func (a *benchRuntimeAudio) SetMuted(m bool) error {
	a.muteMu.Lock()
	defer a.muteMu.Unlock()
	a.muted = m
	return nil
}

func (a *benchRuntimeAudio) Stop() error {
	a.muteMu.Lock()
	defer a.muteMu.Unlock()
	a.stopCalls++
	return nil
}

func (a *benchRuntimeAudio) StopCalls() int {
	a.muteMu.Lock()
	defer a.muteMu.Unlock()
	return a.stopCalls
}

// Run extended streaming / command comparison matrix from a JSONL manifest via OQ_LOCAL_VOICE_MANIFEST.
func TestLocalVoiceBenchmarkManifest(t *testing.T) {
	manifestPath := os.Getenv("OQ_LOCAL_VOICE_MANIFEST")
	baseURL := os.Getenv("OQ_LOCAL_VOICE_URL")
	token := os.Getenv("OQ_LOCAL_VOICE_TOKEN")
	reportOut := os.Getenv("OQ_LOCAL_VOICE_REPORT")
	if manifestPath == "" || baseURL == "" || token == "" {
		t.Skip("set OQ_LOCAL_VOICE_MANIFEST, OQ_LOCAL_VOICE_URL, and OQ_LOCAL_VOICE_TOKEN")
	}
	paced := os.Getenv("OQ_LOCAL_VOICE_PACED") == "1"

	rawManifest, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	type sampleRow struct {
		Path          string `json:"path"`
		Text          string `json:"text"`
		Group         string `json:"group"`
		ExpectReply   string `json:"expect_reply"`
		ExpectTimer   int    `json:"expect_timer_sec"`
		ExpectVol     int    `json:"expect_volume"`
		ExpectItem    string `json:"expect_item"`
		ExpectMuted   *bool  `json:"expect_muted"`
		ExpectStop    bool   `json:"expect_stop"`
		ExpectMediaOp string `json:"expect_media_op"`
	}
	var rows []sampleRow
	for _, line := range strings.Split(string(rawManifest), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var r sampleRow
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, r)
	}

	const devID = "voice-lab"
	client, err := aigateway.New(aigateway.Config{BaseURL: baseURL, DeviceID: devID, Token: token, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	asrProbe := &measuredASR{StreamingASRProvider: asr.NewServerProvider(asr.Config{
		URL: baseURL + "/api/v1/asr/recognize", DeviceID: devID, Token: token, Profile: "local_ru",
	})}
	ttsProbe := &measuredTTS{Client: client}

	type benchResult struct {
		Path           string            `json:"path"`
		Group          string            `json:"group"`
		Reference      string            `json:"reference"`
		Heard          string            `json:"heard"`
		Reply          string            `json:"reply"`
		AudioMs        int64             `json:"audio_ms"`
		StreamUsed     bool              `json:"stream_used"`
		Partials       int               `json:"partials"`
		TTFPms         int64             `json:"ttfp_ms"`
		PostEOFMs      int64             `json:"post_eof_ms"`
		ASRTurnMs      int64             `json:"asr_turn_ms"`
		CommandExecMs  int64             `json:"command_exec_ms"`
		TTSMs          int64             `json:"tts_ms"`
		TTSBytes       int               `json:"tts_bytes"`
		CommandMatched bool              `json:"command_matched"`
		SlotMatched    bool              `json:"slot_matched"`
		VoiceTurn      *VoiceTurnMetrics `json:"voice_turn,omitempty"`
		Error          string            `json:"error,omitempty"`
	}
	var results []benchResult
	manifestDir := filepath.Dir(manifestPath)

	for _, row := range rows {
		raw, err := os.ReadFile(filepath.Join(manifestDir, row.Path))
		if err != nil {
			t.Fatal(err)
		}
		format, pcm, err := audiowav.PCM16(raw)
		if err != nil || format.Channels != 1 {
			t.Fatalf("%s: invalid mono PCM16 WAV: %v %v", row.Path, format, err)
		}
		if format.SampleRate != 16000 {
			pcm, err = io.ReadAll(media.NewChannelResampler(bytes.NewReader(pcm), format.SampleRate, 16000, 1))
			if err != nil {
				t.Fatal(err)
			}
		}
		if len(pcm) > localUtteranceMaxBytes {
			pcm = pcm[:localUtteranceMaxBytes-(localUtteranceMaxBytes%2)]
		}
		audioMs := int64(len(pcm)) * 1000 / 32000

		stream := newFakeVoiceStream()
		close(stream.releaseEarcon)
		audio := &benchRuntimeAudio{testAudio: &testAudio{vol: 50}}
		lg := discardLoggerForTest()
		timers := alarms.NewTimerManager(audio, stream, nil, lg)
		c := NewCoordinator(nil, audio, stream, nil, lg)
		c.SetTimerManager(timers)
		skillsPlugin := skills.NewPlugin(filepath.Join(t.TempDir(), "skills.json"))
		c.SetSkillHandler(skillsPlugin)
		c.ConfigureAssistant(ttsProbe, nil, nil)
		c.SetASRProvider("openquasar-server")
		c.SetASRClient(asrProbe)
		c.SetTTSProvider("openquasar-server")
		c.SetAssistantPolicy(AssistantPolicy{Mode: LocalCommands, Profile: "local_ru", Speak: true})

		asrProbe.text, asrProbe.err = "", nil
		asrProbe.elapsed, asrProbe.ttfp, asrProbe.postSpeechWait, asrProbe.partialCount = 0, 0, 0, 0
		ttsProbe.wav, ttsProbe.text, ttsProbe.err = nil, "", nil
		ttsProbe.elapsed = 0

		sp := newFakeSpotter()
		c.SetSpotter(sp)
		c.OnWakeWord(spotter.WakeWordEvent{Keyword: "local-voice-lab"})
		sp.mu.Lock()
		ch := sp.ch
		sp.mu.Unlock()

		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		chunkBytes := 640
		for len(pcm) > 0 {
			n := min(chunkBytes, len(pcm))
			select {
			case ch <- pcm[:n]:
				pcm = pcm[n:]
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if paced && len(pcm) > 0 {
				time.Sleep(20 * time.Millisecond)
			}
		}
		eofWall := time.Now()
		sp.closeStream()
		waitErr := c.WaitVoiceTurn(ctx)
		turnDoneWall := time.Now()
		cancel()

		res := benchResult{
			Path:       row.Path,
			Group:      row.Group,
			Reference:  row.Text,
			Heard:      asrProbe.text,
			Reply:      ttsProbe.text,
			AudioMs:    audioMs,
			StreamUsed: asrProbe.streamUsed,
			Partials:   asrProbe.partialCount,
			TTFPms:     asrProbe.ttfp.Milliseconds(),
			PostEOFMs:  asrProbe.postSpeechWait.Milliseconds(),
			ASRTurnMs:  asrProbe.elapsed.Milliseconds(),
			TTSMs:      ttsProbe.elapsed.Milliseconds(),
			TTSBytes:   len(ttsProbe.wav),
		}
		if res.PostEOFMs > 0 {
			totalSinceEOF := turnDoneWall.Sub(eofWall).Milliseconds()
			if totalSinceEOF >= res.PostEOFMs+res.TTSMs {
				res.CommandExecMs = totalSinceEOF - res.PostEOFMs - res.TTSMs
			}
		}
		if waitErr != nil {
			res.Error = waitErr.Error()
		} else if asrProbe.err != nil {
			res.Error = asrProbe.err.Error()
		}
		if row.ExpectReply != "" && strings.Contains(strings.ToLower(ttsProbe.text), strings.ToLower(row.ExpectReply)) {
			res.CommandMatched = true
		}
		if row.ExpectStop && audio.StopCalls() > 0 {
			res.CommandMatched = true
			if res.Reply == "" {
				res.Reply = "Остановлено"
			}
		}
		slotOK := res.CommandMatched
		if row.ExpectTimer > 0 {
			active := timers.ActiveTimers()
			slotOK = slotOK && len(active) == 1 && active[0].DurationSec == row.ExpectTimer
		}
		if row.ExpectVol > 0 {
			vol, verr := audio.Volume()
			slotOK = slotOK && verr == nil && vol == row.ExpectVol
		}
		if row.ExpectItem != "" {
			items := skillsPlugin.Store().ListShopping()
			slotOK = false
			for _, it := range items {
				if strings.Contains(strings.ToLower(it.Text), strings.ToLower(row.ExpectItem)) {
					slotOK = res.CommandMatched
					break
				}
			}
		}
		if row.ExpectMuted != nil {
			muted, merr := audio.IsMuted()
			slotOK = slotOK && merr == nil && muted == *row.ExpectMuted
		}
		res.SlotMatched = slotOK

		if tm, ok := c.LastVoiceTurn(); ok {
			res.VoiceTurn = &tm
		}
		t.Logf("%s [%s]: heard=%q cmd=%v slot=%v ttfp=%dms postEOF=%dms asr=%dms cmdExec=%dms tts=%dms partials=%d",
			row.Path, row.Group, res.Heard, res.CommandMatched, res.SlotMatched, res.TTFPms, res.PostEOFMs, res.ASRTurnMs, res.CommandExecMs, res.TTSMs, res.Partials)
		results = append(results, res)

		timers.CancelAllTimers()
		timers.Close()
		c.Close()
	}

	if reportOut != "" {
		encoded, _ := json.MarshalIndent(results, "", "  ")
		if err := os.WriteFile(reportOut, encoded, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

type telemetryMockASR struct {
	postEOFDelay time.Duration
	transcript   string
}

func (m *telemetryMockASR) Name() string { return "vosk-test" }

func (m *telemetryMockASR) Recognize(_ context.Context, _ []byte) (string, error) {
	if m.postEOFDelay > 0 {
		time.Sleep(m.postEOFDelay)
	}
	return m.transcript, nil
}

func (m *telemetryMockASR) RecognizeStream(ctx context.Context, pcm io.Reader, onPartial func(string)) (string, error) {
	if _, err := io.ReadAll(pcm); err != nil {
		return "", err
	}
	if onPartial != nil {
		onPartial("сколько")
	}
	if m.postEOFDelay > 0 {
		select {
		case <-time.After(m.postEOFDelay):
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return m.transcript, nil
}

type telemetryMockSpeechGateway struct {
	synthDelay time.Duration
}

func (m *telemetryMockSpeechGateway) CheckAvailable(_ context.Context) (aigateway.Capabilities, error) {
	var caps aigateway.Capabilities
	caps.AI.Enabled = true
	caps.TTS.ServerConfigured = true
	return caps, nil
}

func (m *telemetryMockSpeechGateway) Profile(_ context.Context, id string) (aigateway.Profile, error) {
	if id == "" {
		id = "local_ru"
	}
	return aigateway.Profile{ID: id, Name: "Local", Streaming: true, IsDefault: true}, nil
}

func (m *telemetryMockSpeechGateway) Chat(_ context.Context, _ aigateway.Request) (aigateway.Completion, error) {
	return aigateway.Completion{Content: "Сейчас тест"}, nil
}

func (m *telemetryMockSpeechGateway) Stream(_ context.Context, _ aigateway.Request, onDelta func(string) error) (aigateway.Done, error) {
	if onDelta != nil {
		_ = onDelta("Сейчас тест")
	}
	return aigateway.Done{}, nil
}

func (m *telemetryMockSpeechGateway) CheckTTS(_ context.Context) error { return nil }

func (m *telemetryMockSpeechGateway) Synthesize(ctx context.Context, _, _ string) ([]byte, audiowav.Format, error) {
	if m.synthDelay > 0 {
		select {
		case <-time.After(m.synthDelay):
		case <-ctx.Done():
			return nil, audiowav.Format{}, ctx.Err()
		}
	}
	pcm := make([]byte, 640)
	return buildTestWAV(16000, 1, pcm), audiowav.Format{SampleRate: 16000, Channels: 1}, nil
}

func buildTestWAV(rate, channels int, pcm []byte) []byte {
	out := make([]byte, 44+len(pcm))
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], uint32(36+len(pcm)))
	copy(out[8:12], "WAVE")
	copy(out[12:16], "fmt ")
	binary.LittleEndian.PutUint32(out[16:20], 16)
	binary.LittleEndian.PutUint16(out[20:22], 1)
	binary.LittleEndian.PutUint16(out[22:24], uint16(channels))
	binary.LittleEndian.PutUint32(out[24:28], uint32(rate))
	binary.LittleEndian.PutUint32(out[28:32], uint32(rate*channels*2))
	binary.LittleEndian.PutUint16(out[32:34], uint16(channels*2))
	binary.LittleEndian.PutUint16(out[34:36], 16)
	copy(out[36:40], "data")
	binary.LittleEndian.PutUint32(out[40:44], uint32(len(pcm)))
	copy(out[44:], pcm)
	return out
}

func TestVoiceTurnTelemetry_AllStagesSeparated(t *testing.T) {
	withPipelineTiming(t, 4*time.Second, 3, 3)

	sp := newFakeSpotter()
	stream := newFakeVoiceStream()
	close(stream.releaseEarcon)
	var playback []byte
	stream.playReaderStreamFunc = func(ctx context.Context, r io.Reader, _ string) error {
		select {
		case <-time.After(20 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
		var err error
		playback, err = io.ReadAll(r)
		return err
	}

	audio := &testAudio{vol: 50}
	c := NewCoordinator(nil, audio, stream, nil, discardLoggerForTest())
	defer func() { _ = c.Close() }()

	if _, ok := c.LastVoiceTurn(); ok {
		t.Fatal("expected no recorded turn telemetry before first wakeword")
	}

	c.SetSpotter(sp)
	c.ConfigureAssistant(&telemetryMockSpeechGateway{synthDelay: 25 * time.Millisecond}, nil, nil)
	c.SetASRProvider("openquasar-server")
	c.SetASRClient(&telemetryMockASR{postEOFDelay: 30 * time.Millisecond, transcript: "сколько времени"})
	c.SetTTSProvider("openquasar-server")
	c.SetAssistantPolicy(AssistantPolicy{Mode: LocalCommands, Profile: "local_ru", Speak: true})

	c.OnWakeWord(spotter.WakeWordEvent{Keyword: "алиса"})
	<-sp.subscribed

	loud := make([]byte, 320)
	for i := 0; i < len(loud); i += 2 {
		binary.LittleEndian.PutUint16(loud[i:], uint16(12000))
	}
	for i := 0; i < 4; i++ {
		if i > 0 {
			time.Sleep(60 * time.Millisecond)
		}
		sp.send(loud)
	}
	silent := make([]byte, 320)
	for i := 0; i < 3; i++ {
		time.Sleep(8 * time.Millisecond)
		sp.send(silent)
	}

	waitVoiceComplete(t, c, sp)
	if len(playback) != 640 {
		t.Fatalf("expected 640 PCM playback bytes, got %d", len(playback))
	}

	m, ok := c.LastVoiceTurn()
	if !ok {
		t.Fatal("expected LastVoiceTurn metrics after completed voice turn")
	}
	if m.Outcome != "ok" || m.VADReason != "silence" || m.Mode != string(LocalCommands) {
		t.Fatalf("unexpected telemetry header: %+v", m)
	}
	if m.ASRProvider != "openquasar-server" || m.TTSProvider != "openquasar-server" {
		t.Fatalf("unexpected providers in telemetry: %+v", m)
	}
	if m.SpeechBytes < 4*len(loud) {
		t.Fatalf("expected SpeechBytes >= %d, got %d", 4*len(loud), m.SpeechBytes)
	}
	for name, ptr := range map[string]*float64{
		"speech_duration_ms":      m.SpeechDurationMs,
		"vad_tail_ms":             m.VADTailMs,
		"asr_wait_ms":             m.ASRWaitMs,
		"intent_ms":               m.IntentMs,
		"tts_ms":                  m.TTSMs,
		"playback_delay_ms":       m.PlaybackDelayMs,
		"post_speech_total_ms":    m.PostSpeechTotalMs,
		"wakeword_to_playback_ms": m.WakewordToPlaybackMs,
	} {
		if ptr == nil {
			t.Fatalf("expected non-nil %s in %+v", name, m)
		}
	}
	if *m.SpeechDurationMs < 130 {
		t.Fatalf("expected SpeechDurationMs >= 130ms, got %.2f", *m.SpeechDurationMs)
	}
	if *m.VADTailMs < 10 {
		t.Fatalf("expected VADTailMs >= 10ms, got %.2f", *m.VADTailMs)
	}
	if *m.ASRWaitMs < 20 {
		t.Fatalf("expected ASRWaitMs >= 20ms, got %.2f", *m.ASRWaitMs)
	}
	if *m.TTSMs < 15 {
		t.Fatalf("expected TTSMs >= 15ms, got %.2f", *m.TTSMs)
	}
	if *m.PlaybackDelayMs < 10 {
		t.Fatalf("expected PlaybackDelayMs >= 10ms, got %.2f", *m.PlaybackDelayMs)
	}
	stageSum := *m.VADTailMs + *m.ASRWaitMs + *m.IntentMs + *m.TTSMs + *m.PlaybackDelayMs
	if math.Abs(*m.PostSpeechTotalMs-stageSum) > 2.0 {
		t.Fatalf("PostSpeechTotalMs %.2fms must equal sum of post-speech stages %.2fms", *m.PostSpeechTotalMs, stageSum)
	}
	if *m.PostSpeechTotalMs >= *m.SpeechDurationMs {
		t.Fatalf("PostSpeechTotalMs %.2fms must exclude SpeechDurationMs %.2fms", *m.PostSpeechTotalMs, *m.SpeechDurationMs)
	}
	if *m.WakewordToPlaybackMs < *m.SpeechDurationMs+*m.PostSpeechTotalMs-2.0 {
		t.Fatalf("WakewordToPlaybackMs %.2fms < speech %.2f + post-speech %.2f", *m.WakewordToPlaybackMs, *m.SpeechDurationMs, *m.PostSpeechTotalMs)
	}

	rawJSON, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	s := strings.ToLower(string(rawJSON))
	for _, forbidden := range []string{"сколько", "времени", "сейчас", "алиса"} {
		if strings.Contains(s, forbidden) {
			t.Fatalf("voice turn telemetry leaked text %q: %s", forbidden, rawJSON)
		}
	}
}
