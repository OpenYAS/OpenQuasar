package spotify

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"openquasar/client/adapters"
	"openquasar/client/pkg/media"
)

// Adapter связывает Soloist со встроенными интерфейсами воспроизведения OpenQuasar,
// обеспечивает взаимную блокировку с Яндекс Музыкой и реализует Voice Ducking для Алисы.
// Наружу выставляется нейтральный контракт adapters.PlaybackAddon — ядро клиента
// не знает о пакете spotify напрямую.
//
// Громкость: apulse не применяет громкость Soloist к звуку, поэтому Soloist
// держится на полной шкале, а фактическая громкость задается через ALSA
// (volumeApplier): кнопки, «Алиса, громче» и ползунок телефона одинаково
// управляют одним микшером.
type Adapter struct {
	client      *Client
	resolver    *SearchResolver
	media       *media.MediaPlayer
	volumeApply func(int) error
	volumeGet   func() (int, error)
	pcmProbe    func() (string, error)
	lg          *log.Logger
	mu          sync.RWMutex
	volumeMu    sync.Mutex

	// Ducking & volume state tracking
	duckDepth           int
	origVolume          int
	userChangedVol      bool
	userVol             int
	sharedHardwareAudio bool
	suspendedPlayback   bool
	suspendEpoch        uint64
}

// SetSharedHardwareAudio marks that Adapter's volume control drives the shared
// station ALSA mixer (used also for Alice TTS and alarms). When true, Suspend
// pauses Soloist playback via suspend/resume instead of attenuating global
// speaker hardware volume.
func (a *Adapter) SetSharedHardwareAudio(shared bool) {
	a.mu.Lock()
	a.sharedHardwareAudio = shared
	a.mu.Unlock()
}

var _ adapters.PlaybackControl = (*Adapter)(nil)
var _ adapters.TrackControl = (*Adapter)(nil)
var _ adapters.PlaybackAddon = (*Adapter)(nil)

// NewAdapter создает адаптер плеера Spotify.
func NewAdapter(client *Client, resolver *SearchResolver, lg *log.Logger) *Adapter {
	if lg == nil {
		lg = log.Default()
	}
	a := &Adapter{
		client:   client,
		resolver: resolver,
		lg:       lg,
	}

	// Подписываемся на события изменения состояния Spotify
	if client != nil {
		client.OnStateChange(func(st PlaybackState) {
			a.onSpotifyStateChange(st)
		})
		// Ползунок громкости в приложении Spotify → ALSA-микшер колонки.
		// Только явные volume_changed: обратной петли нет, applyVolume
		// не меняет громкость Soloist.
		client.OnVolumeChange(func(vol int) {
			a.volumeMu.Lock()
			defer a.volumeMu.Unlock()
			a.mu.Lock()
			if a.duckDepth > 0 {
				a.userChangedVol = true
				a.userVol = vol
			}
			a.mu.Unlock()
			_ = a.applyVolume(vol)
		})
	}

	return a
}

// ID возвращает идентификатор дополнения.
func (a *Adapter) ID() string {
	return "spotify"
}

// SetMediaPlayer связывает адаптер с основным медиаплеером OpenQuasar (Яндекс Музыка).
func (a *Adapter) SetMediaPlayer(mp *media.MediaPlayer) {
	a.mu.Lock()
	a.media = mp
	a.mu.Unlock()
}

// SetVolumeControl задает функции громкости через ALSA-микшер: set — для
// наших команд (SetVolume, Voice Ducking) и синхронизации из Soloist
// (ползунок приложения); get — для восстановления фактической громкости
// после ducking (громкость Soloist и ALSA — независимые значения, поэтому
// восстанавливать устаревшее значение Soloist было бы ошибкой).
func (a *Adapter) SetVolumeControl(set func(int) error, get func() (int, error)) {
	a.mu.Lock()
	a.volumeApply = set
	a.volumeGet = get
	a.mu.Unlock()
}

func (a *Adapter) applyVolume(vol int) error {
	a.mu.RLock()
	fn := a.volumeApply
	get := a.volumeGet
	a.mu.RUnlock()
	if fn == nil {
		return nil
	}
	if vol < 0 {
		vol = 0
	}
	if vol > 100 {
		vol = 100
	}
	if get != nil {
		if cur, err := get(); err == nil && cur == vol {
			return nil
		}
	}
	if err := fn(vol); err != nil {
		a.lg.Printf("[spotify] apply volume %d%%: %v", vol, err)
		return err
	}
	return nil
}

// Play возобновляет воспроизведение текущего трека в Spotify.
func (a *Adapter) Play() error {
	return a.playURI(context.Background(), "")
}

func (a *Adapter) playURI(ctx context.Context, uri string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	st := a.State()
	if !st.Connected || !st.LoggedIn {
		return adapters.ErrUnavailable
	}
	a.mu.Lock()
	a.suspendEpoch++
	a.duckDepth = 0
	a.suspendedPlayback = false
	player := a.media
	a.mu.Unlock()
	if player == nil {
		return a.client.Play(ctx, uri)
	}
	resume := player.Suspend()
	if err := a.client.Play(ctx, uri); err != nil {
		resume()
		return err
	}
	// Transfer focus cleanly: promote temporary suspend into explicit pause so
	// future unrelated releases do not resume MediaPlayer under Spotify.
	_ = player.Pause()
	return nil
}

// Pause ставит Spotify на паузу.
func (a *Adapter) Pause() error {
	if a.client == nil {
		return adapters.ErrUnavailable
	}
	a.mu.Lock()
	a.suspendEpoch++
	a.duckDepth = 0
	a.suspendedPlayback = false
	a.mu.Unlock()
	return a.client.Pause(context.Background())
}

// Stop останавливает воспроизведение Spotify.
func (a *Adapter) Stop() error {
	if a.client == nil {
		return adapters.ErrUnavailable
	}
	a.mu.Lock()
	a.suspendEpoch++
	a.duckDepth = 0
	a.suspendedPlayback = false
	a.mu.Unlock()
	return a.client.Pause(context.Background())
}

// Playing возвращает true, если в данный момент играет Spotify.
func (a *Adapter) Playing() (bool, error) {
	if a.client == nil {
		return false, nil
	}
	st := a.client.State()
	return st.Status == "playing", nil
}

// Next переключает трек вперед в очереди Spotify.
func (a *Adapter) Next() error {
	if a.client == nil {
		return adapters.ErrUnavailable
	}
	return a.client.Next(context.Background())
}

// Prev переключает трек назад в очереди Spotify.
func (a *Adapter) Prev() error {
	if a.client == nil {
		return adapters.ErrUnavailable
	}
	return a.client.Prev(context.Background())
}

// Статусы и ошибки управления громкостью
var (
	ErrVolumeHALFailed        = errors.New("volume: HAL failed to apply volume")
	ErrVolumePartiallyApplied = errors.New("volume: partially applied (HAL ok, Soloist sync failed)")
)

// VolumeSyncStatus отражает результат применения громкости на аппаратном и программном уровнях.
type VolumeSyncStatus string

const (
	VolumeAppliedHAL       VolumeSyncStatus = "applied_hal"
	VolumeSyncedSoloist    VolumeSyncStatus = "synced_soloist"
	VolumePartiallyApplied VolumeSyncStatus = "partially_applied"
	VolumeFailed           VolumeSyncStatus = "failed"
)

// VolumeResult содержит детальный отчет о синхронизации громкости.
type VolumeResult struct {
	Status           VolumeSyncStatus `json:"status"`
	HALApplied       bool             `json:"hal_applied"`
	SoloistSynced    bool             `json:"soloist_synced"`
	DesiredVolume    int              `json:"desired_volume"`
	EffectiveVolume  int              `json:"effective_volume"`
	HardwareReadback *int             `json:"hardware_readback,omitempty"`
	ProviderVolume   *int             `json:"provider_volume,omitempty"`
	Error            string           `json:"error,omitempty"`
}

// VolumeSyncError сообщает о сбое или частичном сбое установки громкости.
type VolumeSyncError struct {
	Status     VolumeSyncStatus
	Volume     int
	HALErr     error
	SoloistErr error
}

func (e *VolumeSyncError) Error() string {
	if e.HALErr != nil && e.SoloistErr != nil {
		return fmt.Sprintf("volume %d%% failed: HAL error (%v), Soloist error (%v)", e.Volume, e.HALErr, e.SoloistErr)
	}
	if e.HALErr != nil {
		return fmt.Sprintf("volume %d%% HAL failed: %v", e.Volume, e.HALErr)
	}
	if e.SoloistErr != nil {
		return fmt.Sprintf("volume %d%% partially applied (HAL ok, Soloist failed): %v", e.Volume, e.SoloistErr)
	}
	return fmt.Sprintf("volume %d%% sync status: %s", e.Volume, e.Status)
}

func (e *VolumeSyncError) Unwrap() error {
	if e.HALErr != nil {
		return ErrVolumeHALFailed
	}
	if e.SoloistErr != nil {
		return ErrVolumePartiallyApplied
	}
	return nil
}

// SetVolume устанавливает громкость через ALSA-микшер и синхронизирует Soloist.
func (a *Adapter) SetVolume(vol int) error {
	_, err := a.SetVolumeDetailed(vol)
	return err
}

// SetVolumeDetailed устанавливает громкость и возвращает детальный результат и типизированную ошибку.
func (a *Adapter) SetVolumeDetailed(vol int) (VolumeResult, error) {
	a.volumeMu.Lock()
	defer a.volumeMu.Unlock()
	vol = min(100, max(0, vol))
	if a.client == nil {
		return VolumeResult{Status: VolumeFailed, Error: adapters.ErrUnavailable.Error()}, adapters.ErrUnavailable
	}

	a.mu.Lock()
	if a.duckDepth > 0 {
		a.userChangedVol = true
		a.userVol = vol
	}
	a.mu.Unlock()

	res := VolumeResult{DesiredVolume: vol, EffectiveVolume: vol}

	halErr := a.applyVolume(vol)
	a.mu.RLock()
	readVolume := a.volumeGet
	a.mu.RUnlock()
	if halErr == nil && readVolume != nil {
		var actual int
		actual, halErr = readVolume()
		if halErr == nil {
			res.EffectiveVolume = actual
			res.HardwareReadback = &actual
		}
	}
	if halErr != nil {
		res.Status = VolumeFailed
		res.Error = halErr.Error()
		return res, &VolumeSyncError{
			Status: VolumeFailed,
			Volume: vol,
			HALErr: halErr,
		}
	}
	res.HALApplied = true

	if state := a.client.State(); state.IsConnected || a.client.IsConnected() {
		if state.IsConnected {
			res.ProviderVolume = &state.Volume
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := a.client.SetVolume(ctx, res.EffectiveVolume); err != nil {
			a.lg.Printf("[spotify] sync volume %d%% to soloist: %v", vol, err)
			res.Status = VolumePartiallyApplied
			res.Error = err.Error()
			return res, &VolumeSyncError{
				Status:     VolumePartiallyApplied,
				Volume:     vol,
				SoloistErr: err,
			}
		}
		res.SoloistSynced = true
		res.Status = VolumeSyncedSoloist
	} else {
		res.Status = VolumeAppliedHAL
	}

	return res, nil
}

// Seek выполняет перемотку на позицию в миллисекундах.
func (a *Adapter) Seek(ctx context.Context, posMs int64) error {
	if a.client == nil {
		return adapters.ErrUnavailable
	}
	return a.client.Seek(ctx, posMs)
}

// State возвращает нейтральный снимок состояния плеера для ядра OpenQuasar.
func (a *Adapter) State() adapters.AddonState {
	if a.client == nil {
		return adapters.AddonState{Status: "idle"}
	}
	st := a.client.State()
	return adapters.AddonState{
		Connected: st.IsConnected,
		LoggedIn:  st.LoggedIn,
		Active:    st.IsActive,
		Status:    st.Status,
		Volume:    st.Volume,
		Title:     st.Title,
		Artist:    st.Artist,
		Album:     st.Album,
		URI:       st.TrackURI,
		DurationS: st.DurationMs / 1000,
	}
}

// SetPCMProbe позволяет задать функцию опроса аппаратного состояния PCM
// (например, полученную из YASS или активного hardware backend).
func (a *Adapter) SetPCMProbe(fn func() (string, error)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pcmProbe = fn
}

// ProbePCM возвращает текущее состояние ALSA PCM ("running", "closed", "unknown")
// и ошибку диагностики при наличии.
func (a *Adapter) ProbePCM() (string, error) {
	a.mu.RLock()
	fn := a.pcmProbe
	a.mu.RUnlock()
	if fn != nil {
		return fn()
	}
	return ProbeSystemPlaybackPCM()
}

// ProbePCMState проверяет фактическое аппаратное состояние ALSA PCM (running / closed / unknown / error: ...)
// для выявления рассинхронизации («играет в приложении, но звука нет», YSE #148886).
// Динамически опрашивает звуковые устройства без жесткой привязки к card0/pcm0p/sub0/status.
func (a *Adapter) ProbePCMState() string {
	state, err := a.ProbePCM()
	if err != nil {
		return fmt.Sprintf("error: %v", err)
	}
	if state == "" {
		return "unknown"
	}
	return state
}

var pcmLineRegex = regexp.MustCompile(`^(\d+)-(\d+):.*playback\s+([1-9]\d*)`)

// ProbeSystemPlaybackPCM динамически сканирует доступные PCM-устройства через /proc/asound/pcm
// и проверяет статус их субдевайсов воспроизведения (/proc/asound/cardX/pcmYp/subZ/status).
// Не зависит от конкретного номера звуковой карты или имени аудиокодека.
func ProbeSystemPlaybackPCM() (string, error) {
	return ProbeProcAsoundPCM("/proc/asound")
}

// ProbeProcAsoundPCM выполняет динамическое сканирование в заданной директории asound.
func ProbeProcAsoundPCM(asoundRoot string) (string, error) {
	pcmPath := filepath.Join(asoundRoot, "pcm")
	data, err := os.ReadFile(pcmPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "unknown", nil
		}
		return "unknown", fmt.Errorf("read %s: %w", pcmPath, err)
	}

	lines := strings.Split(string(data), "\n")
	hasPlaybackDevices := false
	anyRunning := false
	allClosed := true
	var readErrs []string

	for _, line := range lines {
		line = strings.TrimSpace(line)
		m := pcmLineRegex.FindStringSubmatch(line)
		if len(m) >= 4 {
			hasPlaybackDevices = true
			cardIdx := m[1]
			cardNum := strings.TrimLeft(cardIdx, "0")
			if cardNum == "" {
				cardNum = "0"
			}
			pcmIdx := m[2]
			pcmNum := strings.TrimLeft(pcmIdx, "0")
			if pcmNum == "" {
				pcmNum = "0"
			}

			statusPath := filepath.Join(asoundRoot, fmt.Sprintf("card%s", cardNum), fmt.Sprintf("pcm%sp", pcmNum), "sub0", "status")
			statusBytes, sErr := os.ReadFile(statusPath)
			if sErr != nil {
				// Fallback с ведущими нулями (на случай /proc/asound/card00/pcm00p/sub0/status)
				fallbackPath := filepath.Join(asoundRoot, fmt.Sprintf("card%s", cardIdx), fmt.Sprintf("pcm%sp", pcmIdx), "sub0", "status")
				if fbBytes, fbErr := os.ReadFile(fallbackPath); fbErr == nil {
					statusBytes = fbBytes
					sErr = nil
				}
			}

			if sErr != nil {
				if !os.IsNotExist(sErr) {
					readErrs = append(readErrs, fmt.Sprintf("%s: %v", statusPath, sErr))
				}
				continue
			}

			statusStr := strings.TrimSpace(string(statusBytes))
			if strings.Contains(statusStr, "RUNNING") || strings.Contains(statusStr, "state: RUNNING") {
				anyRunning = true
				allClosed = false
			} else if strings.Contains(statusStr, "closed") {
				// закрыт
			} else {
				// PREPARED, PAUSED, DRAIN, XRUN
				allClosed = false
			}
		}
	}

	if len(readErrs) > 0 && !anyRunning {
		return "unknown", fmt.Errorf("pcm diagnostics error: %s", strings.Join(readErrs, "; "))
	}

	if !hasPlaybackDevices {
		return "unknown", nil
	}

	if anyRunning {
		return "running", nil
	}
	if allClosed {
		return "closed", nil
	}
	return "idle", nil
}

// RouteUserQuery анализирует фразу пользователя: либо мгновенная команда
// плеера («дальше», «пауза»), либо поисковый запрос трека («включи X в спотифай»).
func (a *Adapter) RouteUserQuery(text string) (action, searchQuery string, explicit bool) {
	if cmd := ParsePlaybackCommand(text); cmd != ActionNone {
		switch cmd {
		case ActionNext:
			return adapters.AddonActionNext, "", false
		case ActionPrevious:
			return adapters.AddonActionPrevious, "", false
		case ActionPause:
			return adapters.AddonActionPause, "", false
		case ActionResume:
			return adapters.AddonActionResume, "", false
		case ActionStop:
			return adapters.AddonActionStop, "", false
		case ActionRestart:
			return adapters.AddonActionRestart, "", false
		}
	}
	q, explicit := ParseVoiceMusicQuery(text)
	if q != "" {
		return "", q, explicit
	}
	return "", "", false
}

// likedPattern — фразы про любимые/избранные треки пользователя.
var likedPattern = regexp.MustCompile(
	`любим(ые|ого|ых|ая|ой)? ?(трек|песн|музык|композици|плейлист)|избран|liked|моя медиатека|моя библиотека`)

// isLikedQuery определяет просьбу включить любимые треки.
func isLikedQuery(q string) bool {
	return likedPattern.MatchString(sanitizeVoiceText(q))
}

// PlayQuery находит трек по текстовому запросу через Spotify Web API и запускает его в Soloist.
// Просьбы «включи мои любимые треки» маршрутизируются в личную медиатеку (PlayLiked).
func (a *Adapter) PlayQuery(ctx context.Context, query string) error {
	if st := a.State(); !st.Connected || !st.LoggedIn {
		return adapters.ErrUnavailable
	}

	if isLikedQuery(query) {
		return a.PlayLiked(ctx)
	}

	a.lg.Printf("[spotify] resolving query %q...", query)

	uri, err := a.resolver.ResolveURI(ctx, query)
	if err != nil {
		a.lg.Printf("[spotify] resolve failed: %v", err)
		return fmt.Errorf("spotify resolve: %w", err)
	}

	a.lg.Printf("[spotify] playing URI %q in Soloist", uri)
	return a.playURI(ctx, uri)
}

// PlayLiked запускает «Любимые треки» пользователя: первый трек — командой play,
// остальные ставятся в очередь Soloist (add_to_queue). Требуется пользовательский
// refresh-токен (однократный `openquasar-client spotify-login` на ПК).
func (a *Adapter) PlayLiked(ctx context.Context) error {
	if st := a.State(); !st.Connected || !st.LoggedIn {
		return adapters.ErrUnavailable
	}

	a.lg.Printf("[spotify] resolving liked tracks...")
	uris, err := a.resolver.LikedTrackURIs(ctx, 50)
	if err != nil {
		a.lg.Printf("[spotify] liked tracks failed: %v", err)
		return err
	}

	if len(uris) == 0 {
		return fmt.Errorf("spotify: no liked tracks available")
	}
	a.lg.Printf("[spotify] playing %d liked track(s), first: %s", len(uris), uris[0])
	if err := a.playURI(ctx, uris[0]); err != nil {
		return err
	}
	for _, uri := range uris[1:] {
		if err := a.client.SendCommand(ctx, CommandRequest{Type: "command", Command: "add_to_queue", URI: uri}); err != nil {
			a.lg.Printf("[spotify] add_to_queue %s: %v", uri, err)
			break
		}
	}
	return nil
}

// Suspend реализует audio focus для Spotify: на станциях с общим аппаратным
// микшером ставит Soloist на паузу без снижения общей громкости ALSA (чтобы не
// приглушать TTS Алисы и будильники); при наличии независимого микшера выполняет
// volume ducking с подсчётом вложенных ссылок и восстановлением по финальному релизу.
func (a *Adapter) Suspend() func() {
	a.volumeMu.Lock()
	defer a.volumeMu.Unlock()
	a.mu.Lock()
	if a.client == nil {
		a.mu.Unlock()
		return func() {}
	}
	st := a.client.State()

	if a.sharedHardwareAudio {
		if a.duckDepth > 0 && a.suspendedPlayback {
			a.duckDepth++
			epoch := a.suspendEpoch
			a.mu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() { a.releaseSharedSuspend(epoch) })
			}
		}
		if st.Status != "playing" {
			a.mu.Unlock()
			return func() {}
		}
		a.duckDepth = 1
		a.suspendedPlayback = true
		epoch := a.suspendEpoch
		a.mu.Unlock()

		_ = a.client.Pause(context.Background())
		var once sync.Once
		return func() {
			once.Do(func() { a.releaseSharedSuspend(epoch) })
		}
	}

	apply, get := a.volumeApply, a.volumeGet
	if apply == nil || get == nil {
		a.mu.Unlock()
		return func() {}
	}
	if st.Status != "playing" {
		a.mu.Unlock()
		return func() {}
	}

	firstDuck := a.duckDepth == 0
	if firstDuck {
		origVol, err := get()
		if err != nil || origVol < 0 {
			a.mu.Unlock()
			return func() {}
		}
		a.origVolume = origVol
		a.userChangedVol = false
	}
	a.duckDepth++
	origVol := a.origVolume
	epoch := a.suspendEpoch
	a.mu.Unlock()

	if firstDuck {
		// Ducking никогда не делает звук громче исходного.
		duckedVol := 15
		if origVol < 20 {
			duckedVol = 5
		}
		if origVol <= 15 {
			duckedVol = origVol
		}
		if duckedVol > origVol {
			duckedVol = origVol
		}
		_ = a.applyVolume(duckedVol)
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			a.volumeMu.Lock()
			defer a.volumeMu.Unlock()
			a.mu.Lock()
			if a.suspendEpoch != epoch {
				a.mu.Unlock()
				return
			}
			a.duckDepth--
			if a.duckDepth < 0 {
				a.duckDepth = 0
			}
			if a.duckDepth > 0 {
				a.mu.Unlock()
				return
			}
			restoreVol := a.origVolume
			if a.userChangedVol {
				restoreVol = a.userVol
				a.userChangedVol = false
			}
			a.mu.Unlock()

			_ = a.applyVolume(restoreVol)
		})
	}
}

func (a *Adapter) releaseSharedSuspend(epoch uint64) {
	a.mu.Lock()
	if a.suspendEpoch != epoch || !a.suspendedPlayback {
		a.mu.Unlock()
		return
	}
	a.duckDepth--
	if a.duckDepth > 0 {
		a.mu.Unlock()
		return
	}
	a.duckDepth = 0
	a.suspendedPlayback = false
	client := a.client
	a.mu.Unlock()

	if client != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = client.Play(ctx, "")
	}
}

func (a *Adapter) stopYandexMedia() {
	a.mu.RLock()
	mp := a.media
	a.mu.RUnlock()

	if mp != nil {
		st, _ := mp.GetState()
		if st == media.StatePlaying {
			_ = mp.Pause()
		}
	}
}

func (a *Adapter) onSpotifyStateChange(st PlaybackState) {
	if st.Status == "playing" {
		a.stopYandexMedia()
		a.lg.Printf("[spotify] now playing: %s - %s (vol: %d%%)", st.Artist, st.Title, st.Volume)
	}
}
