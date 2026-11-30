package hardware

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/hal"

	"openquasar/client/adapters"
)

func openMock(t *testing.T) *Device {
	t.Helper()
	dev, err := OpenMock(Options{})
	if err != nil {
		t.Fatalf("OpenMock: %v", err)
	}
	t.Cleanup(func() { _ = dev.Close() })
	return dev
}

func TestMicMuteIndicatorTakesPriorityOverPlaybackColors(t *testing.T) {
	raw := &hal.MockLedController{}
	indicator := WithFilePatterns(raw).(*FilePatternsLED)
	if err := indicator.SetMicMuteIndicator(true); err != nil {
		t.Fatal(err)
	}
	if err := NewLEDAdapter(indicator).SetRGB(0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := indicator.SetState("volume"); err != nil {
		t.Fatal(err)
	}
	if err := indicator.Stop(); err != nil {
		t.Fatal(err)
	}
	if got := raw.GetState(); got != "muted" {
		t.Fatalf("indicator during mute = %q, want muted", got)
	}
	if err := indicator.SetMicMuteIndicator(false); err != nil {
		t.Fatal(err)
	}
	if got := raw.GetState(); got != "off" {
		t.Fatalf("indicator after unmute = %q, want off", got)
	}
	if err := indicator.SetState("volume"); err != nil {
		t.Fatal(err)
	}
	if got := raw.GetState(); got != "volume" {
		t.Fatalf("indicator after new update = %q, want volume", got)
	}
}

func TestMicMuteIndicatorPriorityAndRestoreAcrossConsumers(t *testing.T) {
	raw := &hal.MockLedController{}
	shared := WithFilePatterns(raw)
	if again := WithFilePatterns(shared); again != shared {
		t.Fatal("WithFilePatterns must return existing *FilePatternsLED without double-wrapping")
	}
	indicator := shared.(*FilePatternsLED)
	adapter := NewLEDAdapter(shared)

	// Start BT pairing RGB, then mute mic: LED must immediately switch to muted.
	if err := adapter.SetRGB(0, 0, 255); err != nil {
		t.Fatal(err)
	}
	if err := indicator.SetMicMuteIndicator(true); err != nil {
		t.Fatal(err)
	}
	if got := raw.GetState(); got != "muted" {
		t.Fatalf("expected raw LED muted after mute toggle, got %q", got)
	}

	// Simulate alarm chime visual updates while muted: raw LED must remain muted!
	if err := shared.SetState("listening"); err != nil {
		t.Fatal(err)
	}
	if got := raw.GetState(); got != "muted" {
		t.Fatalf("alarm SetState must not overwrite mic mute indicator, got %q", got)
	}

	// Unmute while alarm visual is active: restores "listening".
	if err := indicator.SetMicMuteIndicator(false); err != nil {
		t.Fatal(err)
	}
	if got := raw.GetState(); got != "listening" {
		t.Fatalf("expected unmute to restore pending state listening, got %q", got)
	}

	// Mute again, end alarm with off, set BT RGB while still muted, then unmute -> restores RGB.
	if err := indicator.SetMicMuteIndicator(true); err != nil {
		t.Fatal(err)
	}
	if err := shared.SetState("off"); err != nil {
		t.Fatal(err)
	}
	if err := adapter.SetRGB(0, 0, 255); err != nil {
		t.Fatal(err)
	}
	if got := raw.GetState(); got != "muted" {
		t.Fatalf("BT RGB during mute must not overwrite muted indicator, got %q", got)
	}
	if err := indicator.SetMicMuteIndicator(false); err != nil {
		t.Fatal(err)
	}
	r, g, b := raw.GetRGB()
	if r != 0 || g != 0 || b != 255 {
		t.Fatalf("expected unmute to restore pending RGB (0,0,255), got (%d,%d,%d)", r, g, b)
	}
}

// Smoke-тест границы с YASS: mock-устройство открывается, HAL и хаб ввода
// работоспособны, модель сообщается YASS-ом.
func TestOpenMock(t *testing.T) {
	dev := openMock(t)
	if dev.HAL() == nil {
		t.Fatal("HAL is nil")
	}
	if dev.InputHub() == nil {
		t.Fatal("InputHub is nil")
	}
	if dev.Model() != "mock-station" {
		t.Fatalf("unexpected model: %s", dev.Model())
	}
	if !dev.Has(capability.FeatureLEDRGB) {
		t.Fatal("mock device must report led.rgb")
	}
}

func TestResolveModel(t *testing.T) {
	cases := map[string]string{
		"":             "",
		"station-lite": "station-lite",
		"yandexmicro":  "station-lite",
		"generic":      "generic",
		"mock":         "generic",
	}
	for in, want := range cases {
		if got := resolveModel(in); got != want {
			t.Errorf("resolveModel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAudioAdapterMixer(t *testing.T) {
	dev := openMock(t)
	a := NewAudioAdapter(dev.HAL().Audio())
	if !a.AudioAvailable() {
		t.Fatal("mixer must be available on mock HAL")
	}
	if a.PlaybackAvailable() {
		t.Fatal("transport must be unavailable without PlaybackControl")
	}
	if err := a.Play(); !errors.Is(err, adapters.ErrUnsupported) {
		t.Fatalf("Play without control: %v", err)
	}
	if err := a.SetVolume(42); err != nil {
		t.Fatalf("SetVolume: %v", err)
	}
	vol, err := a.Volume()
	if err != nil || vol != 42 {
		t.Fatalf("Volume = %d, %v", vol, err)
	}
	if muted, err := a.IsMuted(); err != nil || muted {
		t.Fatalf("initial IsMuted = (%v, %v), want (false, nil)", muted, err)
	}
	if err := a.SetMuted(true); err != nil {
		t.Fatalf("SetMuted(true): %v", err)
	}
	if muted, err := a.IsMuted(); err != nil || !muted {
		t.Fatalf("IsMuted after mute = (%v, %v), want (true, nil)", muted, err)
	}
	if dev.HAL().Input().IsMicMuted() {
		t.Fatal("speaker SetMuted must not affect HAL microphone mute state")
	}
}

func TestAudioAdapterTransport(t *testing.T) {
	dev := openMock(t)
	ctrl := &fakePlayback{}
	a := NewAudioAdapter(dev.HAL().Audio(), ctrl)
	if !a.PlaybackAvailable() {
		t.Fatal("transport must be available with PlaybackControl")
	}
	if err := a.Play(); err != nil {
		t.Fatalf("Play: %v", err)
	}
	if err := a.Next(); !errors.Is(err, adapters.ErrUnsupported) {
		t.Fatalf("Next without TrackControl: %v", err)
	}
	playing, err := a.Playing()
	if err != nil || !playing {
		t.Fatalf("Playing = %v, %v", playing, err)
	}
}

type fakePlayback struct{}

func (fakePlayback) Play() error            { return nil }
func (fakePlayback) Pause() error           { return nil }
func (fakePlayback) Stop() error            { return nil }
func (fakePlayback) Playing() (bool, error) { return true, nil }

type fakeTrack struct{ fakePlayback }

func (fakeTrack) Next() error { return nil }
func (fakeTrack) Prev() error { return nil }

func TestAudioAdapterTrackControl(t *testing.T) {
	dev := openMock(t)
	a := NewAudioAdapter(dev.HAL().Audio(), fakeTrack{})
	if err := a.Next(); err != nil {
		t.Fatalf("Next with TrackControl: %v", err)
	}
}

func TestStreamAdapter(t *testing.T) {
	dev := openMock(t)
	s := NewStreamAdapter(dev.HAL().Audio())
	if !s.CaptureAvailable() || !s.PlaybackAvailable() {
		t.Fatal("mock audio must support capture and playback")
	}
	r, err := s.StartCapture(context.Background(), 16000, 1)
	if err != nil {
		t.Fatalf("StartCapture: %v", err)
	}
	_ = r.(io.ReadCloser).Close()
	if err := s.PlayAudioStream(context.Background(), []byte{0, 0}, "audio/x-pcm;rate=48000;channels=1"); err != nil {
		t.Fatalf("PlayAudioStream: %v", err)
	}
	if err := s.PlayEarcon(context.Background(), "cancel"); err != nil {
		t.Fatalf("PlayEarcon: %v", err)
	}
	if err := s.PlayEarcon(context.Background(), "anything-else"); err != nil {
		t.Fatalf("PlayEarcon default: %v", err)
	}
	if err := s.StopPlayback(); err != nil {
		t.Fatalf("StopPlayback: %v", err)
	}
}

func TestStreamAdapter_StreamingAndUpsampling(t *testing.T) {
	dev := openMock(t)
	mockAudio, ok := dev.HAL().Audio().(*hal.MockAudioController)
	if !ok {
		t.Fatalf("expected *hal.MockAudioController, got %T", dev.HAL().Audio())
	}
	s := NewStreamAdapter(mockAudio)

	// 1. PlayReaderStream streaming via StreamAudioController
	streamBytes := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	err := s.PlayReaderStream(context.Background(), bytes.NewReader(streamBytes), "audio/x-pcm;rate=48000;channels=2")
	if err != nil {
		t.Fatalf("PlayReaderStream error: %v", err)
	}
	if !bytes.Equal(mockAudio.LastPlayed(), streamBytes) {
		t.Fatalf("expected %v, got %v", streamBytes, mockAudio.LastPlayed())
	}

	// 2. 16kHz mono raw PCM upsampled to 48kHz stereo
	raw16kMono := []byte{0x00, 0x10, 0x00, 0x20} // 2 samples = 4 bytes
	err = s.PlayAudioStream(context.Background(), raw16kMono, "audio/x-pcm;rate=16000;channels=1")
	if err != nil {
		t.Fatalf("PlayAudioStream 16k upsample: %v", err)
	}
	// 2 input samples * 3x = 6 samples * 4 bytes/stereo frame = 24 bytes
	if len(mockAudio.LastPlayed()) != 24 {
		t.Fatalf("expected 24 bytes upscaled to 48kHz stereo, got %d bytes", len(mockAudio.LastPlayed()))
	}
}

func TestStreamAdapter_PlaybackCancellation(t *testing.T) {
	dev := openMock(t)
	s := NewStreamAdapter(dev.HAL().Audio())

	// Pre-cancelled context must return context.Canceled immediately
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := s.PlayAudioStream(ctx, []byte{1, 2, 3, 4}, "audio/x-pcm;rate=48000;channels=2")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled for PlayAudioStream, got %v", err)
	}

	err = s.PlayReaderStream(ctx, bytes.NewReader([]byte{1, 2, 3, 4}), "audio/x-pcm;rate=48000;channels=2")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled for PlayReaderStream, got %v", err)
	}
}

type nonStreamingAudioController struct {
	hal.AudioController
}

func TestStreamAdapter_PlayReader_UnsupportedBackend(t *testing.T) {
	dev := openMock(t)
	// Wrap mock in a struct that intentionally hides hal.StreamAudioController
	nonStreaming := &nonStreamingAudioController{AudioController: dev.HAL().Audio()}
	s := NewStreamAdapter(nonStreaming)

	err := s.PlayReaderStream(context.Background(), bytes.NewReader([]byte{1, 2, 3}), "audio/x-pcm;rate=48000;channels=2")
	if !errors.Is(err, adapters.ErrUnsupported) {
		t.Fatalf("expected adapters.ErrUnsupported when backend lacks StreamAudioController, got: %v", err)
	}
}

type failingReader struct {
	err error
}

func (f *failingReader) Read(p []byte) (int, error) {
	return 0, f.err
}

func TestStreamAdapter_PlayReader_ReaderError(t *testing.T) {
	dev := openMock(t)
	s := NewStreamAdapter(dev.HAL().Audio())

	sentinel := errors.New("network disconnect during streaming")
	err := s.PlayReaderStream(context.Background(), &failingReader{err: sentinel}, "audio/x-pcm;rate=48000;channels=2")
	if err == nil || !errors.Is(err, sentinel) {
		t.Fatalf("expected reader error to be propagated, got: %v", err)
	}
}

func TestStreamAdapter_PlayReader_BackendError(t *testing.T) {
	dev := openMock(t)
	mockAudio, ok := dev.HAL().Audio().(*hal.MockAudioController)
	if !ok {
		t.Fatalf("expected *hal.MockAudioController, got %T", dev.HAL().Audio())
	}
	s := NewStreamAdapter(mockAudio)

	backendErr := errors.New("alsa driver failed")
	mockAudio.SetPlayStreamError(backendErr)
	defer mockAudio.SetPlayStreamError(nil)

	err := s.PlayReaderStream(context.Background(), bytes.NewReader([]byte{1, 2}), "audio/x-pcm;rate=48000;channels=2")
	if err == nil || !errors.Is(err, backendErr) {
		t.Fatalf("expected backend error to be propagated, got: %v", err)
	}
}

func TestLEDAdapter(t *testing.T) {
	dev := openMock(t)
	a := NewLEDAdapter(dev.HAL().LED())
	if !a.LEDAvailable() {
		t.Fatal("LED must be available on mock HAL")
	}
	if err := a.SetRGB(100, 50, 255); err != nil {
		t.Fatalf("SetRGB: %v", err)
	}
}

// (8) Mock-режим: аппаратный mic gain через YASS optional capability.
func TestStreamAdapter_MicGainWithMockCapability(t *testing.T) {
	dev := openMock(t)
	s := NewStreamAdapter(dev.HAL().Audio())

	if err := s.SetMicGain(context.Background(), 24); err != nil {
		t.Fatalf("SetMicGain: %v", err)
	}
	got, err := s.GetMicGain(context.Background())
	if err != nil {
		t.Fatalf("GetMicGain: %v", err)
	}
	if got != 24 {
		t.Fatalf("gain = %d, want 24", got)
	}

	// Диапазон провайдера доступен из адаптера (Station Lite: 0..48).
	mg, ok := dev.HAL().Audio().(hal.MicrophoneGainController)
	if !ok {
		t.Fatal("mock HAL must implement MicrophoneGainController")
	}
	lo, hi := mg.MicrophoneGainRange()
	if lo != 0 || hi != 48 {
		t.Fatalf("range = [%d..%d], want [0..48]", lo, hi)
	}
}

// (6+7) Модель без mic gain capability: ErrUnsupported, приложение работает.
type audioWithoutGainCapability struct {
	hal.AudioController
}

func TestStreamAdapter_MicGainUnsupported(t *testing.T) {
	dev := openMock(t)
	s := NewStreamAdapter(&audioWithoutGainCapability{AudioController: dev.HAL().Audio()})

	if err := s.SetMicGain(context.Background(), 24); !errors.Is(err, adapters.ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported, got %v", err)
	}
	if _, err := s.GetMicGain(context.Background()); !errors.Is(err, adapters.ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported, got %v", err)
	}
	// Захват PCM не блокируется отсутствием capability.
	r, err := s.StartCapture(context.Background(), 16000, 1)
	if err != nil {
		t.Fatalf("capture must work without mic gain capability: %v", err)
	}
	_ = r.Close()
}

// WithFilePatterns должен прозрачно передавать фирменный паттерн драйверу,
// когда .led-файл в каталогах прошивки отсутствует.
func TestFilePatternsFallback(t *testing.T) {
	dev := openMock(t)
	led := WithFilePatterns(dev.HAL().LED())
	if err := led.PlayPattern("nonexistent-firmware-pattern"); err != nil {
		t.Fatalf("PlayPattern fallback: %v", err)
	}
	if err := led.PlayPatternData(context.Background(), "6464ff 100\n000000 50"); err != nil {
		t.Fatalf("PlayPatternData: %v", err)
	}
	_ = led.Stop()
}

func TestInputAdapter(t *testing.T) {
	dev := openMock(t)
	a := NewInputAdapter(dev.InputHub())
	if !a.InputAvailable() {
		t.Fatal("input must be available on mock HAL")
	}
	ch, err := a.EventsContext(context.Background())
	if err != nil {
		t.Fatalf("EventsContext: %v", err)
	}
	mockInput, ok := dev.HAL().Input().(*hal.MockInputController)
	if !ok {
		t.Fatal("mock HAL input controller expected")
	}
	mockInput.Emit(hal.InputEvent{Button: hal.ButtonVolumeUp, Pressed: true, Time: time.Now()})
	select {
	case ev := <-ch:
		if ev.Key != hal.ButtonVolumeUp || !ev.Pressed {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("input event not delivered")
	}
}

func TestInputAdapterNil(t *testing.T) {
	a := NewInputAdapter(nil)
	if a.InputAvailable() {
		t.Fatal("nil hub must be unavailable")
	}
	if _, err := a.Events(); !errors.Is(err, adapters.ErrUnavailable) {
		t.Fatalf("Events on nil hub: %v", err)
	}
}

func TestSystemState(t *testing.T) {
	s := NewSystemState(fakeSystem{})
	snap, err := s.Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if snap["uptime_sec"] != "3600" {
		t.Fatalf("uptime_sec = %q", snap["uptime_sec"])
	}
	if snap["load1"] != "0.5" {
		t.Fatalf("load1 = %q", snap["load1"])
	}
	if snap["mem_available_kb"] != "262144" {
		t.Fatalf("mem_available_kb = %q", snap["mem_available_kb"])
	}
	if _, err := NewSystemState(nil).Snapshot(); !errors.Is(err, adapters.ErrUnavailable) {
		t.Fatalf("nil sys: %v", err)
	}
	if _, err := NewSystemState(errSystem{}).Snapshot(); err == nil {
		t.Fatal("expected error passthrough for failing controller")
	}

	pct, soh, cycles, isPD := 74, 95, 12, true
	batOnly := NewSystemState(fakeBatterySystem{stats: hal.SystemStats{
		Battery: &hal.BatteryStats{
			CapacityPercent: &pct,
			Status:          "Discharging",
			HealthPercent:   &soh,
			CycleCount:      &cycles,
			IsPD:            &isPD,
			PDProtocol:      "PD3.0",
		},
	}})
	batSnap, err := batOnly.Snapshot()
	if err != nil {
		t.Fatalf("battery-only Snapshot: %v", err)
	}
	if batSnap["battery_percent"] != "74" || batSnap["battery_status"] != "Discharging" ||
		batSnap["battery_health_percent"] != "95" || batSnap["battery_cycles"] != "12" ||
		batSnap["battery_is_pd"] != "true" || batSnap["battery_pd_protocol"] != "PD3.0" {
		t.Fatalf("unexpected battery snapshot: %+v", batSnap)
	}
	if _, ok := batSnap["uptime_sec"]; ok {
		t.Fatalf("did not expect zero uptime_sec in battery-only snapshot: %+v", batSnap)
	}
}

type fakeBatterySystem struct {
	stats hal.SystemStats
}

func (f fakeBatterySystem) Info() hal.SystemInfo            { return hal.SystemInfo{ID: "station-street"} }
func (f fakeBatterySystem) Stats() (hal.SystemStats, error) { return f.stats, nil }

type fakeSystem struct{}

func (fakeSystem) Info() hal.SystemInfo { return hal.SystemInfo{ID: "test"} }

func (fakeSystem) Stats() (hal.SystemStats, error) {
	return hal.SystemStats{
		UptimeSec:  3600,
		LoadAvg1:   0.5,
		LoadAvg5:   0.4,
		LoadAvg15:  0.3,
		MemAvailKB: 262144,
	}, nil
}

type errSystem struct{}

func (errSystem) Info() hal.SystemInfo { return hal.SystemInfo{} }

func (errSystem) Stats() (hal.SystemStats, error) { return hal.SystemStats{}, hal.ErrUnavailable }

type runtimeAECHALAudio struct {
	*hal.MockAudioController
	runtimeOK bool
	aecErr    error
	aecInfo   *hal.AudioStreamInfo
	stdPCM    []byte
	aecOpens  int
	stdOpens  int
}

func (r *runtimeAECHALAudio) AECRuntimeAvailable() bool { return r.runtimeOK }
func (r *runtimeAECHALAudio) StartCapture(ctx context.Context, rate, ch int) (io.ReadCloser, error) {
	r.stdOpens++
	if r.stdPCM != nil {
		return io.NopCloser(bytes.NewReader(r.stdPCM)), nil
	}
	return r.MockAudioController.StartCapture(ctx, rate, ch)
}
func (r *runtimeAECHALAudio) StartAECCapture(ctx context.Context) (io.ReadCloser, hal.AudioStreamInfo, error) {
	r.aecOpens++
	if r.aecErr != nil {
		return nil, hal.AudioStreamInfo{}, r.aecErr
	}
	rc, info, err := r.MockAudioController.StartAECCapture(ctx)
	if r.aecInfo != nil {
		info = *r.aecInfo
	}
	return rc, info, err
}

func TestStreamAdapter_AECCaptureAndFallback(t *testing.T) {
	dev := openMock(t)
	mockAudio := dev.HAL().Audio().(*hal.MockAudioController)

	// Plain MockAudioController lacks AECRuntimeAvailable -> AECCaptureAvailable must be false.
	plain := NewStreamAdapter(mockAudio)
	if plain.AECCaptureAvailable() {
		t.Fatal("expected AECCaptureAvailable false on plain MockAudioController")
	}

	// Build 0.5s 6ch @ 48kHz S16_LE PCM with speaker loopback sine on ch 4..5 + echo on ch 0..3.
	const frames = 24000
	pcm6 := make([]byte, frames*12)
	for i := 0; i < frames; i++ {
		s := int16(2000)
		if i%40 < 20 {
			s = -2000
		}
		for ch := 0; ch < 6; ch++ {
			pcm6[i*12+ch*2] = byte(uint16(s))
			pcm6[i*12+ch*2+1] = byte(uint16(s) >> 8)
		}
	}
	mockAudio.SetAECCaptureReader(io.NopCloser(bytes.NewReader(pcm6)))

	rt := &runtimeAECHALAudio{MockAudioController: mockAudio, runtimeOK: true, stdPCM: []byte{1, 2, 3, 4}}
	sa := NewStreamAdapter(rt)
	if !sa.AECCaptureAvailable() {
		t.Fatal("expected AECCaptureAvailable true when AECRuntimeAvailable is true")
	}
	r, active, err := sa.StartAECCapture(context.Background(), 16000, 1)
	if err != nil || !active {
		t.Fatalf("expected active AEC capture stream, got active=%v err=%v", active, err)
	}
	got, rErr := io.ReadAll(r)
	_ = r.Close()
	if rErr != nil || len(got) < 1024 {
		t.Fatalf("expected valid 16kHz PCM from AECReader, got len=%d err=%v", len(got), rErr)
	}
	if rt.aecOpens != 1 || rt.stdOpens != 0 {
		t.Fatalf("expected single AEC stream open (aec=%d std=%d)", rt.aecOpens, rt.stdOpens)
	}

	// Immediate empty-EOF on multi_capture (e.g. arecord exited on startup) falls back once to StartCapture.
	mockAudio.SetAECCaptureReader(io.NopCloser(bytes.NewReader(nil)))
	rt2 := &runtimeAECHALAudio{MockAudioController: mockAudio, runtimeOK: true, stdPCM: []byte{9, 8, 7, 6}}
	sa2 := NewStreamAdapter(rt2)
	r2, active2, err := sa2.StartAECCapture(context.Background(), 16000, 1)
	if err != nil || !active2 {
		t.Fatalf("StartAECCapture initial open active=%v err=%v", active2, err)
	}
	if sr, ok := r2.(interface{ AECActive() bool }); !ok || !sr.AECActive() {
		t.Fatalf("expected AECActive()=true before fallback")
	}
	fbOut, fbErr := io.ReadAll(r2)
	if sr, ok := r2.(interface{ AECActive() bool }); !ok || sr.AECActive() {
		t.Fatalf("expected AECActive()=false after fallback to StartCapture")
	}
	_ = r2.Close()
	if fbErr != nil || !bytes.Equal(fbOut, []byte{9, 8, 7, 6}) || rt2.stdOpens != 1 {
		t.Fatalf("expected transparent fallback to StartCapture on immediate EOF: out=%v err=%v stdOpens=%d", fbOut, fbErr, rt2.stdOpens)
	}

	// Unsupported multichannel AEC layout must fall back cleanly to standard capture with active=false.
	mockAudio.SetAECCaptureReader(io.NopCloser(bytes.NewReader(pcm6)))
	rt3 := &runtimeAECHALAudio{
		MockAudioController: mockAudio,
		runtimeOK:           true,
		aecInfo:             &hal.AudioStreamInfo{SampleRate: 48000, Channels: 8, Layout: hal.LayoutRaw8Ch},
		stdPCM:              []byte{5, 6},
	}
	sa3 := NewStreamAdapter(rt3)
	r3, active3, err := sa3.StartAECCapture(context.Background(), 16000, 1)
	if err != nil || active3 {
		t.Fatalf("expected fallback (active=false, err=nil) for unmapped layout, got active=%v err=%v", active3, err)
	}
	fb3, _ := io.ReadAll(r3)
	_ = r3.Close()
	if !bytes.Equal(fb3, []byte{5, 6}) || rt3.aecOpens != 1 || rt3.stdOpens != 1 {
		t.Fatalf("unexpected fallback stream output=%v aecOpens=%d stdOpens=%d", fb3, rt3.aecOpens, rt3.stdOpens)
	}

	// Station 3 (orion) verified 96kHz 13ch mroute layout must initialize AEC cleanly.
	const frames96 = 48000 // 0.5s @ 96kHz
	pcm13 := make([]byte, frames96*13*2)
	for i := 0; i < frames96; i++ {
		s := int16(1800)
		if i%80 < 40 {
			s = -1800
		}
		for ch := 0; ch < 11; ch++ {
			pcm13[i*26+ch*2] = byte(uint16(s))
			pcm13[i*26+ch*2+1] = byte(uint16(s) >> 8)
		}
	}
	mockAudio.SetAECCaptureReader(io.NopCloser(bytes.NewReader(pcm13)))
	rt4 := &runtimeAECHALAudio{
		MockAudioController: mockAudio,
		runtimeOK:           true,
		aecInfo:             &hal.AudioStreamInfo{SampleRate: 96000, Channels: 13, Format: "S16_LE", Layout: hal.LayoutMics6Ref5Raw13Ch},
	}
	sa4 := NewStreamAdapter(rt4)
	r4, active4, err := sa4.StartAECCapture(context.Background(), 16000, 1)
	if err != nil || !active4 {
		t.Fatalf("expected active 96kHz 13ch AEC stream for orion layout, got active=%v err=%v", active4, err)
	}
	got4, r4Err := io.ReadAll(r4)
	_ = r4.Close()
	if r4Err != nil || len(got4) < 1024 {
		t.Fatalf("expected valid 16kHz PCM from 96kHz AECReader, got len=%d err=%v", len(got4), r4Err)
	}

	// Station Midi (cucumber) verified 96kHz 8ch capture layout (4 mics + 4 refs).
	pcm8 := make([]byte, frames96*8*2)
	for i := 0; i < frames96; i++ {
		s := int16(1800)
		if i%80 < 40 {
			s = -1800
		}
		for ch := 0; ch < 8; ch++ {
			pcm8[i*16+ch*2] = byte(uint16(s))
			pcm8[i*16+ch*2+1] = byte(uint16(s) >> 8)
		}
	}
	mockAudio.SetAECCaptureReader(io.NopCloser(bytes.NewReader(pcm8)))
	rt5 := &runtimeAECHALAudio{
		MockAudioController: mockAudio,
		runtimeOK:           true,
		aecInfo:             &hal.AudioStreamInfo{SampleRate: 96000, Channels: 8, Format: "S16_LE", Layout: hal.LayoutMics4Ref4Raw8Ch},
	}
	sa5 := NewStreamAdapter(rt5)
	r5, active5, err := sa5.StartAECCapture(context.Background(), 16000, 1)
	if err != nil || !active5 {
		t.Fatalf("expected active 96kHz 8ch AEC stream for midi layout, got active=%v err=%v", active5, err)
	}
	got5, r5Err := io.ReadAll(r5)
	_ = r5.Close()
	if r5Err != nil || len(got5) < 1024 {
		t.Fatalf("expected valid 16kHz PCM from 96kHz 8ch AECReader, got len=%d err=%v", len(got5), r5Err)
	}

	// Station Max (yandexstation_2) verified 48kHz 16ch capture layout (7 mics + refs[8..11]).
	const frames48 = 2400
	pcm16 := make([]byte, frames48*16*2)
	for i := 0; i < frames48; i++ {
		s := int16(1800)
		if i%40 < 20 {
			s = -1800
		}
		for ch := 0; ch < 16; ch++ {
			pcm16[i*32+ch*2] = byte(uint16(s))
			pcm16[i*32+ch*2+1] = byte(uint16(s) >> 8)
		}
	}
	mockAudio.SetAECCaptureReader(io.NopCloser(bytes.NewReader(pcm16)))
	rt6 := &runtimeAECHALAudio{
		MockAudioController: mockAudio,
		runtimeOK:           true,
		aecInfo:             &hal.AudioStreamInfo{SampleRate: 48000, Channels: 16, Format: "S16_LE", Layout: hal.LayoutMics7Ref4Raw16Ch},
	}
	sa6 := NewStreamAdapter(rt6)
	r6, active6, err := sa6.StartAECCapture(context.Background(), 16000, 1)
	if err != nil || !active6 {
		t.Fatalf("expected active 48kHz 16ch AEC stream for max layout, got active=%v err=%v", active6, err)
	}
	got6, r6Err := io.ReadAll(r6)
	_ = r6.Close()
	if r6Err != nil || len(got6) < 1024 {
		t.Fatalf("expected valid 16kHz PCM from 48kHz 16ch AECReader, got len=%d err=%v", len(got6), r6Err)
	}
}

type spyPatternLED struct {
	hal.MockLedController
	playedData   []string
	fallbackName []string
	stopped      bool
}

func (s *spyPatternLED) PlayPatternData(_ context.Context, data string) error {
	s.playedData = append(s.playedData, data)
	return nil
}

func (s *spyPatternLED) PlayPattern(name string) error {
	s.fallbackName = append(s.fallbackName, name)
	return nil
}

func (s *spyPatternLED) Stop() error {
	s.stopped = true
	return s.MockLedController.Stop()
}

func TestFilePatternsLEDSubdirAndTraversal(t *testing.T) {
	root := t.TempDir()
	ringDir := filepath.Join(root, "ring")
	panelDir := filepath.Join(root, "panel")
	if err := os.MkdirAll(ringDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(panelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	basePattern := "loop\nFF0000 50\n"
	ringPattern := "loop\n00FF00 50\n"
	panelPattern := "loop\n0000FF 50\n"
	if err := os.WriteFile(filepath.Join(root, "base.led"), []byte(basePattern), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ringDir, "listening.led"), []byte(ringPattern), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(panelDir, "clock_pulse.led"), []byte(panelPattern), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.led")
	if err := os.WriteFile(outside, []byte("SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}

	raw := &spyPatternLED{}
	wrapped := &FilePatternsLED{
		LedController: raw,
		dirs:          []string{root},
	}

	for _, name := range []string{"base", "listening", "clock_pulse"} {
		if err := wrapped.PlayPattern(name); err != nil {
			t.Fatalf("PlayPattern(%q): %v", name, err)
		}
	}
	wantData := []string{basePattern, ringPattern, panelPattern}
	if len(raw.playedData) != len(wantData) {
		t.Fatalf("playedData = %v, want %v", raw.playedData, wantData)
	}
	for i, w := range wantData {
		if raw.playedData[i] != w {
			t.Fatalf("playedData[%d] = %q, want %q", i, raw.playedData[i], w)
		}
	}

	// Traversal and path-separator names must never read arbitrary files.
	for _, bad := range []string{"../secret", `..\secret`, "ring/listening", ""} {
		if err := wrapped.PlayPattern(bad); err != nil {
			t.Fatalf("PlayPattern(%q): %v", bad, err)
		}
	}
	if len(raw.fallbackName) != 4 {
		t.Fatalf("expected 4 direct fallback calls for unsafe names, got %v", raw.fallbackName)
	}

	// LEDAdapter SetState, Stop and MicMuted/MicMuteState forwarding.
	adapter := NewLEDAdapter(wrapped)
	if muted, known := adapter.MicMuteState(); known || muted {
		t.Fatalf("expected initial MicMuteState (false, false), got (%v, %v)", muted, known)
	}
	if adapter.MicMuted() {
		t.Fatal("expected MicMuted false initially")
	}
	if err := wrapped.SetMicMuteIndicator(true); err != nil {
		t.Fatalf("SetMicMuteIndicator(true): %v", err)
	}
	if muted, known := adapter.MicMuteState(); !known || !muted {
		t.Fatalf("expected MicMuteState (true, true) after mute, got (%v, %v)", muted, known)
	}
	if !adapter.MicMuted() {
		t.Fatal("expected adapter.MicMuted true when mic mute indicator active")
	}
	_ = wrapped.SetMicMuteIndicator(false)
	if muted, known := adapter.MicMuteState(); !known || muted {
		t.Fatalf("expected MicMuteState (false, true) after unmute, got (%v, %v)", muted, known)
	}

	if err := adapter.SetState("thinking"); err != nil {
		t.Fatalf("SetState: %v", err)
	}
	if raw.GetState() != "thinking" {
		t.Fatalf("state = %q, want thinking", raw.GetState())
	}
	if err := adapter.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if !raw.stopped {
		t.Fatal("expected LEDAdapter.Stop to call underlying Stop")
	}

	// Malformed .led syntax must fail parsing before PlayPatternData or fallback.
	badPath := filepath.Join(root, "corrupt.led")
	if err := os.WriteFile(badPath, []byte("not-a-valid-led-pattern\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	beforeCount := len(raw.playedData)
	if err := wrapped.PlayPattern("corrupt"); err == nil {
		t.Fatal("expected parse error for malformed .led file")
	}
	if len(raw.playedData) != beforeCount {
		t.Fatalf("malformed .led reached PlayPatternData (%d -> %d)", beforeCount, len(raw.playedData))
	}

	// Frame-limit overflow in .led file must be rejected.
	var manyFrames strings.Builder
	for i := 0; i < 4100; i++ {
		manyFrames.WriteString("010203 10\n")
	}
	if err := os.WriteFile(filepath.Join(root, "toomany.led"), []byte(manyFrames.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := wrapped.PlayPattern("toomany"); err == nil {
		t.Fatal("expected frame-limit error for .led with >4096 frames")
	}

	// Oversized pattern file must be rejected instead of read into memory.
	hugePath := filepath.Join(root, "huge.led")
	if err := os.WriteFile(hugePath, make([]byte, maxLEDPatternBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := wrapped.PlayPattern("huge"); err == nil {
		t.Fatal("expected error reading oversized .led file")
	}
}
