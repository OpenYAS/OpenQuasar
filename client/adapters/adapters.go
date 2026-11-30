// Package adapters — интерфейсы аппаратных адаптеров Quasar Client (native-режим).
//
// Принцип безопасности: реализации по умолчанию READ-ONLY или недоступны.
// Запись в аппаратные интерфейсы (ALSA-микшер, LED-драйвер, input-устройства)
// допускается только в явных, отдельно включённых реализациях; см.
// docs/hardware/README.md и compatibility/STATUS_MATRIX.md.
package adapters

import (
	"errors"
	"os"
	"runtime"
	"strings"
)

var (
	ErrUnavailable    = errors.New("adapter: not available on this host")
	ErrUnsupported    = errors.New("adapter: unsupported operation")
	ErrMuteUnverified = errors.New("adapter: mute state could not be verified")
)

// AudioAdapter — управление звуком. 0..100.
type AudioAdapter interface {
	AudioAvailable() bool
	SetVolume(v int) error
	Volume() (int, error)
	Play() error
	Pause() error
	Stop() error
	Next() error
	Prev() error
	Playing() (bool, error)
}

// LEDAdapter — управление индикацией.
type LEDAdapter interface {
	LEDAvailable() bool
	SetRGB(r, g, b uint8) error
}

// InputAdapter — аппаратные события ввода (кнопки, сенсоры).
type InputAdapter interface {
	InputAvailable() bool
	// Events возвращает канал событий; адаптер закрывает его при остановке.
	Events() (<-chan InputEvent, error)
}

// DeviceInfoAdapter — статическая информация об устройстве (read-only).
type DeviceInfoAdapter interface {
	Info() (map[string]string, error)
}

// SystemStateAdapter — динамическое состояние системы (read-only).
type SystemStateAdapter interface {
	Snapshot() (map[string]string, error)
}

// InputEvent — событие ввода.
type InputEvent struct {
	Key     string // имя/код
	Pressed bool
	Time    int64 // unix nano
}

// PlaybackControl — управление воспроизведением, независимое от реализации
// медиаплеера. Интегратор отображает Play на MediaPlayer.Resume, а Playing —
// на GetState.
type PlaybackControl interface {
	Play() error
	Pause() error
	Stop() error
	Playing() (bool, error)
}

// TrackControl — опциональное переключение треков (расширение PlaybackControl).
type TrackControl interface {
	Next() error
	Prev() error
}

// --- Реализации по умолчанию ---

// NoopAudio — заглушка: аудио недоступно.
type NoopAudio struct{}

func (NoopAudio) AudioAvailable() bool   { return false }
func (NoopAudio) SetVolume(int) error    { return ErrUnavailable }
func (NoopAudio) Volume() (int, error)   { return 0, ErrUnavailable }
func (NoopAudio) Play() error            { return ErrUnavailable }
func (NoopAudio) Pause() error           { return ErrUnavailable }
func (NoopAudio) Stop() error            { return ErrUnavailable }
func (NoopAudio) Next() error            { return ErrUnavailable }
func (NoopAudio) Prev() error            { return ErrUnavailable }
func (NoopAudio) Playing() (bool, error) { return false, ErrUnavailable }

// NoopLED — заглушка: LED недоступен.
type NoopLED struct{}

func (NoopLED) LEDAvailable() bool               { return false }
func (NoopLED) SetRGB(uint8, uint8, uint8) error { return ErrUnavailable }

// NoopInput — заглушка: ввод недоступен.
type NoopInput struct{}

func (NoopInput) InputAvailable() bool               { return false }
func (NoopInput) Events() (<-chan InputEvent, error) { return nil, ErrUnavailable }

// HostInfo — read-only информация о хосте (кроссплатформенная).
type HostInfo struct{}

func (HostInfo) Info() (map[string]string, error) {
	host, err := os.Hostname()
	if err != nil {
		host = "unknown"
	}
	m := map[string]string{
		"hostname": host,
		"os":       runtime.GOOS,
		"arch":     runtime.GOARCH,
		"cpus":     fmtInt(runtime.NumCPU()),
	}
	if rel, err := os.ReadFile("/etc/os-release"); err == nil {
		for _, line := range strings.Split(string(rel), "\n") {
			if strings.HasPrefix(line, "PRETTY_NAME=") {
				m["os_release"] = strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), `"`)
			}
		}
	}
	if dt, err := os.ReadFile("/proc/device-tree/model"); err == nil {
		m["model"] = strings.TrimRight(string(dt), "\x00\n")
	}
	return m, nil
}

func fmtInt(i int) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var b [20]byte
	pos := len(b)
	for i > 0 {
		pos--
		b[pos] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		pos--
		b[pos] = '-'
	}
	return string(b[pos:])
}
