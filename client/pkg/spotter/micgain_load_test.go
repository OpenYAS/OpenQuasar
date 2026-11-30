package spotter

// Тесты 8.1: приоритет mic_gain (явная конфигурация > сохранённое состояние)
// и software-only восстановление: LoadConfig не меняет аппаратный gain.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// LoadConfig без подключенного контроллера: значение восстанавливается в
// software-состояние, аппаратный контроллер не вызывается, ошибки нет.
func TestLoadConfig_MicGainSoftwareOnlyWithoutController(t *testing.T) {
	e := newTestEngine() // контроллер НЕ подключен

	path := filepath.Join(t.TempDir(), "spotter.json")
	if err := os.WriteFile(path, mustJSON(t, SpotterConfig{MicGain: intPtr(24)}), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.LoadConfig(path); err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	e.mu.Lock()
	cfgGain := e.cfg.MicGain
	e.mu.Unlock()
	if cfgGain == nil || *cfgGain != 24 {
		t.Fatalf("saved gain must be restored in software state, got %v", cfgGain)
	}
}

// LoadConfig с контроллером: восстановленное значение НЕ применяется к
// аппаратуре — контроллер не получает ни одного вызова.
func TestLoadConfig_MicGainDoesNotTouchHardware(t *testing.T) {
	f := &fakeMicGain{}
	e := newTestEngine()
	e.SetMicGainController(f)

	path := filepath.Join(t.TempDir(), "spotter.json")
	if err := os.WriteFile(path, mustJSON(t, SpotterConfig{MicGain: intPtr(24)}), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.LoadConfig(path); err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	if f.setCalls() != 0 {
		t.Fatalf("saved-state restore must not change hardware, controller calls: %d", f.setCalls())
	}
	e.mu.Lock()
	cfgGain := e.cfg.MicGain
	e.mu.Unlock()
	if cfgGain == nil || *cfgGain != 24 {
		t.Fatalf("software state must hold the saved gain, got %v", cfgGain)
	}
}

// Приоритет: явный SetMicGain после LoadConfig перекрывает сохранённое
// значение и доходит до аппаратуры (включая 0).
func TestLoadConfig_ExplicitSetOverridesSaved(t *testing.T) {
	f := &fakeMicGain{}
	e := newTestEngine()
	e.SetMicGainController(f)

	path := filepath.Join(t.TempDir(), "spotter.json")
	if err := os.WriteFile(path, mustJSON(t, SpotterConfig{MicGain: intPtr(40)}), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.LoadConfig(path); err != nil {
		t.Fatal(err)
	}

	if err := e.SetMicGain(0); err != nil {
		t.Fatalf("explicit 0 must be valid: %v", err)
	}
	got, err := f.GetMicGain(context.Background())
	if err != nil || got != 0 {
		t.Fatalf("hardware gain = %d (%v), want 0", got, err)
	}

	if err := e.SetMicGain(48); err != nil {
		t.Fatal(err)
	}
	got, _ = f.GetMicGain(context.Background())
	if got != 48 {
		t.Fatalf("hardware gain = %d, want 48", got)
	}
}

func mustJSON(t *testing.T, v SpotterConfig) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func intPtr(v int) *int { return &v }

// Сохранённый ЯВНЫЙ ноль восстанавливается в software-состояние;
// старый JSON без поля mic_gain (nil) не меняет состояние.
func TestLoadConfig_SavedZeroAndAbsentField(t *testing.T) {
	e := newTestEngine()
	e.mu.Lock()
	e.cfg.MicGain = intPtr(36) // прежнее software-состояние
	e.mu.Unlock()

	// 1. Явный сохранённый ноль → восстанавливается.
	path := filepath.Join(t.TempDir(), "zero.json")
	if err := os.WriteFile(path, mustJSON(t, SpotterConfig{MicGain: intPtr(0)}), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.LoadConfig(path); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	got := e.cfg.MicGain
	e.mu.Unlock()
	if got == nil || *got != 0 {
		t.Fatalf("explicit saved zero must be restored, got %v", got)
	}

	// 2. Старый JSON без поля mic_gain (nil) → состояние не меняется.
	path2 := filepath.Join(t.TempDir(), "absent.json")
	legacy := []byte(`{"enabled":true,"keyword":"alisa"}`)
	if err := os.WriteFile(path2, legacy, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.LoadConfig(path2); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	got2 := e.cfg.MicGain
	e.mu.Unlock()
	if got2 == nil || *got2 != 0 {
		t.Fatalf("absent field must keep the previous software state, got %v", got2)
	}
}
