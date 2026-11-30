package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

type mockFileReader struct {
	files map[string][]byte
}

func (m mockFileReader) ReadFile(name string) ([]byte, error) {
	data, ok := m.files[name]
	if !ok {
		return nil, fmt.Errorf("file not found: %s", name)
	}
	return data, nil
}

func TestCollectDiagnostics_MockDeviceTreeAndMeminfo(t *testing.T) {
	mockFS := mockFileReader{
		files: map[string][]byte{
			"/proc/device-tree/model": []byte("Yandex Station Micro v1.2\x00\n"),
			"/proc/meminfo": []byte(`MemTotal:         243956 kB
MemFree:           74492 kB
MemAvailable:     139360 kB
SwapTotal:             0 kB
SwapFree:              0 kB`),
		},
	}

	info := CollectDiagnostics(mockFS)

	if info.Status != "SMOKE_TEST_OK" {
		t.Fatalf("expected status SMOKE_TEST_OK, got %s", info.Status)
	}
	if info.Model != "Yandex Station Micro v1.2" {
		t.Fatalf("expected model 'Yandex Station Micro v1.2', got '%s'", info.Model)
	}
	if info.MemAvailableKB != "139360 kB" {
		t.Fatalf("expected 139360 kB, got '%s'", info.MemAvailableKB)
	}
	if info.PID <= 0 {
		t.Fatalf("expected positive PID, got %d", info.PID)
	}
}

func TestCollectDiagnostics_MissingFiles(t *testing.T) {
	mockFS := mockFileReader{
		files: map[string][]byte{},
	}

	info := CollectDiagnostics(mockFS)

	if info.Status != "SMOKE_TEST_OK" {
		t.Fatalf("expected status SMOKE_TEST_OK, got %s", info.Status)
	}
	if info.Model != "UNKNOWN" {
		t.Fatalf("expected model UNKNOWN, got '%s'", info.Model)
	}
	if info.MemAvailableKB != "UNKNOWN" {
		t.Fatalf("expected UNKNOWN, got '%s'", info.MemAvailableKB)
	}
}

func TestFormatOutput(t *testing.T) {
	info := DiagnosticInfo{
		Status:         "SMOKE_TEST_OK",
		OS:             "linux",
		Arch:           "arm64",
		NumCPU:         4,
		GoVersion:      "go1.26.0",
		PID:            1234,
		PPID:           1000,
		Model:          "Yandex Station Micro v1.2",
		MemAvailableKB: "139360 kB",
	}

	var buf bytes.Buffer
	FormatOutput(info, &buf)

	output := buf.String()
	requiredSubstrings := []string{
		"STATUS: SMOKE_TEST_OK",
		"GOOS: linux",
		"GOARCH: arm64",
		"NUM_CPU: 4",
		"GO_VERSION: go1.26.0",
		"PID: 1234",
		"PPID: 1000",
		"MODEL: Yandex Station Micro v1.2",
		"MEM_AVAILABLE: 139360 kB",
	}

	for _, sub := range requiredSubstrings {
		if !strings.Contains(output, sub) {
			t.Errorf("output missing expected substring: %q\nFull output:\n%s", sub, output)
		}
	}
}
