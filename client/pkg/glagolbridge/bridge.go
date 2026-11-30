// Package glagolbridge adapts Glagol commands to one device command executor.
package glagolbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
	"sync"
	"time"

	"openquasar/client/adapters"
	"openquasar/client/pkg/device"
	"openquasar/compatibility/glagol"
	"openquasar/pkg/wire"
)

type TextSender interface {
	Ask(context.Context, string) (string, error)
}

type Bridge struct {
	handler    device.Handler
	audio      adapters.AudioAdapter
	log        *log.Logger
	version    string
	mu         sync.RWMutex
	textSender TextSender
}

func New(h device.Handler, audio adapters.AudioAdapter, version string, lg *log.Logger) *Bridge {
	if lg == nil {
		lg = log.Default()
	}
	if audio == nil {
		audio = adapters.NoopAudio{}
	}
	return &Bridge{handler: h, audio: audio, version: version, log: lg}
}

func (b *Bridge) SetTextSender(s TextSender) { b.mu.Lock(); b.textSender = s; b.mu.Unlock() }
func (b *Bridge) SoftwareVersion() string {
	if b.version != "" {
		return b.version
	}
	return "неизвестно"
}

func (b *Bridge) GetVolume() (float64, error) {
	if b.handler != nil {
		if st := b.handler.State(); st != nil && st.Volume != nil {
			return float64(*st.Volume) / 100, nil
		}
	}
	if b.audio.AudioAvailable() {
		vol, err := b.audio.Volume()
		if err != nil {
			return 0, err
		}
		return float64(vol) / 100, nil
	}
	return 0, adapters.ErrUnavailable
}

// Handler is authoritative when present: never perform the hardware operation
// first and then repeat it through native.HandleCommand.
func (b *Bridge) execute(command string, params json.RawMessage, fallback func() error) error {
	if b.handler != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, _, err := b.handler.HandleCommand(ctx, command, params)
		if err != nil {
			return fmt.Errorf("handler command: %w", err)
		}
		return nil
	}
	if !b.audio.AudioAvailable() {
		return adapters.ErrUnavailable
	}
	return fallback()
}

func (b *Bridge) SetVolume(v float64) error {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1 {
		return errors.New("volume must be finite and 0..1")
	}
	volume := int(math.Round(v * 100))
	params, err := json.Marshal(map[string]int{"volume": volume})
	if err != nil {
		return err
	}
	return b.execute(wire.CmdVolumeSet, params, func() error { return b.audio.SetVolume(volume) })
}
func (b *Bridge) Play() error  { return b.execute(wire.CmdPlaybackPlay, nil, b.audio.Play) }
func (b *Bridge) Pause() error { return b.execute(wire.CmdPlaybackPause, nil, b.audio.Pause) }
func (b *Bridge) Stop() error  { return b.execute(wire.CmdPlaybackStop, nil, b.audio.Stop) }
func (b *Bridge) Next() error  { return b.execute(wire.CmdPlaybackNext, nil, b.audio.Next) }
func (b *Bridge) Prev() error  { return b.execute(wire.CmdPlaybackPrev, nil, b.audio.Prev) }

func (b *Bridge) IsPlaying() bool {
	if b.handler != nil {
		if st := b.handler.State(); st != nil && st.Playing != nil {
			return *st.Playing
		}
	}
	playing, err := b.audio.Playing()
	return err == nil && playing
}

func (b *Bridge) SendText(text string) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("empty text")
	}
	b.mu.RLock()
	sender := b.textSender
	b.mu.RUnlock()
	if sender == nil {
		return adapters.ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := sender.Ask(ctx, text); err != nil {
		return fmt.Errorf("send text: %w", err)
	}
	return nil
}

var _ glagol.Backend = (*Bridge)(nil)
