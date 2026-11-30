package alice

import (
	"context"
	"io"
	"sync"
	"time"
)

// VoiceTurnMetrics captures sanitized per-stage timing for the latest completed
// voice interaction. SpeechDurationMs measures active speaking time; all post-
// speech latency fields measure intervals after last_speech_frame and exclude
// speech duration. Raw user transcripts and assistant replies are never stored.
type VoiceTurnMetrics struct {
	RecordedAt           string   `json:"recorded_at"`
	Outcome              string   `json:"outcome"`
	VADReason            string   `json:"vad_reason,omitempty"`
	Mode                 string   `json:"mode,omitempty"`
	ASRProvider          string   `json:"asr_provider,omitempty"`
	TTSProvider          string   `json:"tts_provider,omitempty"`
	SpeechBytes          int      `json:"speech_bytes"`
	SpeechDurationMs     *float64 `json:"speech_duration_ms,omitempty"`
	VADTailMs            *float64 `json:"vad_tail_ms,omitempty"`
	ASRWaitMs            *float64 `json:"asr_wait_ms,omitempty"`
	IntentMs             *float64 `json:"intent_ms,omitempty"`
	TTSMs                *float64 `json:"tts_ms,omitempty"`
	PlaybackDelayMs      *float64 `json:"playback_delay_ms,omitempty"`
	PostSpeechTotalMs    *float64 `json:"post_speech_total_ms,omitempty"`
	WakewordToPlaybackMs *float64 `json:"wakeword_to_playback_ms,omitempty"`
}

type voiceTraceCtxKey struct{}

type voiceTurnTrace struct {
	mu sync.Mutex

	mode        string
	asrProvider string
	ttsProvider string
	vadReason   string
	speechBytes int

	wakewordDetected time.Time
	speechStarted    time.Time
	lastSpeechFrame  time.Time
	vadEndpoint      time.Time
	asrFinal         time.Time
	intentCompleted  time.Time
	ttsReady         time.Time
	playbackStarted  time.Time
}

func newVoiceTurnTrace(wakewordAt time.Time, mode, asrProvider, ttsProvider string) *voiceTurnTrace {
	if wakewordAt.IsZero() {
		wakewordAt = time.Now()
	}
	return &voiceTurnTrace{
		mode:             mode,
		asrProvider:      asrProvider,
		ttsProvider:      ttsProvider,
		wakewordDetected: wakewordAt,
	}
}

func withVoiceTurnTrace(ctx context.Context, tr *voiceTurnTrace) context.Context {
	if tr == nil {
		return ctx
	}
	return context.WithValue(ctx, voiceTraceCtxKey{}, tr)
}

func voiceTurnTraceFromContext(ctx context.Context) *voiceTurnTrace {
	if ctx == nil {
		return nil
	}
	tr, _ := ctx.Value(voiceTraceCtxKey{}).(*voiceTurnTrace)
	return tr
}

func (t *voiceTurnTrace) MarkSpeechFrame(now time.Time, nBytes int) {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.speechStarted.IsZero() {
		t.speechStarted = now
	}
	t.lastSpeechFrame = now
	if nBytes > 0 {
		t.speechBytes += nBytes
	}
	t.mu.Unlock()
}

func (t *voiceTurnTrace) AddBytes(nBytes int) {
	if t == nil || nBytes <= 0 {
		return
	}
	t.mu.Lock()
	t.speechBytes += nBytes
	t.mu.Unlock()
}

func (t *voiceTurnTrace) MarkVADEndpoint(reason string) {
	if t == nil {
		return
	}
	now := time.Now()
	t.mu.Lock()
	if t.vadEndpoint.IsZero() {
		t.vadEndpoint = now
	}
	if reason != "" {
		t.vadReason = reason
	}
	t.mu.Unlock()
}

func (t *voiceTurnTrace) MarkASRFinal() {
	if t == nil {
		return
	}
	now := time.Now()
	t.mu.Lock()
	if t.asrFinal.IsZero() {
		t.asrFinal = now
	}
	t.mu.Unlock()
}

func (t *voiceTurnTrace) MarkIntentCompleted() {
	if t == nil {
		return
	}
	now := time.Now()
	t.mu.Lock()
	if t.intentCompleted.IsZero() {
		t.intentCompleted = now
	}
	t.mu.Unlock()
}

func (t *voiceTurnTrace) MarkTTSReady() {
	if t == nil {
		return
	}
	now := time.Now()
	t.mu.Lock()
	if t.ttsReady.IsZero() {
		t.ttsReady = now
	}
	t.mu.Unlock()
}

func (t *voiceTurnTrace) MarkPlaybackStarted() {
	if t == nil {
		return
	}
	now := time.Now()
	t.mu.Lock()
	if t.playbackStarted.IsZero() {
		t.playbackStarted = now
	}
	t.mu.Unlock()
}

func (t *voiceTurnTrace) Snapshot(outcome string) VoiceTurnMetrics {
	t.mu.Lock()
	defer t.mu.Unlock()

	if outcome == "" {
		outcome = "ok"
	}
	out := VoiceTurnMetrics{
		RecordedAt:       time.Now().UTC().Format(time.RFC3339),
		Outcome:          outcome,
		VADReason:        t.vadReason,
		Mode:             t.mode,
		ASRProvider:      t.asrProvider,
		TTSProvider:      t.ttsProvider,
		SpeechBytes:      t.speechBytes,
		SpeechDurationMs: diffMsPtr(t.speechStarted, t.lastSpeechFrame),
		VADTailMs:        diffMsPtr(t.lastSpeechFrame, t.vadEndpoint),
		ASRWaitMs:        diffMsPtr(t.vadEndpoint, t.asrFinal),
		IntentMs:         diffMsPtr(t.asrFinal, t.intentCompleted),
		TTSMs:            diffMsPtr(t.intentCompleted, t.ttsReady),
		PlaybackDelayMs:  diffMsPtr(t.ttsReady, t.playbackStarted),
	}
	if !t.lastSpeechFrame.IsZero() {
		switch {
		case !t.playbackStarted.IsZero():
			out.PostSpeechTotalMs = diffMsPtr(t.lastSpeechFrame, t.playbackStarted)
		case !t.ttsReady.IsZero():
			out.PostSpeechTotalMs = diffMsPtr(t.lastSpeechFrame, t.ttsReady)
		case !t.intentCompleted.IsZero():
			out.PostSpeechTotalMs = diffMsPtr(t.lastSpeechFrame, t.intentCompleted)
		case !t.asrFinal.IsZero():
			out.PostSpeechTotalMs = diffMsPtr(t.lastSpeechFrame, t.asrFinal)
		}
	}
	if !t.playbackStarted.IsZero() {
		out.WakewordToPlaybackMs = diffMsPtr(t.wakewordDetected, t.playbackStarted)
	}
	return out
}

func diffMsPtr(start, end time.Time) *float64 {
	if start.IsZero() || end.IsZero() {
		return nil
	}
	d := end.Sub(start)
	if d < 0 {
		d = 0
	}
	ms := float64(d.Microseconds()) / 1000.0
	return &ms
}

func (c *Coordinator) recordVoiceTurn(tr *voiceTurnTrace, outcome string) {
	if c == nil || tr == nil {
		return
	}
	snap := tr.Snapshot(outcome)
	c.mu.Lock()
	c.lastVoiceTurn = &snap
	c.mu.Unlock()
}

// LastVoiceTurn returns sanitized latency metrics for the most recent voice turn.
func (c *Coordinator) LastVoiceTurn() (VoiceTurnMetrics, bool) {
	if c == nil {
		return VoiceTurnMetrics{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastVoiceTurn == nil {
		return VoiceTurnMetrics{}, false
	}
	return *c.lastVoiceTurn, true
}

// playStreamWithTrace marks tts_ready and records playback_started on the first read from r.
func (c *Coordinator) playStreamWithTrace(ctx context.Context, r io.Reader, format string) error {
	tr := voiceTurnTraceFromContext(ctx)
	tr.MarkTTSReady()
	if tr == nil || c.stream == nil {
		if c.stream == nil {
			return nil
		}
		return c.stream.PlayReaderStream(ctx, r, format)
	}
	return c.stream.PlayReaderStream(ctx, &firstReadTraceReader{r: r, tr: tr}, format)
}

func (c *Coordinator) playEarconWithTrace(ctx context.Context, kind string) error {
	tr := voiceTurnTraceFromContext(ctx)
	tr.MarkTTSReady()
	tr.MarkPlaybackStarted()
	if c.stream == nil {
		return nil
	}
	return c.stream.PlayEarcon(ctx, kind)
}

type firstReadTraceReader struct {
	r    io.Reader
	tr   *voiceTurnTrace
	once sync.Once
}

func (f *firstReadTraceReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if n > 0 || err != nil {
		f.once.Do(f.tr.MarkPlaybackStarted)
	}
	return n, err
}
