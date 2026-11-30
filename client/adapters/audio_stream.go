package adapters

import (
	"context"
	"errors"
	"io"
)

// AudioStreamAdapter exchanges S16_LE capture PCM and complete playback payloads.
// Реализация предоставляется пакетом client/hardware поверх YASS.
type AudioStreamAdapter interface {
	CaptureAvailable() bool
	StartCapture(context.Context, int, int) (io.ReadCloser, error)
	PlaybackAvailable() bool
	PlayAudioStream(context.Context, []byte, string) error
	PlayReaderStream(context.Context, io.Reader, string) error
	PlayEarcon(context.Context, string) error
	StopPlayback() error
}

type NoopAudioStream struct{}

func (NoopAudioStream) CaptureAvailable() bool  { return false }
func (NoopAudioStream) PlaybackAvailable() bool { return false }
func (NoopAudioStream) StartCapture(context.Context, int, int) (io.ReadCloser, error) {
	return nil, errors.New("audio capture not available")
}
func (NoopAudioStream) PlayAudioStream(context.Context, []byte, string) error     { return nil }
func (NoopAudioStream) PlayReaderStream(context.Context, io.Reader, string) error { return nil }
func (NoopAudioStream) PlayEarcon(context.Context, string) error                  { return nil }
func (NoopAudioStream) StopPlayback() error                                       { return nil }

// MicGainController — аппаратное усиление микрофонов (optional capability
// YASS HAL, например ALSA-контрол "PDM Gain" на Station Lite). Реализуется
// адаптером client/hardware через type assertion; модели без такого
// контроля возвращают ErrUnsupported. Независимо от микрофонного mute и
// громкости динамика.
type MicGainController interface {
	SetMicGain(ctx context.Context, gain int) error
	GetMicGain(ctx context.Context) (int, error)
}

// AECCaptureController — опциональный интерфейс потокового адаптера для захвата
// единого синхронизированного микрофонного + loopback-reference потока (например,
// ALSA multi_capture на Station Lite) с возвратом очищенного PCM в целевом формате.
type AECCaptureController interface {
	AECCaptureAvailable() bool
	StartAECCapture(ctx context.Context, sampleRate, channels int) (stream io.ReadCloser, active bool, err error)
}
