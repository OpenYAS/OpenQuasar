package glagolbridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"testing"

	"openquasar/client/adapters"
	"openquasar/client/pkg/device"
	"openquasar/pkg/wire"
)

type mockAudio struct {
	adapters.NoopAudio
	available bool
	vol       int
	volErr    error
	setVolErr error
	playErr   error
	pauseErr  error
	stopErr   error
	nextErr   error
	prevErr   error
}

func (m *mockAudio) AudioAvailable() bool { return m.available }
func (m *mockAudio) Volume() (int, error) { return m.vol, m.volErr }
func (m *mockAudio) SetVolume(v int) error {
	m.vol = v
	return m.setVolErr
}
func (m *mockAudio) Play() error  { return m.playErr }
func (m *mockAudio) Pause() error { return m.pauseErr }
func (m *mockAudio) Stop() error  { return m.stopErr }
func (m *mockAudio) Next() error  { return m.nextErr }
func (m *mockAudio) Prev() error  { return m.prevErr }

type mockHandler struct {
	state   *wire.DeviceState
	cmdErr  *device.CommandError
	lastCmd string
}

func (m *mockHandler) HandleCommand(_ context.Context, command string, _ json.RawMessage) (json.RawMessage, bool, *device.CommandError) {
	m.lastCmd = command
	if m.cmdErr != nil {
		return nil, false, m.cmdErr
	}
	return json.RawMessage(`{}`), true, nil
}
func (m *mockHandler) State() *wire.DeviceState { return m.state }
func (m *mockHandler) Capabilities() map[string]bool {
	return map[string]bool{}
}
func (m *mockHandler) OnLink(_ context.Context, _ device.Link) {}
func (m *mockHandler) OnUnlink()                               {}

func TestSoftwareVersion(t *testing.T) {
	lg := log.New(io.Discard, "", 0)

	// Без явной версии должна возвращаться строка "неизвестно", а не жёстко зашитая версия
	bDefault := New(&mockHandler{}, &mockAudio{}, "", lg)
	if v := bDefault.SoftwareVersion(); v != "неизвестно" {
		t.Errorf("SoftwareVersion() expected 'неизвестно', got %q", v)
	}

	// С заданной версией возвращается заданная
	bCustom := New(&mockHandler{}, &mockAudio{}, "custom.1.0", lg)
	if v := bCustom.SoftwareVersion(); v != "custom.1.0" {
		t.Errorf("SoftwareVersion() expected 'custom.1.0', got %q", v)
	}
}

func TestGetVolumeNoFictionalValue(t *testing.T) {
	lg := log.New(io.Discard, "", 0)

	// Аудио недоступно и состояния нет: ошибка, а не 0.35
	audio := &mockAudio{available: false}
	h := &mockHandler{}
	b := New(h, audio, "", lg)

	_, err := b.GetVolume()
	if err == nil {
		t.Fatalf("GetVolume() expected error when volume unavailable, got nil")
	}

	// Доступно через State
	volInt := 50
	h.state = &wire.DeviceState{Volume: &volInt}
	vol, err := b.GetVolume()
	if err != nil {
		t.Fatalf("GetVolume() unexpected error: %v", err)
	}
	if vol != 0.5 {
		t.Errorf("GetVolume() expected 0.5, got %f", vol)
	}

	// Доступно через AudioAdapter без handler
	b.handler = nil
	audio.available = true
	audio.vol = 80
	vol, err = b.GetVolume()
	if err != nil {
		t.Fatalf("GetVolume() unexpected error: %v", err)
	}
	if vol != 0.8 {
		t.Errorf("GetVolume() expected 0.8, got %f", vol)
	}
}

func TestPropagateErrors(t *testing.T) {
	lg := log.New(io.Discard, "", 0)
	expectedErr := errors.New("hardware failed")
	audio := &mockAudio{
		available: true,
		setVolErr: expectedErr,
		playErr:   expectedErr,
		pauseErr:  expectedErr,
		stopErr:   expectedErr,
		nextErr:   expectedErr,
		prevErr:   expectedErr,
	}
	b := New(nil, audio, "", lg)

	if err := b.SetVolume(0.5); err == nil {
		t.Errorf("SetVolume expected error when audio adapter fails, got nil")
	}
	if err := b.Play(); err == nil {
		t.Errorf("Play expected error when audio adapter fails, got nil")
	}
	if err := b.Pause(); err == nil {
		t.Errorf("Pause expected error when audio adapter fails, got nil")
	}
	if err := b.Stop(); err == nil {
		t.Errorf("Stop expected error when audio adapter fails, got nil")
	}
	if err := b.Next(); err == nil {
		t.Errorf("Next expected error when audio adapter fails, got nil")
	}
	if err := b.Prev(); err == nil {
		t.Errorf("Prev expected error when audio adapter fails, got nil")
	}

	// Когда адаптер успешен, но Handler возвращает ошибку
	audioGood := &mockAudio{available: true}
	hBad := &mockHandler{cmdErr: device.ErrUnsupported("unsupported command")}
	bHandlerBad := New(hBad, audioGood, "", lg)

	if err := bHandlerBad.Play(); err == nil {
		t.Errorf("Play expected error when handler fails, got nil")
	}
	if err := bHandlerBad.SetVolume(0.7); err == nil {
		t.Errorf("SetVolume expected error when handler fails, got nil")
	}
}
