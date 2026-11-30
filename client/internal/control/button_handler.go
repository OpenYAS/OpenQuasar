// Package control реализует локальные правила управления Станцией:
// реакцию на аппаратные сенсорные кнопки, приоритет звонящего будильника,
// управление воспроизведением музыки и активацию голосовой сессии.
package control

import (
	"context"
	"errors"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/input"
	"github.com/OpenYAS/yass/pkg/led"

	"openquasar/client/adapters"
	"openquasar/client/pkg/alarms"
	"openquasar/client/pkg/alice"
	"openquasar/client/pkg/media"
	"openquasar/client/pkg/spotter"
)

// Deps определяет зависимости для ButtonController. Аппаратные типы
// (хаб ввода, аудио, LED) предоставлены YASS.
type Deps struct {
	Hub               *input.Hub
	Audio             hal.AudioController
	Indicators        hal.LedController
	Display           hal.DisplayController
	DisplaySync       *DisplaySync
	Timers            *alarms.TimerManager
	Media             *media.MediaPlayer
	Addon             adapters.PlaybackAddon // опциональное дополнение плеера (Spotify и др.)
	Alice             *alice.Coordinator
	Spotter           *spotter.Engine
	MicCaptureBlocked func() bool
	Logger            *log.Logger
	OnVolumeChange    func(vol int)
	OnMicMuteChange   func(muted bool)
}

// ButtonController координирует обработку событий кнопок и переключателей.
type ButtonController struct {
	deps        Deps
	lg          *log.Logger
	displaySync *DisplaySync
	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	volumeStep  atomic.Int32
}

// NewButtonController создает контроллер кнопок.
func NewButtonController(deps Deps) *ButtonController {
	lg := deps.Logger
	if lg == nil {
		lg = log.Default()
	}
	controller := &ButtonController{
		deps: deps,
		lg:   lg,
	}
	if deps.DisplaySync != nil {
		controller.displaySync = deps.DisplaySync
	} else if deps.Display != nil {
		controller.displaySync = NewDisplaySync(DisplaySyncConfig{
			Display: deps.Display,
			Logger:  lg,
		})
	}
	controller.SetVolumeStep(10)
	return controller
}

// Start запускает цикл подписки на InputHub и обработки событий в фоновом режиме.
func (c *ButtonController) Start(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.done != nil {
		select {
		case <-c.done:
		default:
			return nil
		}
	}
	if c.displaySync != nil {
		_ = c.displaySync.Start(ctx)
	}
	if c.deps.Hub == nil {
		return nil
	}

	runCtx, cancel := context.WithCancel(ctx)
	sub, err := c.deps.Hub.Subscribe(runCtx)
	if err != nil {
		cancel()
		c.applyMicMute(true)
		return err
	}

	done := make(chan struct{})
	c.cancel, c.done = cancel, done
	// Apply the initial level before Start returns. The subscription queues
	// subsequent transitions while the initial state is being applied.
	if muted, known := c.initialMicMute(); known {
		c.applyMicMute(muted)
	}

	go func() {
		defer close(done)
		defer cancel()
		for {
			err := c.consumeInput(runCtx, sub)
			sub.Close()
			if runCtx.Err() != nil {
				return
			}
			c.applyMicMute(true)
			c.lg.Printf("[control] input subscription disconnected; microphone disabled: %v", err)
			if !errors.Is(err, input.ErrOverflow) {
				return
			}
			sub, err = c.deps.Hub.Subscribe(runCtx)
			if err != nil {
				c.lg.Printf("[control] input subscription recovery: %v", err)
				return
			}
			if muted, known := c.initialMicMute(); known {
				c.applyMicMute(muted)
			}
		}
	}()

	return nil
}

// consumeInput discards queued events once the subscription loses continuity.
func (c *ButtonController) consumeInput(ctx context.Context, sub *input.Subscription) error {
	var checks <-chan time.Time
	if c.deps.MicCaptureBlocked != nil && (c.deps.Alice != nil || c.deps.Spotter != nil) {
		// evdev can lose the confirmed switch state without a button event.
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		checks = ticker.C
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-checks:
			blocked := c.deps.MicCaptureBlocked()
			if (c.deps.Alice != nil && c.deps.Alice.IsMicMuted() != blocked) ||
				(c.deps.Spotter != nil && c.deps.Spotter.MicMuted() != blocked) {
				c.applyMicMute(blocked)
			}
		case ev, ok := <-sub.Events:
			if err := sub.Err(); err != nil || !ok {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if ev.Button == hal.ButtonMicMute && c.deps.MicCaptureBlocked != nil {
				c.applyMicMute(c.deps.MicCaptureBlocked())
			} else {
				c.HandleEvent(ev)
			}
		}
	}
}

// Stop плавно останавливает обработчик кнопок.
func (c *ButtonController) Stop() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.done != nil {
		c.cancel()
		<-c.done
		c.cancel, c.done = nil, nil
	}
	if c.displaySync != nil {
		if err := c.displaySync.Stop(); err != nil {
			c.lg.Printf("[control] display sync stop: %v", err)
		}
	}
	return nil
}

// HandleEvent обрабатывает единичное событие ввода с соблюдением приоритетов:
// 1. Приоритет звонящего таймера/будильника: Play/Pause выключает звонок.
// 2. Управление медиаплеером: Play/Pause ставит воспроизведение на паузу или возобновляет.
// 3. Активация ассистента: Play/Pause или Action запускает Алису, если медиа не играет.
// 4. Регулировка громкости: Vol+ / Vol- меняют громкость на заданный шаг.
// 5. Аппаратный Mute: переключатель микрофона мутирует Алису и споттер.
func (c *ButtonController) HandleEvent(ev hal.InputEvent) {
	switch ev.Button {
	case hal.ButtonVolumeUp:
		if ev.Pressed && c.deps.Audio != nil {
			cur, err := c.deps.Audio.Volume()
			if err != nil {
				cur = 0
			}
			newVol := cur + int(c.volumeStep.Load())
			if newVol > 100 {
				newVol = 100
			}
			if err := c.deps.Audio.SetVolume(newVol); err != nil {
				c.lg.Printf("[control] touch Vol+ failed to set volume: %v", err)
			}
			actualVol, err := c.deps.Audio.Volume()
			if err != nil {
				actualVol = newVol
			}
			if c.deps.Addon != nil {
				_ = c.deps.Addon.SetVolume(actualVol)
			}
			if c.deps.Indicators != nil {
				_ = c.deps.Indicators.SetState(string(led.StateVolume))
			}
			if c.displaySync != nil {
				c.displaySync.ShowVolume(actualVol)
			}
			if c.deps.OnVolumeChange != nil {
				c.deps.OnVolumeChange(actualVol)
			}
			c.lg.Printf("[control] touch Vol+ pressed -> volume %d%%", actualVol)
		}

	case hal.ButtonVolumeDown:
		if ev.Pressed && c.deps.Audio != nil {
			cur, err := c.deps.Audio.Volume()
			if err != nil {
				cur = 0
			}
			newVol := cur - int(c.volumeStep.Load())
			if newVol < 0 {
				newVol = 0
			}
			if err := c.deps.Audio.SetVolume(newVol); err != nil {
				c.lg.Printf("[control] touch Vol- failed to set volume: %v", err)
			}
			actualVol, err := c.deps.Audio.Volume()
			if err != nil {
				actualVol = newVol
			}
			if c.deps.Addon != nil {
				_ = c.deps.Addon.SetVolume(actualVol)
			}
			if c.deps.Indicators != nil {
				_ = c.deps.Indicators.SetState(string(led.StateVolume))
			}
			if c.displaySync != nil {
				c.displaySync.ShowVolume(actualVol)
			}
			if c.deps.OnVolumeChange != nil {
				c.deps.OnVolumeChange(actualVol)
			}
			c.lg.Printf("[control] touch Vol- pressed -> volume %d%%", actualVol)
		}

	case hal.ButtonMicMute:
		c.applyMicMute(ev.Pressed)
		c.lg.Printf("[control] mic mute: muted=%v", ev.Pressed)

	case hal.ButtonPlayPause, hal.ButtonAction:
		if !ev.Pressed {
			return
		}

		// ПРИОРИТЕТ 1: Звонящий будильник/таймер
		if c.deps.Timers != nil && c.deps.Timers.IsRinging() {
			c.deps.Timers.StopRinging()
			c.lg.Printf("[control] touch Play/Pause: stopped ringing alarm")
			return
		}

		// ПРИОРИТЕТ 2: Spotify играет -> Пауза
		if c.deps.Addon != nil {
			if playing, _ := c.deps.Addon.Playing(); playing {
				_ = c.deps.Addon.Pause()
				c.lg.Printf("[control] touch Play/Pause: paused Spotify")
				return
			}
		}

		// ПРИОРИТЕТ 3: Медиаплеер играет -> Пауза
		if c.deps.Media != nil {
			state, _ := c.deps.Media.GetState()
			if state == media.StatePlaying {
				_ = c.deps.Media.Pause()
				c.lg.Printf("[control] touch Play/Pause: paused media")
				return
			}
		}

		// ПРИОРИТЕТ 4: Spotify на паузе -> Возобновить
		if c.deps.Addon != nil && c.deps.Addon.State().Status == "paused" {
			_ = c.deps.Addon.Play()
			c.lg.Printf("[control] touch Play/Pause: resumed Spotify")
			return
		}

		// ПРИОРИТЕТ 5: Медиаплеер на паузе -> Возобновить
		if c.deps.Media != nil {
			state, _ := c.deps.Media.GetState()
			if state == media.StatePaused {
				_ = c.deps.Media.Resume()
				c.lg.Printf("[control] touch Play/Pause: resumed media")
				return
			}
		}

		// ПРИОРИТЕТ 4: Станция свободна -> Активация Алисы
		isMuted := false
		if c.deps.Hub != nil {
			isMuted = c.deps.Hub.IsMicMuted()
		}
		if c.deps.Alice != nil && !isMuted {
			c.lg.Printf("[control] touch Action: triggering Alice wake-word")
			c.deps.Alice.OnWakeWord(spotter.WakeWordEvent{
				Keyword:    "touch_action",
				Confidence: 1.0,
			})
		}
	}
}

func (c *ButtonController) initialMicMute() (muted, known bool) {
	if c.deps.MicCaptureBlocked != nil {
		return c.deps.MicCaptureBlocked(), true
	}
	if c.deps.Hub == nil {
		return false, false
	}
	return c.deps.Hub.MicMuteState()
}

func (c *ButtonController) applyMicMute(muted bool) {
	if c.deps.Alice != nil {
		c.deps.Alice.SetMicMuted(muted)
	}
	if c.deps.Spotter != nil {
		c.deps.Spotter.SetMicMuted(muted)
	}
	if c.displaySync != nil {
		c.displaySync.ShowMicMute(muted)
	}
	if c.deps.Indicators != nil {
		var err error
		if priority, ok := c.deps.Indicators.(interface{ SetMicMuteIndicator(bool) error }); ok {
			err = priority.SetMicMuteIndicator(muted)
		} else {
			state := led.StateOff
			if muted {
				state = led.StateMuted
			}
			err = c.deps.Indicators.SetState(string(state))
		}
		if err != nil {
			c.lg.Printf("[control] mic mute LED: %v", err)
		}
	}
	if c.deps.OnMicMuteChange != nil {
		c.deps.OnMicMuteChange(muted)
	}
}

func (c *ButtonController) SetVolumeStep(step int) {
	c.volumeStep.Store(int32(step))
}
