// Package spotter реализует чистый (clean-room) потоковый нейросетевой детектор
// ключевых слов голосовой активации («Алиса», «Яндекс») на чистом Go без внешних C-зависимостей.
package spotter

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	"openquasar/client/adapters"
	"openquasar/client/pkg/spotter/dsp"
	"openquasar/client/pkg/spotter/nnet"
	"openquasar/client/pkg/spotter/scoring"
)

type State int

const (
	StateDisabled State = iota
	StateListening
	StateDetected
	StateSuppressed // Во время речи Алисы для предотвращения самосрабатывания
)

func (s State) String() string {
	switch s {
	case StateDisabled:
		return "Disabled"
	case StateListening:
		return "Listening"
	case StateDetected:
		return "Detected"
	case StateSuppressed:
		return "Suppressed"
	default:
		return "Unknown"
	}
}

// SpotterConfig содержит настраиваемые параметры детектора ключевых слов.
type SpotterConfig struct {
	Enabled      bool          `yaml:"enabled" json:"enabled"`
	Keyword      string        `yaml:"keyword" json:"keyword"`             // "alisa" | "yandex"
	Threshold    float32       `yaml:"threshold" json:"threshold"`         // Порог срабатывания (0.0..1.0)
	SubThreshold float32       `yaml:"sub_threshold" json:"sub_threshold"` // Промежуточный порог
	Cooldown     time.Duration `yaml:"cooldown" json:"cooldown"`           // Время нечувствительности после срабатывания
	Sensitivity  string        `yaml:"sensitivity" json:"sensitivity"`     // "low" | "medium" | "high"
	// MicGain — последнее известное усиление (software-состояние). В JSON
	// сохраняется как *int: nil = поле отсутствует в сохранённом файле
	// (обратно совместимо с прежними int-файлами), явный 0 восстанавливается.
	MicGain      *int   `yaml:"mic_gain" json:"mic_gain"`           // 0..48 (ALSA PDM Gain)
	MinAmplitude int16  `yaml:"min_amplitude" json:"min_amplitude"` // Минимальный порог голоса
	Debug        bool   `yaml:"debug" json:"debug"`                 // Подробное логирование фонем в консоль
	Backend      string `yaml:"backend" json:"backend"`             // "builtin"
	ModelPath    string `yaml:"model_path" json:"model_path"`
	DisableAEC   bool   `yaml:"disable_aec" json:"disable_aec"`
}

// WakeWordEvent описывает событие успешной детекции слова активации.
type WakeWordEvent struct {
	Keyword      string
	Confidence   float32
	Timestamp    time.Time
	PreRollAudio []byte // Последние 500 мс звука до детекции для плавной передачи в ASR
}

// DefaultConfig возвращает параметры споттера по умолчанию.
func DefaultConfig() SpotterConfig {
	return SpotterConfig{
		Enabled:      true,
		Keyword:      "alisa",
		Threshold:    0.44,
		SubThreshold: 0.20,
		Cooldown:     1500 * time.Millisecond,
		Sensitivity:  "medium",
		// MicGain = nil: аппаратный gain применяется только по явной
		// конфигурации (voice/spotter mic_gain или CLI-команда).
		MicGain:      nil,
		MinAmplitude: 300,
		Debug:        false,
		Backend:      "builtin",
	}
}

// Engine — потоковый обработчик звука и нейросетевой классификатор на чистом Go.
type Engine struct {
	cfg              SpotterConfig
	state            State
	micMuted         bool
	micUnmuted       chan struct{}
	captureCancel    context.CancelFunc
	manualSuppressed bool
	suppressions     int
	runCancel        context.CancelFunc
	runDone          chan struct{} // closed after the capture worker releases its reader
	aecActive        bool
	wakeFeed         func([]byte) // хук своих слов активации (client/pkg/wakeword)
	wakeReset        func()
	hamming          []float32 // предвычисленное окно Хэмминга (16k math.Cos/с → 0)
	fft              *dsp.RealFFT512
	mel              *dsp.MelFilterbank
	model            *nnet.AcousticModel
	scorer           *scoring.Chen14Scorer
	phonetic         *PhoneticSpotter
	streamAdapter    adapters.AudioStreamAdapter
	micGainCtl       adapters.MicGainController
	lg               *log.Logger
	preemphCoeff     float32

	// Кольцевые буферы и память
	pcmRing       []int16
	ringPos       int
	samplesInRing int
	frameBuf      []float32
	powerBuf      []float32
	melBuf        []float32
	cmnMean       []float32

	// Pre-roll буфер для бесшовной передачи речи в ASR
	preRollBytes []byte
	preRollHead  int

	// Подписчики микрофонного аудиопотока (сессии ASR)
	audioSubs []chan []byte

	events      chan WakeWordEvent
	onWakeWord  func(ev WakeWordEvent)
	onAECChange func(active bool)
	mu          sync.RWMutex
}

func NewEngine(cfg SpotterConfig, streamAdapter adapters.AudioStreamAdapter, lg *log.Logger) *Engine {
	normSens, defThreshold, defMinAmp := scoring.SensitivityPreset(cfg.Sensitivity)
	if cfg.Sensitivity == "" {
		cfg.Sensitivity = normSens
	}
	if cfg.Threshold <= 0 {
		cfg.Threshold = float32(defThreshold)
	}
	if cfg.SubThreshold <= 0 {
		cfg.SubThreshold = 0.22
	}
	if cfg.Cooldown <= 0 {
		cfg.Cooldown = 1200 * time.Millisecond
	}
	if cfg.Keyword == "" {
		cfg.Keyword = "alisa"
	}
	if cfg.MinAmplitude <= 0 {
		cfg.MinAmplitude = int16(defMinAmp)
	}
	// MicGain не нормализуется: nil/0 — валидные состояния («gain не
	// управлялся» / «gain 0»); аппаратное значение задаётся только явно.
	if lg == nil {
		lg = log.Default()
	}

	model := selectAcousticModel(cfg.Keyword, cfg.ModelPath, lg)
	if cfg.Enabled && cfg.Backend != "phonetic" && model == nil {
		lg.Print("[spotter] no OQMW model available: automatic keyword detection is inactive; use the Action button, configure spotter.model_path, or enable phonetic explicitly")
	}
	smoothWin := 16
	if cfg.Backend != "phonetic" && model != nil && model.Metadata().Kind == nnet.ModelKindTrained {
		smoothWin = 4
	}

	scorer := scoring.NewChen14Scorer(cfg.Threshold, cfg.SubThreshold, cfg.Cooldown, smoothWin)
	phonetic := NewPhoneticSpotter(cfg.Keyword, cfg.Cooldown)
	phonetic.SetSensitivity(cfg.Sensitivity)
	phonetic.SetDebug(cfg.Debug)

	initialState := StateDisabled
	if cfg.Enabled {
		initialState = StateListening
	}

	window := make([]float32, 400)
	for n := range window {
		window[n] = float32(0.54 - 0.46*math.Cos(2*math.Pi*float64(n)/399))
	}
	return &Engine{
		hamming:       window,
		cfg:           cfg,
		state:         initialState,
		fft:           dsp.NewRealFFT512(),
		mel:           dsp.NewMelFilterbank(16000, 512, 40, 20.0, 8000.0),
		model:         model,
		scorer:        scorer,
		phonetic:      phonetic,
		streamAdapter: streamAdapter,
		lg:            lg,
		preemphCoeff:  0.97,
		pcmRing:       make([]int16, 1024),
		frameBuf:      make([]float32, 512),
		powerBuf:      make([]float32, 257),
		melBuf:        make([]float32, 40),
		cmnMean:       make([]float32, 40),
		preRollBytes:  make([]byte, 16000), // 500 мс @ 16 кГц, 16 бит моно (16000 байт)
		events:        make(chan WakeWordEvent, 16),
	}
}

// AttachWakeWords подключает свой детектор слов активации: каждый 10-мс
// чанк захвата передается в переданную функцию (параллельно штатному
// PhoneticSpotter — слова независимы).
func (e *Engine) AttachWakeWords(fn func([]byte)) {
	e.mu.Lock()
	e.wakeFeed, e.wakeReset = fn, nil
	e.mu.Unlock()
}

// AttachWakeDetector connects the runtime DTW detector to the same mute and
// discontinuity boundary as the built-in detector. Feed and Reset execute
// synchronously under the audio gate and must not call back into the engine.
func (e *Engine) AttachWakeDetector(d interface {
	Feed([]byte)
	Reset()
}) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.wakeFeed, e.wakeReset = d.Feed, d.Reset
	d.Reset()
}

// Stop останавливает споттер и освобождает захват микрофона. Безопасен
// при повторном вызове и для не запущенного движка.
func (e *Engine) Stop() {
	e.mu.Lock()
	cancel, done := e.runCancel, e.runDone
	e.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// Running reports whether the spotter capture worker loop is currently active.
func (e *Engine) Running() bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.runDone != nil
}

// AECActive reports whether the active capture worker is reading from an AEC reference stream.
func (e *Engine) AECActive() bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.aecActive
}

// Config возвращает текущую конфигурацию споттера.
func (e *Engine) Config() SpotterConfig {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.cfg
}

// selectAcousticModel prefers a valid user model, with optional private weights
// or the experimental Yandex heuristic as fallback.
func selectAcousticModel(keyword, modelPath string, lg *log.Logger) *nnet.AcousticModel {
	if modelPath != "" {
		// Reject non-files before opening them (a FIFO can block a startup).
		info, err := os.Stat(modelPath)
		if err == nil && !info.Mode().IsRegular() {
			err = fmt.Errorf("not a regular file")
		}
		if err == nil {
			var model *nnet.AcousticModel
			model, err = nnet.LoadOQMWModel(modelPath, nnet.ModelMetadata{
				Kind:        nnet.ModelKindTrained,
				Keyword:     keyword,
				Description: "Custom OQMW neural wake-word model",
			})
			if err == nil {
				return model
			}
		}
		if lg != nil {
			lg.Printf("[spotter] cannot load model_path %q: %v", modelPath, err)
		}
	}
	if keyword == "yandex" {
		return nnet.NewYandexModel()
	}
	return nnet.NewAlisaModel()
}

// SetKeyword настраивает ключевое слово ("alisa" | "yandex").
func (e *Engine) SetKeyword(kw string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cfg.Keyword = kw
	if e.phonetic != nil {
		e.phonetic.SetKeyword(kw)
	}
	e.model = selectAcousticModel(kw, e.cfg.ModelPath, e.lg)
	smoothWin := 16
	if e.cfg.Backend != "phonetic" && e.model != nil && e.model.Metadata().Kind == nnet.ModelKindTrained {
		smoothWin = 4
	}
	e.scorer = scoring.NewChen14Scorer(e.cfg.Threshold, e.cfg.SubThreshold, e.cfg.Cooldown, smoothWin)
	// Discard accumulated PCM/CMN/scorer history so frames from the previous
	// keyword cannot mix with the newly activated model.
	e.resetProcessingLocked()
	e.lg.Printf("[spotter] keyword set to %q", kw)
}

// SetSensitivity настраивает профиль чувствительности: "high", "medium", "low".
func (e *Engine) SetSensitivity(level string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	norm, threshold, minAmp := scoring.SensitivityPreset(level)
	e.cfg.Sensitivity = norm
	if e.phonetic != nil {
		e.phonetic.SetSensitivity(norm)
	}
	e.cfg.Threshold = float32(threshold)
	e.cfg.MinAmplitude = int16(minAmp)
	e.scorer.Threshold = e.cfg.Threshold
	e.lg.Printf("[spotter] sensitivity set to %s (threshold: %.2f, min-amp: %d)",
		e.cfg.Sensitivity, e.cfg.Threshold, e.cfg.MinAmplitude)
}

// SetThreshold настраивает порог срабатывания детекции.
func (e *Engine) SetThreshold(th float32) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if th > 0 {
		e.cfg.Threshold = th
		if e.scorer != nil {
			e.scorer.Threshold = th
		}
		e.lg.Printf("[spotter] threshold set to %.2f", th)
	}
}

// SetCooldown задает паузу после детекции.
func (e *Engine) SetCooldown(cd time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if cd > 0 {
		e.cfg.Cooldown = cd
		if e.scorer != nil {
			e.scorer.Cooldown = cd
		}
		if e.phonetic != nil {
			e.phonetic.SetCooldown(cd)
		}
		e.lg.Printf("[spotter] cooldown set to %v", cd)
	}
}

// SetMinAmplitude задает минимальную амплитуду голоса.
func (e *Engine) SetMinAmplitude(amp int16) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if amp > 0 {
		e.cfg.MinAmplitude = amp
		e.lg.Printf("[spotter] min amplitude set to %d", amp)
	}
}

// SetMicGainController подключает аппаратный контроллер усиления микрофонов
// (адаптер client/hardware поверх optional capability YASS HAL). Spotter сам
// не выполняет аппаратных операций: он только вызывает контроллер и
// обрабатывает результат.
func (e *Engine) SetMicGainController(c adapters.MicGainController) {
	e.mu.Lock()
	e.micGainCtl = c
	e.mu.Unlock()
}

// SetMicGain задаёт аппаратное усиление PDM-микрофонов через подключенный
// контроллер. Ошибки (вне диапазона, отсутствие аппаратной поддержки, сбой
// mixer) возвращаются вызывающему — аппаратное состояние не меняется молча.
// Отсутствие контроллера — ошибка: wakeword и захват PCM продолжают
// работать без управления gain.
func (e *Engine) SetMicGain(gain int) error {
	e.mu.Lock()
	ctl := e.micGainCtl
	if gain < 0 || gain > 48 {
		e.mu.Unlock()
		return fmt.Errorf("mic gain %d out of range [0..48]", gain)
	}
	g := gain
	e.cfg.MicGain = &g
	e.mu.Unlock()

	if ctl == nil {
		return errors.New("mic gain controller unavailable (hardware without mic gain capability or adapter not wired)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := ctl.SetMicGain(ctx, gain); err != nil {
		return fmt.Errorf("apply mic gain %d: %w", gain, err)
	}
	e.lg.Printf("[spotter] hardware mic gain applied: %d", gain)
	return nil
}

// SetDebug включает подробное логирование переходов состояний фонем.
func (e *Engine) SetDebug(debug bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cfg.Debug = debug
	if e.phonetic != nil {
		e.phonetic.SetDebug(debug)
	}
	e.lg.Printf("[spotter] debug logging: %v", debug)
}

// PhoneticState возвращает строковое описание текущей фазы фонемного автомата.
func (e *Engine) PhoneticState() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.phonetic != nil {
		return e.phonetic.CurrentState().String()
	}
	return "Idle"
}

// SaveConfig сохраняет текущие настройки споттера в JSON-файл.
func (e *Engine) SaveConfig(path string) error {
	e.mu.RLock()
	data, err := json.MarshalIndent(e.cfg, "", "  ")
	e.mu.RUnlock()
	if err != nil {
		return err
	}
	if path == "" {
		path = "/data/quasar/data/spotter.json"
	}
	_ = os.MkdirAll(filepath.Dir(path), 0755)
	return os.WriteFile(path, data, 0644)
}

// LoadConfig загружает параметры споттера из JSON-файла.
func (e *Engine) LoadConfig(path string) error {
	if path == "" {
		path = "/data/quasar/data/spotter.json"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var loaded SpotterConfig
	if err := json.Unmarshal(data, &loaded); err != nil {
		return err
	}
	if loaded.Keyword != "" {
		e.SetKeyword(loaded.Keyword)
	}
	if loaded.Sensitivity != "" {
		e.SetSensitivity(loaded.Sensitivity)
	}
	if loaded.Threshold > 0 {
		e.SetThreshold(loaded.Threshold)
	}
	if loaded.Cooldown > 0 {
		e.SetCooldown(loaded.Cooldown)
	}
	// MicGain: восстановление сохранённого состояния — ТОЛЬКО программное
	// (e.cfg.MicGain). Аппаратное усиление меняется исключительно
	// SetMicrophoneGain-путём: явной конфигурацией (mic_gain из YAML/CLI
	// через Builder) или ручной CLI-командой «spotter gain» (SetMicGain).
	// Указатель различает явный ноль и отсутствие поля в старом файле.
	if loaded.MicGain != nil {
		v := *loaded.MicGain
		e.mu.Lock()
		e.cfg.MicGain = &v
		e.mu.Unlock()
		e.lg.Printf("[spotter] restored saved mic gain %d (software state only; hardware unchanged)", v)
	}
	if loaded.MinAmplitude > 0 {
		e.SetMinAmplitude(loaded.MinAmplitude)
	}
	e.SetDebug(loaded.Debug)
	return nil
}

func (e *Engine) State() State {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.state
}

// SetSuppressed is a legacy/manual gate. It cannot release a TTS/ASR lease
// or a hardware mic mute. New asynchronous users must AcquireSuppression.
func (e *Engine) SetSuppressed(suppressed bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.manualSuppressed = suppressed
	e.updateGateLocked()
}

// AcquireSuppression returns an idempotent release token for one TTS/ASR owner.
// Audio subscribers still receive PCM while detection is suppressed (not muted).
func (e *Engine) AcquireSuppression() func() {
	e.mu.Lock()
	e.suppressions++
	e.updateGateLocked()
	e.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			e.mu.Lock()
			e.suppressions--
			e.updateGateLocked()
			e.mu.Unlock()
		})
	}
}

// SetMicMuted is independent of TTS/ASR suppression. Muted PCM is neither
// detected, retained in pre-roll, nor forwarded to ASR subscribers.
func (e *Engine) SetMicMuted(muted bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.micMuted == muted {
		return
	}
	e.micMuted = muted
	e.resetProcessingLocked()
	if muted {
		e.micUnmuted = make(chan struct{})
		if e.captureCancel != nil {
			e.captureCancel()
		}
		// Do not leave pre-mute audio in subscriber queues.
		for _, ch := range e.audioSubs {
		drain:
			for {
				select {
				case <-ch:
				default:
					break drain
				}
			}
		}
	} else {
		close(e.micUnmuted)
		e.micUnmuted = nil
	}
	e.updateGateLocked()
}
func (e *Engine) MicMuted() bool { e.mu.RLock(); defer e.mu.RUnlock(); return e.micMuted }
func (e *Engine) updateGateLocked() {
	previous := e.state
	switch {
	case !e.cfg.Enabled:
		e.state = StateDisabled
	case e.micMuted || e.manualSuppressed || e.suppressions > 0:
		e.state = StateSuppressed
	default:
		e.state = StateListening
	}
	if previous != e.state {
		e.resetProcessingLocked()
	}
}
func (e *Engine) resetProcessingLocked() {
	if e.wakeReset != nil {
		e.wakeReset()
	}
	clear(e.pcmRing)
	clear(e.preRollBytes)
	clear(e.cmnMean)
	e.ringPos, e.samplesInRing, e.preRollHead = 0, 0, 0
	e.scorer.Reset()
	if e.phonetic != nil {
		e.phonetic.Reset()
	}
	if e.model != nil {
		e.model.Reset()
	}
}

func (e *Engine) SetOnWakeWord(fn func(ev WakeWordEvent)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.onWakeWord = fn
}

// SetOnAECStateChange registers a listener notified whenever active AEC usage changes.
func (e *Engine) SetOnAECStateChange(fn func(active bool)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.onAECChange = fn
}

func (e *Engine) Events() <-chan WakeWordEvent {
	return e.events
}

// SubscribeAudio регистрирует слушателя аудиопотока микрофона (например, для ASR распознавания речи).
// Возвращает канал с чанками 16кГц 16-бит моно PCM (по 320 байт) и функцию отписки.
func (e *Engine) SubscribeAudio() (<-chan []byte, func()) {
	e.mu.Lock()
	defer e.mu.Unlock()

	ch := make(chan []byte, 64)
	e.audioSubs = append(e.audioSubs, ch)

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			e.mu.Lock()
			defer e.mu.Unlock()
			for i, sub := range e.audioSubs {
				if sub == ch {
					e.audioSubs = append(e.audioSubs[:i], e.audioSubs[i+1:]...)
					close(ch)
					break
				}
			}
		})
	}
	return ch, unsub
}

// Start запускает непрерывный захват микрофона и распознавание в фоне.
func (e *Engine) Start(ctx context.Context) error {
	e.mu.Lock()
	cfg := e.cfg
	if e.runDone != nil {
		e.mu.Unlock()
		return errors.New("spotter: already started")
	}
	if err := ctx.Err(); err != nil {
		e.mu.Unlock()
		return err
	}
	if !cfg.Enabled {
		e.mu.Unlock()

		e.lg.Printf("[spotter] neural spotter is disabled in config")
		return nil
	}

	if e.streamAdapter == nil || !e.streamAdapter.CaptureAvailable() {
		e.mu.Unlock()
		e.lg.Printf("[spotter] audio capture not available, spotter idle")
		return errors.New("spotter: audio capture not available")
	}

	// Производный контекст: Stop() корректно останавливает захват микрофона,
	// даже если внешний ctx не отменен.
	runCtx, runCancel := context.WithCancel(ctx)
	e.runCancel = runCancel
	done := make(chan struct{})
	e.runDone = done

	e.updateGateLocked()
	e.mu.Unlock()

	e.lg.Printf("[spotter] starting pure-Go wake-word spotter (keyword: %q, sensitivity: %s, threshold: %.2f)",
		cfg.Keyword, cfg.Sensitivity, cfg.Threshold)

	go func() {
		defer func() {
			e.mu.Lock()
			e.runCancel, e.runDone = nil, nil
			e.captureCancel = nil
			prevAEC := e.aecActive
			e.aecActive = false
			cb := e.onAECChange
			e.state = StateDisabled
			e.resetProcessingLocked()
			close(done)
			e.mu.Unlock()
			if prevAEC && cb != nil {
				cb(false)
			}
		}()
		for {
			select {
			case <-runCtx.Done():
				return
			default:
			}

			e.mu.Lock()
			if ready := e.micUnmuted; ready != nil {
				e.mu.Unlock()
				select {
				case <-runCtx.Done():
					return
				case <-ready:
					continue
				}
			}
			captureCtx, cancelCapture := context.WithCancel(runCtx)
			e.captureCancel = cancelCapture
			e.mu.Unlock()

			var (
				stream    io.ReadCloser
				aecActive bool
				err       error
			)
			if !cfg.DisableAEC {
				if aecCtl, ok := e.streamAdapter.(adapters.AECCaptureController); ok && aecCtl.AECCaptureAvailable() {
					stream, aecActive, err = aecCtl.StartAECCapture(captureCtx, 16000, 1)
				}
			}
			if stream == nil && err == nil {
				stream, err = e.streamAdapter.StartCapture(captureCtx, 16000, 1)
			}
			if err != nil {
				interrupted := captureCtx.Err() != nil
				cancelCapture()
				if interrupted {
					continue
				}
				e.lg.Printf("[spotter] mic capture start error: %v, retrying in 2s", err)
				select {
				case <-runCtx.Done():
					return
				case <-time.After(2 * time.Second):
					continue
				}
			}

			e.lg.Printf("[spotter] microphone stream connected (aec=%v), listening for %q...", aecActive, cfg.Keyword)
			e.mu.Lock()
			prevAEC := e.aecActive
			e.aecActive = aecActive
			cb := e.onAECChange
			e.resetProcessingLocked() // A reconnected stream has no contiguous acoustic history.
			e.mu.Unlock()
			if prevAEC != aecActive && cb != nil {
				cb(aecActive)
			}
			// Stop and normal EOF share ownership of this single close.
			closeStream := sync.OnceFunc(func() { _ = stream.Close() })
			stopClose := context.AfterFunc(captureCtx, closeStream)
			err = e.readPCM(captureCtx, stream)
			stopClose()
			closeStream()
			interrupted := captureCtx.Err() != nil
			cancelCapture()

			if runCtx.Err() != nil {
				return
			}
			if interrupted {
				e.setCaptureAEC(false)
				continue
			}
			if err != nil {
				e.lg.Printf("[spotter] stream error: %v, reconnecting mic in 1s", err)
				select {
				case <-runCtx.Done():
					return
				case <-time.After(time.Second):
				}
			}
		}
	}()

	return nil
}

// ProcessStream выполняет потоковый анализ поступающего PCM 16kHz звука.
func (e *Engine) ProcessStream(ctx context.Context, r io.Reader) error {
	if closer, ok := r.(io.Closer); ok {
		closed := make(chan struct{})
		stop := context.AfterFunc(ctx, func() {
			defer close(closed)
			_ = closer.Close()
		})
		defer func() {
			if !stop() {
				<-closed
			}
		}()
	}
	return e.readPCM(ctx, r)
}

func (e *Engine) syncAECState(r io.Reader) {
	sr, ok := r.(interface{ AECActive() bool })
	if !ok {
		return
	}
	e.setCaptureAEC(sr.AECActive())
}

func (e *Engine) setCaptureAEC(active bool) {
	e.mu.Lock()
	changed := e.aecActive != active
	e.aecActive = active
	cb := e.onAECChange
	e.mu.Unlock()
	if changed {
		e.lg.Printf("[spotter] AEC runtime state updated (aec=%v)", active)
		if cb != nil {
			cb(active)
		}
	}
}

func (e *Engine) readPCM(ctx context.Context, r io.Reader) error {
	chunkBytes := make([]byte, 320) // 160 сэмплов (10 мс)

	// Пропускаем первые 200 мс (20 чанков) для стабилизации переходных процессов PDM-микрофонов
	for i := 0; i < 20; i++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		_, err := io.ReadFull(r, chunkBytes)
		e.syncAECState(r)
		if err != nil {
			return err
		}
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		_, err := io.ReadFull(r, chunkBytes)
		e.syncAECState(r)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		e.ProcessChunk(chunkBytes)
	}
}

// ProcessChunk обрабатывает один 10-мс чанк звука (160 сэмплов S16_LE = 320 байт).
func (e *Engine) ProcessChunk(chunkBytes []byte) (detected bool, score float32) {
	if len(chunkBytes) != 320 {
		return false, 0
	}
	e.mu.Lock()
	if e.wakeFeed != nil && !e.micMuted && e.cfg.Enabled && e.state == StateListening {
		if e.wakeReset != nil {
			e.wakeFeed(chunkBytes)
		} else {
			// Legacy observers may query the engine from inside their callback.
			feed := e.wakeFeed
			e.mu.Unlock()
			feed(chunkBytes)
			e.mu.Lock()
		}
	}
	defer e.mu.Unlock()
	if e.micMuted || !e.cfg.Enabled {
		return false, 0
	}
	// Keep mic-mute and forwarding under the same gate lock. Each subscriber
	// owns its bytes; mutating one subscription cannot race another.
	for _, sub := range e.audioSubs {
		// All producers hold mu. A receiver can only make more room.
		if len(sub) < cap(sub) {
			sub <- append([]byte(nil), chunkBytes...)
		}
	}

	// 1. Запись в буфер пре-ролла
	copy(e.preRollBytes[e.preRollHead:], chunkBytes)
	e.preRollHead = (e.preRollHead + len(chunkBytes)) % len(e.preRollBytes)

	// Если подавлен (например, играет речь Алисы или идет сессия ASR), пропускаем вычисления нейросети
	if e.state == StateSuppressed || e.state == StateDisabled {
		return false, 0
	}

	// Keep shared capture available for the manual session and opt-in DTW
	// even when the built-in keyword detector has no model.
	if e.model == nil && e.cfg.Backend != "phonetic" {
		return false, 0
	}

	// 2. Распаковка S16_LE в int16 кольцевой буфер
	numSamples := len(chunkBytes) / 2
	for i := 0; i < numSamples; i++ {
		sample := int16(binary.LittleEndian.Uint16(chunkBytes[i*2:]))
		e.pcmRing[e.ringPos] = sample
		e.ringPos = (e.ringPos + 1) % len(e.pcmRing)
	}
	e.samplesInRing += numSamples

	// 3. Вычисление кадра при накоплении 400 сэмплов (25 мс)
	if e.samplesInRing >= 400 {
		readStart := (e.ringPos - 400 + len(e.pcmRing)) % len(e.pcmRing)
		prevIdx := (readStart - 1 + len(e.pcmRing)) % len(e.pcmRing)
		prevSample := float32(e.pcmRing[prevIdx])
		var maxPeak int32
		for n := 0; n < 400; n++ {
			idx := (readStart + n) % len(e.pcmRing)
			s := e.pcmRing[idx]
			absS := int32(s)
			if absS < 0 {
				absS = -absS
			}
			if absS > maxPeak {
				maxPeak = absS
			}
			current := float32(s)
			// Pre-emphasis фильтр: y[n] = x[n] - preemph*x[n-1]
			val := current - e.preemphCoeff*prevSample
			prevSample = current
			// Окно Хэмминга (предвычислено: иначе ~16k math.Cos/с на ARM)
			e.frameBuf[n] = val * e.hamming[n]
		}
		for n := 400; n < 512; n++ {
			e.frameBuf[n] = 0 // Zero-padding до 512
		}

		// Спектр мощности (257 бинов)
		e.fft.ComputePowerSpectrum(e.frameBuf, e.powerBuf)

		// 40 каналов Log-Mel энергий
		e.mel.ExtractLogMel(e.powerBuf, e.melBuf)

		now := time.Now()
		useNeural := e.cfg.Backend != "phonetic" && e.model != nil && e.model.Metadata().Kind == nnet.ModelKindTrained

		var rawProb float32
		if e.model != nil && e.model.ExpectsRawMel() {
			rawProb = e.model.Predict(e.melBuf)
		}

		// Фонетический последовательный распознаватель («Алиса», «Яндекс»)
		var phoneticTrig bool
		var pScore float32
		if !useNeural && e.phonetic != nil {
			phoneticTrig, pScore = e.phonetic.ProcessFrame(e.melBuf, now)
		}

		// CMN: поддерживается для эвристических/фонетических моделей и сброса состояния
		for m := 0; m < 40; m++ {
			if e.cmnMean[m] == 0 {
				e.cmnMean[m] = e.melBuf[m]
			} else {
				e.cmnMean[m] = 0.99*e.cmnMean[m] + 0.01*e.melBuf[m]
			}
			e.melBuf[m] -= e.cmnMean[m]
		}

		if e.model != nil && !e.model.ExpectsRawMel() {
			rawProb = e.model.Predict(e.melBuf)
		}
		neuralTrig, smoothScore := e.scorer.AddPosterior(rawProb, now)

		minAmp := e.cfg.MinAmplitude
		if minAmp <= 0 {
			minAmp = 250
		}

		var activated bool
		if useNeural {
			score = smoothScore
			activated = neuralTrig && maxPeak > int32(minAmp) && score >= e.cfg.Threshold
		} else {
			if phoneticTrig {
				score = 0.80*pScore + 0.20*smoothScore
			} else {
				score = pScore
				if smoothScore > score && smoothScore <= e.cfg.Threshold {
					score = smoothScore
				}
			}
			// Фонетический режим требует прохождения [A -> L -> I -> S -> A] и уровня речи
			activated = phoneticTrig && maxPeak > int32(minAmp) && score >= e.cfg.Threshold
		}

		e.samplesInRing -= 160 // advance even when this frame triggers
		if activated {
			e.state = StateDetected
			e.lg.Printf("[spotter] WAKE-WORD DETECTED: %q (score=%.3f, threshold=%.2f, peak=%d)",
				e.cfg.Keyword, score, e.cfg.Threshold, maxPeak)

			preRollCopy := make([]byte, len(e.preRollBytes))
			copy(preRollCopy, e.preRollBytes[e.preRollHead:])
			copy(preRollCopy[len(e.preRollBytes)-e.preRollHead:], e.preRollBytes[:e.preRollHead])

			ev := WakeWordEvent{
				Keyword:      e.cfg.Keyword,
				Confidence:   score,
				Timestamp:    now,
				PreRollAudio: preRollCopy,
			}

			cb := e.onWakeWord
			if cb != nil {
				go cb(ev)
			}

			select {
			case e.events <- ev:
			default:
			}

			// Возвращаемся в режим прослушивания
			e.state = StateListening
			return true, score
		}

	}

	return false, score
}
