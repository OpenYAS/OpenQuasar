package hardware

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/led"

	"openquasar/client/adapters"
	"openquasar/client/pkg/paths"
)

// LEDAdapter реализует adapters.LEDAdapter поверх LED-контроллера YASS.
// Преобразование семантических состояний и цветов Алисы выполняет YASS —
// OpenQuasar не хранит собственных таблиц цветов.
type LEDAdapter struct {
	led hal.LedController
}

// NewLEDAdapter собирает LED-адаптер над YASS-контроллером.
func NewLEDAdapter(led hal.LedController) *LEDAdapter {
	return &LEDAdapter{led: led}
}

// LEDAvailable сообщает о доступности произвольного цвета.
func (a *LEDAdapter) LEDAvailable() bool {
	if av, ok := a.led.(interface{ RGBAvailable() bool }); ok {
		return av.RGBAvailable()
	}
	return a.led != nil
}

// RGBAvailable дублирует контракт YASS для проверки возможностей (native).
func (a *LEDAdapter) RGBAvailable() bool {
	if av, ok := a.led.(interface{ RGBAvailable() bool }); ok {
		return av.RGBAvailable()
	}
	return false
}

// PatternAvailable сообщает о поддержке именованных паттернов на данной модели.
func (a *LEDAdapter) PatternAvailable() bool {
	if av, ok := a.led.(interface{ PatternAvailable() bool }); ok {
		return av.PatternAvailable()
	}
	return false
}

func (a *LEDAdapter) SetRGB(r, g, b uint8) error {
	if a.led == nil {
		return adapters.ErrUnavailable
	}
	return mapErr(a.led.SetRGB(r, g, b))
}

// SetState переводит LED-подсистему в именованное состояние через YASS.
func (a *LEDAdapter) SetState(state string) error {
	if a.led == nil {
		return adapters.ErrUnavailable
	}
	return mapErr(a.led.SetState(state))
}

// Stop останавливает текущий LED-эффект или анимацию через YASS.
func (a *LEDAdapter) Stop() error {
	if a.led == nil {
		return adapters.ErrUnavailable
	}
	return mapErr(a.led.Stop())
}

// MicMuted сообщает, удерживается ли LED приоритетным состоянием аппаратного Mic Mute.
func (a *LEDAdapter) MicMuted() bool {
	muted, known := a.MicMuteState()
	return known && muted
}

// MicMuteState возвращает состояние приоритетной индикации Mic Mute и признак
// того, что оно достоверно известно (known=true).
func (a *LEDAdapter) MicMuteState() (bool, bool) {
	if ms, ok := a.led.(interface{ MicMuteState() (bool, bool) }); ok {
		return ms.MicMuteState()
	}
	if m, ok := a.led.(interface{ MicMuted() bool }); ok {
		return m.MicMuted(), true
	}
	return false, false
}

// Каталоги именованных LED-паттернов оригинальной прошивки. Наличие файла
// не гарантирует его семантики: содержимое передается парсеру .led в YASS.
var ledPatternDirs = []string{
	paths.QuasarVendorPath("ledpatterns"),
	"/data/quasar/ledpatterns",
}

// FilePatternsLED — обертка hal.LedController, поднимающая именованные
// паттерны из .led-файлов оригинальной прошивки: если файл с таким именем
// найден, он проигрывается через аниматор YASS (PlayPatternData), иначе имя
// передается драйверу как фирменный паттерн прошивки.
type ledVisualKind uint8

const (
	ledVisualOff ledVisualKind = iota
	ledVisualState
	ledVisualRGB
)

type FilePatternsLED struct {
	hal.LedController
	dirs         []string
	mu           sync.Mutex
	muted        bool
	muteKnown    bool
	pendingKind  ledVisualKind
	pendingState string
	pendingRGB   [3]uint8
}

// WithFilePatterns оборачивает LED-контроллер YASS поддержкой .led-файлов.
func WithFilePatterns(led hal.LedController) hal.LedController {
	if existing, ok := led.(*FilePatternsLED); ok {
		return existing
	}
	return &FilePatternsLED{LedController: led}
}

// SetMicMuteIndicator gives the microphone indicator priority over transient
// application colors and animations until the microphone is unmuted.
// On unmute, it restores the last non-muted visual state requested before or
// during mute instead of discarding active alerts or pairing indicators.
func (l *FilePatternsLED) SetMicMuteIndicator(muted bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.muted = muted
	l.muteKnown = true
	if muted {
		return l.LedController.SetState(string(led.StateMuted))
	}
	switch l.pendingKind {
	case ledVisualRGB:
		return l.LedController.SetRGB(l.pendingRGB[0], l.pendingRGB[1], l.pendingRGB[2])
	case ledVisualState:
		if l.pendingState != "" && l.pendingState != string(led.StateMuted) {
			return l.LedController.SetState(l.pendingState)
		}
	}
	return l.LedController.SetState(string(led.StateOff))
}

// MicMuted сообщает, активна ли приоритетная индикация аппаратного Mic Mute.
func (l *FilePatternsLED) MicMuted() bool {
	muted, known := l.MicMuteState()
	return known && muted
}

// MicMuteState возвращает состояние приоритетной индикации аппаратного Mic Mute
// и признак того, что переключатель уже достоверно опрошен/переключён.
func (l *FilePatternsLED) MicMuteState() (bool, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.muted, l.muteKnown
}

func (l *FilePatternsLED) whileUnmuted(record func(), update func() error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if record != nil {
		record()
	}
	if l.muted {
		return nil
	}
	return update()
}

func (l *FilePatternsLED) SetRGB(r, g, b uint8) error {
	return l.whileUnmuted(func() {
		if r == 0 && g == 0 && b == 0 {
			l.pendingKind = ledVisualOff
		} else {
			l.pendingKind = ledVisualRGB
			l.pendingRGB = [3]uint8{r, g, b}
		}
	}, func() error { return l.LedController.SetRGB(r, g, b) })
}

func (l *FilePatternsLED) SetState(state string) error {
	return l.whileUnmuted(func() {
		if state == "" || state == string(led.StateOff) {
			l.pendingKind = ledVisualOff
			l.pendingState = ""
		} else {
			l.pendingKind = ledVisualState
			l.pendingState = state
		}
	}, func() error { return l.LedController.SetState(state) })
}

func (l *FilePatternsLED) PlayPatternData(ctx context.Context, data string) error {
	return l.whileUnmuted(nil, func() error { return l.LedController.PlayPatternData(ctx, data) })
}

func (l *FilePatternsLED) Stop() error {
	return l.whileUnmuted(func() {
		l.pendingKind = ledVisualOff
		l.pendingState = ""
	}, l.LedController.Stop)
}

func (l *FilePatternsLED) PlayPattern(name string) error {
	return l.whileUnmuted(nil, func() error { return l.playPattern(name) })
}

const maxLEDPatternBytes = 512 * 1024

var ledPatternSubdirs = []string{"", "ring", "panel"}

func isSafePatternName(name string) bool {
	return name != "" && name != "." && name != ".." &&
		!strings.ContainsAny(name, `/\`) && filepath.Base(name) == name
}

func readBoundedPatternFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("pattern %q is not a regular file", path)
	}
	if st.Size() > maxLEDPatternBytes {
		return "", fmt.Errorf("pattern %q exceeds %d bytes", path, maxLEDPatternBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxLEDPatternBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxLEDPatternBytes {
		return "", fmt.Errorf("pattern %q exceeds %d bytes", path, maxLEDPatternBytes)
	}
	content := string(data)
	if _, err := led.ParsePatternWithLimits(strings.NewReader(content), led.Limits{
		MaxBytes:  maxLEDPatternBytes,
		MaxFrames: led.DefaultMaxFrames,
		MaxColors: led.DefaultMaxColors,
	}); err != nil {
		return "", fmt.Errorf("invalid pattern %q: %w", path, err)
	}
	return content, nil
}

func (l *FilePatternsLED) playPattern(name string) error {
	if isSafePatternName(name) {
		dirs := l.dirs
		if len(dirs) == 0 {
			dirs = ledPatternDirs
		}
		for _, dir := range dirs {
			for _, sub := range ledPatternSubdirs {
				candidate := filepath.Join(dir, name+".led")
				if sub != "" {
					candidate = filepath.Join(dir, sub, name+".led")
				}
				if data, err := readBoundedPatternFile(candidate); err == nil {
					return l.LedController.PlayPatternData(context.Background(), data)
				} else if !os.IsNotExist(err) {
					return err
				}
			}
		}
	}
	return l.LedController.PlayPattern(name)
}
