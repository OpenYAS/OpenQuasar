package settings

import (
	"testing"

	"github.com/OpenYAS/yass/pkg/hal"
)

type fixtureMixer struct {
	hal.AudioController
	volume        int
	ignoresWrites bool
}

func (m *fixtureMixer) SetVolume(volume int) error {
	if !m.ignoresWrites {
		m.volume = volume
	}
	return nil
}

func (m *fixtureMixer) Volume() (int, error) { return m.volume, nil }

func TestAudioLimitRequiresMixerReadback(t *testing.T) {
	m := &fixtureMixer{volume: 60, ignoresWrites: true}
	audio := LimitAudio(m)
	if _, err := audio.ApplyLimit(15); err == nil {
		t.Fatal("accepted a limit the mixer did not apply")
	}
	m.ignoresWrites = false
	if err := audio.SetVolume(45); err != nil || m.volume != 45 {
		t.Fatalf("failed limit must leave original configuration in effect: volume %d, error %v", m.volume, err)
	}
	if _, err := audio.ApplyLimit(15); err != nil || m.volume != 15 {
		t.Fatalf("applying limit: volume %d, error %v", m.volume, err)
	}
	m.volume, m.ignoresWrites = 25, true
	if err := audio.SetVolume(75); err == nil {
		t.Fatal("reported success while mixer remained above the limit")
	}
}

type mockMuteFallbackHAL struct {
	hal.AudioController
	hwVol int
	muted bool
	saved int
	known bool
}

func (m *mockMuteFallbackHAL) Volume() (int, error) {
	if m.muted && m.known {
		return m.saved, nil
	}
	return m.hwVol, nil
}
func (m *mockMuteFallbackHAL) SetVolume(v int) error {
	if m.muted {
		m.saved = v
		m.known = true
		return nil
	}
	m.hwVol = v
	m.saved = v
	m.known = true
	return nil
}
func (m *mockMuteFallbackHAL) MuteAvailable() bool         { return true }
func (m *mockMuteFallbackHAL) HardwareMuteAvailable() bool { return false }
func (m *mockMuteFallbackHAL) IsMuted() (bool, error)      { return m.muted, nil }
func (m *mockMuteFallbackHAL) SetMuted(muted bool) error {
	if muted {
		if !m.muted {
			m.saved = m.hwVol
			m.known = true
		}
		m.hwVol = 0
		m.muted = true
		return nil
	}
	m.hwVol = m.saved
	m.muted = false
	return nil
}
func (m *mockMuteFallbackHAL) MuteStatus() hal.MuteState {
	return hal.MuteState{Muted: m.muted, Known: true, Software: m.muted, Mode: hal.MuteModeSoftwareVolume}
}

func TestAudioLimit_PreservesMuteAndClampsOnLimitOrUnmute(t *testing.T) {
	base := &mockMuteFallbackHAL{hwVol: 40, saved: 40, known: true}
	lim := LimitAudio(base)
	if !lim.MuteAvailable() || lim.HardwareMuteAvailable() {
		t.Fatalf("unexpected mute caps: avail=%v hw=%v", lim.MuteAvailable(), lim.HardwareMuteAvailable())
	}
	if err := lim.SetMuted(true); err != nil {
		t.Fatalf("SetMuted(true): %v", err)
	}
	if base.hwVol != 0 || !base.muted {
		t.Fatalf("expected hardware muted at 0, got hwVol=%d muted=%v", base.hwVol, base.muted)
	}
	// Applying maximum_volume=15 while muted must clamp logical saved volume without blasting audio.
	if _, err := lim.ApplyLimit(15); err != nil {
		t.Fatalf("ApplyLimit(15) while muted: %v", err)
	}
	if base.hwVol != 0 {
		t.Fatalf("ApplyLimit while muted unexpectedly unmuted hardware: hwVol=%d", base.hwVol)
	}
	if err := lim.SetMuted(false); err != nil {
		t.Fatalf("SetMuted(false): %v", err)
	}
	if base.hwVol != 15 {
		t.Fatalf("expected clamped volume 15 on unmute, got %d", base.hwVol)
	}
}
