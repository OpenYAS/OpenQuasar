package alice

// Regression tests for the local voice pipeline ordering: the microphone
// subscription must start immediately after the wakeword, before any
// blocking hardware operation (StopPlayback / LED / Earcon), so that speech
// spoken during the activation sound is captured. All tests are in-memory:
// a fake spotter (with real spotter drop semantics), a controllable stream
// adapter and a recording ASR. Event order is verified through channels,
// not sleeps.

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"openquasar/client/adapters"
	"openquasar/client/pkg/aigateway"
	"openquasar/client/pkg/spotter"
)

// --- управляемые фейки ---

// fakeSpotter воспроизводит семантику реального SpotterEngine: чанки,
// отправленные без активного подписчика, ДРОПАЮТСЯ (non-blocking send).
type fakeSpotter struct {
	mu         sync.Mutex
	subCalls   int
	unsubCalls int
	ch         chan []byte
	subscribed chan struct{}
	subOnce    sync.Once
	micMuted   bool
}

func newFakeSpotter() *fakeSpotter {
	return &fakeSpotter{subscribed: make(chan struct{})}
}

func (f *fakeSpotter) SetSuppressed(bool) {}

func (f *fakeSpotter) MicMuted() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.micMuted
}

func (f *fakeSpotter) SubscribeAudio() (<-chan []byte, func()) {
	f.mu.Lock()
	f.subCalls++
	f.ch = make(chan []byte, 256)
	ch := f.ch
	f.mu.Unlock()
	f.subOnce.Do(func() { close(f.subscribed) })
	return ch, func() {
		f.mu.Lock()
		f.unsubCalls++
		f.mu.Unlock()
	}
}

func (f *fakeSpotter) subscriptions() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.subCalls
}

func waitVoiceComplete(t *testing.T, c *Coordinator, sp *fakeSpotter) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := c.WaitVoiceTurn(ctx); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.unsubCalls != 1 {
		t.Fatalf("voice turn must release its subscription once, got %d", sp.unsubCalls)
	}
}

// send отправляет чанк: активному подписчику в буфер, без подписчика — в никуда.
func (f *fakeSpotter) send(chunk []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ch == nil {
		return // дроп: подписчика нет (реальное поведение споттера)
	}
	select {
	case f.ch <- chunk:
	default: // буфер полон — дроп, как у реального споттера
	}
}

// closeStream имитирует остановку споттера: подписка закрывается.
func (f *fakeSpotter) closeStream() {
	f.mu.Lock()
	ch := f.ch
	f.mu.Unlock()
	if ch != nil {
		close(ch)
	}
}

// fakeVoiceStream — управляемый аудио-адаптер с контролем earcon.
type fakeVoiceStream struct {
	adapters.NoopAudioStream

	earconStarted chan struct{} // закрыт на входе в PlayEarcon("start")
	startOnce     sync.Once
	releaseEarcon chan struct{} // тест закрывает → earcon завершается
	earconDelay   time.Duration // программная «медлительность» earcon
	earconErr     error

	mu            sync.Mutex
	earconKinds   []string
	playbackStops int

	// PlayReaderStreamFunc — опциональная реализация потокового чтения
	// (для тестов SpeechKit-тракта); nil — no-op.
	playReaderStreamFunc func(ctx context.Context, r io.Reader, format string) error

	// playReaderBytes — суммарно прочитанные PlayReaderStream'ом байты
	// (для ожидания фактического старта воспроизведения).
	playReaderBytes atomic.Int64
	playReaderAlive chan struct{}
	playReaderDone  chan struct{}
}

func newFakeVoiceStream() *fakeVoiceStream {
	return &fakeVoiceStream{
		earconStarted: make(chan struct{}),
		releaseEarcon: make(chan struct{}),
	}
}

func (f *fakeVoiceStream) PlayReaderStream(ctx context.Context, r io.Reader, format string) error {
	if f.playReaderStreamFunc != nil {
		return f.playReaderStreamFunc(ctx, r, format)
	}
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			f.playReaderBytes.Add(int64(n))
		}
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
	}
}

func (f *fakeVoiceStream) StopPlayback() error {
	f.mu.Lock()
	f.playbackStops++
	f.mu.Unlock()
	return nil
}

func (f *fakeVoiceStream) PlayEarcon(ctx context.Context, kind string) error {
	f.mu.Lock()
	f.earconKinds = append(f.earconKinds, kind)
	f.mu.Unlock()
	if kind == "start" {
		f.startOnce.Do(func() { close(f.earconStarted) })
		if f.earconDelay > 0 {
			select {
			case <-time.After(f.earconDelay):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		select {
		case <-f.releaseEarcon:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.earconErr
}

func (f *fakeVoiceStream) playedEarcon(kind string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range f.earconKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// recordingASR запоминает полученные PCM-данные и возвращает заготовленный текст.
type recordingASR struct {
	mu    sync.Mutex
	pcm   []byte
	calls int
	text  string
	err   error
}

func (a *recordingASR) Name() string { return "recording-asr" }

func (a *recordingASR) Recognize(_ context.Context, pcmData []byte) (string, error) {
	a.mu.Lock()
	a.pcm = append(a.pcm, pcmData...)
	a.calls++
	text, err := a.text, a.err
	a.mu.Unlock()
	return text, err
}

func (a *recordingASR) snapshot() (calls int, pcm []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls, a.pcm
}

// --- чанки и утилиты ---

const chunkSize = 320 // 160 сэмплов 16 кГц моно S16

func loudChunk(marker ...byte) []byte {
	chunk := make([]byte, chunkSize)
	for i := 0; i < chunkSize/2; i++ {
		chunk[i*2] = 0x00
		chunk[i*2+1] = 0x20 // амплитуда 8192 > порога речи
	}
	copy(chunk, marker)
	return chunk
}

func silentChunk() []byte { return make([]byte, chunkSize) }

func waitFor(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("condition not met in time: %s", desc)
}

// withPipelineTiming подменяет лимиты пайплайна на быстрые тестовые значения.
func withPipelineTiming(t *testing.T, timeout time.Duration, silence, minSpoken int) {
	t.Helper()
	prevTimeout, prevSilence, prevSpoken := localUtteranceTimeout, localVADSilenceChunks, localVADMinSpokenChunks
	localUtteranceTimeout, localVADSilenceChunks, localVADMinSpokenChunks = timeout, silence, minSpoken
	t.Cleanup(func() {
		localUtteranceTimeout, localVADSilenceChunks, localVADMinSpokenChunks = prevTimeout, prevSilence, prevSpoken
	})
}

func newPipelineCoordinator(t *testing.T, sp SpotterService, stream *fakeVoiceStream, asr ASRProvider) (*Coordinator, *testAudio, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	audio := &testAudio{vol: 50}
	c := NewCoordinator(nil, audio, stream, nil, log.New(&buf, "", 0))
	t.Cleanup(func() { _ = c.Close() })
	c.SetSpotter(sp)
	// Локальный провайдер: OnWakeWord направляет сессию в runLocalVoicePipeline
	// (значение "none" означало бы осознанно отключённый ASR — только сигнал).
	c.SetASRProvider("local")
	if asr != nil {
		c.SetASRClient(asr)
	}
	return c, audio, &buf
}

// --- тесты ---

// (1)+(2) Пользователь начинает команду сразу после wakeword и во время earcon:
// чанки, отправленные до завершения earcon, доходят до ASR. На коде с поздней
// подпиской эти чанки были бы дропнуты (нет подписчика — семантика реального
// споттера), и тест падал бы.
func TestVoicePipeline_SpeechDuringEarconCaptured(t *testing.T) {
	withPipelineTiming(t, 2*time.Second, 2, 1)

	sp := newFakeSpotter()
	stream := newFakeVoiceStream()
	asr := &recordingASR{text: "сделай громче"}
	c, audio, _ := newPipelineCoordinator(t, sp, stream, asr)

	early := loudChunk(0xAB, 0xCD, 0x11)

	c.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa", Confidence: 0.95})

	// Подписка уже выполнена production-кодом.
	waitFor(t, "subscription", func() bool { return sp.subscriptions() == 1 })

	// Речь начинается СРАЗУ — до того, как earcon даже начался.
	sp.send(early)
	sp.send(silentChunk())

	// Earcon начался; речь продолжается во время его воспроизведения.
	waitFor(t, "earcon started", func() func() bool {
		return func() bool {
			select {
			case <-stream.earconStarted:
				return true
			default:
				return false
			}
		}
	}())
	sp.send(loudChunk(0xEE))
	sp.send(silentChunk())

	// Отпускаем earcon: VAD-финиш по тишине активируется, сессия завершается.
	close(stream.releaseEarcon)
	// Тишина после готовности — триггер VAD-финиша (чанки, отправленные до
	// активации финиша, уже в буфере записи).
	sp.send(silentChunk())
	sp.send(silentChunk())
	waitVoiceComplete(t, c, sp)

	calls, pcm := asr.snapshot()
	if calls != 1 {
		t.Fatalf("expected exactly one ASR call, got %d", calls)
	}
	if !bytes.Contains(pcm, []byte{0xAB, 0xCD, 0x11}) {
		t.Fatal("early speech chunk (before earcon finished) was lost")
	}
	if !bytes.Contains(pcm, []byte{0xEE}) {
		t.Fatal("speech chunk spoken during earcon was lost")
	}
	if audio.vol != 60 {
		t.Fatalf("recognized command must adjust volume 50 -> 60, got %d", audio.vol)
	}
}

// (3) Команда начинается после earcon — обычный путь работает.
func TestVoicePipeline_SpeechAfterEarcon(t *testing.T) {
	withPipelineTiming(t, 2*time.Second, 2, 1)

	sp := newFakeSpotter()
	stream := newFakeVoiceStream()
	asr := &recordingASR{text: "сделай громче"}
	c, audio, _ := newPipelineCoordinator(t, sp, stream, asr)

	c.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa"})
	waitFor(t, "subscription", func() bool { return sp.subscriptions() == 1 })
	close(stream.releaseEarcon) // earcon завершён

	sp.send(loudChunk())
	sp.send(silentChunk())
	sp.send(silentChunk())
	waitVoiceComplete(t, c, sp)

	calls, _ := asr.snapshot()
	if calls != 1 {
		t.Fatalf("expected one ASR call, got %d", calls)
	}
	if audio.vol != 60 {
		t.Fatalf("expected volume 60, got %d", audio.vol)
	}
}

// (4) Медленный earcon: речь, отправленная во время задержки воспроизведения,
// не теряется.
func TestVoicePipeline_SlowEarconKeepsSpeech(t *testing.T) {
	withPipelineTiming(t, 2*time.Second, 2, 1)

	sp := newFakeSpotter()
	stream := newFakeVoiceStream()
	stream.earconDelay = 250 * time.Millisecond
	asr := &recordingASR{text: "сделай громче"}
	c, audio, _ := newPipelineCoordinator(t, sp, stream, asr)

	c.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa"})
	waitFor(t, "subscription", func() bool { return sp.subscriptions() == 1 })
	waitFor(t, "earcon started", func() bool {
		select {
		case <-stream.earconStarted:
			return true
		default:
			return false
		}
	})

	// Речь уходит, пока earcon «ещё играет» (внутри earconDelay).
	sp.send(loudChunk(0x77))
	sp.send(silentChunk())

	close(stream.releaseEarcon)
	sp.send(silentChunk())
	sp.send(silentChunk())
	waitVoiceComplete(t, c, sp)

	calls, pcm := asr.snapshot()
	if calls != 1 {
		t.Fatalf("expected one ASR call, got %d", calls)
	}
	if !bytes.Contains(pcm, []byte{0x77}) {
		t.Fatal("speech spoken during a slow earcon was lost")
	}
	if audio.vol != 60 {
		t.Fatalf("expected volume 60, got %d", audio.vol)
	}
}

// (5) Ошибка воспроизведения earcon не срывает сессию: VAD-финиш активируется,
// команда распознаётся.
func TestVoicePipeline_EarconErrorDoesNotBreakSession(t *testing.T) {
	withPipelineTiming(t, 2*time.Second, 2, 1)

	sp := newFakeSpotter()
	stream := newFakeVoiceStream()
	stream.earconErr = errors.New("alsa earcon device busy")
	asr := &recordingASR{text: "сделай громче"}
	c, audio, _ := newPipelineCoordinator(t, sp, stream, asr)

	c.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa"})
	waitFor(t, "subscription", func() bool { return sp.subscriptions() == 1 })

	close(stream.releaseEarcon) // earcon завершится ошибкой
	waitFor(t, "earcon finished", func() bool {
		select {
		case <-stream.earconStarted:
			return true
		default:
			return false
		}
	})

	sp.send(loudChunk())
	sp.send(silentChunk())
	sp.send(silentChunk())
	waitVoiceComplete(t, c, sp)

	calls, _ := asr.snapshot()
	if calls != 1 {
		t.Fatalf("expected one ASR call despite earcon error, got %d", calls)
	}
	if audio.vol != 60 {
		t.Fatalf("expected volume 60, got %d", audio.vol)
	}
}

// (6) PCM-источник закрылся (остановка споттера): сессия завершается без
// зависания, подписка освобождается, накопленное передаётся в ASR.
func TestVoicePipeline_PCMStreamClosed(t *testing.T) {
	withPipelineTiming(t, 5*time.Second, 2, 1)

	sp := newFakeSpotter()
	stream := newFakeVoiceStream()
	asr := &recordingASR{text: "сделай громче"}
	c, _, _ := newPipelineCoordinator(t, sp, stream, asr)

	c.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa"})
	waitFor(t, "subscription", func() bool { return sp.subscriptions() == 1 })

	sp.closeStream() // «ошибка»/завершение источника PCM
	waitVoiceComplete(t, c, sp)

	calls, _ := asr.snapshot()
	if calls != 1 {
		t.Fatalf("expected session to finish with one ASR call, got %d", calls)
	}
}

// (7) Подписка невозможна (spotter отсутствует): сессия не создаётся,
// конкурентных горутин нет, состояние сессии сброшено.
func TestVoicePipeline_SubscriptionUnavailable(t *testing.T) {
	var buf bytes.Buffer
	c := NewCoordinator(nil, &testAudio{vol: 50}, newFakeVoiceStream(), nil, log.New(&buf, "", 0))

	voiceCtx, voiceCancel := context.WithCancel(context.Background())
	c.runLocalVoicePipeline(voiceCtx, voiceCancel, spotter.WakeWordEvent{}, nil, nil)

	if c.voiceCancel != nil {
		t.Fatal("session state must be reset when subscription is unavailable")
	}
}

// (8) Отмена контекста сессии: распознавание не запускается, подписка
// освобождается, состояние сброшено.
func TestVoicePipeline_ContextCancelled(t *testing.T) {
	withPipelineTiming(t, 5*time.Second, 2, 1)

	sp := newFakeSpotter()
	stream := newFakeVoiceStream()
	asr := &recordingASR{text: "сделай громче"}
	c, _, _ := newPipelineCoordinator(t, sp, stream, asr)

	c.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa"})
	waitFor(t, "subscription", func() bool { return sp.subscriptions() == 1 })

	c.mu.Lock()
	sessionCancel := c.voiceCancel
	c.mu.Unlock()
	if sessionCancel == nil {
		t.Fatal("expected an active voice session")
	}
	sessionCancel() // отмена голосовой сессии (аналог Shutdown/повторного гейта)

	waitVoiceComplete(t, c, sp)
	calls, _ := asr.snapshot()
	if calls != 0 {
		t.Fatal("ASR must not run on a cancelled session context")
	}
	c.mu.Lock()
	reset := c.voiceCancel == nil
	c.mu.Unlock()
	if !reset {
		t.Fatal("session state must be reset after cancellation")
	}
}

// (9) Запись завершается по таймауту; ASR получает данные на ЖИВОМ контексте.
func TestVoicePipeline_UtteranceTimeout(t *testing.T) {
	withPipelineTiming(t, 150*time.Millisecond, 2, 1)

	sp := newFakeSpotter()
	stream := newFakeVoiceStream()
	asr := &recordingASR{text: "сделай громче"}
	c, audio, _ := newPipelineCoordinator(t, sp, stream, asr)

	c.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa"})
	waitFor(t, "subscription", func() bool { return sp.subscriptions() == 1 })

	// Тишина без конца earcon: VAD-финиш неактивен, сработает таймаут записи.
	for i := 0; i < 10; i++ {
		sp.send(silentChunk())
	}

	waitVoiceComplete(t, c, sp)

	calls, _ := asr.snapshot()
	if calls != 1 {
		t.Fatalf("expected ASR after utterance timeout, got %d calls", calls)
	}
	if audio.vol != 60 {
		t.Fatalf("expected volume 60 after timeout-driven recognition, got %d", audio.vol)
	}
}

// (10) ASR получает корректные PCM-данные: pre-roll из ring buffer споттера
// в начале, затем маркерные чанки произнесённой фразы.
func TestVoicePipeline_ASRReceivesCorrectPCM(t *testing.T) {
	withPipelineTiming(t, 2*time.Second, 2, 1)

	sp := newFakeSpotter()
	stream := newFakeVoiceStream()
	asr := &recordingASR{text: "сделай громче"}
	c, _, _ := newPipelineCoordinator(t, sp, stream, asr)

	preRoll := []byte{0x01, 0x02, 0x03, 0x04}
	c.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa", PreRollAudio: preRoll})
	waitFor(t, "subscription", func() bool { return sp.subscriptions() == 1 })

	marker := loudChunk(0xDE, 0xAD)
	sp.send(marker)
	sp.send(silentChunk())
	sp.send(silentChunk())
	close(stream.releaseEarcon)
	sp.send(silentChunk())
	sp.send(silentChunk())
	waitVoiceComplete(t, c, sp)

	_, pcm := asr.snapshot()
	if !bytes.HasPrefix(pcm, preRoll) {
		t.Fatalf("ASR PCM must start with the spotter pre-roll, got % x", pcm[:min(8, len(pcm))])
	}
	if !bytes.Contains(pcm, []byte{0xDE, 0xAD}) {
		t.Fatal("ASR PCM must contain the spoken marker chunk")
	}
}

// (11) Повторное срабатывание wakeword во время активной сессии не создаёт
// конкурирующих сессий: вторая подписка не открывается.
func TestVoicePipeline_SecondWakewordNoConcurrentSessions(t *testing.T) {
	withPipelineTiming(t, 2*time.Second, 2, 1)

	sp := newFakeSpotter()
	stream := newFakeVoiceStream()
	asr := &recordingASR{text: "сделай громче"}
	c, _, _ := newPipelineCoordinator(t, sp, stream, asr)

	c.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa"})
	waitFor(t, "subscription", func() bool { return sp.subscriptions() == 1 })

	// Повторный wakeword во время записи — гейт voiceCancel отсекает.
	c.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa"})
	waitFor(t, "no second subscription", func() bool { return sp.subscriptions() == 1 })

	close(stream.releaseEarcon)
	sp.send(loudChunk())
	sp.send(silentChunk())
	sp.send(silentChunk())
	waitVoiceComplete(t, c, sp)
}

// (13) Физический выключатель микрофона: сессия не создаётся вообще —
// ни подписки, ни earcon.
func TestVoicePipeline_MicMutedByHardwareSwitch(t *testing.T) {
	sp := newFakeSpotter()
	sp.mu.Lock()
	sp.micMuted = true
	sp.mu.Unlock()
	stream := newFakeVoiceStream()
	c, _, _ := newPipelineCoordinator(t, sp, stream, nil)

	c.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa"})

	if sp.subscriptions() != 0 {
		t.Fatalf("muted microphone must not create a subscription, got %d", sp.subscriptions())
	}
	if stream.playedEarcon("start") {
		t.Fatal("muted microphone must not trigger the activation earcon")
	}
	c.mu.Lock()
	reset := c.voiceCancel == nil
	c.mu.Unlock()
	if !reset {
		t.Fatal("no session state must remain for a muted microphone")
	}
}

type cancelAwareASR struct {
	started chan struct{}
	stopped chan struct{}
}

func (*cancelAwareASR) Name() string { return "cancel-aware-asr" }

func (a *cancelAwareASR) Recognize(ctx context.Context, _ []byte) (string, error) {
	close(a.started)
	<-ctx.Done()
	close(a.stopped)
	// Some providers still return a result when cancellation races completion.
	return "сделай громче", nil
}

func TestVoicePipeline_MicMuteCancelsActiveRecognition(t *testing.T) {
	withPipelineTiming(t, 2*time.Second, 2, 1)
	sp := newFakeSpotter()
	stream := newFakeVoiceStream()
	asr := &cancelAwareASR{started: make(chan struct{}), stopped: make(chan struct{})}
	c, audio, _ := newPipelineCoordinator(t, sp, stream, asr)
	c.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa"})
	waitFor(t, "subscription", func() bool { return sp.subscriptions() == 1 })
	sp.send(loudChunk())
	sp.send(silentChunk())
	sp.send(silentChunk())
	close(stream.releaseEarcon)
	select {
	case <-asr.started:
	case <-time.After(3 * time.Second):
		t.Fatal("recognition never started")
	}
	c.SetMicMuted(true)
	select {
	case <-asr.stopped:
	case <-time.After(time.Second):
		t.Fatal("mute did not cancel recognition")
	}
	waitVoiceComplete(t, c, sp)
	if volume, _ := audio.Volume(); volume != 50 {
		t.Fatalf("canceled voice session changed volume to %d", volume)
	}
}

// (14) При отсутствии ASR система не выдаёт ложный результат распознавания:
// команда не исполняется, звучит сигнал «не распознано».
func TestVoicePipeline_NoASRNoFalseRecognition(t *testing.T) {
	withPipelineTiming(t, 2*time.Second, 2, 1)

	sp := newFakeSpotter()
	stream := newFakeVoiceStream()
	c, audio, logBuf := newPipelineCoordinator(t, sp, stream, nil)

	c.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa"})
	waitFor(t, "subscription", func() bool { return sp.subscriptions() == 1 })

	// Пользователь произносит команду, которая могла бы изменить громкость.
	sp.send(loudChunk())
	sp.send(silentChunk())
	sp.send(silentChunk())
	close(stream.releaseEarcon)
	waitVoiceComplete(t, c, sp)

	if audio.vol != 50 {
		t.Fatalf("no ASR configured: volume must stay 50, got %d", audio.vol)
	}
	if !stream.playedEarcon("activation") {
		t.Fatal("expected the no-ASR feedback earcon")
	}
	if !strings.Contains(logBuf.String(), "no local ASR engine configured") {
		t.Fatal("expected an explicit no-ASR diagnostic in the log")
	}
}

func TestVoicePipelineUsesRuntimeSilenceTimeout(t *testing.T) {
	withPipelineTiming(t, 2*time.Second, 120, 1)
	sp := newFakeSpotter()
	stream := newFakeVoiceStream()
	asr := &recordingASR{text: "сделай громче"}
	c, _, _ := newPipelineCoordinator(t, sp, stream, asr)
	c.SetVADSilenceTimeout(100)
	close(stream.releaseEarcon)
	c.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa"})
	<-sp.subscribed
	sp.send(loudChunk())
	// Feed fewer silent chunks than the legacy default; allow for the ready
	// notification to race the first chunks as the earcon goroutine completes.
	for i := 0; i < 30; i++ {
		sp.send(silentChunk())
		time.Sleep(3 * time.Millisecond)
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if calls, _ := asr.snapshot(); calls == 1 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the configured silence timeout did not finish the utterance")
}

type suppressionSpySpotter struct {
	mu         sync.Mutex
	suppressed bool
	events     []bool
}

func (s *suppressionSpySpotter) SetSuppressed(v bool) {
	s.mu.Lock()
	s.suppressed = v
	s.events = append(s.events, v)
	s.mu.Unlock()
}

func (s *suppressionSpySpotter) SubscribeAudio() (<-chan []byte, func()) {
	ch := make(chan []byte)
	return ch, func() { close(ch) }
}

func (s *suppressionSpySpotter) isSuppressed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.suppressed
}

type earconSpyStream struct {
	adapters.NoopAudioStream
	onEarcon func(kind string)
}

func (e *earconSpyStream) PlayEarcon(_ context.Context, kind string) error {
	if e.onEarcon != nil {
		e.onEarcon(kind)
	}
	return nil
}

func TestCoordinator_ASRNoneSuppressesDuringEarcon(t *testing.T) {
	sp := &suppressionSpySpotter{}
	var suppressedDuringEarcon bool
	stream := &earconSpyStream{
		onEarcon: func(kind string) {
			if kind == "activation" {
				suppressedDuringEarcon = sp.isSuppressed()
			}
		},
	}
	c := NewCoordinator(nil, &testAudio{vol: 50}, stream, nil, discardLoggerForTest())
	c.suppressionDelay = 0
	c.SetSpotter(sp)
	c.SetASRProvider("none")

	c.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa"})

	if !suppressedDuringEarcon {
		t.Fatal("spotter was not suppressed while activation earcon played")
	}
	if sp.isSuppressed() {
		t.Fatal("spotter remained suppressed after asr_provider=none earcon finished")
	}
}

func makeSmallPCM16WAV() []byte {
	wav := make([]byte, 48)
	copy(wav, "RIFF")
	copy(wav[8:], "WAVEfmt ")
	copy(wav[36:], "data")
	binary.LittleEndian.PutUint32(wav[4:], 40)
	binary.LittleEndian.PutUint32(wav[16:], 16)
	binary.LittleEndian.PutUint16(wav[20:], 1)
	binary.LittleEndian.PutUint16(wav[22:], 1)
	binary.LittleEndian.PutUint32(wav[24:], 22050)
	binary.LittleEndian.PutUint32(wav[28:], 44100)
	binary.LittleEndian.PutUint16(wav[32:], 2)
	binary.LittleEndian.PutUint16(wav[34:], 16)
	binary.LittleEndian.PutUint32(wav[40:], 4)
	return wav
}

func TestCoordinator_GatewayAndEarconLocalFeedback(t *testing.T) {
	withPipelineTiming(t, 2*time.Second, 2, 1)

	var ttsCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/capabilities", "/api/v1/ai/capabilities":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ai":  map[string]any{"enabled": true, "chat": true, "default_profile": "fast"},
				"tts": map[string]any{"server_configured": true},
			})
		case "/api/v1/ai/profiles/fast":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "fast", "name": "Fast", "streaming": true})
		case "/api/v1/tts/capabilities":
			_ = json.NewEncoder(w).Encode(map[string]any{"synthesize": true})
		case "/api/v1/tts/synthesize":
			ttsCalls.Add(1)
			w.Header().Set("Content-Type", "audio/wav")
			_, _ = w.Write(makeSmallPCM16WAV())
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	gateway, err := aigateway.New(aigateway.Config{BaseURL: srv.URL, DeviceID: "dev-1", Token: "tok-1"})
	if err != nil {
		t.Fatal(err)
	}

	sp := newFakeSpotter()
	stream := newFakeVoiceStream()
	asrProv := &recordingASR{text: "сделай громче"}
	c, audio, _ := newPipelineCoordinator(t, sp, stream, asrProv)
	c.ConfigureAssistant(gateway, nil, nil)
	c.SetTTSProvider("openquasar-server")
	c.SetAssistantPolicy(AssistantPolicy{Mode: LocalCommands, Speak: true})

	c.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa"})
	waitFor(t, "subscription", func() bool { return sp.subscriptions() == 1 })
	close(stream.releaseEarcon)
	sp.send(loudChunk())
	sp.send(silentChunk())
	sp.send(silentChunk())
	waitVoiceComplete(t, c, sp)

	if audio.vol != 60 {
		t.Fatalf("expected volume 60, got %d", audio.vol)
	}
	if ttsCalls.Load() != 1 || stream.playReaderBytes.Load() == 0 {
		t.Fatalf("expected openquasar-server TTS synthesis and playback, calls=%d bytes=%d", ttsCalls.Load(), stream.playReaderBytes.Load())
	}

	// Explicit earcon mode must play activation cue without calling remote TTS
	c.SetTTSProvider("earcon")
	if reply, err := c.Ask(context.Background(), "тише"); err != nil || !strings.Contains(reply, "Громкость") {
		t.Fatalf("earcon Ask failed: %q err=%v", reply, err)
	}
	if !stream.playedEarcon("activation") || ttsCalls.Load() != 1 {
		t.Fatalf("expected earcon activation without extra TTS call, kinds=%v ttsCalls=%d", stream.earconKinds, ttsCalls.Load())
	}
}

type fakeStreamingASR struct {
	started     chan struct{}
	firstChunk  chan int
	streamedMu  sync.Mutex
	streamedLen int
	canceled    chan struct{}
	partial     string
	finalText   string
	batchCalled atomic.Bool
}

func (*fakeStreamingASR) Name() string { return "fake-streaming-asr" }

func (f *fakeStreamingASR) Recognize(context.Context, []byte) (string, error) {
	f.batchCalled.Store(true)
	return f.finalText, nil
}

func (f *fakeStreamingASR) RecognizeStream(ctx context.Context, pcm io.Reader, onPartial func(string)) (string, error) {
	close(f.started)
	buf := make([]byte, 512)
	sentFirst := false
	for {
		n, err := pcm.Read(buf)
		if n > 0 {
			f.streamedMu.Lock()
			f.streamedLen += n
			total := f.streamedLen
			f.streamedMu.Unlock()
			if !sentFirst && f.firstChunk != nil {
				sentFirst = true
				select {
				case f.firstChunk <- total:
				default:
				}
			}
			if onPartial != nil && f.partial != "" {
				onPartial(f.partial)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return f.finalText, nil
			}
			if ctx.Err() != nil && f.canceled != nil {
				close(f.canceled)
			}
			return "", err
		}
		if ctx.Err() != nil {
			if f.canceled != nil {
				close(f.canceled)
			}
			return "", ctx.Err()
		}
	}
}

func TestVoicePipeline_StreamingASROverlapAndMicMuteAbort(t *testing.T) {
	withPipelineTiming(t, 2*time.Second, 2, 1)

	sp := newFakeSpotter()
	stream := newFakeVoiceStream()
	close(stream.releaseEarcon)
	sASR := &fakeStreamingASR{
		started:    make(chan struct{}),
		firstChunk: make(chan int, 1),
		partial:    "сделай",
		finalText:  "сделай громче",
	}
	c, audio, logBuf := newPipelineCoordinator(t, sp, stream, sASR)

	c.OnWakeWord(spotter.WakeWordEvent{
		Keyword:      "alisa",
		PreRollAudio: bytes.Repeat([]byte{1, 0}, 160),
	})
	waitFor(t, "subscription", func() bool { return sp.subscriptions() == 1 })
	select {
	case <-sASR.started:
	case <-time.After(2 * time.Second):
		t.Fatal("streaming ASR did not start while capture was opening")
	}

	sp.send(loudChunk())
	select {
	case n := <-sASR.firstChunk:
		if n == 0 {
			t.Fatal("expected streamed PCM bytes during capture")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("streaming ASR did not receive live chunks before VAD finished")
	}
	sp.send(silentChunk())
	sp.send(silentChunk())
	waitVoiceComplete(t, c, sp)

	if sASR.batchCalled.Load() {
		t.Fatal("streaming ASR provider must use RecognizeStream instead of batch Recognize")
	}
	if audio.vol != 60 {
		t.Fatalf("expected volume 60 from streaming ASR, got %d", audio.vol)
	}
	if !strings.Contains(logBuf.String(), `local ASR partial (fake-streaming-asr): count=1`) {
		t.Fatalf("expected non-speech partial count diagnostic in log, got:\n%s", logBuf.String())
	}
	if strings.Contains(logBuf.String(), "сделай") {
		t.Fatalf("user speech text must not be logged by default, got:\n%s", logBuf.String())
	}

	// Hardware MicMute switch mid-capture aborts active stream immediately without executing partial command.
	sp2 := newFakeSpotter()
	stream2 := newFakeVoiceStream()
	close(stream2.releaseEarcon)
	sASR2 := &fakeStreamingASR{
		started:  make(chan struct{}),
		canceled: make(chan struct{}),
		partial:  "сделай громче",
	}
	c2, audio2, _ := newPipelineCoordinator(t, sp2, stream2, sASR2)
	c2.OnWakeWord(spotter.WakeWordEvent{Keyword: "alisa"})
	waitFor(t, "subscription 2", func() bool { return sp2.subscriptions() == 1 })
	<-sASR2.started

	sp2.mu.Lock()
	sp2.micMuted = true
	sp2.mu.Unlock()
	sp2.send(loudChunk())

	select {
	case <-sASR2.canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("hardware mic mute mid-stream did not abort RecognizeStream immediately")
	}
	waitVoiceComplete(t, c2, sp2)
	if audio2.vol != 50 {
		t.Fatalf("muted mid-stream session must not execute commands, volume=%d", audio2.vol)
	}
}
