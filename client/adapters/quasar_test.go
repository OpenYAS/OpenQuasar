package adapters

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPatternValidation(t *testing.T) {
	invalidPatterns := []string{
		"../../etc/passwd",
		"pattern/sub",
		"pattern with spaces",
		"pattern$invalid",
		"",
		strings.Repeat("a", 65),
		"../blink",
		"blink.led",
	}

	adapter := QuasarLEDAdapter{}
	for _, p := range invalidPatterns {
		err := adapter.PlayPattern(p)
		if err == nil {
			t.Errorf("PlayPattern(%q) expected error, got nil", p)
		}
	}
}

func TestPlayPatternDirectoryVerification(t *testing.T) {
	tmpDir := t.TempDir()
	origDir := ledPatternsDir
	origBin := ledUtilPath
	defer func() {
		ledPatternsDir = origDir
		ledUtilPath = origBin
	}()
	ledPatternsDir = tmpDir
	ledUtilPath = filepath.Join(tmpDir, "dummy_led_util")

	// Create dummy pattern file
	patternName := "test_pulse"
	patternFile := filepath.Join(tmpDir, patternName+".led")
	if err := os.WriteFile(patternFile, []byte("LED_PATTERN"), 0644); err != nil {
		t.Fatalf("failed to create pattern file: %v", err)
	}

	adapter := QuasarLEDAdapter{}

	// Requesting an unlisted pattern must fail
	if err := adapter.PlayPattern("unlisted_pattern"); err == nil {
		t.Errorf("PlayPattern(unlisted) expected error, got nil")
	}

	// Requesting an existing pattern but missing led_util binary must fail cleanly
	err := adapter.PlayPattern(patternName)
	if err == nil {
		t.Errorf("PlayPattern with missing led_util expected error, got nil")
	} else if !strings.Contains(err.Error(), "led_util binary not found") {
		t.Errorf("unexpected error message: %v", err)
	}
}

func TestQuasarAudioAdapterUnsupported(t *testing.T) {
	adapter := QuasarAudioAdapter{}

	if err := adapter.Play(); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Play() expected ErrUnsupported, got %v", err)
	}
	if err := adapter.Pause(); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Pause() expected ErrUnsupported, got %v", err)
	}
	if err := adapter.Stop(); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Stop() expected ErrUnsupported, got %v", err)
	}
	if err := adapter.Next(); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Next() expected ErrUnsupported, got %v", err)
	}
	if err := adapter.Prev(); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Prev() expected ErrUnsupported, got %v", err)
	}
	playing, err := adapter.Playing()
	if playing || !errors.Is(err, ErrUnsupported) {
		t.Errorf("Playing() expected (false, ErrUnsupported), got (%v, %v)", playing, err)
	}
	if adapter.PlaybackAvailable() {
		t.Errorf("PlaybackAvailable() expected false, got true")
	}
}

func TestQuasarLEDAdapterUnsupported(t *testing.T) {
	adapter := QuasarLEDAdapter{}

	if err := adapter.SetRGB(255, 128, 0); !errors.Is(err, ErrUnsupported) {
		t.Errorf("SetRGB() expected ErrUnsupported, got %v", err)
	}
	if adapter.LEDAvailable() {
		t.Errorf("LEDAvailable() expected false (RGB unsupported), got true")
	}
	if adapter.RGBAvailable() {
		t.Errorf("RGBAvailable() expected false, got true")
	}
}

func TestQuasarDiagQueryDisabled(t *testing.T) {
	_, err := QuasarDiagQuery()
	if err == nil {
		t.Fatalf("QuasarDiagQuery expected error due to clean-room rules, got nil")
	}
	if !strings.Contains(err.Error(), "clean-room") {
		t.Errorf("QuasarDiagQuery error expected clean-room mention, got %v", err)
	}
}

func TestMaskIdentifier(t *testing.T) {
	cases := []struct {
		input    string
		expected string
	}{
		{"", ""},
		{"a", "****"},
		{"abcd", "****"},
		{"12345678", "12****78"},
		{"device-id-12345", "devi****2345"},
	}

	for _, tc := range cases {
		got := MaskIdentifier(tc.input)
		if got != tc.expected {
			t.Errorf("MaskIdentifier(%q) = %q, expected %q", tc.input, got, tc.expected)
		}
	}
}

func TestQuasarInfoAdapterMasking(t *testing.T) {
	adapter := QuasarInfoAdapter{}
	info, err := adapter.Info()
	if err != nil {
		t.Fatalf("Info() error: %v", err)
	}
	if info["platform"] != "yandexmicro" {
		t.Errorf("expected platform yandexmicro, got %s", info["platform"])
	}
	if devID, ok := info["device_id"]; ok && !strings.Contains(devID, "****") {
		t.Errorf("device_id must be masked, got: %s", devID)
	}

	custom := QuasarInfoAdapter{Platform: "orion"}
	customInfo, err := custom.Info()
	if err != nil {
		t.Fatalf("custom Info() error: %v", err)
	}
	if customInfo["platform"] != "orion" {
		t.Errorf("expected explicit platform orion, got %s", customInfo["platform"])
	}
}
