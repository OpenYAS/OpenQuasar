package bluetooth

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"openquasar/client/adapters"
	"openquasar/sdk/plugin"
)

func TestBluetoothManager_Lifecycle(t *testing.T) {
	tmpDir := t.TempDir()
	persistPath := filepath.Join(tmpDir, "bt_known_devices.dat")

	mgr := NewManager(persistPath, nil, nil, nil)
	mgr.mockMode = true

	// 1. Enable with timeout
	if err := mgr.EnableWithTimeout(30 * time.Second); err != nil {
		t.Fatalf("Enable failed: %v", err)
	}
	st, err := mgr.GetStatus()
	if err != nil {
		t.Fatalf("GetStatus failed: %v", err)
	}
	if !st.Powered || !st.Discoverable || !st.Pairable {
		t.Errorf("expected powered/discoverable/pairable after enable, got %+v", st)
	}

	// 2. Discoverable toggling
	if err := mgr.SetDiscoverable(false, 0); err != nil {
		t.Fatalf("SetDiscoverable failed: %v", err)
	}
	st, _ = mgr.GetStatus()
	if st.Discoverable {
		t.Errorf("expected not discoverable, got %+v", st)
	}

	if err := mgr.SetDiscoverable(true, 10); err != nil {
		t.Fatalf("SetDiscoverable true failed: %v", err)
	}
	st, _ = mgr.GetStatus()
	if !st.Discoverable {
		t.Errorf("expected discoverable, got %+v", st)
	}

	// 3. Disable
	if err := mgr.Disable(); err != nil {
		t.Fatalf("Disable failed: %v", err)
	}
	st, _ = mgr.GetStatus()
	if st.Discoverable || st.Pairable {
		t.Errorf("expected not discoverable after disable, got %+v", st)
	}

	// 4. Known devices persistence
	known := map[string]any{
		"AA:BB:CC:DD:EE:FF": map[string]any{"name": "Phone", "paired": true},
	}
	if err := mgr.SaveKnownDevices(known); err != nil {
		t.Fatalf("SaveKnownDevices failed: %v", err)
	}

	if _, err := os.Stat(persistPath); err != nil {
		t.Fatalf("expected persisted file to exist: %v", err)
	}

	if err := mgr.LoadKnownDevices(); err != nil {
		t.Fatalf("LoadKnownDevices failed: %v", err)
	}

	_ = mgr.Close()
}

func TestBluetoothManager_InvalidMAC(t *testing.T) {
	mgr := NewManager("", nil, nil, nil)
	mgr.mockMode = true

	if err := mgr.Disconnect("invalid-mac"); err == nil {
		t.Fatal("expected error for invalid MAC address")
	}

	if err := mgr.Disconnect("3C:0B:4F:62:94:E1"); err != nil {
		t.Fatalf("unexpected error for valid MAC in mockMode: %v", err)
	}
}

func TestBluetoothPlugin_WireCommands(t *testing.T) {
	mgr := NewManager("", nil, nil, nil)
	mgr.mockMode = true

	plug := NewPlugin(mgr)
	pm := plugin.NewManager(nil, nil)

	if err := pm.Register(plug); err != nil {
		t.Fatalf("pm.Register failed: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := pm.Start(ctx); err != nil {
		t.Fatalf("pm.Start failed: %v", err)
	}
	defer pm.Stop()

	// Execute bluetooth.enable
	raw, handled, err := pm.HandleCommand(ctx, "bluetooth.enable", []byte(`{"timeout_sec": 60}`))
	if !handled || err != nil {
		t.Fatalf("bluetooth.enable handler failed: handled=%v err=%v", handled, err)
	}
	var st Status
	if err := json.Unmarshal(raw, &st); err != nil || !st.Discoverable {
		t.Fatalf("unexpected status after enable: %+v", st)
	}

	// Execute bluetooth.status
	raw, handled, err = pm.HandleCommand(ctx, "bluetooth.status", nil)
	if !handled || err != nil {
		t.Fatalf("bluetooth.status handler failed: handled=%v err=%v", handled, err)
	}
	if err := json.Unmarshal(raw, &st); err != nil || !st.Discoverable {
		t.Fatalf("unexpected status response: %+v", st)
	}

	// Execute bluetooth.disable
	raw, handled, err = pm.HandleCommand(ctx, "bluetooth.disable", nil)
	if !handled || err != nil {
		t.Fatalf("bluetooth.disable handler failed: handled=%v err=%v", handled, err)
	}
	if err := json.Unmarshal(raw, &st); err != nil || st.Discoverable {
		t.Fatalf("unexpected status after disable: %+v", st)
	}

	// Execute bluetooth.power
	raw, handled, err = pm.HandleCommand(ctx, "bluetooth.power", []byte(`{"powered": false}`))
	if !handled || err != nil {
		t.Fatalf("bluetooth.power handler failed: handled=%v err=%v", handled, err)
	}
	if err := json.Unmarshal(raw, &st); err != nil || st.Powered {
		t.Fatalf("unexpected status after power off: %+v", st)
	}

	// Execute bluetooth.start_pairing with bounds validation
	_, _, err = pm.HandleCommand(ctx, "bluetooth.start_pairing", []byte(`{"timeout_sec": 5}`))
	if err == nil {
		t.Fatalf("expected error for timeout_sec < 10")
	}

	raw, handled, err = pm.HandleCommand(ctx, "bluetooth.start_pairing", []byte(`{"timeout_sec": 120}`))
	if !handled || err != nil {
		t.Fatalf("bluetooth.start_pairing failed: %v", err)
	}
	if err := json.Unmarshal(raw, &st); err != nil || !st.Powered || !st.Discoverable || !st.Pairable {
		t.Fatalf("unexpected status after start_pairing: %+v", st)
	}

	// Execute bluetooth.stop_pairing (power should stay on)
	raw, handled, err = pm.HandleCommand(ctx, "bluetooth.stop_pairing", nil)
	if !handled || err != nil {
		t.Fatalf("bluetooth.stop_pairing failed: %v", err)
	}
	if err := json.Unmarshal(raw, &st); err != nil || !st.Powered || st.Discoverable || st.Pairable {
		t.Fatalf("unexpected status after stop_pairing: %+v", st)
	}
}

func TestBluetoothManager_SeparatedOperations(t *testing.T) {
	mgr := NewManager("", nil, nil, nil)
	mgr.mockMode = true

	// 1. Power On only (controller powered on, but NOT discoverable)
	if err := mgr.SetPower(true); err != nil {
		t.Fatalf("SetPower(true) failed: %v", err)
	}
	st, _ := mgr.GetStatus()
	if !st.Powered || st.Discoverable || st.Pairable {
		t.Fatalf("expected powered=true, discoverable=false, pairable=false, got %+v", st)
	}

	// 2. Start Pairing
	if err := mgr.StartPairing(30 * time.Second); err != nil {
		t.Fatalf("StartPairing failed: %v", err)
	}
	st, _ = mgr.GetStatus()
	if !st.Powered || !st.Discoverable || !st.Pairable {
		t.Fatalf("expected all true after StartPairing, got %+v", st)
	}

	// 3. Stop Pairing (power MUST remain true!)
	if err := mgr.StopPairing(); err != nil {
		t.Fatalf("StopPairing failed: %v", err)
	}
	st, _ = mgr.GetStatus()
	if !st.Powered || st.Discoverable || st.Pairable {
		t.Fatalf("expected powered=true, discoverable=false, pairable=false after StopPairing, got %+v", st)
	}

	// 4. Power Off
	if err := mgr.SetPower(false); err != nil {
		t.Fatalf("SetPower(false) failed: %v", err)
	}
	st, _ = mgr.GetStatus()
	if st.Powered || st.Discoverable || st.Pairable {
		t.Fatalf("expected all false after SetPower(false), got %+v", st)
	}
}

func TestBluetoothManager_TimeoutValidation(t *testing.T) {
	// Below minimum (10s)
	if _, err := ValidateTimeoutSec(5); err == nil {
		t.Fatalf("expected error for timeout < 10s")
	}

	// Above maximum (600s)
	if _, err := ValidateTimeoutSec(601); err == nil {
		t.Fatalf("expected error for timeout > 600s")
	}

	// Default fallback (0)
	dur, err := ValidateTimeoutSec(0)
	if err != nil || dur != 180*time.Second {
		t.Fatalf("expected default 180s for 0, got %v, err=%v", dur, err)
	}

	// Valid in-range
	dur, err = ValidateTimeoutSec(120)
	if err != nil || dur != 120*time.Second {
		t.Fatalf("expected 120s, got %v, err=%v", dur, err)
	}
}

func TestBluetoothManager_RuntimeCapabilities(t *testing.T) {
	mgr := NewManager("", nil, nil, nil)
	expectedStatus := Status{
		Powered:           true,
		Discoverable:      false,
		Pairable:          true,
		ControllerPresent: true,
		AgentRunning:      true,
		BlueALSARunning:   true,
		A2DPSinkReady:     true,
		A2DPSourceReady:   false,
		PCMActive:         true,
		ActiveDeviceMAC:   "14:3C:C3:AB:02:0E",
		Devices: []Device{
			{MAC: "14:3C:C3:AB:02:0E", Name: "HONOR 20", Connected: true, Paired: true},
		},
	}
	mgr.SetMockStatus(expectedStatus)

	st, err := mgr.GetStatus()
	if err != nil {
		t.Fatalf("GetStatus failed: %v", err)
	}
	if !st.ControllerPresent || !st.AgentRunning || !st.BlueALSARunning || !st.A2DPSinkReady || !st.PCMActive {
		t.Fatalf("unexpected runtime capabilities: %+v", st)
	}
	if st.ActiveDeviceMAC != "14:3C:C3:AB:02:0E" {
		t.Fatalf("expected ActiveDeviceMAC 14:3C:C3:AB:02:0E, got %s", st.ActiveDeviceMAC)
	}

	// Test bluetooth.diagnostics command
	plug := NewPlugin(mgr)
	pm := plugin.NewManager(nil, nil)
	_ = pm.Register(plug)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = pm.Start(ctx)
	defer pm.Stop()

	raw, handled, err := pm.HandleCommand(ctx, "bluetooth.diagnostics", nil)
	if !handled || err != nil {
		t.Fatalf("bluetooth.diagnostics failed: %v", err)
	}
	var diag Status
	if err := json.Unmarshal(raw, &diag); err != nil || !diag.A2DPSinkReady || !diag.PCMActive {
		t.Fatalf("unexpected diagnostics response: %+v", diag)
	}
}

func TestBluetooth_StateSeparationAndAudibleConfirmation(t *testing.T) {
	mgr := NewManager("", nil, nil, nil)
	mgr.mockMode = true

	// 1. By default AudibleConfirmed is false
	st, err := mgr.GetStatus()
	if err != nil {
		t.Fatal(err)
	}
	if st.AudibleConfirmed {
		t.Fatalf("audible confirmed must default to false until owner verified")
	}
	if st.AudibleWarning == "" {
		t.Fatalf("expected audible warning when unconfirmed")
	}

	// 2. SetAudibleConfirmed updates status
	mgr.SetAudibleConfirmed(true)
	st, _ = mgr.GetStatus()
	if !st.AudibleConfirmed {
		t.Fatalf("expected audible confirmed == true")
	}
	if st.AudibleWarning != "" {
		t.Fatalf("expected empty warning when confirmed, got %q", st.AudibleWarning)
	}

	// 3. Test bluetooth.confirm_audible plugin command
	plug := NewPlugin(mgr)
	pm := plugin.NewManager(nil, nil)
	_ = pm.Register(plug)
	ctx := context.Background()
	_ = pm.Start(ctx)
	defer pm.Stop()

	mgr.SetAudibleConfirmed(false)
	raw, handled, err := pm.HandleCommand(ctx, "bluetooth.confirm_audible", []byte(`{"confirmed": true}`))
	if !handled || err != nil {
		t.Fatalf("confirm_audible failed: handled=%v err=%v", handled, err)
	}
	var res Status
	if err := json.Unmarshal(raw, &res); err != nil || !res.AudibleConfirmed {
		t.Fatalf("unexpected response: %+v", res)
	}
}

func TestProbeProfileRegistration(t *testing.T) {
	// 1. BlueALSA not running -> everything false
	sink, source, registered := probeProfileRegistration("UUID: Audio Sink (0000110b-0000-1000-8000-00805f9b34fb)", false)
	if sink || source || registered {
		t.Fatalf("expected all false when bluealsa is not running")
	}

	// 2. BlueALSA running with Audio Sink registered in BlueZ
	showOut := `Controller 3C:0B:4F:62:94:E1 (public)
	Powered: yes
	UUID: Audio Sink                (0000110b-0000-1000-8000-00805f9b34fb)
	UUID: Audio Source              (0000110a-0000-1000-8000-00805f9b34fb)`

	sink, source, registered = probeProfileRegistration(showOut, true)
	if !sink || !source || !registered {
		t.Fatalf("expected sink=true, source=true, registered=true, got sink=%t, source=%t, reg=%t", sink, source, registered)
	}

	// 3. BlueALSA running but controller hasn't registered Audio Sink UUID
	noSinkOut := `Controller 3C:0B:4F:62:94:E1 (public)
	Powered: yes
	UUID: Generic Access Profile    (00001800-0000-1000-8000-00805f9b34fb)`

	sink, source, registered = probeProfileRegistration(noSinkOut, true)
	if sink || source || registered {
		t.Fatalf("expected all false when UUIDs are missing in controller")
	}
}

type mockPairingLED struct {
	pattern string
	err     error
	rgb     [3]uint8
	rgbSet  bool
}

func (m *mockPairingLED) SetRGB(r, g, b uint8) error {
	m.rgb = [3]uint8{r, g, b}
	m.rgbSet = true
	return nil
}

func (m *mockPairingLED) PlayPattern(name string) error {
	if m.err != nil {
		return m.err
	}
	m.pattern = name
	return nil
}

func TestSetBluetoothPairingLED(t *testing.T) {
	withPattern := &mockPairingLED{}
	setBluetoothPairingLED(withPattern)
	if withPattern.pattern != "bluetooth_pairing" || withPattern.rgbSet {
		t.Fatalf("expected bluetooth_pairing pattern without RGB fallback, got %+v", withPattern)
	}

	fallback := &mockPairingLED{err: os.ErrNotExist}
	setBluetoothPairingLED(fallback)
	if !fallback.rgbSet || fallback.rgb != [3]uint8{0, 0, 255} {
		t.Fatalf("expected blue RGB fallback on pattern error, got %+v", fallback)
	}
}

type segfaultErr struct{ msg string }

func (e segfaultErr) Error() string { return e.msg }

func TestBluetoothRunCommandSafetyAndPreSegfaultState(t *testing.T) {
	// 1. Command printed completion before SIGSEGV teardown -> succeeds without retrying.
	mgr := NewManager("", nil, nil, nil)
	defer mgr.Close()
	connectCalls := 0
	mgr.execRun = func(_ context.Context, args ...string) ([]byte, error) {
		connectCalls++
		return []byte("Attempting to connect to 14:3C:C3:AB:02:0E\nConnection successful\n[DEL] Controller"), segfaultErr{"signal: segmentation fault"}
	}
	if err := mgr.connect(context.Background(), "14:3C:C3:AB:02:0E"); err != nil {
		t.Fatalf("expected completed connect before SIGSEGV to succeed, got %v", err)
	}
	if connectCalls != 1 {
		t.Fatalf("expected 1 connect attempt when stdout confirmed success, got %d", connectCalls)
	}

	// 2. Connect applied state in bluetoothd before stdout flushed, then SIGSEGV -> verified via devices Connected, not repeated.
	mgr2 := NewManager("", nil, nil, nil)
	defer mgr2.Close()
	cCalls, devChecks := 0, 0
	mgr2.execRun = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "connect" {
			cCalls++
			return nil, segfaultErr{"signal: segmentation fault"}
		}
		if args[0] == "devices" && len(args) > 1 && args[1] == "Connected" {
			devChecks++
			return []byte("Device 14:3C:C3:AB:02:0E HONOR 20\n"), nil
		}
		return nil, nil
	}
	if err := mgr2.connect(context.Background(), "14:3C:C3:AB:02:0E"); err != nil {
		t.Fatalf("expected state-verified connect after SIGSEGV to succeed, got %v", err)
	}
	if cCalls != 1 || devChecks != 1 {
		t.Fatalf("expected 1 connect + 1 devices check, got cCalls=%d devChecks=%d", cCalls, devChecks)
	}

	// 3. Real BlueZ failure accompanied by SIGSEGV is NOT masked and NOT retried.
	mgr3 := NewManager("", nil, nil, nil)
	defer mgr3.Close()
	failCalls := 0
	mgr3.execRun = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "devices" {
			return nil, nil
		}
		failCalls++
		return []byte("Failed to connect: org.bluez.Error.Failed"), segfaultErr{"signal: segmentation fault"}
	}
	if err := mgr3.connect(context.Background(), "14:3C:C3:AB:02:0E"); err == nil || failCalls != 1 {
		t.Fatalf("expected explicit error without retry masking failure, got calls=%d err=%v", failCalls, err)
	}

	// 4. Manager.Close() cancels in-flight retries cleanly.
	mgr4 := NewManager("", nil, nil, nil)
	inExec := make(chan struct{}, 1)
	mgr4.execRun = func(ctx context.Context, args ...string) ([]byte, error) {
		select {
		case inExec <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	done := make(chan error, 1)
	go func() { done <- mgr4.SetPower(true) }()
	<-inExec
	_ = mgr4.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected canceled SetPower error on Close()")
		}
	case <-time.After(time.Second):
		t.Fatal("SetPower did not unblock on Manager.Close()")
	}
}

type mockBTAudio struct {
	adapters.NoopAudio
	vol int
}

func (a *mockBTAudio) AudioAvailable() bool { return true }
func (a *mockBTAudio) Volume() (int, error) { return a.vol, nil }
func (a *mockBTAudio) SetVolume(v int) error {
	a.vol = v
	return nil
}

func TestBluetoothManager_SuspendFocusLifecycle(t *testing.T) {
	audio := &mockBTAudio{vol: 60}
	mgr := NewManager("", audio, nil, nil)
	defer mgr.Close()

	// Not streaming -> no ducking
	mgr.SetMockStatus(Status{Powered: true, Connected: true, PlaybackState: "connected"})
	relIdle := mgr.Suspend()
	if audio.vol != 60 {
		t.Fatalf("idle bluetooth should not duck, vol=%d", audio.vol)
	}
	relIdle()

	// Streaming -> nested suspend/release ducks once 60 -> 15 and restores on final release
	mgr.SetMockStatus(Status{Powered: true, Connected: true, PCMActive: true, PlaybackState: "streaming"})
	rel1 := mgr.Suspend()
	if audio.vol != 15 {
		t.Fatalf("expected ducked vol 15, got %d", audio.vol)
	}
	rel2 := mgr.Suspend()
	rel1()
	if audio.vol != 15 {
		t.Fatalf("expected nested hold to keep ducked vol 15, got %d", audio.vol)
	}
	rel2()
	if audio.vol != 60 {
		t.Fatalf("expected vol restored to 60 after final release, got %d", audio.vol)
	}

	// User adjusts volume during suspend -> keep user's volume, do not revert to stale orig
	rel3 := mgr.Suspend()
	_ = audio.SetVolume(42)
	mgr.NotifyUserVolumeChanged(42)
	rel3()
	if audio.vol != 42 {
		t.Fatalf("expected user-selected volume 42 preserved, got %d", audio.vol)
	}

	// Disconnect during suspend -> do not stomp audio on release
	_ = audio.SetVolume(55)
	rel4 := mgr.Suspend()
	mgr.SetMockStatus(Status{Powered: true, Connected: false, PlaybackState: "idle"})
	_ = audio.SetVolume(80)
	rel4()
	if audio.vol != 80 {
		t.Fatalf("disconnected BT must not restore stale volume, got %d", audio.vol)
	}

	// Single-card shared hardware mixer must NOT duck global speaker volume (protects TTS/Alarm loudness).
	_ = audio.SetVolume(65)
	mgr.SetSharedHardwareAudio(true)
	mgr.SetMockStatus(Status{Powered: true, Connected: true, PCMActive: true, PlaybackState: "streaming"})
	relShared := mgr.Suspend()
	if audio.vol != 65 {
		t.Fatalf("shared-hardware-mixer BT Suspend must not lower global volume, got %d", audio.vol)
	}
	relShared()
	if audio.vol != 65 {
		t.Fatalf("shared-hardware-mixer release must preserve volume 65, got %d", audio.vol)
	}
}

func TestBluetoothManager_SharedHardwareAudioAVRCPFocus(t *testing.T) {
	audio := &mockBTAudio{vol: 65}
	mgr := NewManager("", audio, nil, nil)
	defer mgr.Close()
	mgr.SetSharedHardwareAudio(true)

	playerStatus := "playing"
	var btCalls []string
	var dbusCalls []string
	mgr.execRun = func(_ context.Context, args ...string) ([]byte, error) {
		btCalls = append(btCalls, args[0])
		if args[0] == "disconnect" {
			return []byte("Successful disconnected"), nil
		}
		if args[0] == "power" {
			return []byte("Changing power succeeded"), nil
		}
		return nil, nil
	}
	mgr.dbusRun = func(_ context.Context, args ...string) ([]byte, error) {
		joined := args[len(args)-1]
		if len(args) >= 2 && args[len(args)-2] == "string:org.bluez.MediaControl1" {
			dbusCalls = append(dbusCalls, "get_player")
			return []byte(`variant       object path "/org/bluez/hci0/dev_14_3C_C3_AB_02_0E/player0"`), nil
		}
		if len(args) >= 2 && args[len(args)-2] == "string:org.bluez.MediaPlayer1" && joined == "string:Status" {
			dbusCalls = append(dbusCalls, "get_status:"+playerStatus)
			return []byte(`variant       string "` + playerStatus + `"`), nil
		}
		switch joined {
		case "org.bluez.MediaPlayer1.Pause":
			dbusCalls = append(dbusCalls, "pause")
			playerStatus = "paused"
			return nil, nil
		case "org.bluez.MediaPlayer1.Play":
			dbusCalls = append(dbusCalls, "play")
			playerStatus = "playing"
			return nil, nil
		}
		return nil, nil
	}

	mgr.SetMockStatus(Status{
		Powered:         true,
		Connected:       true,
		PCMActive:       true,
		PlaybackState:   "streaming",
		ActiveDeviceMAC: "14:3C:C3:AB:02:0E",
	})

	// 1. Nested focus pauses AVRCP once and resumes once, keeping global speaker volume 65 intact and never calling disconnect.
	rel1 := mgr.Suspend()
	rel2 := mgr.Suspend()
	if audio.vol != 65 {
		t.Fatalf("shared-hardware AVRCP focus must preserve global volume 65, got %d", audio.vol)
	}
	if playerStatus != "paused" {
		t.Fatalf("expected AVRCP Pause during active suspend, got status=%q", playerStatus)
	}
	rel1()
	if playerStatus != "paused" {
		t.Fatalf("nested hold must stay paused until final release, got %q", playerStatus)
	}
	rel2()
	if playerStatus != "playing" {
		t.Fatalf("expected AVRCP Play after final release, got %q", playerStatus)
	}
	for _, cmd := range btCalls {
		if cmd == "disconnect" || cmd == "connect" {
			t.Fatalf("Suspend must never disconnect/reconnect phone, saw %v", btCalls)
		}
	}

	// 2. If user/phone is already paused before Suspend, Suspend must NOT resume it on release.
	dbusCalls = nil
	playerStatus = "paused"
	relAlreadyPaused := mgr.Suspend()
	relAlreadyPaused()
	for _, dc := range dbusCalls {
		if dc == "pause" || dc == "play" {
			t.Fatalf("must not pause or auto-play already-paused player, saw %v", dbusCalls)
		}
	}

	// 3. If user manually stopped BT during Suspend, final release must NOT auto-resume it.
	dbusCalls = nil
	playerStatus = "playing"
	relStopped := mgr.Suspend()
	playerStatus = "stopped"
	relStopped()
	for _, dc := range dbusCalls {
		if dc == "play" {
			t.Fatalf("must not force Play when user stopped player during suspend, saw %v", dbusCalls)
		}
	}

	// 4. Disconnect during Suspend invalidates focus epoch so release never sends Play.
	dbusCalls = nil
	playerStatus = "playing"
	relDisc := mgr.Suspend()
	if err := mgr.Disconnect("14:3C:C3:AB:02:0E"); err != nil {
		t.Fatalf("Disconnect failed: %v", err)
	}
	mgr.SetMockStatus(Status{Powered: true, Connected: false, PlaybackState: "idle"})
	relDisc()
	for _, dc := range dbusCalls {
		if dc == "play" {
			t.Fatalf("must not send Play after Disconnect during suspend, saw %v", dbusCalls)
		}
	}

	// 5. Even when phone accepts AVRCP Pause yet continues "playing" (HONOR 20 observed behavior),
	// BlueALSA org.bluealsa.PCM1 SoftVolume mute bits (0x8080) silence BT per-transport
	// without touching global Master, and restore exact level on release.
	var pcmVol uint16 = 4883 // 0x1313 = 19/127
	mgrPCM := NewManager("", audio, nil, nil)
	defer mgrPCM.Close()
	mgrPCM.SetSharedHardwareAudio(true)
	mgrPCM.dbusRun = func(_ context.Context, args ...string) ([]byte, error) {
		last := args[len(args)-1]
		if args[0] == "--dest=org.bluealsa" && last == "org.freedesktop.DBus.ObjectManager.GetManagedObjects" {
			return []byte(`object path "/org/bluealsa/hci0/dev_14_3C_C3_AB_02_0E/a2dpsnk/source"
         string "org.bluealsa.PCM1"
            string "Device" variant object path "/org/bluez/hci0/dev_14_3C_C3_AB_02_0E"
            string "SoftVolume" variant boolean true
            string "Volume" variant uint16 ` + fmt.Sprintf("%d", pcmVol)), nil
		}
		if args[0] == "--dest=org.bluealsa" && strings.HasPrefix(last, "variant:uint16:") {
			var v uint16
			_, _ = fmt.Sscanf(last, "variant:uint16:%d", &v)
			pcmVol = v
			return nil, nil
		}
		if args[0] == "--dest=org.bluealsa" && last == "string:Volume" {
			return []byte(fmt.Sprintf("   variant       uint16 %d", pcmVol)), nil
		}
		return nil, nil
	}
	mgrPCM.SetMockStatus(Status{
		Powered:         true,
		Connected:       true,
		PCMActive:       true,
		PlaybackState:   "streaming",
		ActiveDeviceMAC: "14:3C:C3:AB:02:0E",
	})
	relPCM := mgrPCM.Suspend()
	if audio.vol != 65 {
		t.Fatalf("PCM1 focus must not change global audio.vol, got %d", audio.vol)
	}
	if pcmVol != (4883 | 0x8080) {
		t.Fatalf("expected BlueALSA PCM1 mute bits set (0x%04x), got 0x%04x", 4883|0x8080, pcmVol)
	}
	relPCM()
	if pcmVol != 4883 {
		t.Fatalf("expected BlueALSA PCM1 volume restored to 4883, got %d", pcmVol)
	}
}

func TestBluetoothManager_DoubleAttenuationFixAndEdgeCases(t *testing.T) {
	// 1. Initial connect with SoftVolume=true and phone at 15% (19/127) when station Master=70%:
	// must align station DOWN to 15% before disabling SoftVolume (zero loudness spike),
	// never push 100%/127 to phone/transport, and afterwards track phone AVRCP changes.
	var (
		softVol          = true
		pcmVol    uint16 = 0x1313 // 19/127 (~15%)
		mtVol     uint16 = 19
		pcmPath          = "/org/bluealsa/hci0/dev_14_3C_C3_AB_02_0E/a2dpsnk/source"
		devPath          = "/org/bluez/hci0/dev_14_3C_C3_AB_02_0E"
		activePC         = true
		playerSt         = "playing"
		dbusCalls []string
		mtSetSeen bool
	)
	audio := &mockBTAudio{vol: 70}
	mgr := NewManager("", audio, nil, nil)
	defer mgr.Close()
	mgr.SetSharedHardwareAudio(true)

	var onVolCalls []int
	mgr.SetOnVolumeChanged(func(v int) { onVolCalls = append(onVolCalls, v) })
	mgr.execRun = func(_ context.Context, args ...string) ([]byte, error) {
		if len(args) > 0 && args[0] == "connect" {
			return []byte("Connection successful"), nil
		}
		if len(args) > 0 && args[0] == "disconnect" {
			return []byte("Successful disconnected"), nil
		}
		return nil, nil
	}
	mgr.dbusRun = func(_ context.Context, args ...string) ([]byte, error) {
		last := args[len(args)-1]
		switch {
		case args[0] == "--dest=org.bluealsa" && last == "org.freedesktop.DBus.ObjectManager.GetManagedObjects":
			if !activePC {
				return []byte("method return\n   array []"), nil
			}
			return []byte(fmt.Sprintf(`object path %q
         string "org.bluealsa.PCM1"
            string "Device" variant object path %q
            string "SoftVolume" variant boolean %t
            string "Volume" variant uint16 %d`, pcmPath, devPath, softVol, pcmVol)), nil
		case args[0] == "--dest=org.bluez" && last == "org.freedesktop.DBus.ObjectManager.GetManagedObjects":
			if !activePC {
				return []byte("method return\n   array []"), nil
			}
			return []byte(fmt.Sprintf(`object path "%s/fd2"
         string "org.bluez.MediaTransport1"
            string "Device" variant object path %q
            string "Volume" variant uint16 %d`, devPath, devPath, mtVol)), nil
		case args[0] == "--dest=org.bluealsa" && len(args) >= 5 && args[4] == "string:SoftVolume":
			if args[2] == "org.freedesktop.DBus.Properties.Set" {
				softVol = strings.HasSuffix(last, "boolean:true")
				dbusCalls = append(dbusCalls, fmt.Sprintf("set_softvol:%t", softVol))
				return nil, nil
			}
			return []byte(fmt.Sprintf("   variant       boolean %t", softVol)), nil
		case args[0] == "--dest=org.bluealsa" && last == "string:Volume":
			return []byte(fmt.Sprintf("   variant       uint16 %d", pcmVol)), nil
		case args[0] == "--dest=org.bluealsa" && strings.HasPrefix(last, "variant:uint16:"):
			var v uint16
			_, _ = fmt.Sscanf(last, "variant:uint16:%d", &v)
			pcmVol = v
			dbusCalls = append(dbusCalls, fmt.Sprintf("set_pcmvol:0x%04x", v))
			return nil, nil
		case args[0] == "--dest=org.bluez" && len(args) >= 3 && strings.Contains(args[2], "MediaTransport1") && strings.HasPrefix(last, "variant:uint16:"):
			mtSetSeen = true
			return nil, nil
		case len(args) >= 2 && args[len(args)-2] == "string:org.bluez.MediaControl1":
			return []byte(fmt.Sprintf("   variant       object path \"%s/player0\"", devPath)), nil
		case len(args) >= 2 && args[len(args)-2] == "string:org.bluez.MediaPlayer1" && last == "string:Status":
			return []byte(fmt.Sprintf("   variant       string %q", playerSt)), nil
		case last == "org.bluez.MediaPlayer1.Pause":
			playerSt = "paused"
			dbusCalls = append(dbusCalls, "pause")
			return nil, nil
		case last == "org.bluez.MediaPlayer1.Play":
			playerSt = "playing"
			dbusCalls = append(dbusCalls, "play")
			return nil, nil
		}
		return nil, nil
	}

	mgr.SetMockStatus(Status{
		Powered: true, Connected: true, PCMActive: true, PlaybackState: "streaming",
		ActiveDeviceMAC: "14:3C:C3:AB:02:0E",
	})
	mgr.reconcileTransportAudio(context.Background(), devPath)
	if softVol {
		t.Fatal("expected BlueALSA SoftVolume disabled to avoid double attenuation")
	}
	if audio.vol != 15 {
		t.Fatalf("expected station aligned down 70 -> 15 on connect before SoftVolume=false, got %d", audio.vol)
	}
	if mtVol != 19 || (pcmVol&0x7f) != 19 || mtSetSeen {
		t.Fatalf("must not write 100%%/max to phone/MediaTransport1: mtVol=%d pcmVol=0x%04x mtSet=%v", mtVol, pcmVol, mtSetSeen)
	}

	// Phone increases AVRCP volume 19 -> 38 (30%): station tracks up to 30% cleanly.
	mtVol = 38
	pcmVol = 0x2626
	mgr.reconcileTransportAudio(context.Background(), devPath)
	if audio.vol != 30 {
		t.Fatalf("expected station synced to phone AVRCP volume 30%%, got %d", audio.vol)
	}
	if len(onVolCalls) == 0 || onVolCalls[len(onVolCalls)-1] != 30 {
		t.Fatalf("expected onVolumeChanged(30), got %v", onVolCalls)
	}

	// Station muted or set lower than incoming BT (station=10%, phone connects at 50%/64):
	// station must stay at 10% (no jump UP!).
	audio.vol = 10
	softVol = true
	mtVol = 64
	pcmVol = 0x4040
	pcmPath = "/org/bluealsa/hci0/dev_14_3C_C3_AB_02_0E/a2dpsnk/source2"
	mgr.reconcileTransportAudio(context.Background(), devPath)
	if softVol {
		t.Fatal("expected SoftVolume=false on second transport")
	}
	if audio.vol != 10 {
		t.Fatalf("connect when station=10%% and phone=50%% must not jump station volume up, got %d", audio.vol)
	}

	// 2. Suspend edge cases with SoftVolume=false:
	// 2a. User drops phone BT volume to 0 during Suspend -> release clears 0x8080 leaving 0, not stale 0x4040!
	playerSt = "playing"
	relZero := mgr.Suspend()
	if (pcmVol & 0x8080) != 0x8080 {
		t.Fatalf("expected PCM1 muted (0x8080) even with SoftVolume=false, got 0x%04x", pcmVol)
	}
	pcmVol = 0x8080
	relZero()
	if pcmVol != 0 {
		t.Fatalf("expected user-zeroed volume preserved as 0 on release, got 0x%04x", pcmVol)
	}

	// 2b. Manual Pause during Suspend: phone switched status="stopped" -> release unmutes PCM1 but NEVER forces Play.
	pcmVol = 0x2626
	playerSt = "playing"
	dbusCalls = nil
	relManualStop := mgr.Suspend()
	playerSt = "stopped"
	relManualStop()
	if pcmVol != 0x2626 {
		t.Fatalf("expected PCM1 unmuted to 0x2626, got 0x%04x", pcmVol)
	}
	for _, dc := range dbusCalls {
		if dc == "play" {
			t.Fatalf("must not send AVRCP Play after manual stop during Suspend: %v", dbusCalls)
		}
	}

	// 2c. Transport disconnect during Suspend -> release skips touching missing/replaced transport.
	dbusCalls = nil
	playerSt = "playing"
	pcmVol = 0x2626
	relGone := mgr.Suspend()
	activePC = false
	relGone()
	if pcmVol != (0x2626 | 0x8080) {
		t.Fatalf("disconnected transport must not be modified on release, got 0x%04x", pcmVol)
	}
	for _, dc := range dbusCalls {
		if dc == "play" {
			t.Fatalf("disconnected transport must not send Play: %v", dbusCalls)
		}
	}
	activePC = true

	// 2d. Connecting ANOTHER BT device (AA -> BB) during Suspend invalidates Device A focus cleanly.
	dbusCalls = nil
	playerSt = "playing"
	pcmVol = 0x2626
	relOther := mgr.Suspend()
	if err := mgr.Connect("AA:BB:CC:DD:EE:FF"); err != nil {
		t.Fatalf("Connect second device: %v", err)
	}
	pcmPath = "/org/bluealsa/hci0/dev_AA_BB_CC_DD_EE_FF/a2dpsnk/source"
	devPath = "/org/bluez/hci0/dev_AA_BB_CC_DD_EE_FF"
	mgr.SetMockStatus(Status{
		Powered: true, Connected: true, PCMActive: true, PlaybackState: "streaming",
		ActiveDeviceMAC: "AA:BB:CC:DD:EE:FF",
	})
	relOther()
	for _, dc := range dbusCalls {
		if dc == "play" || strings.HasPrefix(dc, "set_pcmvol:0x2626") {
			t.Fatalf("focus from Device A must never touch Device B after Connect(B): %v", dbusCalls)
		}
	}

	// 2e. D-Bus errors on Pause and PCM1 Set/Get degrade gracefully without panic or stuck focusDepth.
	mgrErr := NewManager("", audio, nil, nil)
	defer mgrErr.Close()
	mgrErr.SetSharedHardwareAudio(true)
	mgrErr.dbusRun = func(_ context.Context, args ...string) ([]byte, error) {
		return nil, fmt.Errorf("dbus broken pipe")
	}
	mgrErr.SetMockStatus(Status{
		Powered: true, Connected: true, PCMActive: true, PlaybackState: "streaming",
		ActiveDeviceMAC: "14:3C:C3:AB:02:0E",
	})
	relErr := mgrErr.Suspend()
	relErr()
	if mgrErr.focusDepth != 0 {
		t.Fatalf("expected focusDepth=0 after D-Bus error release, got %d", mgrErr.focusDepth)
	}
}
