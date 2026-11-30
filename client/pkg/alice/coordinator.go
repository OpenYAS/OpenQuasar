// Package alice реализует высокоуровневый координатор голосового ассистента Алиса
// в OpenQuasar (эквивалент демона aliced).
package alice

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"openquasar/client/adapters"
	"openquasar/client/pkg/alarms"
	"openquasar/client/pkg/bluetooth"
	"openquasar/client/pkg/media"
	"openquasar/client/pkg/paths"
	"openquasar/client/pkg/spotter"
	"openquasar/client/pkg/yandexmusic"
	"openquasar/compatibility/speechkit"
	"openquasar/compatibility/uniproxy"
)

type SpotterService interface {
	SetSuppressed(suppressed bool)
	SubscribeAudio() (<-chan []byte, func())
}

// ASRProvider определяет независимый интерфейс распознавания речи для голосового ассистента.
type ASRProvider interface {
	Name() string
	Recognize(ctx context.Context, pcmData []byte) (string, error)
}

// StreamingASRProvider потоково передаёт PCM16LE по мере захвата и при
// поддержке бэкенда сообщает промежуточные гипотезы распознавания.
type StreamingASRProvider interface {
	ASRProvider
	RecognizeStream(ctx context.Context, pcm io.Reader, onPartial func(string)) (string, error)
}

// RadioStarter provides voice lookup and playback of saved internet radio stations.
type RadioStarter interface {
	PlayRadioByName(ctx context.Context, query string) (string, error)
}

// VoiceSkillHandler processes optional local voice skills (weather, calc, lists, notes, custom phrases).
type VoiceSkillHandler interface {
	HandleVoiceQuery(ctx context.Context, text string) (reply string, handled bool, err error)
}

// Coordinator управляет диалоговыми сессиями, директивами и звуковым вводом/выводом.
type Coordinator struct {
	client            *uniproxy.Client
	audio             adapters.AudioAdapter
	stream            adapters.AudioStreamAdapter
	led               adapters.LEDAdapter
	spotter           SpotterService
	timers            *alarms.TimerManager
	media             *media.MediaPlayer
	spotify           adapters.PlaybackAddon // опциональное дополнение плеера (Spotify и др.)
	volumeStep        int
	defaultSnoozeSec  int
	vadSilenceChunks  int
	musicProvider     string // "yandex" | "spotify" (id дополнения)
	ttsProvider       string // "uniproxy" | "speechkit" | "openquasar-server" | "earcon" | "none"
	musicToken        string
	asrProvider       string      // "uniproxy" | "none"
	asrClient         ASRProvider // опциональный локальный/внешний ASR движок
	lastUserQuery     string
	lastReply         string // последний ответ Алисы (для «повтори» / «скажи ещё раз»)
	ipc               *IPCServer
	lg                *log.Logger
	mu                sync.Mutex
	streams           map[uint32]*ttsStream
	rejectedStreams   map[uint32]bool
	finishedTTS       map[uint32]struct{} // завершённые TTS-стримы: поздние фрагменты не создают зомби
	abandonedTTS      map[ttsKey]struct{}
	ttsResults        map[ttsKey]*ttsResult
	ttsFinished       []ttsKey
	ttsOrder          uint64
	ttsChanged        chan struct{}
	ttsPending        *ttsStream
	ttsPlaying        *ttsStream
	ttsWorker         bool
	ttsWorkers        sync.WaitGroup
	stopContext       func() bool
	closeDone         chan struct{}
	ctx               context.Context
	suppressionMu     sync.Mutex
	suppressions      int
	suppressionDelay  time.Duration
	clock             Clock // подменяемые часы (pacing uplink; тесты — fake)
	micMuted          bool
	closed            bool
	ledFlashSeq       uint64
	ledFlashTimer     *time.Timer
	voiceCancel       context.CancelFunc
	voiceDone         chan struct{}
	voiceSpeaking     bool
	voiceAfterCapture bool
	voiceRestart      *spotter.WakeWordEvent
	activeVoiceStream uint32        // поток ASR, открытый в данный момент (1)
	voiceEOS          chan struct{} // закрывается при серверном EOS голосового потока
	directiveHook     func(uniproxy.Directive)
	bluetooth         *bluetooth.Manager
	bluetoothEnabled  bool
	radio             RadioStarter
	smartHomeHandler  VoiceSkillHandler
	skillHandler      VoiceSkillHandler
	speechKit         *speechkit.Client
	assistantPolicy   AssistantPolicy
	assistantGateway  AssistantGateway
	assistantPlugins  PluginCommands
	assistantAliases  map[string]string
	assistantSession  string
	assistantTurn     *assistantTurn
	lastVoiceTurn     *VoiceTurnMetrics
	savedMuteVol      int
	savedMuteVolKnown bool
}

const (
	maxTTSStreams     = 2
	maxTTSBytes       = 8 << 20
	ttsCollectTimeout = 5 * time.Second
)

type ttsKey struct {
	ref string
	id  uint32
}

type ttsResult struct {
	order        uint64
	announcement string
	done         chan struct{}
	err          error
}

type ttsStream struct {
	id         uint32
	ref        string
	format     string
	ctx        context.Context
	result     *ttsResult
	inputErr   error
	buf        bytes.Buffer
	done       chan struct{}
	ended      bool
	started    bool
	cancel     context.CancelCauseFunc
	expiry     *time.Timer
	playCancel context.CancelCauseFunc
	opus       *opusTTSPlayback // потоковый Opus-путь (задача 12.3); nil = PCM-путь
	progress   chan struct{}
}

func NewCoordinator(
	client *uniproxy.Client,
	audio adapters.AudioAdapter,
	stream adapters.AudioStreamAdapter,
	led adapters.LEDAdapter,
	lg *log.Logger,
) *Coordinator {
	if audio == nil {
		audio = adapters.NoopAudio{}
	}
	if stream == nil {
		stream = adapters.NoopAudioStream{}
	}
	if led == nil {
		led = adapters.NoopLED{}
	}
	if lg == nil {
		lg = log.Default()
	}

	c := &Coordinator{
		client:           client,
		audio:            audio,
		stream:           stream,
		led:              led,
		lg:               lg,
		ipc:              NewIPCServer(fmt.Sprintf("127.0.0.1:%d", paths.AlicedIPCPort), lg),
		streams:          make(map[uint32]*ttsStream),
		rejectedStreams:  make(map[uint32]bool),
		finishedTTS:      make(map[uint32]struct{}),
		ctx:              context.Background(),
		suppressionDelay: 1500 * time.Millisecond,
		clock:            realClock{},
		ttsResults:       make(map[ttsKey]*ttsResult),
		ttsChanged:       make(chan struct{}),
		closeDone:        make(chan struct{}),
		ttsProvider:      "none",
		asrProvider:      "none",
	}

	if client != nil {
		c.ttsProvider = "uniproxy"
		c.asrProvider = "uniproxy"
	}

	// Регистрация обработчиков входящих данных от UniProxy (если клиент задан)
	if client != nil {
		client.SetOnDirective(c.handleDirective)
		client.SetOnAudioChunk(c.handleAudioChunk)
		client.SetOnStreamControl(c.handleStreamControl)
		client.SetOnASRResult(c.handleASRResult)
		client.SetOnTTSSpeakEvent(func(ev uniproxy.ServerEvent) {
			format := ev.TTSFormat
			if format == "" {
				format = "audio/opus"
			}
			if strings.Contains(strings.ToLower(format), "pcm") && !strings.Contains(format, "channels=") {
				format += ";channels=1"
			}
			c.announceTTS(nil, ev.StreamID, format, ev.RefMessageID, ev.MessageID)
		})
		client.SetOnDisconnect(c.onDisconnect)
	}

	return c
}

// Start запускает цикл подключения UniProxy и локальный ASIO IPC сервер (127.0.0.1:9875).
func (c *Coordinator) Start(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.stopContext != nil {
		return
	}
	c.ctx = ctx
	if c.ipc != nil {
		if err := c.ipc.Start(); err != nil {
			c.lg.Printf("[alice] aliced IPC server warning: %v", err)
		}
	}
	c.stopContext = context.AfterFunc(ctx, func() { _ = c.Close() })
	if c.client != nil {
		c.client.Start(ctx)
	}
}

func (c *Coordinator) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		<-c.closeDone
		return nil
	}
	c.closed = true
	if c.ledFlashTimer != nil {
		c.ledFlashTimer.Stop()
		c.ledFlashTimer = nil
	}
	c.cancelAssistantLocked()
	if c.stopContext != nil {
		c.stopContext()
	}
	if c.voiceCancel != nil {
		c.voiceCancel()
	}
	voiceDone := c.voiceDone
	c.voiceRestart = nil
	c.cancelTTSLocked(context.Canceled)
	c.mu.Unlock()

	if c.client != nil {
		_ = c.client.Close()
	}
	if c.ipc != nil {
		_ = c.ipc.Close()
	}
	if voiceDone != nil {
		<-voiceDone
	}
	c.ttsWorkers.Wait()
	close(c.closeDone)
	return nil
}

func (c *Coordinator) onDisconnect() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.voiceCancel != nil && c.asrProvider == "uniproxy" &&
		(c.assistantPolicy.Mode == "" || c.assistantPolicy.Mode == OriginalAlice) {
		c.voiceCancel()
	}
	c.cancelTTSLocked(uniproxy.ErrDisconnected)
	clear(c.finishedTTS)
	clear(c.ttsResults)
	clear(c.abandonedTTS)
	c.ttsFinished = nil
}

// SetTimerManager регистрирует подсистему таймеров и будильников.
func (c *Coordinator) SetTimerManager(tm *alarms.TimerManager) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.timers = tm
}

// SetMediaPlayer регистрирует медиаплеер.
func (c *Coordinator) SetMediaPlayer(mp *media.MediaPlayer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.media = mp
}

// SetSpotter регистрирует споттер для временного подавления во время речи.
func (c *Coordinator) SetSpotter(s SpotterService) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.spotter = s
}

// SetBluetoothManager регистрирует подсистему Bluetooth.
func (c *Coordinator) SetBluetoothManager(bt *bluetooth.Manager) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bluetooth = bt
	if bt != nil {
		c.bluetoothEnabled = true
	}
}

// SetBluetoothEnabled устанавливает статус доступности Bluetooth из настроек.
func (c *Coordinator) SetBluetoothEnabled(enabled bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bluetoothEnabled = enabled
}

// SetRadioStarter attaches an internet radio player for local "включи радио ..." intents.
func (c *Coordinator) SetRadioStarter(r RadioStarter) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.radio = r
}

// SetSkillHandler attaches local built-in skills (weather, calculator, lists, notes, custom phrases).
func (c *Coordinator) SetSkillHandler(h VoiceSkillHandler) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.skillHandler = h
}

// SetSmartHomeHandler attaches an authorized smart-home voice handler (e.g. server Home Assistant bridge).
func (c *Coordinator) SetSmartHomeHandler(h VoiceSkillHandler) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.smartHomeHandler = h
}

// SetSpotify регистрирует дополнение музыкального плеера (Spotify и др.).
// Устаревшее имя: используйте SetPlaybackAddon.
func (c *Coordinator) SetSpotify(a adapters.PlaybackAddon) {
	c.SetPlaybackAddon(a)
}

// SetPlaybackAddon регистрирует опциональное дополнение плеера (adapters.PlaybackAddon).
func (c *Coordinator) SetPlaybackAddon(a adapters.PlaybackAddon) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.spotify = a
}

// SetMusicProvider задает основной источник музыки (id дополнения, напр. "spotify").
func (c *Coordinator) SetMusicProvider(provider string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if provider != "" {
		c.musicProvider = strings.ToLower(provider)
	}
}

func (c *Coordinator) SetMusicToken(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.musicToken = token
}

// SetDefaultSnoozeSec configures the fallback snooze duration in seconds
// used when voice snooze commands do not specify an interval.
func (c *Coordinator) SetDefaultSnoozeSec(sec int) {
	if sec < 60 {
		sec = 60
	} else if sec > 3600 {
		sec = 3600
	}
	c.mu.Lock()
	c.defaultSnoozeSec = sec
	c.mu.Unlock()
}

// DefaultSnoozeSec returns the configured fallback snooze duration (default 600s).
func (c *Coordinator) DefaultSnoozeSec() int {
	c.mu.Lock()
	sec := c.defaultSnoozeSec
	c.mu.Unlock()
	if sec <= 0 {
		return 600
	}
	return sec
}

// SetTTSProvider задает активный движок синтеза речи ("uniproxy" | "speechkit" | "openquasar-server" | "earcon" | "none").
func (c *Coordinator) SetTTSProvider(p string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ttsProvider = strings.ToLower(strings.TrimSpace(p))
}

// TTSProvider возвращает текущий движок синтеза речи.
func (c *Coordinator) TTSProvider() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ttsProvider
}

// SetASRProvider задает активный движок распознавания речи ("uniproxy" | "none").
func (c *Coordinator) SetASRProvider(p string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asrProvider = strings.ToLower(strings.TrimSpace(p))
}

// ASRProvider возвращает текущий движок распознавания речи.
func (c *Coordinator) ASRProvider() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.asrProvider
}

// SetASRClient подключает локальный/внешний движок распознавания речи.
func (c *Coordinator) SetASRClient(asr ASRProvider) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asrClient = asr
}

// SetSpeechKit подключает официальный клиент синтеза речи Yandex Cloud SpeechKit HTTP REST.
func (c *Coordinator) SetSpeechKit(sk *speechkit.Client) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.speechKit = sk
}

// synthesizeAndPlay выполняет синтез речи согласно c.ttsProvider и воспроизводит аудио.
func (c *Coordinator) synthesizeAndPlay(ctx context.Context, text string) error {
	c.mu.Lock()
	ttsMode := c.ttsProvider
	sk := c.speechKit
	client := c.client
	gateway := c.assistantGateway
	profile := c.assistantPolicy.Profile
	speakPolicy := c.assistantPolicy.Speak
	c.mu.Unlock()

	if ttsMode == "none" {
		c.lg.Printf("[alice] TTS is disabled (tts_provider=none), skipping speech synthesis")
		return nil
	}

	if ttsMode == "earcon" {
		if c.stream != nil {
			return c.playEarconWithTrace(ctx, "activation")
		}
		return nil
	}

	if ttsMode == "openquasar-server" {
		return c.playGatewayText(ctx, gateway, profile, text)
	}

	if ttsMode == "speechkit" {
		if sk == nil {
			return errors.New("speechkit TTS requested but speechkit client is not configured")
		}
		// Потоковый путь: SynthesizeReader отдаёт непрерывный LPCM-поток
		// (память O(размера буфера читателя), а не всего ответа), который
		// сразу идёт в YASS PlayReader → ALSA. Ответ больше лимита мягко
		// обрезается на EOF лимит-ридера.
		body, err := sk.SynthesizeReader(ctx, speechkit.SynthesizeRequest{Text: text})
		if err != nil {
			return fmt.Errorf("speechkit synthesis failed: %w", err)
		}
		defer body.Close()
		return c.playStreamWithTrace(ctx, body, "audio/x-pcm;rate=48000;channels=1")
	}

	// Default: uniproxy
	if client != nil {
		ref, lifetime, err := client.RequestTTSWithReference(ctx, text)
		if err != nil {
			return err
		}
		return c.waitReplyTTS(ctx, lifetime, ref, 15*time.Second, 0)
	}
	if ttsMode == "" && speakPolicy && gateway != nil {
		return c.playGatewayText(ctx, gateway, profile, text)
	}

	return errors.New("uniproxy TTS requested but uniproxy client is not connected")
}

// See local_commands.go for handleLocalVoiceCommand and parsers.

// SetOnDirectiveHook регистрирует внешний перехватчик директив (для SDK плагинов).
func (c *Coordinator) SetOnDirectiveHook(fn func(uniproxy.Directive)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.directiveHook = fn
}

// suspendMedia безопасно приостанавливает медиаплеер (чтение c.media под mu)
// и возвращает функцию-релиз для восстановления воспроизведения.
func (c *Coordinator) suspendMedia() func() {
	c.mu.Lock()
	media := c.media
	c.mu.Unlock()
	if media == nil {
		return func() {}
	}
	return media.Suspend()
}

// execPlaybackAction исполняет быструю плеерную команду через дополнение
// (Spotify и др.). Возвращает true, если команда распознана и исполнена.
func (c *Coordinator) execPlaybackAction(action string) bool {
	if action == "" {
		return false
	}
	c.mu.Lock()
	addon := c.spotify
	c.mu.Unlock()
	if addon == nil {
		return false
	}

	c.lg.Printf("[alice] local fast playback command: %s", action)
	switch action {
	case adapters.AddonActionNext:
		_ = addon.Next()
	case adapters.AddonActionPrevious:
		_ = addon.Prev()
	case adapters.AddonActionPause:
		_ = addon.Pause()
	case adapters.AddonActionResume:
		_ = addon.Play()
	case adapters.AddonActionStop:
		_ = addon.Stop()
	case adapters.AddonActionRestart:
		_ = addon.Seek(context.Background(), 0)
	default:
		return false
	}
	return true
}

// musicFallbackForPlus перехватывает отказ «нужна подписка Плюс»: если запрос
// был музыкальным, трек запускается через дополнение плеера (напр. Spotify).
func (c *Coordinator) musicFallbackForPlus(userQuery, replyText string) {
	if userQuery == "" || replyText == "" {
		return
	}
	if !strings.Contains(replyText, "подписку Плюс") && !strings.Contains(replyText, "подписка Плюс") {
		return
	}

	c.mu.Lock()
	addon := c.spotify
	prov := c.musicProvider
	c.mu.Unlock()
	if addon == nil {
		return
	}

	_, searchQ, explicit := addon.RouteUserQuery(userQuery)
	if searchQ == "" || (prov != addon.ID() && !explicit) {
		return
	}

	c.lg.Printf("[alice] Yandex Plus required for music, falling back to %s", addon.ID())
	go func() {
		_ = addon.PlayQuery(context.Background(), searchQ)
	}()
}

// repeatPattern — фразы «повтори / скажи ещё раз» (sanitizeVoiceText уже
// привел текст к нижнему регистру и убрал 'ё'/пунктуацию/«алиса»).
var repeatPattern = regexp.MustCompile(
	`^(?:повтори|повтори (?:еще раз|ответ|пожалуйста|что (?:ты )?(?:говорил|сказала))|скажи еще раз|что ты (?:сказала|говорила))$`)

// normalizePhrase — лёгкая нормализация голосовой фразы (нижний регистр,
// 'ё'→'е', пунктуация → пробелы, снятие «алиса»/«пожалуйста» по краям).
func normalizePhrase(text string) string {
	t := strings.ReplaceAll(strings.ToLower(text), "ё", "е")
	var b strings.Builder
	for _, r := range t {
		if unicode.IsPunct(r) {
			b.WriteRune(' ')
		} else {
			b.WriteRune(r)
		}
	}
	fields := strings.Fields(b.String())
	if len(fields) > 0 && fields[0] == "алиса" {
		fields = fields[1:]
	}
	if len(fields) > 0 && fields[len(fields)-1] == "пожалуйста" {
		fields = fields[:len(fields)-1]
	}
	return strings.Join(fields, " ")
}

// repeatLastReply локально повторяет последний ответ Алисы через RequestTTS / SpeechKit
// (паритет с оригинальным Quasar: «Алиса, повтори»). Возвращает текст, который
// был озвучен, — вызывающий показывает его в консоли/Glagol.
func (c *Coordinator) repeatLastReply(ctx context.Context) (string, error) {
	c.mu.Lock()
	reply := c.lastReply
	c.mu.Unlock()

	if reply == "" || reply == "(директива выполнена)" {
		reply = "Мне пока нечего повторить."
	}

	return reply, c.synthesizeAndPlay(ctx, reply)
}

func (c *Coordinator) askOriginal(ctx context.Context, text string, musicFallback bool) (string, error) {
	defer c.suspendPlayback()()

	c.mu.Lock()
	c.lastUserQuery = text
	c.mu.Unlock()

	if c.ipc != nil {
		c.ipc.BroadcastText(text)
	}

	// Анимация светодиодов: начало обработки запроса
	_ = c.led.SetRGB(100, 50, 255) // Фирменный фиолетовый цвет Алисы

	curVol, _ := c.audio.Volume()
	soundLevel := (curVol + 5) / 10
	if soundLevel <= 0 && curVol > 0 {
		soundLevel = 1
	}
	if soundLevel > 10 {
		soundLevel = 10
	}
	isMuted := c.speakerMuted(curVol)

	// В автономном локальном режиме (без UniProxy) обрабатываем локальные команды
	if c.client == nil {
		_ = c.led.SetRGB(0, 0, 0)
		_ = c.stream.PlayEarcon(ctx, "activation")
		return "(локальная команда принята)", nil
	}

	resp, err := c.client.SendTextInputWithState(ctx, text, soundLevel, isMuted)
	if err != nil {
		_ = c.led.SetRGB(255, 0, 0) // Ошибка
		return "", fmt.Errorf("alice request: %w", err)
	}

	// Возврат в обычное состояние светодиодов
	_ = c.led.SetRGB(0, 0, 0)

	replyText := resp.Text
	if replyText == "" {
		replyText = "(директива выполнена)"
	}

	c.lg.Printf("[alice] Alice replied (streamId: %d, hasAudio: %v)", resp.StreamID, resp.HasAudio)

	var playbackErr error
	if replyText != "" && replyText != "(директива выполнена)" {
		var textTTSGraceWait = 400 * time.Millisecond
		if resp.HasAudio || resp.StreamID != 0 {
			playbackErr = c.waitReplyTTS(ctx, resp.ConnectionContext(), resp.RefMessageID, 15*time.Second, resp.StreamID)
		} else if c.ttsProvider == "uniproxy" && resp.RefMessageID != "" {
			playbackErr = c.waitReplyTTS(ctx, resp.ConnectionContext(), resp.RefMessageID, textTTSGraceWait, 0)
			if errors.Is(playbackErr, errTTSAnnounceTimeout) && ctx.Err() == nil {
				playbackErr = c.synthesizeAndPlay(ctx, replyText)
			}
		} else {
			playbackErr = c.synthesizeAndPlay(ctx, replyText)
		}
		if musicFallback {
			c.musicFallbackForPlus(text, replyText)
		}
	}

	c.mu.Lock()
	c.lastReply = replyText
	c.mu.Unlock()

	return replyText, playbackErr
}

func (c *Coordinator) suspendPlayback() func() {
	releaseMedia := c.suspendMedia()
	c.mu.Lock()
	addon := c.spotify
	bt := c.bluetooth
	c.mu.Unlock()
	releaseAddon := func() {}
	if addon != nil {
		releaseAddon = addon.Suspend()
	}
	releaseBT := func() {}
	if bt != nil {
		releaseBT = bt.Suspend()
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			releaseBT()
			releaseAddon()
			releaseMedia()
		})
	}
}

// subscribeVoiceAudio subscribes to Spotter's shared PCM stream or opens direct
// capture when Spotter is absent. Subscribing before suppression/suspend prevents
// losing words spoken right after wakeword detection.
func (c *Coordinator) subscribeVoiceAudio(ctx context.Context, sp SpotterService, tag string) (<-chan []byte, func()) {
	if sp != nil {
		return sp.SubscribeAudio()
	}
	if c.stream == nil || !c.stream.CaptureAvailable() {
		return nil, nil
	}
	var (
		r   io.ReadCloser
		err error
	)
	if aecCtl, ok := c.stream.(adapters.AECCaptureController); ok && aecCtl.AECCaptureAvailable() {
		r, _, err = aecCtl.StartAECCapture(ctx, 16000, 1)
	} else {
		r, err = c.stream.StartCapture(ctx, 16000, 1)
	}
	if err != nil {
		c.lg.Printf("[alice] %s: direct capture start error: %v", tag, err)
		return nil, nil
	}
	ch := make(chan []byte, 64)
	var once sync.Once
	unsub := func() {
		once.Do(func() {
			_ = r.Close()
		})
	}
	go func() {
		defer close(ch)
		buf := make([]byte, 320)
		for {
			n, err := io.ReadFull(r, buf)
			if n > 0 {
				chunk := make([]byte, n)
				copy(chunk, buf[:n])
				select {
				case ch <- chunk:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	return ch, unsub
}

// OnWakeWord вызывается споттером при обнаружении ключевого слова («Алиса», «Яндекс»).
func (c *Coordinator) OnWakeWord(ev spotter.WakeWordEvent) {
	c.lg.Printf("[alice] WAKE-WORD ACTIVATED: %q (confidence=%.2f)", ev.Keyword, ev.Confidence)

	c.mu.Lock()
	sp := c.spotter
	muted := c.micMuted
	if gate, ok := sp.(interface{ MicMuted() bool }); ok {
		muted = muted || gate.MicMuted()
	}
	if c.closed || muted {
		c.mu.Unlock()
		return
	}
	if c.voiceCancel != nil {
		if c.voiceSpeaking || c.voiceAfterCapture || c.ttsPlaying != nil || c.assistantTurn != nil {
			c.voiceRestart = &ev
			c.voiceCancel()
		}
		c.mu.Unlock()
		return
	}
	client := c.client
	asrMode := c.asrProvider
	asrCli := c.asrClient
	voiceBudget := 40 * time.Second
	if mode := c.assistantPolicy.Mode; mode != "" && mode != OriginalAlice && (asrMode == "" || asrMode == "uniproxy") {
		if asrCli != nil {
			asrMode = "local"
		} else {
			asrMode = "none"
		}
	}
	if mode := c.assistantPolicy.Mode; mode != "" && mode != OriginalAlice {
		budget := c.assistantPolicy.Timeout
		if budget <= 0 {
			budget = 30 * time.Second
		}
		voiceBudget = max(voiceBudget, localUtteranceTimeout+localASRTimeout+budget)
	}
	voiceCtx, voiceCancel := context.WithTimeout(c.ctx, voiceBudget)
	c.voiceCancel = voiceCancel
	c.voiceDone = make(chan struct{})
	c.cancelTTSLocked(context.Canceled)
	c.mu.Unlock()

	// Если ASR отключен (asr_provider=none), воспроизводим сигнал под подавлением споттера и завершаем
	if asrMode == "none" {
		c.lg.Printf("[alice] wake word %q detected, but ASR is disabled (asr_provider=none)", ev.Keyword)
		release := c.acquireSuppression()
		releasePlayback := c.suspendPlayback()
		if c.stream != nil {
			_ = c.stream.PlayEarcon(voiceCtx, "activation")
		}
		releasePlayback()
		release()
		c.finishVoice(voiceCancel)
		return
	}

	// В автономном локальном режиме (без UniProxy или при локальном ASR движке)
	if client == nil || asrMode != "uniproxy" {
		c.runLocalVoicePipeline(voiceCtx, voiceCancel, ev, sp, asrCli)
		return
	}

	// Подписка на микрофон до suppression/suspend: приглушение медиаплееров не
	// должно терять начало пользовательской фразы сразу после ключевого слова.
	audioCh, unsub := c.subscribeVoiceAudio(voiceCtx, sp, "uniproxy voice")
	if audioCh == nil {
		c.lg.Printf("[alice] uniproxy voice: no microphone stream available")
		c.finishVoice(voiceCancel)
		return
	}
	stopCapture := func() {}
	if unsub != nil {
		stopCapture = sync.OnceFunc(unsub)
	}

	release := c.acquireSuppression()
	releasePlayback := c.suspendPlayback()
	go func() {
		defer c.finishVoice(voiceCancel)
		defer release()
		defer releasePlayback()
		defer stopCapture()

		var setupBuf bytes.Buffer
		stopCollect := make(chan struct{})
		collectDone := make(chan struct{})
		go func() {
			defer close(collectDone)
			for {
				select {
				case chunk, ok := <-audioCh:
					if !ok {
						return
					}
					if remaining := 8*32000 - setupBuf.Len(); remaining > 0 {
						setupBuf.Write(chunk[:min(remaining, len(chunk))])
					}
				case <-stopCollect:
					return
				}
			}
		}()

		_ = c.stream.StopPlayback()

		// 2. Световая индикация: фирменный фиолетовый цвет Алисы (слушает)
		_ = c.led.SetRGB(100, 50, 255)

		// 3. Воспроизведение двухтонального звукового сигнала активации (Earcon Chime)
		chimeCtx, chimeCancel := context.WithTimeout(voiceCtx, 2*time.Second)
		_ = c.stream.PlayEarcon(chimeCtx, "start")
		chimeCancel()

		curVol, _ := c.audio.Volume()
		soundLevel := (curVol + 5) / 10
		if soundLevel <= 0 && curVol > 0 {
			soundLevel = 1
		}
		if soundLevel > 10 {
			soundLevel = 10
		}
		isMuted := c.speakerMuted(curVol)

		// 4. Открываем сессию распознавания голоса в UniProxy ASR с актуальным состоянием устройства
		// Регистрируем активный голосовой поток для реакции на серверный EOS
		c.mu.Lock()
		c.activeVoiceStream = uniproxy.VoiceInputStreamID
		c.voiceEOS = make(chan struct{})
		eosCh := c.voiceEOS
		c.mu.Unlock()
		defer func() {
			c.mu.Lock()
			c.activeVoiceStream = 0
			c.voiceEOS = nil
			c.mu.Unlock()
		}()

		streamID, reqID, respCh, err := c.client.StartVoiceSession(voiceCtx, soundLevel, isMuted)
		if err != nil {
			close(stopCollect)
			<-collectDone
			stopCapture()
			c.lg.Printf("[alice] start voice session error: %v, falling back to prompt", err)
			askCtx, askCancel := context.WithTimeout(voiceCtx, 10*time.Second)
			defer askCancel()
			_, _ = c.Ask(askCtx, "Алиса")
			_ = c.led.SetRGB(0, 0, 0)
			return
		}

		session, err := c.client.VoiceSession(reqID)
		if err != nil {
			close(stopCollect)
			<-collectDone
			stopCapture()
			return
		}
		defer c.client.ReleaseVoiceSession(reqID)
		defer c.abandonTTSWait(reqID, 0, session.Context())

		// 5. Отправляем в поток накопленное аудио (pre-roll + речь во время
		// настройки) в ТЕМПЕ РЕАЛЬНОГО ВРЕМЕНИ — burst-отправка нескольких
		// секунд быстрее реального времени даёт пустой ASR (наблюдение
		// alice-emulator; задача 12.2 §5). Live-чанки ниже физически
		// ограничены темпом capture и уходят без задержек.
		// SpotterEnd (StreamControl{SpotterEnd}, protobuf 12.2) отделяет
		// фразу активации от команды пользователя.
		{
			close(stopCollect)
			<-collectDone
			paced := make([]byte, 0, len(ev.PreRollAudio)+setupBuf.Len())
			paced = append(paced, ev.PreRollAudio...)
			paced = append(paced, setupBuf.Bytes()...)
			if err := flushPacedAudio(voiceCtx, c.clock, func(chunk []byte) error {
				select {
				case <-eosCh:
					return errVoiceInputEnded
				default:
					return c.client.SendVoiceAudio(voiceCtx, reqID, streamID, chunk)
				}
			}, paced); err != nil {
				c.lg.Printf("[alice] paced audio flush stopped: %v", err)
			}
			select {
			case <-eosCh:
			default:
				_ = c.client.SendVoiceSpotterEnd(voiceCtx, reqID, streamID)
			}
		}

		c.lg.Printf("[alice] listening to user utterance (streaming mic to UniProxy stream %d, reqId: %s)...", streamID, reqID)

		silentSamples := 0
		spokenSamples := 0
		vadComplete := false
		maxUtteranceTimeout := time.After(7 * time.Second) // Максимум 7 секунд на фразу

	streamLoop:
		for {
			select {
			case <-voiceCtx.Done():
				break streamLoop
			case <-maxUtteranceTimeout:
				c.lg.Printf("[alice] utterance timeout (7s), closing voice stream")
				break streamLoop
			case <-eosCh:
				// Сервер сам определил конец фразы (endOfUtt + streamcontrol EOS):
				// завершаем передачу и ждем ответ, чтобы не слать бесполезные чанки.
				c.lg.Printf("[alice] server closed voice stream (EOS), waiting for response")
				break streamLoop

			case chunk, ok := <-audioCh:
				if !ok || len(chunk) == 0 {
					break streamLoop
				}

				// Ошибка отправки = соединение умерло: нет смысла стримить
				// дальше и копить зависшие goroutines (задача 12.2 §4.9).
				if sendErr := c.client.SendVoiceAudio(voiceCtx, reqID, streamID, chunk); sendErr != nil {
					c.lg.Printf("[alice] mic uplink send failed (stream %d): %v, stopping upload", streamID, sendErr)
					break streamLoop
				}

				// Voice Activity Detection (VAD)
				var maxAmp int32
				for i := 0; i < len(chunk)/2; i++ {
					s := int32(int16(binary.LittleEndian.Uint16(chunk[i*2:])))
					if s < 0 {
						s = -s
					}
					if s > maxAmp {
						maxAmp = s
					}
				}

				samples := len(chunk) / 2
				if maxAmp > 700 { // Уровень речи
					spokenSamples += samples
					silentSamples = 0
				} else {
					if spokenSamples >= 8000 { // 500 мс речи при 16 кГц
						silentSamples += samples
						if silentSamples >= 24000 { // 1.5 секунды устойчивой тишины
							vadComplete = true
							c.lg.Printf("[alice] end of utterance detected (silence after speech)")
							break streamLoop
						}
					}
				}
			}
		}

		// Отписываемся от микрофонного потока
		stopCapture()

		closeUplink := func(reason int32) {
			if err := session.Close(streamID, reason); err != nil {
				c.lg.Printf("[alice] close voice session failed (stream %d): %v", streamID, err)
			}
		}
		if voiceCtx.Err() == nil && vadComplete {
			closeUplink(int32(uniproxy.CloseReasonOK))
		} else {
			select {
			case <-voiceCtx.Done():
				closeUplink(int32(uniproxy.CloseReasonCancel))
				return
			case <-eosCh:
				closeUplink(int32(uniproxy.CloseReasonOK))
			case <-time.After(500 * time.Millisecond):
				closeUplink(int32(uniproxy.CloseReasonCancel))
			}
		}

		// Индикация: Алиса думает
		_ = c.led.SetRGB(150, 50, 255)

		// 8. Ожидаем распознанного ответа от Megamind
		select {
		case <-voiceCtx.Done():
			return
		case resp := <-respCh:
			if resp != nil {
				c.mu.Lock()
				c.lastUserQuery = resp.UserQuery
				addon := c.spotify
				c.mu.Unlock()

				if resp.UserQuery != "" && c.ipc != nil {
					c.ipc.BroadcastText(resp.UserQuery)
				}

				// Быстрая локальная обработка команд воспроизведения через дополнение
				// (плеерные фразы не требуют сетевого круга через Megamind)
				if addon != nil && resp.UserQuery != "" {
					action, _, _ := addon.RouteUserQuery(resp.UserQuery)
					if c.execPlaybackAction(action) {
						return
					}
				}

				if resp.Text != "" && resp.Text != "(директива выполнена)" {
					if c.ipc != nil {
						c.ipc.BroadcastText(resp.Text)
					}
					c.lg.Printf("[alice] received voice response")

					c.mu.Lock()
					c.lastReply = resp.Text
					c.mu.Unlock()

					c.setVoiceSpeaking(true)
					err := c.waitTTS(voiceCtx, session.Context(), resp.RefMessageID, 15*time.Second, resp.StreamID)
					c.setVoiceSpeaking(false)
					if err != nil {
						c.lg.Printf("[alice] response playback: %v", err)
					}

					// Перехват отказа подписки Плюс для запуска через дополнение плеера
					c.musicFallbackForPlus(resp.UserQuery, resp.Text)
				}
			}
		case <-time.After(12 * time.Second):
			c.lg.Printf("[alice] voice session response timeout")
			_ = c.led.SetRGB(255, 0, 0)
			select {
			case <-voiceCtx.Done():
			case <-time.After(500 * time.Millisecond):
			}
		}

		_ = c.led.SetRGB(0, 0, 0)
	}()
}

var errVoiceInputEnded = errors.New("alice: server ended voice input")

func (c *Coordinator) setVoiceSpeaking(speaking bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.voiceSpeaking = speaking
}

func (c *Coordinator) finishVoice(cancel context.CancelFunc) {
	cancel()
	c.mu.Lock()
	c.voiceCancel = nil
	c.voiceSpeaking = false
	c.voiceAfterCapture = false
	if c.voiceDone != nil {
		close(c.voiceDone)
		c.voiceDone = nil
	}
	restart := c.voiceRestart
	c.voiceRestart = nil
	c.mu.Unlock()
	if restart != nil {
		c.OnWakeWord(*restart)
	}
}

// WaitVoiceTurn blocks until the active voice session completes, or until ctx expires.
// Returns nil immediately if no voice session is active.
func (c *Coordinator) WaitVoiceTurn(ctx context.Context) error {
	c.mu.Lock()
	done := c.voiceDone
	c.mu.Unlock()
	if done == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return nil
	}
}

// LastReply returns the text of the most recent response spoken by Alice.
func (c *Coordinator) LastReply() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastReply
}

// LastUserQuery returns the text of the most recent user utterance recognized by ASR.
func (c *Coordinator) LastUserQuery() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastUserQuery
}

// Лимиты локального голосового пайплайна. Переменные пакета (а не const) —
// осознанный шов для регрессионных тестов: тесты подставляют короткие
// таймауты и пороги, не трогая production-значения.
var (
	// localUtteranceTimeout — максимальная длительность записи фразы.
	localUtteranceTimeout = 7 * time.Second
	// localVADSilenceChunks — тишину такой длины (в чанках по 10 мс) после
	// речи считаем концом фразы.
	localVADSilenceChunks = 120
	// localVADMinSpokenChunks — минимум громких чанков, чтобы считать фразу сказанной.
	localVADMinSpokenChunks = 30
	// localSpeechAmplitude — порог амплитуды PCM, различающий речь и тишину.
	localSpeechAmplitude = int32(700)
	// localASRTimeout — отдельный бюджет распознавания, независимый от
	// таймера записи.
	localASRTimeout = 10 * time.Second
)

// localUtteranceMaxBytes — жёсткий предел буфера записи: 7 секунд 16 кГц
// моно S16 (224 КБ). Буфер никогда не растёт сверх этого значения.
const localUtteranceMaxBytes = 7 * 32000

type localStreamResult struct {
	text string
	err  error
}

type localPCMStreamSession struct {
	cancel   context.CancelFunc
	pr       *io.PipeReader
	pw       *io.PipeWriter
	chunks   chan []byte
	feedDone chan struct{}
	asrDone  chan localStreamResult

	mu       sync.Mutex
	closed   bool
	waitOnce sync.Once
	res      localStreamResult
}

func startLocalPCMStreamSession(parent context.Context, preRoll []byte, provider StreamingASRProvider, lg *log.Logger) *localPCMStreamSession {
	asrCtx, cancel := context.WithTimeout(parent, localUtteranceTimeout+localASRTimeout)
	pr, pw := io.Pipe()
	preRollCopy := bytes.Clone(preRoll)
	s := &localPCMStreamSession{
		cancel:   cancel,
		pr:       pr,
		pw:       pw,
		chunks:   make(chan []byte, 512),
		feedDone: make(chan struct{}),
		asrDone:  make(chan localStreamResult, 1),
	}

	go func() {
		defer close(s.feedDone)
		remaining := localUtteranceMaxBytes
		writeChunk := func(data []byte) bool {
			if len(data) == 0 || remaining <= 0 {
				return remaining > 0
			}
			if len(data) > remaining {
				data = data[:remaining]
			}
			remaining -= len(data)
			for len(data) > 0 {
				n, err := pw.Write(data)
				data = data[n:]
				if err != nil {
					return false
				}
			}
			return true
		}

		if len(preRollCopy) > 0 && !writeChunk(preRollCopy) {
			return
		}
		for {
			select {
			case <-asrCtx.Done():
				_ = pw.CloseWithError(asrCtx.Err())
				return
			case chunk, ok := <-s.chunks:
				if !ok {
					_ = pw.Close()
					return
				}
				if !writeChunk(chunk) {
					return
				}
			}
		}
	}()

	go func() {
		var lastPartial string
		var partialCount int
		text, err := provider.RecognizeStream(asrCtx, pr, func(partial string) {
			if partial != "" && partial != lastPartial {
				lastPartial = partial
				partialCount++
				lg.Printf("[alice] local ASR partial (%s): count=%d chars=%d", provider.Name(), partialCount, len([]rune(partial)))
			}
		})
		if err != nil {
			_ = pr.CloseWithError(err)
		} else {
			_ = pr.Close()
		}
		s.asrDone <- localStreamResult{text: text, err: err}
	}()

	return s
}

func (s *localPCMStreamSession) enqueue(chunk []byte) {
	if s == nil || len(chunk) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	select {
	case s.chunks <- bytes.Clone(chunk):
	default:
	}
}

func (s *localPCMStreamSession) closeInput() {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		close(s.chunks)
	}
	s.mu.Unlock()
}

func (s *localPCMStreamSession) waitResult() localStreamResult {
	s.waitOnce.Do(func() {
		<-s.feedDone
		s.res = <-s.asrDone
		s.cancel()
	})
	return s.res
}

func (s *localPCMStreamSession) abort(err error) {
	if s == nil {
		return
	}
	if err == nil {
		err = context.Canceled
	}
	_ = s.pr.CloseWithError(err)
	_ = s.pw.CloseWithError(err)
	s.cancel()
	s.closeInput()
	_ = s.waitResult()
}

func (s *localPCMStreamSession) finish() (string, error) {
	s.closeInput()
	res := s.waitResult()
	return res.text, res.err
}

func (c *Coordinator) isVoiceMicMuted(sp SpotterService) bool {
	c.mu.Lock()
	muted := c.micMuted
	c.mu.Unlock()
	if gate, ok := sp.(interface{ MicMuted() bool }); ok {
		muted = muted || gate.MicMuted()
	}
	return muted
}

// runLocalVoicePipeline — автономная голосовая сессия без облачного UniProxy.
//
// Порядок критичен для сохранения начала фразы:
//
//	wakeword → SubscribeAudio (немедленно) → чтение PCM стартует сразу
//	    → StopPlayback / LED / Earcon — в ФОНОВОЙ горутине
//	    → потоковый ASR (если поддерживается) стартует параллельно с записью
//	    → VAD-финиш по тишине активен только после завершения earcon
//	    → локальный роутер → TTS
//
// Подписка создаётся через существующий SpotterEngine.SubscribeAudio() —
// вторая ALSA capture-сессия не открывается. Аудио, произнесённое во время
// earcon, накапливается/стримится наравне с остальным: периодов игнорирования PCM нет.
// Полноценного AEC нет — earcon может попасть в запись; без AEC это
// устранить нельзя, и программная фильтрация эха не заявляется.
func (c *Coordinator) runLocalVoicePipeline(voiceCtx context.Context, voiceCancel context.CancelFunc, ev spotter.WakeWordEvent, sp SpotterService, asrCli ASRProvider) {
	// ШАГ 1 — подписка немедленно: все последующие операции (suppression,
	// пауза медиа, индикация, earcon) выполняются, пока PCM уже поступает.
	audioCh, unsub := c.subscribeVoiceAudio(voiceCtx, sp, "local voice pipeline")
	if audioCh == nil {
		c.lg.Printf("[alice] local voice pipeline: no microphone stream available")
		c.finishVoice(voiceCancel)
		return
	}

	release := c.acquireSuppression()
	releasePlayback := c.suspendPlayback()

	c.mu.Lock()
	turnTrace := newVoiceTurnTrace(time.Now(), string(c.assistantPolicy.Mode), c.asrProvider, c.ttsProvider)
	c.mu.Unlock()
	if asrCli != nil && (turnTrace.asrProvider == "" || turnTrace.asrProvider == "uniproxy") {
		turnTrace.asrProvider = asrCli.Name()
	}
	voiceCtx = withVoiceTurnTrace(voiceCtx, turnTrace)

	go func() {
		outcome := "aborted"
		defer func() {
			c.recordVoiceTurn(turnTrace, outcome)
		}()
		defer c.finishVoice(voiceCancel)
		defer release()
		defer releasePlayback()
		stopCapture := sync.OnceFunc(unsub)
		defer stopCapture()
		defer func() { _ = c.led.SetRGB(0, 0, 0) }()

		// ШАГ 2 — индикация и earcon в фоновой горутине: приём PCM не
		// прерывается. readyCh закрывается, когда earcon завершён (успешно
		// или с ошибкой — обе ветки одинаково активируют VAD-финиш).
		earconDone := make(chan struct{})
		var readyCh <-chan struct{} = earconDone
		defer func() {
			voiceCancel()
			<-earconDone
		}()
		go func() {
			defer close(earconDone)
			_ = c.stream.StopPlayback()
			_ = c.led.SetRGB(100, 50, 255)
			chimeCtx, chimeCancel := context.WithTimeout(voiceCtx, 2*time.Second)
			_ = c.stream.PlayEarcon(chimeCtx, "start")
			chimeCancel()
		}()

		if c.isVoiceMicMuted(sp) || voiceCtx.Err() != nil {
			turnTrace.MarkVADEndpoint("muted")
			return
		}

		// ШАГ 3 — захват PCM с немедленным потоковым стримингом в ASR (если
		// провайдер поддерживает StreamingASRProvider) и жёстким лимитом буфера.
		var streamSess *localPCMStreamSession
		var recorded []byte
		capturedBytes := min(len(ev.PreRollAudio), localUtteranceMaxBytes)
		if capturedBytes > 0 {
			turnTrace.AddBytes(capturedBytes)
		}
		if streamProvider, ok := asrCli.(StreamingASRProvider); ok && asrCli != nil {
			streamSess = startLocalPCMStreamSession(voiceCtx, ev.PreRollAudio, streamProvider, c.lg)
			defer streamSess.abort(context.Canceled)
		} else {
			recorded = make([]byte, 0, localUtteranceMaxBytes)
			if len(ev.PreRollAudio) > 0 {
				recorded = append(recorded, ev.PreRollAudio[:capturedBytes]...)
			}
		}

		utteranceTimeout := time.NewTimer(localUtteranceTimeout)
		defer utteranceTimeout.Stop()

		silenceLimit := c.vadSilenceLimit()
		silenceChunks, spokenChunks := 0, 0

	recordLoop:
		for {
			select {
			case <-voiceCtx.Done():
				turnTrace.MarkVADEndpoint("aborted")
				c.lg.Printf("[alice] local voice: session context done, aborting recording")
				return // распознавание на отменённом контексте не запускаем
			case <-utteranceTimeout.C:
				if c.isVoiceMicMuted(sp) {
					turnTrace.MarkVADEndpoint("muted")
					return
				}
				turnTrace.MarkVADEndpoint("timeout")
				c.lg.Printf("[alice] local voice: utterance timeout, processing speech (%d bytes)", capturedBytes)
				break recordLoop
			case <-readyCh:
				readyCh = nil // earcon завершён: VAD-финиш по тишине активен
				if c.isVoiceMicMuted(sp) {
					turnTrace.MarkVADEndpoint("muted")
					return
				}
				// Тишина могла уже накопиться, пока играл earcon.
				if spokenChunks >= localVADMinSpokenChunks && silenceChunks >= silenceLimit {
					turnTrace.MarkVADEndpoint("silence")
					break recordLoop
				}
			case chunk, ok := <-audioCh:
				if c.isVoiceMicMuted(sp) {
					turnTrace.MarkVADEndpoint("muted")
					c.lg.Printf("[alice] local voice: mic muted during capture, aborting")
					return
				}
				if !ok || len(chunk) == 0 {
					// Споттер остановлен или закрыл подписку.
					turnTrace.MarkVADEndpoint("eof")
					c.lg.Printf("[alice] local voice: PCM stream ended")
					break recordLoop
				}
				if space := localUtteranceMaxBytes - capturedBytes; space > 0 {
					toAppend := chunk
					if len(toAppend) > space {
						toAppend = toAppend[:space]
					}
					capturedBytes += len(toAppend)
					turnTrace.AddBytes(len(toAppend))
					if streamSess != nil {
						streamSess.enqueue(toAppend)
					} else {
						recorded = append(recorded, toAppend...)
					}
				}

				// VAD (Voice Activity Detection)
				var maxAmp int32
				for i := 0; i < len(chunk)/2; i++ {
					s := int32(int16(binary.LittleEndian.Uint16(chunk[i*2:])))
					if s < 0 {
						s = -s
					}
					if s > maxAmp {
						maxAmp = s
					}
				}

				if maxAmp > localSpeechAmplitude {
					turnTrace.MarkSpeechFrame(time.Now(), 0)
					spokenChunks++
					silenceChunks = 0
				} else if spokenChunks >= localVADMinSpokenChunks {
					// Финиш по тишине — только после завершения earcon:
					// иначе звук активации мог бы обрезать начало фразы.
					silenceChunks++
					if readyCh == nil && silenceChunks >= silenceLimit {
						turnTrace.MarkVADEndpoint("silence")
						c.lg.Printf("[alice] local voice: VAD silence detected, recording complete (%d bytes)", capturedBytes)
						break recordLoop
					}
				}
			}
		}

		stopCapture()
		c.mu.Lock()
		c.voiceAfterCapture = true
		c.mu.Unlock()
		if c.isVoiceMicMuted(sp) || voiceCtx.Err() != nil {
			return
		}

		// ШАГ 4 — распознавание: при streaming-провайдере поток уже шёл в реальном
		// времени, остаётся дождаться финала; при batch-провайдере вызывается Recognize.
		if asrCli == nil {
			outcome = "no_asr"
			c.lg.Printf("[alice] local utterance recorded (%d bytes, spoken=%d chunks), but no local ASR engine configured (set ASRProvider or use uniproxy)", capturedBytes, spokenChunks)
			_ = c.playEarconWithTrace(voiceCtx, "activation")
			return
		}
		_ = c.led.SetRGB(150, 50, 255)
		var text string
		var err error
		if streamSess != nil {
			c.lg.Printf("[alice] local voice: awaiting streaming speech recognition with %s (%d bytes)...", asrCli.Name(), capturedBytes)
			text, err = streamSess.finish()
		} else {
			asrCtx, asrCancel := context.WithTimeout(voiceCtx, localASRTimeout)
			defer asrCancel()
			c.lg.Printf("[alice] local voice: recognizing speech with %s (%d bytes)...", asrCli.Name(), len(recorded))
			text, err = asrCli.Recognize(asrCtx, recorded)
		}
		turnTrace.MarkASRFinal()
		if voiceCtx.Err() != nil || c.isVoiceMicMuted(sp) {
			return
		}
		if err != nil {
			outcome = "asr_error"
			if voiceCtx.Err() == nil {
				c.lg.Printf("[alice] local ASR error: %v", err)
				_ = c.playEarconWithTrace(voiceCtx, "error")
			}
			return
		}
		if strings.TrimSpace(text) != "" {
			if c.ipc != nil {
				c.ipc.BroadcastText(text)
			}
			c.setVoiceSpeaking(true)
			_, err := c.ask(voiceCtx, text, true)
			c.setVoiceSpeaking(false)
			if err == nil {
				outcome = "ok"
			} else if errors.Is(err, ErrLocalCommandUnknown) {
				outcome = "unknown_command"
			} else {
				outcome = "error"
			}
			if err != nil && voiceCtx.Err() == nil && c.stream != nil {
				if errors.Is(err, ErrLocalCommandUnknown) {
					c.mu.Lock()
					speech := c.ttsProvider == "openquasar-server" || c.ttsProvider == "speechkit"
					c.mu.Unlock()
					if !speech || c.synthesizeAndPlay(voiceCtx, "Не удалось распознать локальную команду.") != nil {
						if voiceCtx.Err() == nil {
							_ = c.playEarconWithTrace(voiceCtx, "cancel")
						}
					}
				} else {
					_ = c.playEarconWithTrace(voiceCtx, "error")
				}
			}
			return
		}
		outcome = "empty"
		c.lg.Printf("[alice] local ASR returned empty speech text")
		_ = c.playEarconWithTrace(voiceCtx, "cancel")
	}()
}

func (c *Coordinator) handleDirective(d uniproxy.Directive) {
	c.mu.Lock()
	hook := c.directiveHook
	c.mu.Unlock()
	if hook != nil {
		hook(d)
	}

	name := d.Header.Name
	if name == "" {
		name = d.Name
	}
	switch d.Header.Namespace {
	case "TTS":
		if !strings.EqualFold(name, "Speak") {
			return
		}
		name = "speak"
	case "AudioPlayer":
		switch name {
		case "Play":
			name = "audio_play"
		case "Stop":
			name = "player_stop"
		case "Pause":
			name = "player_pause"
		case "Resume":
			name = "player_continue"
		default:
			return
		}
	case "", "Vins": // Exact legacy directive names, not substring aliases.
	default:
		return
	}
	c.mu.Lock()
	mp, tm := c.media, c.timers
	c.mu.Unlock()

	c.lg.Printf("[alice] received directive: %s (name=%s, namespace=%s)", name, d.Name, d.Header.Namespace)

	switch {
	case name == "sound_set_level":
		var p uniproxy.SoundSetLevelPayload
		if err := json.Unmarshal(d.Payload, &p); err == nil {
			var vol int
			if p.NewLevel != nil {
				vol = *p.NewLevel * 10
			} else if p.NewPercentLevel != nil {
				vol = int(*p.NewPercentLevel * 100)
			} else {
				break
			}
			if vol > 100 {
				vol = 100
			} else if vol < 0 {
				vol = 0
			}
			_ = c.audio.SetVolume(vol)
			actualVol, err := c.audio.Volume()
			if err != nil {
				actualVol = vol
			}
			c.lg.Printf("[alice] setting volume to %d%% (level: %v) from directive", actualVol, p.NewLevel)
			c.flashLED(100, 255, 100, time.Second)
		}

	case name == "sound_louder":
		curVol, _ := c.audio.Volume()
		newVol := curVol + c.VolumeStep()
		if newVol > 100 {
			newVol = 100
		}
		_ = c.audio.SetVolume(newVol)
		actualVol, err := c.audio.Volume()
		if err != nil {
			actualVol = newVol
		}
		c.lg.Printf("[alice] volume up: %d%% -> %d%%", curVol, actualVol)
		c.flashLED(100, 255, 100, time.Second)

	case name == "sound_quiter" || name == "sound_quieter":
		curVol, _ := c.audio.Volume()
		newVol := curVol - c.VolumeStep()
		if newVol < 0 {
			newVol = 0
		}
		_ = c.audio.SetVolume(newVol)
		actualVol, err := c.audio.Volume()
		if err != nil {
			actualVol = newVol
		}
		c.lg.Printf("[alice] volume down: %d%% -> %d%%", curVol, actualVol)
		c.flashLED(100, 255, 100, time.Second)

	case name == "sound_mute":
		c.lg.Printf("[alice] sound_mute directive: muting audio")
		if err := c.muteSpeaker(); err != nil {
			c.lg.Printf("[alice] sound_mute directive failed: %v", err)
		}

	case name == "sound_unmute":
		c.lg.Printf("[alice] sound_unmute directive: unmuting audio")
		if err := c.unmuteSpeaker(); err != nil {
			c.lg.Printf("[alice] sound_unmute directive failed: %v", err)
		}

	case name == "set_timer":
		var tp struct {
			Duration int `json:"duration"`
		}
		if err := json.Unmarshal(d.Payload, &tp); err == nil && tp.Duration > 0 {
			if tm != nil {
				id := tm.SetTimer(tp.Duration, "Таймер")
				c.lg.Printf("[alice] set_timer directive executed: id=%s, duration=%ds", id, tp.Duration)
			}
		}

	case name == "timer_set_directive":
		var tp struct {
			Timer struct {
				TimerID   string `json:"timer_id"`
				Duration  int    `json:"duration"`
				Remaining int    `json:"remaining"`
			} `json:"timer"`
		}
		if err := json.Unmarshal(d.Payload, &tp); err == nil {
			dur := tp.Timer.Duration
			if tp.Timer.Remaining > 0 {
				dur = tp.Timer.Remaining
			}
			if dur > 0 && tm != nil {
				id := tm.SetTimerWithID(tp.Timer.TimerID, dur, "Таймер")
				c.lg.Printf("[alice] timer_set_directive executed: id=%s, duration=%ds", id, dur)
			}
		}

	case name == "cancel_timer" || name == "timer_cancel" || name == "timer_cancel_directive":
		var cp struct {
			TimerID string `json:"timer_id"`
		}
		_ = json.Unmarshal(d.Payload, &cp)
		if tm != nil {
			if cp.TimerID != "" {
				tm.CancelTimer(cp.TimerID)
			} else {
				tm.CancelAllTimers()
			}
			c.lg.Printf("[alice] timer cancel directive executed: %s", cp.TimerID)
		}

	case name == "pause_timer" || name == "timer_pause_directive":
		var pp struct {
			TimerID string `json:"timer_id"`
		}
		_ = json.Unmarshal(d.Payload, &pp)
		if tm != nil && pp.TimerID != "" {
			tm.PauseTimer(pp.TimerID)
			c.lg.Printf("[alice] pause_timer executed: %s", pp.TimerID)
		}

	case name == "resume_timer" || name == "timer_resume_directive":
		var rp struct {
			TimerID string `json:"timer_id"`
		}
		_ = json.Unmarshal(d.Payload, &rp)
		if tm != nil && rp.TimerID != "" {
			tm.ResumeTimer(rp.TimerID)
			c.lg.Printf("[alice] resume_timer executed: %s", rp.TimerID)
		}

	case name == "alarm_add_directive":
		var ap struct {
			Alarm struct {
				AlarmID   string `json:"alarm_id"`
				LocalTime struct {
					Hours   int `json:"hours"`
					Minutes int `json:"minutes"`
					Seconds int `json:"seconds"`
				} `json:"local_time"`
			} `json:"alarm"`
		}
		if err := json.Unmarshal(d.Payload, &ap); err == nil && tm != nil {
			now := time.Now()
			target := time.Date(now.Year(), now.Month(), now.Day(), ap.Alarm.LocalTime.Hours, ap.Alarm.LocalTime.Minutes, ap.Alarm.LocalTime.Seconds, 0, now.Location())
			if target.Before(now) {
				target = target.Add(24 * time.Hour)
			}
			// Сохраняем серверный alarm_id: без него alarm_cancel_directive
			// по ID не находит будильник (критично для отмены из приложения).
			id := tm.SetAlarmWithID(ap.Alarm.AlarmID, target, "Будильник")
			c.lg.Printf("[alice] alarm_add_directive executed: id=%s (server_id=%s) at %s", id, ap.Alarm.AlarmID, target.Format("15:04:05"))
		}

	case name == "alarm_cancel_directive":
		var ac struct {
			AlarmID string `json:"alarm_id"`
		}
		_ = json.Unmarshal(d.Payload, &ac)
		if tm != nil {
			if ac.AlarmID != "" {
				tm.CancelTimer(ac.AlarmID)
			} else {
				tm.CancelAllTimers()
			}
			c.lg.Printf("[alice] alarm_cancel_directive executed: %s", ac.AlarmID)
		}

	case name == "set_do_not_disturb_directive":
		var dp struct {
			ForceDoNotDisturbState string `json:"force_do_not_disturb_state"`
		}
		if err := json.Unmarshal(d.Payload, &dp); err == nil {
			c.lg.Printf("[alice] set_do_not_disturb_directive: %s", dp.ForceDoNotDisturbState)
		}

	case name == "open_uri":
		var op struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(d.Payload, &op); err == nil && op.URI != "" {
			c.lg.Printf("[alice] playing open_uri directive")
			if mp != nil {
				_ = mp.PlayURL(context.Background(), op.URI, media.TrackMetadata{URL: op.URI, Type: "stream"})
			}
		}

	case name == "audio_play" || name == "play_audio" || name == "audioplayer":
		var ap struct {
			Stream struct {
				URL string `json:"url"`
				ID  string `json:"id"`
			} `json:"stream"`
			Track struct {
				Title  string `json:"title"`
				Artist string `json:"artist"`
			} `json:"track"`
			URL string `json:"url"`
			URI string `json:"uri"`
		}
		_ = json.Unmarshal(d.Payload, &ap)
		streamURL := ap.Stream.URL
		if streamURL == "" {
			streamURL = ap.URL
		}
		if streamURL == "" {
			streamURL = ap.URI
		}
		if streamURL != "" && mp != nil {
			c.lg.Printf("[alice] playing audio_play directive")
			_ = mp.PlayURL(context.Background(), streamURL, media.TrackMetadata{
				URL:    streamURL,
				Title:  ap.Track.Title,
				Artist: ap.Track.Artist,
				Type:   "track",
			})
		}

	case name == "music_play":
		var musicPayload struct {
			FirstTrackID string `json:"first_track_id"`
			SessionID    string `json:"session_id"`
			Offset       int    `json:"offset"`
		}
		_ = json.Unmarshal(d.Payload, &musicPayload)
		c.lg.Printf("[alice] music_play directive: track_id=%q, session_id=%q, offset=%d",
			musicPayload.FirstTrackID, musicPayload.SessionID, musicPayload.Offset)
		_ = c.led.SetRGB(100, 50, 255)

		c.mu.Lock()
		addon := c.spotify
		musicProv := c.musicProvider
		musicToken := c.musicToken
		lastQ := c.lastUserQuery
		c.mu.Unlock()

		var parsedQuery string
		var isExplicitAddon bool
		if addon != nil {
			_, parsedQuery, isExplicitAddon = addon.RouteUserQuery(lastQ)
		}
		useAddon := addon != nil && (musicProv == addon.ID() || isExplicitAddon)

		if useAddon {
			go func() {
				playbackCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = c.waitTTS(playbackCtx, nil, d.Header.RefMessageID, 5*time.Second)
				cancel()

				var targetQuery string
				// 1. Пытаемся получить точное название трека и артиста из Yandex Music
				if musicPayload.FirstTrackID != "" && musicToken != "" {
					ymClient := yandexmusic.NewClient(musicToken)
					tCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					info, err := ymClient.GetTrackInfo(tCtx, musicPayload.FirstTrackID)
					cancel()
					if err == nil && info != nil && info.Title != "" {
						targetQuery = info.Artist + " " + info.Title
					}
				}

				// 2. Если трек не был найден в Яндекс Музыке, используем распарсенный запрос
				if targetQuery == "" {
					targetQuery = parsedQuery
				}
				if targetQuery == "" {
					targetQuery = lastQ
				}

				c.lg.Printf("[alice] routing music_play to %s (explicit=%v)", addon.ID(), isExplicitAddon)
				if err := addon.PlayQuery(context.Background(), targetQuery); err != nil {
					c.lg.Printf("[alice] %s play error: %v", addon.ID(), err)
				}
			}()
			return
		}

		if mp == nil || musicToken == "" {
			c.lg.Printf("[alice] music_play requires a MediaPlayer and a Yandex Music token")
			return
		}
		ymClient := yandexmusic.NewClient(musicToken)

		go func() {
			playbackCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = c.waitTTS(playbackCtx, nil, d.Header.RefMessageID, 5*time.Second)
			cancel()

			// Если передана session_id («Моя волна», радио, альбом), загружаем последовательность треков
			if musicPayload.SessionID != "" {
				sessCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
				tracks, err := ymClient.ResolveSessionTrackList(sessCtx, musicPayload.SessionID)
				cancel()
				if err == nil && len(tracks) > 0 {
					var queue []media.TrackMetadata
					seenIDs := make(map[string]bool)
					var playedIDs []string
					for _, t := range tracks {
						seenIDs[t.ID] = true
						queue = append(queue, media.TrackMetadata{
							Title:  t.Title,
							Artist: t.Artist,
							Album:  t.Album,
							Type:   "music",
							URL:    t.ID,
						})
					}
					// Если был задан first_track_id, переставляем его первым
					if musicPayload.FirstTrackID != "" && queue[0].URL != musicPayload.FirstTrackID {
						for i, q := range queue {
							if q.URL == musicPayload.FirstTrackID {
								queue = append(queue[i:], queue[:i]...)
								break
							}
						}
					}
					c.lg.Printf("[alice] starting music queue (%d tracks) for session %s", len(queue), musicPayload.SessionID)
					if mp != nil {
						// OQ-A35: авто-подгрузка следующих пачек ротор-сессии («Моя волна»)
						mp.SetMoreProvider(func(ctx context.Context) ([]media.TrackMetadata, error) {
							nextTracks, err := ymClient.FetchNextRotorBatch(ctx, musicPayload.SessionID, playedIDs)
							if err != nil {
								c.lg.Printf("[alice] rotor next batch error: %v", err)
								return nil, err
							}
							var moreQueue []media.TrackMetadata
							for _, t := range nextTracks {
								if !seenIDs[t.ID] {
									seenIDs[t.ID] = true
									moreQueue = append(moreQueue, media.TrackMetadata{
										Title:  t.Title,
										Artist: t.Artist,
										Album:  t.Album,
										Type:   "music",
										URL:    t.ID,
									})
								}
							}
							c.lg.Printf("[alice] rotor fetched next batch of %d tracks", len(moreQueue))
							return moreQueue, nil
						})

						_ = mp.PlayQueue(context.Background(), queue, func(ctx context.Context, item media.TrackMetadata) (string, error) {
							playedIDs = append(playedIDs, item.URL)
							return ymClient.ResolveTrackURL(ctx, item.URL)
						})
					}
					return
				}
			}

			// Одиночный трек
			trackID := musicPayload.FirstTrackID
			if trackID == "" {
				c.lg.Printf("[alice] music_play: no track id resolved")
				return
			}

			c.lg.Printf("[alice] resolving stream URL for track %s...", trackID)
			resCtx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			directURL, err := ymClient.ResolveTrackURL(resCtx, trackID)
			cancel()
			if err != nil {
				c.lg.Printf("[alice] resolve track URL error: %v", err)
				return
			}

			c.lg.Printf("[alice] starting track playback for track %s", trackID)
			if mp != nil {
				_ = mp.PlayURL(context.Background(), directURL, media.TrackMetadata{
					URL:   directURL,
					Title: trackID,
					Type:  "music",
				})
			}
		}()

	case name == "start_bluetooth" || name == "bluetooth_start":
		c.lg.Printf("[alice] start_bluetooth directive: enabling bluetooth discoverable & pairable")
		c.mu.Lock()
		bt := c.bluetooth
		c.mu.Unlock()
		if bt != nil {
			go func() {
				if err := bt.Enable(); err != nil {
					c.lg.Printf("[alice] start_bluetooth failed: %v", err)
				}
			}()
		}

	case name == "stop_bluetooth" || name == "bluetooth_stop":
		c.lg.Printf("[alice] stop_bluetooth directive: disabling bluetooth discoverable")
		c.mu.Lock()
		bt := c.bluetooth
		c.mu.Unlock()
		if bt != nil {
			go func() {
				if err := bt.Disable(); err != nil {
					c.lg.Printf("[alice] stop_bluetooth failed: %v", err)
				}
			}()
		}

	case name == "player_pause" || name == "general_conversation_player_pause" || name == "player_stop" || name == "alarm_stop" || name == "timer_stop_directive" || name == "stop":
		c.lg.Printf("[alice] pause/stop playback from directive: %s", name)
		if tm != nil && tm.IsRinging() {
			tm.StopRinging()
		}
		if mp != nil {
			if name == "player_stop" {
				_ = mp.Stop()
			} else {
				_ = mp.Pause()
			}
		}
		c.mu.Lock()
		addon := c.spotify
		c.mu.Unlock()
		if addon != nil {
			if name == "player_stop" {
				_ = addon.Stop()
			} else {
				_ = addon.Pause()
			}
		}
		c.mu.Lock()
		c.cancelTTSLocked(context.Canceled)
		c.mu.Unlock()
		_ = c.stream.StopPlayback()

	case name == "player_continue" || name == "resume":
		c.lg.Printf("[alice] player_continue from directive: %s", name)
		c.mu.Lock()
		addon := c.spotify
		c.mu.Unlock()
		if addon != nil && addon.State().Status == "paused" {
			_ = addon.Play()
		} else if mp != nil {
			_ = mp.Resume()
		}

	case name == "player_next_track":
		c.lg.Printf("[alice] player_next_track from directive")
		c.mu.Lock()
		addon := c.spotify
		c.mu.Unlock()
		if addon != nil {
			if playing, _ := addon.Playing(); playing {
				_ = addon.Next()
				break
			}
		}
		if mp != nil {
			_ = mp.Next()
		} else {
			_ = c.audio.Next()
		}

	case name == "player_previous_track":
		c.lg.Printf("[alice] player_previous_track from directive")
		c.mu.Lock()
		addon := c.spotify
		c.mu.Unlock()
		if addon != nil {
			if playing, _ := addon.Playing(); playing {
				_ = addon.Prev()
				break
			}
		}
		if mp != nil {
			_ = mp.Prev()
		} else {
			_ = c.audio.Prev()
		}

	case name == "speak":
		streamID := d.Header.StreamID
		format := "audio/opus"
		var sp uniproxy.SpeakPayload
		if err := json.Unmarshal(d.Payload, &sp); err == nil {
			if streamID == 0 {
				streamID = sp.StreamID
			}
			if sp.Format != "" {
				format = sp.Format
			}
		}
		if strings.Contains(strings.ToLower(format), "pcm") && !strings.Contains(format, "channels=") {
			format += ";channels=1"
		}
		c.announceTTS(nil, streamID, format, d.Header.RefMessageID, d.Header.MessageID)
	}
}

// SetMicMuted cancels capture/ASR independently of TTS suppression.
func (c *Coordinator) SetMicMuted(muted bool) {
	c.mu.Lock()
	c.micMuted = muted
	if muted {
		c.cancelAssistantLocked()
		c.voiceRestart = nil
	}
	if muted && c.voiceCancel != nil {
		c.voiceCancel()
	}
	sp := c.spotter
	c.mu.Unlock()
	if gate, ok := sp.(interface{ SetMicMuted(bool) }); ok {
		gate.SetMicMuted(muted)
	}
}

// IsMicMuted returns whether the microphone is currently muted.
func (c *Coordinator) IsMicMuted() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.micMuted
}

func (c *Coordinator) acquireSuppression() func() {
	c.mu.Lock()
	sp := c.spotter
	delay := c.suppressionDelay
	c.mu.Unlock()
	if sp == nil {
		return func() {}
	}
	var release func()
	if leases, ok := sp.(interface{ AcquireSuppression() func() }); ok {
		release = leases.AcquireSuppression()
	} else {
		c.suppressionMu.Lock()
		c.suppressions++
		if c.suppressions == 1 {
			sp.SetSuppressed(true)
		}
		c.suppressionMu.Unlock()
		release = func() {
			c.suppressionMu.Lock()
			defer c.suppressionMu.Unlock()
			c.suppressions--
			if c.suppressions == 0 {
				sp.SetSuppressed(false)
			}
		}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			if delay > 0 {
				time.AfterFunc(delay, release)
			} else {
				release()
			}
		})
	}
}

// streamLocked registers EOS synchronously, including EOS arriving before Speak.
func (c *Coordinator) streamLocked(id uint32) *ttsStream {
	if id == 0 || c.closed {
		return nil
	}
	if st := c.streams[id]; st != nil {
		return st
	}
	if len(c.streams) >= maxTTSStreams {
		return nil
	}
	st := &ttsStream{
		id:       id,
		done:     make(chan struct{}),
		progress: make(chan struct{}, 1),
	}
	c.streams[id] = st
	st.expiry = time.AfterFunc(ttsCollectTimeout, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.streams[id] == st && !st.started {
			delete(c.streams, id)
		}
	})
	return st
}
func (c *Coordinator) handleAudioChunk(id uint32, chunk []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rejectedStreams[id] {
		return
	}
	// Поздний фрагмент завершённого стрима: НЕ пересоздавать зомби-стрим
	// без декодера (12.3.1: гонка «фрагмент после конца playback»).
	if _, fin := c.finishedTTS[id]; fin {
		return
	}
	st := c.streamLocked(id)
	if st == nil || st.ended {
		return
	}
	// Opus-путь (задача 12.3): сырой кадр Ogg/Opus в bounded-очередь
	// pump-горутины. readLoop не блокируется никогда: переполнение =
	// drop с счётчиком.
	if st.opus != nil {
		st.opus.feed(chunk)
		return
	}
	if len(chunk) > maxTTSBytes-st.buf.Len() {
		st.buf = bytes.Buffer{}
		st.inputErr = errors.New("alice: TTS input budget exceeded")
		st.ended = true
		select {
		case <-st.done:
		default:
			close(st.done)
		}
		return
	}
	_, _ = st.buf.Write(chunk)
	if st.progress != nil {
		select {
		case st.progress <- struct{}{}:
		default:
		}
	}
}

func (c *Coordinator) handleStreamControl(sc uniproxy.StreamControlPayload) {
	// Action 0 is EOS. Other actions have unknown original semantics and must not be treated as successful completion.
	// Kind "close" — protobuf TStreamControl.Action=Close (соседнее поле
	// TServerMessage, задача 12.1): серверное закрытие канала, в т.ч.
	// STOP_RECORDING микрофона. Любой Close на голосовом потоке завершает
	// приём фразы; причина (enum EReason) — только для диагностики.
	// ВАЖНО: proto-путь (Kind != "") не использует Action — у него другой
	// смысл (Action=oneof), и нулевое значение не означает EOS.
	isClose := sc.Kind == uniproxy.StreamControlKindClose || ((sc.Kind == "" || sc.Kind == uniproxy.StreamControlKindJSON) && sc.Action == 0)
	switch {
	case isClose:
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.rejectedStreams, sc.StreamID)
		// Сервер закончил прием фразы пользователя — сигнализируем циклу захвата
		if c.activeVoiceStream != 0 && sc.StreamID == c.activeVoiceStream && c.voiceEOS != nil {
			close(c.voiceEOS)
			c.voiceEOS = nil
		}
		// Поиск БЕЗ создания: Close для несуществующего/завершённого
		// стрима не должен порождать зомби без декодера (12.3.1).
		st := c.streams[sc.StreamID]
		if st != nil && !st.ended {
			st.ended = true
			select {
			case <-st.done:
			default:
				close(st.done)
			}
			// Opus-путь (задача 12.3): EOF входа — pump дренажирует очередь
			// кадров и завершает чтение (без блокировки readLoop).
			if st.opus != nil {
				st.opus.endInput()
			}
		}
	default:
		c.lg.Printf("[alice] received streamcontrol (kind=%s, action=%d, reason=%d) for stream %d; non-EOS ignored",
			sc.Kind, sc.Action, sc.Reason, sc.StreamID)
	}
}

// handleASRResult получает события распознавания UniProxy (задача 12.1):
// промежуточные гипотезы и финалы AsrResult. В Local Command Router ничего
// не маршрутизируется — финальный текст становится UserQuery ответа Алисы
// (клиент сохраняет его в lastASR по RefMessageId).
func (c *Coordinator) handleASRResult(ev uniproxy.ServerEvent) {
	if ev.ASR == nil {
		return
	}
	if ev.ASR.EndOfUtt {
		c.lg.Printf("[alice] ASR final (refId: %s)", ev.RefMessageID)
		return
	}
	// Промежуточные гипотезы: только наблюдение (без маршрутизации и без
	// спама в лог — каждая десятая).
	if ev.ASR.MessagesCount%10 == 1 {
		c.lg.Printf("[alice] ASR partial #%d (refId: %s)", ev.ASR.MessagesCount, ev.RefMessageID)
	}
}

func (c *Coordinator) playTTS(st *ttsStream) error {
	timer := time.NewTimer(ttsCollectTimeout)
	defer timer.Stop()
	for {
		select {
		case <-st.done:
			goto ready
		case <-st.progress:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(ttsCollectTimeout)
		case <-timer.C:
			return fmt.Errorf("alice: TTS stream %d missing input EOF: %w", st.id, context.DeadlineExceeded)
		case <-st.ctx.Done():
			return context.Cause(st.ctx)
		}
	}

ready:
	if err := context.Cause(st.ctx); err != nil {
		return err
	}

	c.mu.Lock()
	data, err := st.buf.Bytes(), st.inputErr
	st.buf = bytes.Buffer{}
	c.mu.Unlock()
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return errors.New("alice: empty TTS stream")
	}
	_ = c.led.SetRGB(100, 50, 255)
	defer c.led.SetRGB(0, 0, 0)
	playCtx, cancel := context.WithTimeout(st.ctx, 30*time.Second)
	defer cancel()
	return c.stream.PlayAudioStream(playCtx, data, st.format)
}

func (c *Coordinator) SetVolumeStep(step int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.volumeStep = step
}

func (c *Coordinator) VolumeStep() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.volumeStep == 0 {
		return 10
	}
	return c.volumeStep
}

func (c *Coordinator) SetVADSilenceTimeout(ms int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.vadSilenceChunks = (ms + 9) / 10
}

func (c *Coordinator) vadSilenceLimit() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.vadSilenceChunks == 0 {
		return localVADSilenceChunks
	}
	return c.vadSilenceChunks
}

// flashLED transiently sets the LED ring and schedules a reset unless superseded or closed.
func (c *Coordinator) flashLED(r, g, b uint8, dur time.Duration) {
	_ = c.led.SetRGB(r, g, b)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.ledFlashSeq++
	seq := c.ledFlashSeq
	if c.ledFlashTimer != nil {
		c.ledFlashTimer.Stop()
	}
	c.ledFlashTimer = time.AfterFunc(dur, func() {
		c.mu.Lock()
		active := !c.closed && c.ledFlashSeq == seq
		if active {
			c.ledFlashTimer = nil
		}
		c.mu.Unlock()
		if active {
			_ = c.led.SetRGB(0, 0, 0)
		}
	})
}
