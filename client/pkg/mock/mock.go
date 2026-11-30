// Package mock — полностью программное устройство Quasar Client для тестов
// и демонстрации: громкость, воспроизведение, события, обрывы связи.
package mock

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math/rand/v2"
	"sync"
	"time"

	"openquasar/client/pkg/clientconf"
	"openquasar/client/pkg/device"
	"openquasar/pkg/wire"
)

type Device struct {
	cfg *clientconf.Config
	log *log.Logger
	rng *rand.Rand

	mu      sync.Mutex
	volume  int
	playing bool
	muted   bool
	track   map[string]string
	trackNo int
	link    device.Link
	cancel  context.CancelFunc // останавливает фоновые горутины режима
}

func New(cfg *clientconf.Config, lg *log.Logger) *Device {
	return &Device{
		cfg:    cfg,
		log:    lg,
		volume: cfg.Mock.InitialVolume,
		rng:    rand.New(rand.NewPCG(0x4f454e51, uint64(time.Now().UnixNano()))), // "OPENQ"
		track: map[string]string{
			"title":  "OpenQuasar Signal",
			"artist": "Mock Player",
		},
	}
}

func (d *Device) Capabilities() map[string]bool {
	caps := map[string]bool{wire.CapDeviceState: true}
	if v, ok := d.cfg.Capabilities[wire.CapAudioVolume]; !ok || v {
		caps[wire.CapAudioVolume] = true
	}
	if v, ok := d.cfg.Capabilities[wire.CapAudioPlayback]; !ok || v {
		caps[wire.CapAudioPlayback] = true
	}
	return caps
}

func (d *Device) State() *wire.DeviceState {
	d.mu.Lock()
	defer d.mu.Unlock()
	v := d.volume
	p := d.playing
	m := d.muted
	track := make(map[string]string, len(d.track)+1)
	for k, t := range d.track {
		track[k] = t
	}
	track["index"] = fmt.Sprintf("%d", d.trackNo)
	return &wire.DeviceState{
		Volume:  &v,
		Playing: &p,
		Muted:   &m,
		Track:   track,
		Extra:   map[string]string{"mode": "mock"},
	}
}

func (d *Device) HandleCommand(_ context.Context, command string, params json.RawMessage) (json.RawMessage, bool, *device.CommandError) {
	d.mu.Lock()
	defer d.mu.Unlock()
	changed := false
	switch command {
	case wire.CmdVolumeSet:
		var p struct {
			Volume *int `json:"volume"`
		}
		if err := json.Unmarshal(params, &p); err != nil || p.Volume == nil {
			return nil, false, device.ErrPayload("volume.set requires integer payload.volume")
		}
		if *p.Volume < 0 || *p.Volume > 100 {
			return nil, false, device.ErrPayload("volume must be 0..100")
		}
		d.volume = *p.Volume
		changed = true
		return mustJSON(map[string]any{"volume": d.volume}), changed, nil

	case wire.CmdPlaybackPlay:
		d.playing = true
		d.trackNo++
		d.track["title"] = fmt.Sprintf("OpenQuasar Track %02d", d.trackNo)
		changed = true
		return mustJSON(map[string]any{"playing": true}), changed, nil

	case wire.CmdPlaybackPause:
		d.playing = false
		changed = true
		return mustJSON(map[string]any{"playing": false}), changed, nil

	case wire.CmdPlaybackStop:
		d.playing = false
		d.trackNo = 0
		d.track["title"] = "OpenQuasar Signal"
		changed = true
		return mustJSON(map[string]any{"playing": false}), changed, nil

	case wire.CmdPlaybackNext:
		d.trackNo++
		d.track["title"] = fmt.Sprintf("OpenQuasar Track %02d", d.trackNo)
		d.playing = true
		changed = true
		return mustJSON(map[string]any{"index": d.trackNo}), changed, nil

	case wire.CmdPlaybackPrev:
		if d.trackNo > 0 {
			d.trackNo--
		}
		d.track["title"] = fmt.Sprintf("OpenQuasar Track %02d", d.trackNo)
		changed = true
		return mustJSON(map[string]any{"index": d.trackNo}), changed, nil

	case wire.CmdDeviceGetState:
		b, _ := json.Marshal(d.snapshotLocked())
		return b, false, nil

	case wire.CmdPing:
		return mustJSON(map[string]any{"pong": true, "mode": "mock"}), false, nil

	default:
		return nil, false, device.ErrUnsupported("mock device does not implement " + command)
	}
}

func (d *Device) snapshotLocked() *wire.DeviceState {
	// State() берёт мьютекс; здесь уже под锁ем — строим вручную.
	v, p, m := d.volume, d.playing, d.muted
	track := map[string]string{}
	for k, t := range d.track {
		track[k] = t
	}
	track["index"] = fmt.Sprintf("%d", d.trackNo)
	return &wire.DeviceState{Volume: &v, Playing: &p, Muted: &m, Track: track, Extra: map[string]string{"mode": "mock"}}
}

// OnLink запускает фоновые сценарии mock-режима на время соединения.
func (d *Device) OnLink(ctx context.Context, link device.Link) {
	d.mu.Lock()
	d.link = link
	ctx2, cancel := context.WithCancel(ctx)
	d.cancel = cancel
	chaos := d.cfg.Mock.Chaos
	periodic := d.cfg.Mock.PeriodicEventSec
	d.mu.Unlock()

	if chaos {
		go d.chaosLoop(ctx2, link)
	}
	if periodic > 0 {
		go d.eventLoop(ctx2, link, periodic)
	}
}

func (d *Device) OnUnlink() {
	d.mu.Lock()
	if d.cancel != nil {
		d.cancel()
	}
	d.cancel = nil
	d.link = nil
	d.mu.Unlock()
}

// chaosLoop периодически рвёт соединение для проверки реконнекта.
func (d *Device) chaosLoop(ctx context.Context, link device.Link) {
	for {
		lo := d.cfg.Mock.ChaosMinSec
		hi := d.cfg.Mock.ChaosMaxSec
		if hi <= lo {
			hi = lo + 10
		}
		wait := lo + d.rng.Float64()*(hi-lo)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(wait * float64(time.Second))):
		}
		d.log.Printf("mock: chaos drop (%.0fs uptime)", wait)
		link.Drop("mock chaos")
	}
}

// eventLoop имитирует события устройства (например, нажатие кнопки).
func (d *Device) eventLoop(ctx context.Context, link device.Link, everySec float64) {
	n := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(everySec * float64(time.Second))):
			n++
			data, _ := json.Marshal(map[string]any{"press": n, "key": "volume_up"})
			if err := link.SendEvent("button.press", data); err != nil {
				d.log.Printf("mock: event send: %v", err)
			}
		}
	}
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
