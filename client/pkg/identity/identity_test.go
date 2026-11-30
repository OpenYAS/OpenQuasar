package identity

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIdentityResolve_WithFiles(t *testing.T) {
	tmpDir := t.TempDir()
	restore := OverridePathsForTest(tmpDir)
	defer restore()

	// 1. Создаем quasar.cfg
	qcfgContent := `{
		"aliced": {"port": 9875},
		"authd": {
			"deviceName": "TestStation",
			"accountStorageFile": "` + filepath.ToSlash(filepath.Join(tmpDir, "custom_account.dat")) + `"
		},
		"common": {
			"softwareVersion": "1.2.3.4"
		}
	}`
	if err := os.WriteFile(filepath.Join(tmpDir, "quasar.cfg"), []byte(qcfgContent), 0644); err != nil {
		t.Fatal(err)
	}

	// 2. Создаем device_id
	if err := os.WriteFile(filepath.Join(tmpDir, "device_id"), []byte("station-id-9988\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 3. Создаем custom_account.dat с y0__ токеном
	if err := os.WriteFile(filepath.Join(tmpDir, "custom_account.dat"), []byte("\x08\x01\x12>y0__AgAAAAABtestToken123456789\x1a\x10$2:AAA:xtoken999"), 0644); err != nil {
		t.Fatal(err)
	}

	// 4. Создаем version_full
	if err := os.WriteFile(filepath.Join(tmpDir, "version_full"), []byte("1.2.3.4-prod\n"), 0644); err != nil {
		t.Fatal(err)
	}

	id, err := Resolve(filepath.Join(tmpDir, "quasar.cfg"))
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}

	if id.DeviceID != "station-id-9988" {
		t.Errorf("expected DeviceID station-id-9988, got %q", id.DeviceID)
	}
	if id.Token != "y0__AgAAAAABtestToken123456789" {
		t.Errorf("expected token y0__..., got %q", id.Token)
	}
	if id.XToken != "$2:AAA:xtoken999" {
		t.Errorf("expected xtoken $2:AAA:..., got %q", id.XToken)
	}
	if id.Name != "TestStation" {
		t.Errorf("expected Name TestStation, got %q", id.Name)
	}
	if id.Version != "1.2.3.4-prod" {
		t.Errorf("expected Version 1.2.3.4-prod, got %q", id.Version)
	}
	if !id.QuasarCfgLoaded {
		t.Errorf("expected QuasarCfgLoaded to be true")
	}
}

func TestIdentityResolve_Fallback(t *testing.T) {
	tmpDir := t.TempDir()
	restore := OverridePathsForTest(tmpDir)
	defer restore()

	// Пустая директория — должен сработать безопасный fallback (unknown/unsupported)
	id, err := Resolve("")
	if err != nil {
		t.Fatalf("Resolve fallback failed: %v", err)
	}
	if id.DeviceID == "" {
		t.Errorf("expected non-empty DeviceID")
	}
	if id.Platform != "unknown" {
		t.Errorf("expected platform unknown, got %s", id.Platform)
	}
	if id.Model != "unsupported" {
		t.Errorf("expected model unsupported, got %s", id.Model)
	}

	// С файлом devices.json для yandexmicro
	devsJSON := `{
		"devices": [
			{
				"id": "station-micro-123",
				"platform": "yandexmicro",
				"glagol": {
					"security": {
						"server_certificate": "cert123",
						"server_private_key": "key123"
					}
				}
			}
		]
	}`
	_ = os.WriteFile(filepath.Join(tmpDir, "devices.json"), []byte(devsJSON), 0644)
	devData := ParseDevicesData(filepath.Join(tmpDir, "devices.json"))
	if devData.DeviceID != "station-micro-123" || devData.Platform != "yandexmicro" {
		t.Errorf("unexpected devData: %+v", devData)
	}
	if model := ModelForPlatform(devData.Platform); model != "station-lite" {
		t.Errorf("expected model station-lite for yandexmicro, got %s", model)
	}
}

func TestParseDevicesData_MatchesLocalDeviceNotFirstLite(t *testing.T) {
	tmpDir := t.TempDir()
	origDeviceID := DefaultDeviceIDPath
	defer func() { DefaultDeviceIDPath = origDeviceID }()

	devIDFile := filepath.Join(tmpDir, "device_id")
	_ = os.WriteFile(devIDFile, []byte("PLUM987654321\n"), 0644)
	DefaultDeviceIDPath = devIDFile

	devsPath := filepath.Join(tmpDir, "devices.json")
	devsJSON := `{
		"devices": [
			{"id": "LG111111", "platform": "yandexmicro"},
			{"id": "PLUM987654321", "platform": "plum", "glagol": {"security": {"server_certificate": "plum-cert", "server_private_key": "plum-key"}}}
		]
	}`
	_ = os.WriteFile(devsPath, []byte(devsJSON), 0644)

	got := ParseDevicesData(devsPath)
	if got.DeviceID != "PLUM987654321" || got.Platform != "plum" || got.ServerCert != "plum-cert" {
		t.Fatalf("expected matched plum device without Station Lite preference, got %+v", got)
	}
}

func TestMaskToken(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", "<none>"},
		{"short", "****"},
		{"y0__AgAAAAABtestToken123456789", "y0__****6789"},
	}
	for _, tc := range cases {
		got := MaskToken(tc.in)
		if got != tc.want {
			t.Errorf("MaskToken(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestModelForPlatform(t *testing.T) {
	cases := []struct {
		platform string
		want     string
	}{
		{"yandexmicro", "station-lite"},
		{"plum", "station-lite-2"},
		{"yandexmini", "station-mini"},
		{"bergamot", "station-mini-3"},
		{"cucumber", "station-midi"},
		{"yandexmidi", "station-2"},
		{"yandexmini_2", "station-mini-2"},
		{"pickle", "station-mini-3-pro"},
		{"chiron", "station-duo-max"},
		{"yandexmax", "station-max"},
		{"yandexstation_2", "station-max"},
		{"orion", "station-3"},
		{"yandexstation", "station-1"},
		{"mango", "station-street"},
		{"unknown_device", "unsupported"},
		{"", "unsupported"},
	}
	for _, tc := range cases {
		got := ModelForPlatform(tc.platform)
		if got != tc.want {
			t.Errorf("ModelForPlatform(%q) = %q, want %q", tc.platform, got, tc.want)
		}
	}
}

func TestDetectPlatformFromString(t *testing.T) {
	cases := []struct {
		input        string
		wantPlatform string
		wantModel    string
	}{
		{"yandex,station-micro amlogic, axg", "yandexmicro", "station-lite"},
		{"Yandex Station Micro v1.2", "yandexmicro", "station-lite"},
		{"amlogic,axg", "unknown", "unsupported"},
		{"amlogic,axg yandex,bergamot", "bergamot", "station-mini-3"},
		{"android,bionic amlogic,axg", "unknown", "unsupported"},
		{"yandex,station-lite", "yandexmicro", "station-lite"},
		{"plum", "plum", "station-lite-2"},
		{"bergamot", "bergamot", "station-mini-3"},
		{"pickle", "pickle", "station-mini-3-pro"},
		{"cucumber", "cucumber", "station-midi"},
		{"yandexmidi", "yandexmidi", "station-2"},
		{"orion", "orion", "station-3"},
		{"yandex,station-mini", "yandexmini", "station-mini"},
		{"yandexmini_2", "yandexmini_2", "station-mini-2"},
		{"yandex,station-mini2-evt2", "yandexmini_2", "station-mini-2"},
		{"station-max", "yandexmax", "station-max"},
		{"yandexstation", "yandexstation", "station-1"},
		{"chiron", "chiron", "station-duo-max"},
		{"mango", "mango", "station-street"},
		{"unknown-board", "unknown", "unsupported"},
	}
	for _, tc := range cases {
		pform, mdl := DetectPlatformFromString(tc.input)
		if pform != tc.wantPlatform || mdl != tc.wantModel {
			t.Errorf("DetectPlatformFromString(%q) = (%q, %q), want (%q, %q)",
				tc.input, pform, mdl, tc.wantPlatform, tc.wantModel)
		}
	}
}

func TestParseDevicesData_RejectsAmbiguousOrMismatchedFallback(t *testing.T) {
	tmpDir := t.TempDir()
	origDeviceID := DefaultDeviceIDPath
	defer func() { DefaultDeviceIDPath = origDeviceID }()

	devsPath := filepath.Join(tmpDir, "devices.json")
	devsJSON := `{
		"devices": [
			{"id": "LG111111", "platform": "yandexmicro", "glagol": {"security": {"server_certificate": "c1"}}},
			{"id": "ORI22222", "platform": "orion", "glagol": {"security": {"server_certificate": "c2"}}}
		]
	}`
	_ = os.WriteFile(devsPath, []byte(devsJSON), 0644)

	// 1. Multiple devices without local device_id or DT hint -> must NOT pick devices[0].
	DefaultDeviceIDPath = filepath.Join(tmpDir, "missing_device_id")
	if got := ParseDevicesData(devsPath); got != (DevicesData{}) {
		t.Fatalf("expected empty DevicesData on ambiguous multi-device registry, got %+v", got)
	}

	// 2. Non-matching local device_id -> must NOT steal devices[0] certs/ID.
	mismatchIDFile := filepath.Join(tmpDir, "device_id")
	_ = os.WriteFile(mismatchIDFile, []byte("PLUM999999\n"), 0644)
	DefaultDeviceIDPath = mismatchIDFile
	if got := ParseDevicesData(devsPath); got != (DevicesData{}) {
		t.Fatalf("expected empty DevicesData when device_id mismatches all entries, got %+v", got)
	}
}
