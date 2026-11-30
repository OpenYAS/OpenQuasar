package native

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/OpenYAS/yass/pkg/hal"

	"openquasar/client/adapters"
	"openquasar/client/pkg/alarms"
	"openquasar/pkg/wire"
)

type stateLink struct {
	states chan *wire.DeviceState
}

func (l stateLink) SendEvent(string, json.RawMessage) error { return nil }
func (l stateLink) Drop(string)                             {}
func (l stateLink) SendState(state *wire.DeviceState, _ bool) error {
	l.states <- state
	return nil
}

func TestNativePublishesLocalStateWithoutInputAdapter(t *testing.T) {
	dev := New(Deps{})
	link := stateLink{states: make(chan *wire.DeviceState, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dev.OnLink(ctx, link)
	defer dev.OnUnlink()
	dev.NotifyStateChanged()
	select {
	case state := <-link.states:
		if state.Extra["mode"] != "native" {
			t.Fatalf("unexpected state: %+v", state)
		}
	case <-time.After(time.Second):
		t.Fatal("local state change never reached the Wire link")
	}
}

func TestNativeCapabilitiesWithQuasarAdapters(t *testing.T) {
	dev := New(Deps{
		Audio: adapters.QuasarAudioAdapter{},
		LED:   adapters.QuasarLEDAdapter{},
	})

	caps := dev.Capabilities()

	if caps[wire.CapAudioPlayback] {
		t.Errorf("CapAudioPlayback should not be declared for QuasarAudioAdapter")
	}
	if caps[wire.CapLED] {
		t.Errorf("CapLED (led.rgb) should not be declared for QuasarLEDAdapter")
	}
	if !caps[wire.CapDeviceState] {
		t.Errorf("CapDeviceState should be true")
	}
}

type mockRouter struct{}

func (mockRouter) HandleCommand(ctx context.Context, command string, params json.RawMessage) (json.RawMessage, bool, error) {
	if command == "plugin.action" {
		b, _ := json.Marshal(map[string]string{"result": "ok"})
		return b, true, nil
	}
	return nil, false, nil
}

func (mockRouter) Commands() []string {
	return []string{"plugin.action"}
}

func TestNativeRouterIntegration(t *testing.T) {
	dev := New(Deps{
		Router: mockRouter{},
	})

	caps := dev.Capabilities()
	if !caps["plugin.action"] {
		t.Fatal("expected plugin.action capability to be advertised")
	}

	res, changed, err := dev.HandleCommand(context.Background(), "plugin.action", nil)
	if err != nil || changed {
		t.Fatalf("HandleCommand failed: %v", err)
	}
	var resMap map[string]string
	_ = json.Unmarshal(res, &resMap)
	if resMap["result"] != "ok" {
		t.Fatalf("unexpected result: %+v", resMap)
	}
}

type mutedAudio struct {
	adapters.NoopAudio
	muted bool
}

func (m mutedAudio) AudioAvailable() bool   { return true }
func (m mutedAudio) Volume() (int, error)   { return 15, nil }
func (m mutedAudio) IsMuted() (bool, error) { return m.muted, nil }

func TestNativeStateReportsSpeakerMuteSeparately(t *testing.T) {
	unmuted := New(Deps{Audio: mutedAudio{muted: false}})
	stUnmuted := unmuted.State()
	if stUnmuted.Muted == nil || *stUnmuted.Muted {
		t.Fatalf("expected Muted=false in DeviceState, got %v", stUnmuted.Muted)
	}

	muted := New(Deps{Audio: mutedAudio{muted: true}})
	stMuted := muted.State()
	if stMuted.Muted == nil || !*stMuted.Muted {
		t.Fatalf("expected Muted=true in DeviceState, got %v", stMuted.Muted)
	}
}

func TestNativeCapabilitiesPropagateHardwareFeaturesSafely(t *testing.T) {
	dev := New(Deps{
		Audio: adapters.NoopAudio{},
		LED:   adapters.NoopLED{},
		Features: []string{
			"audio.capture",
			"input.buttons",
			"display.text",
			"led.rgb", // must stay false when runtime RGBAvailable() is false
		},
	})
	caps := dev.Capabilities()
	for _, wantFalse := range []string{"audio.capture", "audio.aec_reference", "led.rgb", "display.text"} {
		if caps[wantFalse] {
			t.Errorf("expected capability %q to be false when runtime adapter is missing", wantFalse)
		}
	}
	if !caps["input.buttons"] {
		t.Errorf("expected declared generic feature %q to remain true", "input.buttons")
	}

	// audio.mute must treat ErrUnavailable (e.g. closed/unavailable ALSA mixer) as false
	// and never invoke IsMuted() when MuteAvailable() is implemented.
	probedMute := &probeCountingMuteAudio{isMutedErr: adapters.ErrUnavailable}
	noSpawnDev := New(Deps{
		Audio:    probedMute,
		LED:      adapters.NoopLED{},
		Features: []string{"audio.mute"},
	})
	if noSpawnDev.Capabilities()["audio.mute"] {
		t.Errorf("expected audio.mute false when MuteAvailable() is false")
	}
	if probedMute.isMutedCalls != 0 {
		t.Errorf("Capabilities() called IsMuted() %d times despite MuteAvailable() fast path", probedMute.isMutedCalls)
	}
	_ = noSpawnDev.State()
	if probedMute.isMutedCalls != 1 {
		t.Errorf("State() expected 1 IsMuted() call (PlaybackAvailable fast check), got %d", probedMute.isMutedCalls)
	}

	unavailMute := &errMuteAudio{err: adapters.ErrUnavailable}
	unavailDev := New(Deps{
		Audio:    unavailMute,
		LED:      adapters.NoopLED{},
		Features: []string{"audio.mute"},
	})
	if unavailDev.Capabilities()["audio.mute"] {
		t.Errorf("expected audio.mute false on ErrUnavailable")
	}
	if caps[wire.CapLED] {
		t.Errorf("expected CapLED (%q) to stay false when NoopLED does not support RGB at runtime", wire.CapLED)
	}

	// With explicit Stream & Display adapters attached, runtime unavailability must gate declared HAL features.
	gated := New(Deps{
		Audio:   adapters.NoopAudio{},
		Stream:  adapters.NoopAudioStream{},
		LED:     adapters.NoopLED{},
		Display: unavailableDisplay{},
		Features: []string{
			"audio.capture",
			"audio.aec_reference",
			"audio.mute",
			"led.ring",
			"led.patterns",
			"display.text",
			"system.stats",
		},
	})
	gcaps := gated.Capabilities()
	for _, wantFalse := range []string{"audio.capture", "audio.aec_reference", "audio.mute", "led.ring", "led.patterns", "display.text"} {
		if gcaps[wantFalse] {
			t.Errorf("expected gated capability %q to be false when runtime backend is unavailable", wantFalse)
		}
	}
	if !gcaps["system.stats"] {
		t.Errorf("expected system.stats to remain true")
	}
}

type unavailableDisplay struct{}

func (unavailableDisplay) IsAvailable() bool { return false }

type probeCountingMuteAudio struct {
	adapters.NoopAudio
	muteAvail    bool
	isMutedErr   error
	isMutedCalls int
}

func (a *probeCountingMuteAudio) AudioAvailable() bool { return true }
func (a *probeCountingMuteAudio) MuteAvailable() bool  { return a.muteAvail }
func (a *probeCountingMuteAudio) IsMuted() (bool, error) {
	a.isMutedCalls++
	return false, a.isMutedErr
}

type errMuteAudio struct {
	adapters.NoopAudio
	err error
}

type micMutedMockLED struct {
	fullLEDMock
	micMuted bool
}

func (m *micMutedMockLED) MicMuted() bool { return m.micMuted }

type micMuteStateMockLED struct {
	fullLEDMock
	muted bool
	known bool
}

func (m *micMuteStateMockLED) MicMuteState() (bool, bool) { return m.muted, m.known }

type mutableAudioMock struct {
	adapters.NoopAudio
	muted bool
}

func (a *mutableAudioMock) AudioAvailable() bool { return true }
func (a *mutableAudioMock) MuteAvailable() bool  { return true }
func (a *mutableAudioMock) IsMuted() (bool, error) {
	return a.muted, nil
}
func (a *mutableAudioMock) SetMuted(m bool) error {
	a.muted = m
	return nil
}

func (a *errMuteAudio) AudioAvailable() bool   { return true }
func (a *errMuteAudio) IsMuted() (bool, error) { return false, a.err }

type fullLEDMock struct {
	hal.MockLedController
	rgbAvail bool
}

func (f *fullLEDMock) LEDAvailable() bool { return f.rgbAvail }
func (f *fullLEDMock) RGBAvailable() bool { return f.rgbAvail }

type spyNativeDisplay struct {
	available bool
	text      string
	cleared   bool
}

func (d *spyNativeDisplay) IsAvailable() bool { return d.available }
func (d *spyNativeDisplay) SetText(s string) error {
	if !d.available {
		return hal.ErrUnsupported
	}
	d.text = s
	d.cleared = false
	return nil
}
func (d *spyNativeDisplay) Clear() error {
	if !d.available {
		return hal.ErrUnsupported
	}
	d.text = ""
	d.cleared = true
	return nil
}

func TestNativeLEDAndDisplayCommands(t *testing.T) {
	ledMock := &fullLEDMock{rgbAvail: true}
	disp := &spyNativeDisplay{available: true}
	dev := New(Deps{
		LED:     ledMock,
		Display: disp,
	})

	caps := dev.Capabilities()
	if !caps[wire.CapLED] || !caps[wire.CapDisplayText] {
		t.Fatalf("expected led.rgb and display.text true, got %+v", caps)
	}

	if _, _, err := dev.HandleCommand(context.Background(), wire.CmdLEDSetRGB, json.RawMessage(`{"r":300,"g":1,"b":2}`)); err == nil || err.Code != wire.ErrInvalidPayload {
		t.Fatalf("expected ErrInvalidPayload for out-of-range rgb, got %+v", err)
	}
	if _, _, err := dev.HandleCommand(context.Background(), wire.CmdLEDSetRGB, json.RawMessage(`{"r":10,"g":20,"b":30}`)); err != nil {
		t.Fatalf("led.setRGB failed: %v", err)
	}
	r, g, b := ledMock.GetRGB()
	if r != 10 || g != 20 || b != 30 {
		t.Fatalf("unexpected LED RGB = (%d,%d,%d)", r, g, b)
	}

	if _, _, err := dev.HandleCommand(context.Background(), wire.CmdLEDSetState, json.RawMessage(`{"state":"listening"}`)); err != nil {
		t.Fatalf("led.setState failed: %v", err)
	}
	if got := ledMock.GetState(); got != "listening" {
		t.Fatalf("LED state = %q, want listening", got)
	}

	if _, _, err := dev.HandleCommand(context.Background(), wire.CmdDisplaySetText, json.RawMessage(`{}`)); err == nil || err.Code != wire.ErrInvalidPayload {
		t.Fatalf("expected ErrInvalidPayload when text missing, got %+v", err)
	}
	if _, changed, err := dev.HandleCommand(context.Background(), wire.CmdDisplaySetText, json.RawMessage(`{"text":"12:45"}`)); err != nil || !changed {
		t.Fatalf("display.setText failed: err=%v changed=%v", err, changed)
	}
	if disp.text != "12:45" {
		t.Fatalf("display text = %q, want 12:45", disp.text)
	}
	if _, _, err := dev.HandleCommand(context.Background(), wire.CmdDisplayClear, json.RawMessage(`{"mode":"bogus"}`)); err == nil || err.Code != wire.ErrInvalidPayload {
		t.Fatalf("expected ErrInvalidPayload for bad clear mode, got %+v", err)
	}
	if _, changed, err := dev.HandleCommand(context.Background(), wire.CmdDisplayClear, nil); err != nil || !changed {
		t.Fatalf("display.clear failed: err=%v changed=%v", err, changed)
	}
	if !disp.cleared || disp.text != "" {
		t.Fatalf("expected display cleared, got text=%q cleared=%v", disp.text, disp.cleared)
	}

	// Mic mute priority blocks Wire LED commands with ErrBusy instead of false OK.
	mutedLED := &micMutedMockLED{fullLEDMock: fullLEDMock{rgbAvail: true}, micMuted: true}
	mutedDev := New(Deps{LED: mutedLED})
	if st := mutedDev.State(); st.Extra["mic_muted"] != "true" {
		t.Fatalf("expected Extra.mic_muted=true, got %+v", st.Extra)
	}
	if _, _, err := mutedDev.HandleCommand(context.Background(), wire.CmdLEDSetRGB, json.RawMessage(`{"r":1,"g":2,"b":3}`)); err == nil || err.Code != wire.ErrBusy {
		t.Fatalf("expected ErrBusy during mic mute for led.setRGB, got %+v", err)
	}
	if _, _, err := mutedDev.HandleCommand(context.Background(), wire.CmdLEDSetState, json.RawMessage(`{"state":"listening"}`)); err == nil || err.Code != wire.ErrBusy {
		t.Fatalf("expected ErrBusy during mic mute for led.setState, got %+v", err)
	}

	// Unknown mic mute state (MicMuteState returning known=false) must NOT fake mic_muted="false".
	unknownMuteLED := &micMuteStateMockLED{fullLEDMock: fullLEDMock{rgbAvail: true}, muted: false, known: false}
	unknownDev := New(Deps{LED: unknownMuteLED})
	if v, ok := unknownDev.State().Extra["mic_muted"]; ok {
		t.Fatalf("expected no Extra.mic_muted when hardware state unknown, got %q", v)
	}
	unknownMuteLED.muted, unknownMuteLED.known = true, true
	if v := unknownDev.State().Extra["mic_muted"]; v != "true" {
		t.Fatalf("expected Extra.mic_muted=true once known=true, got %q", v)
	}
	unknownMuteLED.muted, unknownMuteLED.known = false, true
	if v := unknownDev.State().Extra["mic_muted"]; v != "false" {
		t.Fatalf("expected Extra.mic_muted=false once confirmed unmuted, got %q", v)
	}

	// audio.setMute validates payload, mutates audio mute, and propagates Muted in State().
	muteAudio := &mutableAudioMock{}
	muteDev := New(Deps{Audio: muteAudio})
	if !muteDev.Capabilities()[wire.CapAudioMute] {
		t.Fatalf("expected audio.mute capability true on mutableAudioMock")
	}
	if _, _, err := muteDev.HandleCommand(context.Background(), wire.CmdAudioSetMute, json.RawMessage(`{}`)); err == nil || err.Code != wire.ErrInvalidPayload {
		t.Fatalf("expected ErrInvalidPayload for missing muted field, got %+v", err)
	}
	res, changed, err := muteDev.HandleCommand(context.Background(), wire.CmdAudioSetMute, json.RawMessage(`{"muted":true}`))
	if err != nil || !changed || !strings.Contains(string(res), `"muted":true`) {
		t.Fatalf("audio.setMute(true) failed: res=%s changed=%v err=%v", res, changed, err)
	}
	if st := muteDev.State(); st.Muted == nil || !*st.Muted {
		t.Fatalf("expected DeviceState.Muted=true after audio.setMute(true), got %v", st.Muted)
	}

	// Unsupported runtime LED/Display must return ErrCommandUnsupported.
	unavail := New(Deps{
		LED:     &fullLEDMock{rgbAvail: false},
		Display: unavailableDisplay{},
	})
	if uc := unavail.Capabilities(); uc[wire.CapLED] || uc[wire.CapDisplayText] {
		t.Fatalf("expected unavailable led.rgb/display.text false, got %+v", uc)
	}
	for _, tc := range []struct {
		cmd  string
		body string
	}{
		{wire.CmdLEDSetRGB, `{"r":1,"g":2,"b":3}`},
		{wire.CmdLEDSetState, `{"state":"idle"}`},
		{wire.CmdDisplaySetText, `{"text":"12:00"}`},
		{wire.CmdDisplayClear, `{}`},
		{wire.CmdTimersList, `{}`},
	} {
		if _, _, err := unavail.HandleCommand(context.Background(), tc.cmd, json.RawMessage(tc.body)); err == nil || !errors.Is(errors.New(err.Code), errors.New(wire.ErrCommandUnsupported)) && err.Code != wire.ErrCommandUnsupported {
			t.Fatalf("%s expected ErrCommandUnsupported, got %+v", tc.cmd, err)
		}
	}
}

func TestNativeTimersAndAlarmsCommands(t *testing.T) {
	tm := alarms.NewTimerManager(nil, nil, nil, nil)
	defer tm.Close()

	dev := New(Deps{Timers: tm})
	if !dev.Capabilities()[wire.CapTimers] {
		t.Fatalf("expected %s capability true when Timers attached", wire.CapTimers)
	}

	if _, _, err := dev.HandleCommand(context.Background(), wire.CmdTimerSet, json.RawMessage(`{"duration_sec":0}`)); err == nil || err.Code != wire.ErrInvalidPayload {
		t.Fatalf("expected ErrInvalidPayload for duration_sec=0, got %+v", err)
	}

	res, changed, err := dev.HandleCommand(context.Background(), wire.CmdTimerSet, json.RawMessage(`{"duration_sec":120,"label":"Паста"}`))
	if err != nil || !changed || !strings.Contains(string(res), `"id":"timer_`) {
		t.Fatalf("timers.set failed: res=%s changed=%v err=%v", res, changed, err)
	}

	var timerCreated struct {
		ID string `json:"id"`
	}
	if uerr := json.Unmarshal(res, &timerCreated); uerr != nil || timerCreated.ID == "" {
		t.Fatalf("failed to decode created timer id: %v (%s)", uerr, res)
	}

	res, changed, err = dev.HandleCommand(context.Background(), wire.CmdAlarmSet, json.RawMessage(`{"hours":7,"minutes":45,"days_of_week":[1,2],"label":"Подъём"}`))
	if err != nil || !changed || !strings.Contains(string(res), `"id":"alarm_`) {
		t.Fatalf("alarms.set failed: res=%s changed=%v err=%v", res, changed, err)
	}

	if st := dev.State(); st.Extra["timers_active"] != "2" || st.Extra["alarm_ringing"] != "false" {
		t.Fatalf("unexpected Extra timers state: %+v", st.Extra)
	}

	listRes, changed, err := dev.HandleCommand(context.Background(), wire.CmdTimersList, nil)
	if err != nil || changed || !strings.Contains(string(listRes), `"Паста"`) || !strings.Contains(string(listRes), `"Подъём"`) {
		t.Fatalf("timers.list failed: res=%s changed=%v err=%v", listRes, changed, err)
	}

	if _, changed, err := dev.HandleCommand(context.Background(), wire.CmdTimerControl, json.RawMessage(`{"action":"pause","id":"`+timerCreated.ID+`"}`)); err != nil || !changed {
		t.Fatalf("timers.control pause failed: changed=%v err=%v", changed, err)
	}
	if _, changed, err := dev.HandleCommand(context.Background(), wire.CmdTimerControl, json.RawMessage(`{"action":"resume","id":"`+timerCreated.ID+`"}`)); err != nil || !changed {
		t.Fatalf("timers.control resume failed: changed=%v err=%v", changed, err)
	}
	if _, changed, err := dev.HandleCommand(context.Background(), wire.CmdTimerControl, json.RawMessage(`{"action":"cancel_all"}`)); err != nil || !changed {
		t.Fatalf("timers.control cancel_all failed: changed=%v err=%v", changed, err)
	}
	if st := dev.State(); st.Extra["timers_active"] != "0" {
		t.Fatalf("expected timers_active=0 after cancel_all, got %+v", st.Extra)
	}
}

func TestNativeTimersPersistenceErrorAndMissedAlerts(t *testing.T) {
	dir := t.TempDir()
	p := dir + "/alarms.json"
	past := time.Now().Add(-2 * time.Minute)
	if err := os.WriteFile(p, []byte(`{"timers":[{"id":"timer_1","duration_sec":10,"deadline":"`+past.Format(time.RFC3339)+`","label":"Tea"}],"alarms":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	tm := alarms.NewTimerManager(nil, nil, nil, nil)
	defer tm.Close()
	if err := tm.SetPersistPath(p); err != nil {
		t.Fatal(err)
	}
	dev := New(Deps{Timers: tm})

	if st := dev.State(); st.Extra["missed_alerts"] != "1" {
		t.Fatalf("expected missed_alerts=1 in Extra state, got %+v", st.Extra)
	}
	listRes, _, err := dev.HandleCommand(context.Background(), wire.CmdTimersList, nil)
	if err != nil || !strings.Contains(string(listRes), `"missed_alerts"`) {
		t.Fatalf("expected missed_alerts in timers.list, got %s err=%v", listRes, err)
	}
	if _, _, err := dev.HandleCommand(context.Background(), wire.CmdTimerControl, json.RawMessage(`{"action":"dismiss_missed"}`)); err != nil {
		t.Fatalf("dismiss_missed error: %v", err)
	}
	if st := dev.State(); st.Extra["missed_alerts"] != "" {
		t.Fatalf("expected missed_alerts cleared after dismiss, got %+v", st.Extra)
	}

	tmFail := alarms.NewTimerManager(nil, nil, nil, nil)
	defer tmFail.Close()
	_ = tmFail.SetPersistPath(dir + "/missing_sub/dir/alarms.json")
	devFail := New(Deps{Timers: tmFail})
	if _, _, cmdErr := devFail.HandleCommand(context.Background(), wire.CmdTimerSet, json.RawMessage(`{"duration_sec":30}`)); cmdErr == nil || cmdErr.Code != wire.ErrPersistence {
		t.Fatalf("expected ErrPersistence, got %+v", cmdErr)
	}
	if st := devFail.State(); st.Extra["timers_persist_error"] == "" {
		t.Fatalf("expected timers_persist_error in Extra state, got %+v", st.Extra)
	}
}

type badReadbackAudio struct {
	adapters.NoopAudio
	setErr error
	muted  bool
	isErr  error
}

func (a *badReadbackAudio) AudioAvailable() bool   { return true }
func (a *badReadbackAudio) MuteAvailable() bool    { return true }
func (a *badReadbackAudio) SetMuted(m bool) error  { return a.setErr }
func (a *badReadbackAudio) IsMuted() (bool, error) { return a.muted, a.isErr }

func TestNativeCmdAudioSetMute_RejectsMismatchAndReadbackError(t *testing.T) {
	// 1. SetMuted succeeds but IsMuted disagrees (remains false) -> error.
	bad := &badReadbackAudio{muted: false}
	dev := New(Deps{Audio: bad})
	if _, changed, err := dev.HandleCommand(context.Background(), wire.CmdAudioSetMute, json.RawMessage(`{"muted":true}`)); err == nil || changed {
		t.Fatalf("expected mismatch failure on audio.setMute, got changed=%v err=%v", changed, err)
	}

	// 2. SetMuted succeeds but IsMuted errors -> error (never fabricate requested state).
	bad.isErr = errors.New("readback failed")
	if _, changed, err := dev.HandleCommand(context.Background(), wire.CmdAudioSetMute, json.RawMessage(`{"muted":true}`)); err == nil || changed {
		t.Fatalf("expected readback failure on audio.setMute, got changed=%v err=%v", changed, err)
	}

	// 3. SetMuted fails directly -> error.
	bad.isErr = nil
	bad.setErr = adapters.ErrMuteUnverified
	if _, changed, err := dev.HandleCommand(context.Background(), wire.CmdAudioSetMute, json.RawMessage(`{"muted":true}`)); err == nil || changed {
		t.Fatalf("expected setErr failure on audio.setMute, got changed=%v err=%v", changed, err)
	}

	// 4. Verified software fallback exposes honest mode without claiming hardware mute.
	sw := &swMuteMockAudio{muted: true}
	devSW := New(Deps{Audio: sw})
	stSW := devSW.State()
	if stSW.Extra["mute_mode"] != string(hal.MuteModeSoftwareVolume) || stSW.Extra["mute_software"] != "true" {
		t.Fatalf("expected mute_mode=software_volume & mute_software=true in State, got %+v", stSW.Extra)
	}
	resSW, changedSW, errSW := devSW.HandleCommand(context.Background(), wire.CmdAudioSetMute, json.RawMessage(`{"muted":false}`))
	if errSW != nil || !changedSW || !strings.Contains(string(resSW), `"hardware":false`) || !strings.Contains(string(resSW), `"mode":"software_volume"`) {
		t.Fatalf("unexpected audio.setMute software fallback response: res=%s changed=%v err=%v", resSW, changedSW, errSW)
	}
}

type swMuteMockAudio struct {
	adapters.NoopAudio
	muted bool
}

func (a *swMuteMockAudio) AudioAvailable() bool   { return true }
func (a *swMuteMockAudio) MuteAvailable() bool    { return true }
func (a *swMuteMockAudio) IsMuted() (bool, error) { return a.muted, nil }
func (a *swMuteMockAudio) SetMuted(m bool) error  { a.muted = m; return nil }
func (a *swMuteMockAudio) MuteStatus() hal.MuteState {
	return hal.MuteState{Muted: a.muted, Known: true, Hardware: false, Software: a.muted, Mode: hal.MuteModeSoftwareVolume}
}

type fakeBatterySnapshot struct{}

func (fakeBatterySnapshot) Snapshot() (map[string]string, error) {
	return map[string]string{
		"uptime_sec":             "120",
		"battery_percent":        "68",
		"battery_status":         "Charging",
		"battery_health_percent": "97",
		"battery_cycles":         "8",
		"battery_is_pd":          "true",
		"battery_pd_protocol":    "PD2.0",
	}, nil
}

func TestNativeState_PropagatesBatteryStats(t *testing.T) {
	dev := New(Deps{Sys: fakeBatterySnapshot{}})
	st := dev.State()
	if st.Battery == nil || st.Battery.CapacityPercent == nil || *st.Battery.CapacityPercent != 68 ||
		st.Battery.Status != "Charging" || st.Battery.HealthPercent == nil || *st.Battery.HealthPercent != 97 ||
		st.Battery.CycleCount == nil || *st.Battery.CycleCount != 8 ||
		st.Battery.IsPD == nil || !*st.Battery.IsPD || st.Battery.PDProtocol != "PD2.0" {
		t.Fatalf("expected full Battery telemetry, got %+v", st.Battery)
	}
	if st.Extra["battery_percent"] != "68" || st.Extra["battery_status"] != "Charging" ||
		st.Extra["battery_health_percent"] != "97" || st.Extra["battery_pd_protocol"] != "PD2.0" {
		t.Fatalf("expected extra battery keys, got %+v", st.Extra)
	}
}
