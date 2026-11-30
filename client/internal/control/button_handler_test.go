package control_test

import (
	"context"
	"io"
	"log"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/input"
	"github.com/OpenYAS/yass/pkg/led"

	"openquasar/client/hardware"
	"openquasar/client/internal/control"
	"openquasar/client/pkg/alarms"
	"openquasar/client/pkg/media"
)

type dummyTransport func(*http.Request) (*http.Response, error)

func (d dummyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return d(r)
}

func openMockDevice(t *testing.T) *hardware.Device {
	t.Helper()
	dev, err := hardware.OpenMock(hardware.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dev.Close() })
	return dev
}

func TestButtonController_VolumeControl(t *testing.T) {
	dev := openMockDevice(t)
	h := dev.HAL()

	_ = h.Audio().SetVolume(50)

	ctrl := control.NewButtonController(control.Deps{
		Audio:      h.Audio(),
		Indicators: h.LED(),
	})

	// Vol+
	ctrl.HandleEvent(hal.InputEvent{Button: hal.ButtonVolumeUp, Pressed: true})
	vol, _ := h.Audio().Volume()
	if vol != 60 {
		t.Errorf("expected volume 60, got %d", vol)
	}

	// Vol-
	ctrl.HandleEvent(hal.InputEvent{Button: hal.ButtonVolumeDown, Pressed: true})
	vol, _ = h.Audio().Volume()
	if vol != 50 {
		t.Errorf("expected volume 50, got %d", vol)
	}
}

func TestButtonController_VolumeStates(t *testing.T) {
	dev := openMockDevice(t)
	h := dev.HAL()
	mockLED := &hal.MockLedController{}

	ctrl := control.NewButtonController(control.Deps{
		Audio:      h.Audio(),
		Indicators: mockLED,
	})

	ctrl.HandleEvent(hal.InputEvent{Button: hal.ButtonVolumeUp, Pressed: true})
	if st := mockLED.GetState(); st != string(led.StateVolume) {
		t.Errorf("expected LED state %q, got %q", led.StateVolume, st)
	}
}

func TestButtonController_Priorities(t *testing.T) {
	dev := openMockDevice(t)
	h := dev.HAL()

	audioAdapter := hardware.NewAudioAdapter(h.Audio())
	streamAdapter := hardware.NewStreamAdapter(h.Audio())

	timerMgr := alarms.NewTimerManager(audioAdapter, streamAdapter, h.LED(), nil)
	player := media.NewMediaPlayer(audioAdapter, streamAdapter, h.LED(), nil)

	// In-flight HTTP request dummy transport
	reqStarted := make(chan struct{})
	player.SetHTTPClient(&http.Client{
		Transport: dummyTransport(func(r *http.Request) (*http.Response, error) {
			select {
			case <-reqStarted:
			default:
				close(reqStarted)
			}
			<-r.Context().Done()
			return nil, r.Context().Err()
		}),
	})

	ctrl := control.NewButtonController(control.Deps{
		Audio:      h.Audio(),
		Indicators: h.LED(),
		Timers:     timerMgr,
		Media:      player,
	})

	// 1. Приоритет будильника: если будильник звонит, нажатие Play/Pause останавливает звонок
	timerMgr.SetTimer(1, "quick")
	for i := 0; i < 40; i++ {
		if timerMgr.IsRinging() {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !timerMgr.IsRinging() {
		t.Fatal("expected alarm to be ringing")
	}

	ctrl.HandleEvent(hal.InputEvent{Button: hal.ButtonPlayPause, Pressed: true})
	if timerMgr.IsRinging() {
		t.Error("Play/Pause must stop ringing alarm")
	}

	// 2. Приоритет медиа: запускаем медиа
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := player.PlayURL(ctx, "http://fixture.invalid/music", media.TrackMetadata{Title: "Track 1"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reqStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("player failed to start")
	}

	state, _ := player.GetState()
	if state != media.StatePlaying {
		t.Fatalf("expected state playing, got %s", state)
	}

	// Нажатие Play/Pause при играющем медиа -> Пауза
	ctrl.HandleEvent(hal.InputEvent{Button: hal.ButtonPlayPause, Pressed: true})
	state, _ = player.GetState()
	if state != media.StatePaused {
		t.Errorf("expected state paused, got %s", state)
	}

	_ = player.Stop()
}

func TestButtonController_StartStop(t *testing.T) {
	dev := openMockDevice(t)
	h := dev.HAL()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	hub := input.NewHub(ctx, h.Input())
	defer hub.Close()

	ledController := &hal.MockLedController{}
	ctrl := control.NewButtonController(control.Deps{
		Hub:        hub,
		Audio:      h.Audio(),
		Indicators: ledController,
	})

	mockInput := h.Input().(*hal.MockInputController)
	if err := ctrl.Stop(); err != nil {
		t.Fatal(err)
	}
	for _, muted := range []bool{true, false, true, false} {
		mockInput.SetMicMuted(muted)
		if err := ctrl.Start(ctx); err != nil {
			t.Fatal(err)
		}
		if got := ledController.GetState() == string(led.StateMuted); got != muted {
			t.Fatalf("mute indicator at Start: got %v, want %v", got, muted)
		}
		if err := ctrl.Stop(); err != nil {
			t.Fatal(err)
		}
	}
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Start(ctx); err == nil {
		t.Fatal("expected closed hub to reject subscription")
	}
	if st := ledController.GetState(); st != string(led.StateMuted) {
		t.Fatalf("expected fail-closed mute indicator, got %s", st)
	}
}

func TestButtonController_MicMute(t *testing.T) {
	mockLED := &hal.MockLedController{}

	ctrl := control.NewButtonController(control.Deps{
		Indicators: mockLED,
	})

	// Mute toggled on -> LED StateMuted
	ctrl.HandleEvent(hal.InputEvent{Button: hal.ButtonMicMute, Pressed: true})
	if st := mockLED.GetState(); st != string(led.StateMuted) {
		t.Errorf("expected LED state %q, got %q", led.StateMuted, st)
	}

	// Mute toggled off -> LED StateOff
	ctrl.HandleEvent(hal.InputEvent{Button: hal.ButtonMicMute, Pressed: false})
	if st := mockLED.GetState(); st != string(led.StateOff) {
		t.Errorf("expected LED state %q, got %q", led.StateOff, st)
	}
}

type inputFixture struct {
	events chan hal.InputEvent
	muted  atomic.Bool
}

func (f *inputFixture) Events() <-chan hal.InputEvent { return f.events }
func (f *inputFixture) IsMicMuted() bool              { return f.muted.Load() }
func (f *inputFixture) MicMuteState() (bool, bool)    { return f.muted.Load(), true }

type muteIndicator struct {
	hal.MockLedController
	updates chan bool
	resume  chan struct{}
}

func (l *muteIndicator) SetMicMuteIndicator(muted bool) error {
	l.updates <- muted
	if l.resume != nil {
		<-l.resume
	}
	return nil
}

func expectMuteIndicator(t *testing.T, l *muteIndicator, want bool) {
	t.Helper()
	select {
	case got := <-l.updates:
		if got != want {
			t.Fatalf("mute indicator = %t, want %t", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("no mute indicator update, want %t", want)
	}
}

func TestButtonControllerRecoversAfterInputOverflow(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	source := &inputFixture{events: make(chan hal.InputEvent)}
	hub := input.NewHub(ctx, source)
	defer hub.Close()
	indicator := &muteIndicator{updates: make(chan bool, 128), resume: make(chan struct{}, 1)}
	ctrl := control.NewButtonController(control.Deps{Hub: hub, Indicators: indicator, Logger: log.New(io.Discard, "", 0)})
	defer ctrl.Stop()
	defer close(indicator.resume)
	indicator.resume <- struct{}{}
	if err := ctrl.Start(ctx); err != nil {
		t.Fatal(err)
	}
	expectMuteIndicator(t, indicator, false)

	source.events <- hal.InputEvent{Button: hal.ButtonMicMute, Pressed: true}
	expectMuteIndicator(t, indicator, true)
	// The indicator blocks the consumer. An unbuffered source send after the
	// 65th event proves the hub has already exceeded its 64-event queue.
	for range 65 {
		source.events <- hal.InputEvent{Button: hal.ButtonMicMute}
	}
	source.events <- hal.InputEvent{Button: hal.ButtonVolumeUp}
	indicator.resume <- struct{}{}
	expectMuteIndicator(t, indicator, true)
	indicator.resume <- struct{}{}
	expectMuteIndicator(t, indicator, false)
	indicator.resume <- struct{}{}

	source.muted.Store(true)
	source.events <- hal.InputEvent{Button: hal.ButtonMicMute, Pressed: true}
	expectMuteIndicator(t, indicator, true)
}

func TestButtonControllerThousandMuteTransitions(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	source := &inputFixture{events: make(chan hal.InputEvent)}
	hub := input.NewHub(ctx, source)
	defer hub.Close()
	indicator := &muteIndicator{updates: make(chan bool, 4)}
	ctrl := control.NewButtonController(control.Deps{Hub: hub, Indicators: indicator, Logger: log.New(io.Discard, "", 0)})
	defer ctrl.Stop()
	for cycle := range 1000 {
		if err := ctrl.Start(ctx); err != nil {
			t.Fatal(err)
		}
		expectMuteIndicator(t, indicator, source.IsMicMuted())
		if err := ctrl.Start(ctx); err != nil {
			t.Fatal(err)
		}
		muted := cycle%2 == 0
		source.muted.Store(muted)
		source.events <- hal.InputEvent{Button: hal.ButtonMicMute, Pressed: muted}
		expectMuteIndicator(t, indicator, muted)
		if err := ctrl.Stop(); err != nil {
			t.Fatal(err)
		}
		if err := ctrl.Stop(); err != nil {
			t.Fatal(err)
		}
	}
}
