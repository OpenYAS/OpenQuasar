package settings

import (
	"errors"
	"fmt"
	"sync"

	"github.com/OpenYAS/yass/pkg/hal"
)

// AudioLimit caps volume writes through the Client's controlled audio paths.
type AudioLimit struct {
	hal.AudioController
	mu  sync.Mutex
	max int
}

func LimitAudio(audio hal.AudioController) *AudioLimit {
	return &AudioLimit{AudioController: audio, max: 100}
}

func (a *AudioLimit) SetVolume(volume int) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.writeVolume(volume, a.max)
}

// writeVolume is called with mu held. A configured safety limit is effective
// only if the mixer confirms a level within that limit.
func (a *AudioLimit) writeVolume(volume, maximum int) error {
	if err := a.AudioController.SetVolume(min(volume, maximum)); err != nil || maximum == 100 {
		return err
	}
	actual, err := a.AudioController.Volume()
	if err != nil {
		return fmt.Errorf("verify volume limit: %w", err)
	}
	if actual > maximum {
		return fmt.Errorf("mixer volume %d exceeds configured limit %d", actual, maximum)
	}
	return nil
}

func (a *AudioLimit) SetMuted(muted bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.AudioController.SetMuted(muted); err != nil || muted || a.max == 100 {
		return err
	}
	return a.clamp()
}

func (a *AudioLimit) MuteAvailable() bool {
	if ma, ok := a.AudioController.(interface{ MuteAvailable() bool }); ok {
		return ma.MuteAvailable()
	}
	_, err := a.AudioController.IsMuted()
	return !errors.Is(err, hal.ErrUnsupported) && !errors.Is(err, hal.ErrUnavailable)
}

func (a *AudioLimit) HardwareMuteAvailable() bool {
	if hma, ok := a.AudioController.(interface{ HardwareMuteAvailable() bool }); ok {
		return hma.HardwareMuteAvailable()
	}
	return a.MuteAvailable()
}

func (a *AudioLimit) MuteStatus() hal.MuteState {
	if ms, ok := a.AudioController.(hal.MuteStatusController); ok {
		return ms.MuteStatus()
	}
	muted, err := a.AudioController.IsMuted()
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

func (a *AudioLimit) AudioState() hal.AudioState {
	if sc, ok := a.AudioController.(hal.AudioStateController); ok {
		return sc.AudioState()
	}
	st := hal.AudioState{
		PlaybackAvailable:     a.AudioController.PlaybackAvailable(),
		CaptureAvailable:      a.AudioController.CaptureAvailable(),
		MuteAvailable:         a.MuteAvailable(),
		HardwareMuteAvailable: a.HardwareMuteAvailable(),
	}
	if v, err := a.AudioController.Volume(); err == nil {
		st.Volume = v
		st.VolumeKnown = true
	}
	if m, err := a.AudioController.IsMuted(); err == nil {
		st.Muted = m
		st.MuteKnown = true
	}
	return st
}

func (a *AudioLimit) AudioFormats() hal.AudioFormatCapabilities {
	if fc, ok := a.AudioController.(hal.AudioFormatsController); ok {
		return fc.AudioFormats()
	}
	return hal.AudioFormatCapabilities{
		PlaybackAvailable:     a.AudioController.PlaybackAvailable(),
		CaptureAvailable:      a.AudioController.CaptureAvailable(),
		MuteAvailable:         a.MuteAvailable(),
		HardwareMuteAvailable: a.HardwareMuteAvailable(),
	}
}

func (a *AudioLimit) clamp() error {
	v, err := a.AudioController.Volume()
	if err != nil {
		return err
	}
	if v > a.max {
		return a.writeVolume(a.max, a.max)
	}
	return nil
}

func (a *AudioLimit) ApplyLimit(maximum int) (func() error, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	previousMax := a.max
	if maximum >= previousMax {
		a.max = maximum
		return func() error {
			a.mu.Lock()
			defer a.mu.Unlock()
			a.max = previousMax
			return a.clamp()
		}, nil
	}
	v, err := a.AudioController.Volume()
	if err != nil {
		return nil, err
	}
	clamped := v > maximum
	if clamped {
		if err := a.writeVolume(maximum, maximum); err != nil {
			return nil, errors.Join(err, a.AudioController.SetVolume(v))
		}
	}
	a.max = maximum
	return func() error {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.max = previousMax
		if clamped {
			return a.AudioController.SetVolume(v)
		}
		return nil
	}, nil
}
