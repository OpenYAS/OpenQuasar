package hardware

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/OpenYAS/yass/pkg/audio"
	"github.com/OpenYAS/yass/pkg/hal"

	"openquasar/client/adapters"
	"openquasar/pkg/audiowav"
)

// mapErr приводит ошибки-ограничители YASS к ограничителям клиентских
// интерфейсов, чтобы коды ошибок Wire v1 (native.hardwareErr) сохранялись.
func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, hal.ErrUnsupported):
		return adapters.ErrUnsupported
	case errors.Is(err, hal.ErrUnavailable):
		return adapters.ErrUnavailable
	case errors.Is(err, hal.ErrMuteUnverified):
		return fmt.Errorf("%w: %v", adapters.ErrMuteUnverified, err)
	default:
		return err
	}
}

// AudioAdapter реализует adapters.AudioAdapter поверх аудиоконтроллера YASS
// и опционального контроллера воспроизведения (медиаплеер клиента).
// Микшер и транспорт воспроизведения остаются раздельными возможностями.
type AudioAdapter struct {
	sub   hal.AudioController
	ctrl  adapters.PlaybackControl
	track adapters.TrackControl
}

// NewAudioAdapter собирает аудиоадаптер над YASS-аудио. Передача control
// включает транспортные методы (Play/Pause/Stop/Playing), track — Next/Prev.
func NewAudioAdapter(sub hal.AudioController, control ...adapters.PlaybackControl) *AudioAdapter {
	a := &AudioAdapter{sub: sub}
	if len(control) > 0 {
		a.ctrl = control[0]
		if t, ok := a.ctrl.(adapters.TrackControl); ok {
			a.track = t
		}
	}
	return a
}

// AudioAvailable сообщает о доступности микшера.
func (a *AudioAdapter) AudioAvailable() bool { return a.sub != nil }

// MuteAvailable сообщает о поддержке заглушения динамика без запуска внешнего процесса.
func (a *AudioAdapter) MuteAvailable() bool {
	if a.sub == nil {
		return false
	}
	if m, ok := a.sub.(interface{ MuteAvailable() bool }); ok {
		return m.MuteAvailable()
	}
	_, err := a.sub.IsMuted()
	return !errors.Is(err, hal.ErrUnsupported) && !errors.Is(err, hal.ErrUnavailable)
}

// HardwareMuteAvailable сообщает о наличии подтверждённого аппаратного mute.
func (a *AudioAdapter) HardwareMuteAvailable() bool {
	if a.sub == nil {
		return false
	}
	if hma, ok := a.sub.(interface{ HardwareMuteAvailable() bool }); ok {
		return hma.HardwareMuteAvailable()
	}
	return a.MuteAvailable()
}

// MuteStatus возвращает детализированное состояние mute (hardware vs software fallback).
func (a *AudioAdapter) MuteStatus() hal.MuteState {
	if a.sub == nil {
		return hal.MuteState{Mode: hal.MuteModeUnavailable, Error: hal.ErrUnavailable.Error()}
	}
	if ms, ok := a.sub.(hal.MuteStatusController); ok {
		return ms.MuteStatus()
	}
	muted, err := a.sub.IsMuted()
	if err != nil {
		mode := hal.MuteModeUnknown
		switch {
		case errors.Is(err, hal.ErrUnsupported):
			mode = hal.MuteModeUnsupported
		case errors.Is(err, hal.ErrUnavailable):
			mode = hal.MuteModeUnavailable
		case errors.Is(err, hal.ErrMutePartial):
			mode = hal.MuteModePartial
		}
		return hal.MuteState{Mode: mode, Error: err.Error()}
	}
	return hal.MuteState{
		Muted:    muted,
		Known:    true,
		Hardware: a.HardwareMuteAvailable(),
		Mode:     hal.MuteModeHardware,
	}
}

// PlaybackAvailable сообщает о наличии контроллера воспроизведения.
func (a *AudioAdapter) PlaybackAvailable() bool { return a.ctrl != nil }

func (a *AudioAdapter) SetVolume(v int) error {
	if a.sub == nil {
		return adapters.ErrUnavailable
	}
	return mapErr(a.sub.SetVolume(v))
}

func (a *AudioAdapter) Volume() (int, error) {
	if a.sub == nil {
		return 0, adapters.ErrUnavailable
	}
	v, err := a.sub.Volume()
	return v, mapErr(err)
}

func (a *AudioAdapter) IsMuted() (bool, error) {
	if a.sub == nil {
		return false, adapters.ErrUnavailable
	}
	m, err := a.sub.IsMuted()
	return m, mapErr(err)
}

func (a *AudioAdapter) SetMuted(muted bool) error {
	if a.sub == nil {
		return adapters.ErrUnavailable
	}
	return mapErr(a.sub.SetMuted(muted))
}

func (a *AudioAdapter) Play() error {
	if a.ctrl == nil {
		return adapters.ErrUnsupported
	}
	return a.ctrl.Play()
}

func (a *AudioAdapter) Pause() error {
	if a.ctrl == nil {
		return adapters.ErrUnsupported
	}
	return a.ctrl.Pause()
}

func (a *AudioAdapter) Stop() error {
	if a.ctrl == nil {
		return adapters.ErrUnsupported
	}
	return a.ctrl.Stop()
}

func (a *AudioAdapter) Next() error {
	if a.track == nil {
		return adapters.ErrUnsupported
	}
	return a.track.Next()
}

func (a *AudioAdapter) Prev() error {
	if a.track == nil {
		return adapters.ErrUnsupported
	}
	return a.track.Prev()
}

func (a *AudioAdapter) Playing() (bool, error) {
	if a.ctrl == nil {
		return false, adapters.ErrUnsupported
	}
	return a.ctrl.Playing()
}

// StreamAdapter реализует adapters.AudioStreamAdapter поверх аудиоконтроллера
// YASS: захват микрофонов, воспроизведение PCM/WAV и сигналы обратной связи.
type StreamAdapter struct {
	sub hal.AudioController
}

// NewStreamAdapter собирает потоковый аудиоадаптер над YASS-аудио.
func NewStreamAdapter(sub hal.AudioController) *StreamAdapter {
	return &StreamAdapter{sub: sub}
}

func (a *StreamAdapter) CaptureAvailable() bool { return a.sub != nil && a.sub.CaptureAvailable() }

func (a *StreamAdapter) StartCapture(ctx context.Context, sampleRate, channels int) (io.ReadCloser, error) {
	if a.sub == nil {
		return nil, adapters.ErrUnavailable
	}
	r, err := a.sub.StartCapture(ctx, sampleRate, channels)
	return r, mapErr(err)
}

// AECCaptureAvailable reports whether the underlying YASS HAL provides a
// runtime-openable multichannel AEC stream (determined by station ALSA/HAL config).
func (a *StreamAdapter) AECCaptureAvailable() bool {
	if a.sub == nil {
		return false
	}
	mc, ok := a.sub.(hal.MultichannelAudioController)
	if !ok || !mc.AECReferenceAvailable() {
		return false
	}
	// YASS *alsa.Audio implements AECRuntimeAvailable() checking OS multi_capture config;
	// non-ALSA mocks lacking this probe stay on standard capture unless explicitly enabled.
	rt, ok := a.sub.(interface{ AECRuntimeAvailable() bool })
	return ok && rt.AECRuntimeAvailable()
}

// aecChannelMap maps HAL multichannel capture layouts into microphone and
// speaker loopback reference channel indices for audiowav.NewAECReader.
func aecChannelMap(info hal.AudioStreamInfo) (micCh, refCh []int, ok bool) {
	switch info.Layout {
	case hal.LayoutMicsLoopback6Ch:
		if info.SampleRate == 48000 && info.Channels == 6 {
			return []int{0, 1, 2, 3}, []int{4, 5}, true
		}
	case hal.LayoutMics4Ref4Raw8Ch:
		if info.SampleRate == 96000 && info.Channels == 8 {
			return []int{0, 1, 2, 3}, []int{4, 5, 6, 7}, true
		}
	case hal.LayoutMics6Ref5Raw13Ch:
		if info.SampleRate == 96000 && info.Channels == 13 {
			return []int{0, 1, 2, 3, 4, 5}, []int{6, 7, 8, 9, 10}, true
		}
	case hal.LayoutMics7Ref4Raw16Ch:
		if info.SampleRate == 48000 && info.Channels == 16 {
			return []int{0, 1, 2, 3, 4, 5, 6}, []int{8, 9, 10, 11}, true
		}
	}
	return nil, nil, false
}

// StartAECCapture opens a single synchronized multichannel AEC reference stream when
// runtime-available, applies pure-Go echo cancellation, and emits target 16 kHz mono PCM.
// Falls back automatically to plain StartCapture if multi_capture is unavailable or fails before producing audio.
func (a *StreamAdapter) StartAECCapture(ctx context.Context, sampleRate, channels int) (io.ReadCloser, bool, error) {
	if a.sub == nil {
		return nil, false, adapters.ErrUnavailable
	}
	if sampleRate == 0 {
		sampleRate = 16000
	}
	if channels == 0 {
		channels = 1
	}
	if sampleRate != 16000 || channels != 1 || !a.AECCaptureAvailable() {
		r, err := a.StartCapture(ctx, sampleRate, channels)
		return r, false, err
	}
	mc := a.sub.(hal.MultichannelAudioController)
	rawStream, info, err := mc.StartAECCapture(ctx)
	if err != nil {
		r, fbErr := a.StartCapture(ctx, sampleRate, channels)
		return r, false, fbErr
	}
	micCh, refCh, ok := aecChannelMap(info)
	if !ok {
		_ = rawStream.Close()
		r, fbErr := a.StartCapture(ctx, sampleRate, channels)
		return r, false, fbErr
	}
	aecReader, err := audiowav.NewAECReader(rawStream, info.SampleRate, info.Channels, micCh, refCh)
	if err != nil {
		_ = rawStream.Close()
		r, fbErr := a.StartCapture(ctx, sampleRate, channels)
		return r, false, fbErr
	}
	return &aecFallbackReader{
		ctx:        ctx,
		sampleRate: sampleRate,
		channels:   channels,
		adapter:    a,
		cur:        aecReader,
		aecActive:  true,
	}, true, nil
}

type aecFallbackReader struct {
	mu         sync.Mutex
	ctx        context.Context
	sampleRate int
	channels   int
	adapter    *StreamAdapter
	cur        io.ReadCloser
	produced   bool
	closed     bool
	aecActive  bool
}

// AECActive reports whether the stream is currently reading from the AEC reference source.
func (f *aecFallbackReader) AECActive() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.aecActive
}

func (f *aecFallbackReader) Read(p []byte) (int, error) {
	f.mu.Lock()
	cur := f.cur
	produced := f.produced
	closed := f.closed
	f.mu.Unlock()
	if closed || cur == nil {
		return 0, io.ErrClosedPipe
	}
	n, err := cur.Read(p)
	if n > 0 {
		f.mu.Lock()
		f.produced = true
		f.mu.Unlock()
		return n, err
	}
	if !produced && err != nil && f.ctx.Err() == nil {
		// Runtime ALSA multi_capture exited immediately before yielding any PCM:
		// release it and fall back once to standard single-stream StartCapture.
		_ = cur.Close()
		fb, fbErr := f.adapter.StartCapture(f.ctx, f.sampleRate, f.channels)
		if fbErr != nil {
			return 0, err
		}
		f.mu.Lock()
		if f.closed {
			f.mu.Unlock()
			_ = fb.Close()
			return 0, io.ErrClosedPipe
		}
		f.cur = fb
		f.produced = true
		f.aecActive = false
		f.mu.Unlock()
		return fb.Read(p)
	}
	return n, err
}

func (f *aecFallbackReader) Close() error {
	f.mu.Lock()
	f.closed = true
	cur := f.cur
	f.cur = nil
	f.mu.Unlock()
	if cur != nil {
		return cur.Close()
	}
	return nil
}

func (a *StreamAdapter) PlaybackAvailable() bool { return a.sub != nil && a.sub.PlaybackAvailable() }

func (a *StreamAdapter) PlayAudioStream(ctx context.Context, data []byte, format string) error {
	if a.sub == nil {
		return adapters.ErrUnavailable
	}
	if len(data) == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	payload := data
	targetFormat := format

	// Если передан «сырой» 16кГц моно PCM (например, TTS от UniProxy),
	// повышаем частоту до 48кГц стерео для универсальной совместимости с аудиотрактом.
	if !audio.IsWAV(data) {
		pcmFmt, err := audio.ParseFormat(format, audio.PCMFormat{SampleRate: 48000, Channels: 1})
		if err == nil {
			if pcmFmt.Channels == 1 && pcmFmt.SampleRate == 16000 {
				payload = pcm16kTo48kStereo(data)
				targetFormat = "audio/x-pcm;rate=48000;channels=2"
			} else if pcmFmt.Channels == 1 {
				payload = audio.MonoToStereo(data)
				targetFormat = fmt.Sprintf("audio/x-pcm;rate=%d;channels=2", pcmFmt.SampleRate)
			}
		}
	}

	return mapErr(a.sub.PlayStream(ctx, payload, targetFormat))
}

// PlayReaderStream воспроизводит аудиопоток из io.Reader через YASS без загрузки в память.
func (a *StreamAdapter) PlayReaderStream(ctx context.Context, r io.Reader, format string) error {
	if a.sub == nil {
		return adapters.ErrUnavailable
	}
	if r == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if s, ok := a.sub.(hal.StreamAudioController); ok {
		return mapErr(s.PlayReader(ctx, r, format))
	}

	return fmt.Errorf("%w: audio backend %T does not support streaming playback (StreamAudioController required)", adapters.ErrUnsupported, a.sub)
}

// PlayEarcon проигрывает сигнал обратной связи: "activation" (по умолчанию),
// "cancel" или "error". Именование совпадает с контрактом YASS.
func (a *StreamAdapter) PlayEarcon(ctx context.Context, kind string) error {
	if a.sub == nil {
		return adapters.ErrUnavailable
	}
	switch kind {
	case "cancel", "error":
	default:
		kind = "activation"
	}

	return mapErr(a.sub.PlayChime(ctx, kind))
}

func (a *StreamAdapter) StopPlayback() error {
	if a.sub == nil {
		return adapters.ErrUnavailable
	}
	return mapErr(a.sub.StopPlayback())
}

// SetMicGain применяет аппаратное усиление микрофонов через YASS
// (optional capability MicrophoneGainController; на Station Lite — ALSA
// контрол "PDM Gain"). Модели без такого контроля возвращают
// ErrUnsupported: приложение продолжает работать без управления gain.
func (a *StreamAdapter) SetMicGain(ctx context.Context, gain int) error {
	if a.sub == nil {
		return adapters.ErrUnavailable
	}
	mg, ok := a.sub.(hal.MicrophoneGainController)
	if !ok {
		return adapters.ErrUnsupported
	}
	return mapErr(mg.SetMicrophoneGain(ctx, gain))
}

// GetMicGain возвращает последнее применённое в сессии усиление.
// До первого SetMicrophoneGain YASS возвращает ошибку (драйвер не
// выдумывает наблюдения о железе) — она пробрасывается вызывающему.
func (a *StreamAdapter) GetMicGain(ctx context.Context) (int, error) {
	if a.sub == nil {
		return 0, adapters.ErrUnavailable
	}
	mg, ok := a.sub.(hal.MicrophoneGainController)
	if !ok {
		return 0, adapters.ErrUnsupported
	}
	v, err := mg.GetMicrophoneGain(ctx)
	return v, mapErr(err)
}

func pcm16kTo48kStereo(mono []byte) []byte {
	numIn := len(mono) / 2
	if numIn == 0 {
		return nil
	}
	out := make([]byte, numIn*3*4) // 3x сэмплов, 4 байта на стереофрейм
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
