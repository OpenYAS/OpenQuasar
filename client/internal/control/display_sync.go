package control

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/OpenYAS/yass/pkg/hal"
)

const (
	defaultDisplayOverlayDuration = 3 * time.Second
	defaultDisplayTickInterval    = 500 * time.Millisecond
	micMutedDisplayText           = "----"

	DisplayModeAuto   = "clock"
	DisplayModeManual = "manual"
	DisplayModeBlank  = "blank"
)

// DisplaySyncConfig configures multi-device status rendering onto YASS
// hal.DisplayController (7-segment sysfs clocks and framebuffer dot-matrices).
type DisplaySyncConfig struct {
	Display         hal.DisplayController
	Logger          *log.Logger
	Now             func() time.Time
	OverlayDuration time.Duration
	TickInterval    time.Duration
}

// DisplaySync drives a clock display, manual text hold, and transient status
// overlays (volume, mic mute) across heterogeneous hardware through
// hal.DisplayController. Rendered auto/overlay strings use only digits,
// spaces, '-', and ':' so they work uniformly on 4-digit 7-segment clocks
// (SegmentClock) and dot-matrix panels (fbscreen).
type DisplaySync struct {
	display      hal.DisplayController
	lg           *log.Logger
	now          func() time.Time
	overlayDur   time.Duration
	tickInterval time.Duration

	mu           sync.Mutex
	mode         string
	manualText   string
	overlayText  string
	overlayUntil time.Time
	lastText     string
	lastBlank    bool
	touched      bool
	running      bool
	cancel       context.CancelFunc
	done         chan struct{}
}

// NewDisplaySync creates a DisplaySync bound to display. When display is nil,
// calls become safe no-ops returning hal.ErrUnsupported.
func NewDisplaySync(cfg DisplaySyncConfig) *DisplaySync {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	lg := cfg.Logger
	if lg == nil {
		lg = log.Default()
	}
	hold := cfg.OverlayDuration
	if hold <= 0 {
		hold = defaultDisplayOverlayDuration
	}
	tick := cfg.TickInterval
	if tick <= 0 {
		tick = defaultDisplayTickInterval
	}
	return &DisplaySync{
		display:      cfg.Display,
		lg:           lg,
		now:          now,
		overlayDur:   hold,
		tickInterval: tick,
		mode:         DisplayModeAuto,
	}
}

// IsAvailable reports whether the underlying hardware display is available.
func (d *DisplaySync) IsAvailable() bool {
	return d != nil && d.display != nil && d.display.IsAvailable()
}

// Mode returns the current display control mode ("clock", "manual", "blank", or "off").
func (d *DisplaySync) Mode() string {
	if !d.IsAvailable() {
		return "off"
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.mode == "" {
		return DisplayModeAuto
	}
	return d.mode
}

// Start begins periodic clock/overlay updates when the hardware display reports
// IsAvailable(). It is idempotent while already running.
func (d *DisplaySync) Start(ctx context.Context) error {
	if d == nil || d.display == nil || !d.display.IsAvailable() {
		return nil
	}

	d.mu.Lock()
	if d.done != nil {
		select {
		case <-d.done:
		default:
			d.mu.Unlock()
			return nil
		}
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	d.cancel = cancel
	d.done = done
	d.running = true
	if d.mode == "" {
		d.mode = DisplayModeAuto
	}
	d.refreshLocked(d.now())
	d.mu.Unlock()

	go d.loop(runCtx, done)
	return nil
}

// Stop stops background updates and clears the display if it was rendered to.
func (d *DisplaySync) Stop() error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	cancel := d.cancel
	done := d.done
	d.cancel = nil
	d.done = nil
	d.running = false
	d.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	wasTouched := d.touched
	d.overlayText = ""
	d.overlayUntil = time.Time{}
	d.manualText = ""
	d.mode = DisplayModeAuto
	d.lastText = ""
	d.lastBlank = false
	d.touched = false
	if wasTouched && d.display != nil && d.display.IsAvailable() {
		return d.display.Clear()
	}
	return nil
}

// SetText sets manual display text and holds it across clock ticks so the
// automatic clock never overwrites explicit user/app text.
func (d *DisplaySync) SetText(text string) error {
	if !d.IsAvailable() {
		return hal.ErrUnsupported
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.display.SetText(text); err != nil {
		return err
	}
	d.mode = DisplayModeManual
	d.manualText = text
	d.overlayText = ""
	d.overlayUntil = time.Time{}
	d.lastText = text
	d.lastBlank = false
	d.touched = true
	return nil
}

// Clear clears any manual text and returns to the automatic clock when running,
// or blanks the display if the clock loop is inactive.
func (d *DisplaySync) Clear() error {
	if !d.IsAvailable() {
		return hal.ErrUnsupported
	}
	d.mu.Lock()
	target := DisplayModeBlank
	if d.running {
		target = DisplayModeAuto
	}
	d.mu.Unlock()
	return d.ClearMode(target)
}

// ClearMode explicitly transitions the display to automatic clock ("auto"/"clock")
// or blanks and holds it off ("blank").
func (d *DisplaySync) ClearMode(mode string) error {
	if !d.IsAvailable() {
		return hal.ErrUnsupported
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.overlayText = ""
	d.overlayUntil = time.Time{}
	d.manualText = ""

	switch mode {
	case "", "auto", DisplayModeAuto:
		d.mode = DisplayModeAuto
		d.lastText = ""
		d.lastBlank = false
		if d.running {
			d.refreshLocked(d.now())
			return nil
		}
		if err := d.display.Clear(); err != nil {
			return err
		}
		d.touched = true
		return nil

	case DisplayModeBlank:
		d.mode = DisplayModeBlank
		if err := d.display.Clear(); err != nil {
			return err
		}
		d.lastText = ""
		d.lastBlank = true
		d.touched = true
		return nil

	default:
		return fmt.Errorf("unsupported display clear mode %q", mode)
	}
}

// ShowVolume displays a transient volume indicator ("- 50", "-100") compatible
// with both 7-segment clocks and dot-matrix displays.
func (d *DisplaySync) ShowVolume(vol int) {
	if d == nil || d.display == nil || !d.display.IsAvailable() {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	d.overlayText = formatVolumeText(vol)
	d.overlayUntil = now.Add(d.overlayDur)
	d.refreshLocked(now)
}

// ShowMicMute briefly shows "----" when muted or restores the clock immediately
// when unmuted.
func (d *DisplaySync) ShowMicMute(muted bool) {
	if d == nil || d.display == nil || !d.display.IsAvailable() {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	if muted {
		d.overlayText = micMutedDisplayText
		d.overlayUntil = now.Add(d.overlayDur)
	} else {
		d.overlayText = ""
		d.overlayUntil = time.Time{}
	}
	d.refreshLocked(now)
}

// Refresh evaluates the current desired text and updates the display if changed.
func (d *DisplaySync) Refresh() {
	if d == nil || d.display == nil || !d.display.IsAvailable() {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.refreshLocked(d.now())
}

func (d *DisplaySync) loop(ctx context.Context, done chan struct{}) {
	defer close(done)
	ticker := time.NewTicker(d.tickInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if d.display == nil || !d.display.IsAvailable() {
				d.mu.Lock()
				d.lastText = ""
				d.lastBlank = false
				d.mu.Unlock()
				continue
			}
			d.mu.Lock()
			d.refreshLocked(d.now())
			d.mu.Unlock()
		}
	}
}

func (d *DisplaySync) refreshLocked(now time.Time) {
	desired, blank := d.desiredTextLocked(now)
	if blank {
		if d.lastBlank {
			return
		}
		if err := d.display.Clear(); err != nil {
			d.lg.Printf("[control] display clear: %v", err)
			d.lastText = ""
			d.lastBlank = false
			return
		}
		d.lastText = ""
		d.lastBlank = true
		d.touched = true
		return
	}
	if !d.lastBlank && desired == d.lastText {
		return
	}
	if err := d.display.SetText(desired); err != nil {
		d.lg.Printf("[control] display update %q: %v", desired, err)
		d.lastText = ""
		d.lastBlank = false
		return
	}
	d.lastText = desired
	d.lastBlank = false
	d.touched = true
}

func (d *DisplaySync) desiredTextLocked(now time.Time) (text string, blank bool) {
	if d.overlayText != "" && now.Before(d.overlayUntil) {
		return d.overlayText, false
	}
	d.overlayText = ""
	d.overlayUntil = time.Time{}
	switch d.mode {
	case DisplayModeManual:
		return d.manualText, false
	case DisplayModeBlank:
		return "", true
	default:
		return now.Format("15:04"), false
	}
}

func formatVolumeText(vol int) string {
	if vol < 0 {
		vol = 0
	} else if vol > 100 {
		vol = 100
	}
	return fmt.Sprintf("-%3d", vol)
}
