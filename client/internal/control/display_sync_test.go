package control_test

import (
	"context"
	"io"
	"log"
	"sync"
	"testing"
	"time"

	"github.com/OpenYAS/yass/pkg/hal"

	"openquasar/client/internal/control"
)

type spyDisplay struct {
	mu        sync.Mutex
	available bool
	writes    []string
	clears    int
	lastText  string
}

func (d *spyDisplay) IsAvailable() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.available
}

func (d *spyDisplay) SetText(text string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.available {
		return hal.ErrUnsupported
	}
	d.lastText = text
	d.writes = append(d.writes, text)
	return nil
}

func (d *spyDisplay) Clear() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.available {
		return hal.ErrUnsupported
	}
	d.lastText = ""
	d.clears++
	return nil
}

func (d *spyDisplay) snapshot() (last string, writes []string, clears int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, len(d.writes))
	copy(out, d.writes)
	return d.lastText, out, d.clears
}

func TestDisplaySyncClockAndOverlays(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Date(2026, 5, 1, 14, 23, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		defer clockMu.Unlock()
		now = now.Add(d)
	}

	disp := &spyDisplay{available: true}
	syncer := control.NewDisplaySync(control.DisplaySyncConfig{
		Display:         disp,
		Logger:          log.New(io.Discard, "", 0),
		Now:             getNow,
		OverlayDuration: 3 * time.Second,
		TickInterval:    10 * time.Millisecond,
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := syncer.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	last, _, _ := disp.snapshot()
	if last != "14:23" {
		t.Fatalf("initial clock text = %q, want 14:23", last)
	}

	syncer.ShowVolume(65)
	if last, _, _ := disp.snapshot(); last != "- 65" {
		t.Fatalf("volume overlay = %q, want '- 65'", last)
	}

	advance(4 * time.Second)
	deadline := time.Now().Add(time.Second)
	for {
		if got, _, _ := disp.snapshot(); got == "14:23" {
			break
		}
		if time.Now().After(deadline) {
			got, _, _ := disp.snapshot()
			t.Fatalf("overlay did not expire back to clock, got %q", got)
		}
		time.Sleep(5 * time.Millisecond)
	}

	syncer.ShowMicMute(true)
	if last, _, _ := disp.snapshot(); last != "----" {
		t.Fatalf("mute overlay = %q, want ----", last)
	}
	syncer.ShowMicMute(false)
	if last, _, _ := disp.snapshot(); last != "14:23" {
		t.Fatalf("unmute clock restore = %q, want 14:23", last)
	}

	if err := syncer.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	last, _, clears := disp.snapshot()
	if last != "" || clears != 1 {
		t.Fatalf("after Stop: last=%q clears=%d, want empty and clears=1", last, clears)
	}
}

func TestDisplaySyncSkipsUnavailableHardware(t *testing.T) {
	disp := &spyDisplay{available: false}
	syncer := control.NewDisplaySync(control.DisplaySyncConfig{
		Display: disp,
		Logger:  log.New(io.Discard, "", 0),
	})
	if err := syncer.Start(context.Background()); err != nil {
		t.Fatalf("Start unavailable: %v", err)
	}
	syncer.ShowVolume(40)
	syncer.ShowMicMute(true)
	if err := syncer.Stop(); err != nil {
		t.Fatalf("Stop unavailable: %v", err)
	}
	_, writes, clears := disp.snapshot()
	if len(writes) != 0 || clears != 0 {
		t.Fatalf("unavailable display should never be written/cleared: writes=%v clears=%d", writes, clears)
	}
}

func TestButtonControllerUpdatesDisplaySync(t *testing.T) {
	dev := openMockDevice(t)
	h := dev.HAL()
	_ = h.Audio().SetVolume(50)

	disp := &spyDisplay{available: true}
	ctrl := control.NewButtonController(control.Deps{
		Audio:      h.Audio(),
		Indicators: h.LED(),
		Display:    disp,
		Logger:     log.New(io.Discard, "", 0),
	})

	ctrl.HandleEvent(hal.InputEvent{Button: hal.ButtonVolumeUp, Pressed: true})
	if last, _, _ := disp.snapshot(); last != "- 60" {
		t.Fatalf("Display after Vol+ = %q, want '- 60'", last)
	}

	ctrl.HandleEvent(hal.InputEvent{Button: hal.ButtonMicMute, Pressed: true})
	if last, _, _ := disp.snapshot(); last != "----" {
		t.Fatalf("Display after mic mute = %q, want '----'", last)
	}

	if err := ctrl.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if last, _, clears := disp.snapshot(); last != "" || clears != 1 {
		t.Fatalf("Display after ctrl.Stop: last=%q clears=%d", last, clears)
	}
}

func TestDisplaySyncManualHoldAndModeTransitions(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Date(2026, 5, 1, 9, 15, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		defer clockMu.Unlock()
		now = now.Add(d)
	}

	disp := &spyDisplay{available: true}
	syncer := control.NewDisplaySync(control.DisplaySyncConfig{
		Display:         disp,
		Logger:          log.New(io.Discard, "", 0),
		Now:             getNow,
		OverlayDuration: 3 * time.Second,
		TickInterval:    10 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := syncer.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := syncer.Mode(); got != control.DisplayModeAuto {
		t.Fatalf("initial Mode = %q, want clock", got)
	}

	// Manual text must hold even after multiple clock ticks.
	if err := syncer.SetText("88:88"); err != nil {
		t.Fatalf("SetText: %v", err)
	}
	if got := syncer.Mode(); got != control.DisplayModeManual {
		t.Fatalf("Mode after SetText = %q, want manual", got)
	}
	advance(2 * time.Minute)
	time.Sleep(40 * time.Millisecond)
	if last, _, _ := disp.snapshot(); last != "88:88" {
		t.Fatalf("manual text overwritten by clock: got %q, want 88:88", last)
	}

	// Transient volume overlay must restore manual text after expiry, not clock.
	syncer.ShowVolume(75)
	if last, _, _ := disp.snapshot(); last != "- 75" {
		t.Fatalf("volume overlay = %q, want '- 75'", last)
	}
	advance(4 * time.Second)
	deadline := time.Now().Add(time.Second)
	for {
		if last, _, _ := disp.snapshot(); last == "88:88" {
			break
		}
		if time.Now().After(deadline) {
			last, _, _ := disp.snapshot()
			t.Fatalf("manual text not restored after volume overlay, got %q", last)
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Blank mode blanks hardware and suppresses clock ticks until returned to auto.
	if err := syncer.ClearMode("blank"); err != nil {
		t.Fatalf("ClearMode(blank): %v", err)
	}
	if got := syncer.Mode(); got != control.DisplayModeBlank {
		t.Fatalf("Mode after ClearMode(blank) = %q", got)
	}
	advance(2 * time.Minute)
	time.Sleep(40 * time.Millisecond)
	if last, _, _ := disp.snapshot(); last != "" {
		t.Fatalf("blank display was overwritten by clock: got %q", last)
	}

	// Clear() while running restores automatic HH:MM clock.
	if err := syncer.Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if got := syncer.Mode(); got != control.DisplayModeAuto {
		t.Fatalf("Mode after Clear = %q, want clock", got)
	}
	if last, _, _ := disp.snapshot(); last != "09:19" {
		t.Fatalf("auto clock after Clear = %q, want 09:19", last)
	}

	// Display temporarily becomes unavailable: once it comes back at the same HH:MM,
	// DisplaySync must re-render instead of assuming stale lastText is still on screen.
	disp.mu.Lock()
	disp.available = false
	disp.lastText = "CLEARED"
	disp.mu.Unlock()
	time.Sleep(35 * time.Millisecond)

	disp.mu.Lock()
	disp.available = true
	disp.mu.Unlock()
	deadline = time.Now().Add(time.Second)
	for {
		if last, _, _ := disp.snapshot(); last == "09:19" {
			break
		}
		if time.Now().After(deadline) {
			last, _, _ := disp.snapshot()
			t.Fatalf("display did not re-render clock after reconnect, got %q", last)
		}
		time.Sleep(5 * time.Millisecond)
	}

	if err := syncer.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}
