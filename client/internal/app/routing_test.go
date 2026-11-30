package app

import (
	"context"
	"io"
	"testing"

	"github.com/OpenYAS/yass/pkg/hal"
)

type fakeRoutingHAL struct {
	hal.StationHAL
	audio hal.AudioController
}

func (f fakeRoutingHAL) Audio() hal.AudioController { return f.audio }

type fakeTopologyAudio struct {
	hal.AudioController
	caps hal.AudioFormatCapabilities
}

func (f fakeTopologyAudio) AudioFormats() hal.AudioFormatCapabilities { return f.caps }
func (f fakeTopologyAudio) PlaybackAvailable() bool                   { return true }
func (f fakeTopologyAudio) CaptureAvailable() bool                    { return false }
func (f fakeTopologyAudio) SetVolume(int) error                       { return nil }
func (f fakeTopologyAudio) Volume() (int, error)                      { return 15, nil }
func (f fakeTopologyAudio) SetMuted(bool) error                       { return nil }
func (f fakeTopologyAudio) IsMuted() (bool, error)                    { return false, nil }
func (f fakeTopologyAudio) PlayStream(context.Context, []byte, string) error {
	return nil
}
func (f fakeTopologyAudio) StartCapture(context.Context, int, int) (io.ReadCloser, error) {
	return nil, nil
}
func (f fakeTopologyAudio) Close() error { return nil }

func TestResolveBluetoothSharedAudioRouting_ExplicitVsConservative(t *testing.T) {
	// 1. Confirmed shared system mixer profile (e.g. station-lite): returns true.
	if got := resolveBluetoothSharedAudioRouting(fakeRoutingHAL{
		audio: fakeTopologyAudio{caps: hal.AudioFormatCapabilities{
			PlaybackAvailable: true, MixerTopologyKnown: true, SharedOutputMixer: true,
		}},
	}, "station-lite", "yandexmicro", nil); !got {
		t.Fatal("expected true for verified shared-output mixer profile")
	}

	// 2. Confirmed independent Bluetooth mixer profile: returns false (allows ducking).
	if got := resolveBluetoothSharedAudioRouting(fakeRoutingHAL{
		audio: fakeTopologyAudio{caps: hal.AudioFormatCapabilities{
			PlaybackAvailable: true, MixerTopologyKnown: true, SharedOutputMixer: false,
		}},
	}, "custom-dual-card", "custom", nil); got {
		t.Fatal("expected false for verified independent Bluetooth mixer profile")
	}

	// 3. Unknown topology (PlaybackAvailable=true without MixerTopologyKnown):
	// must NOT treat AudioAvailable() as proof; defaults conservatively to true (shared focus).
	if got := resolveBluetoothSharedAudioRouting(fakeRoutingHAL{
		audio: fakeTopologyAudio{caps: hal.AudioFormatCapabilities{
			PlaybackAvailable: true, MixerTopologyKnown: false, SharedOutputMixer: false,
		}},
	}, "generic", "generic", nil); !got {
		t.Fatal("expected conservative shared focus (true) when mixer topology is unverified")
	}
}
