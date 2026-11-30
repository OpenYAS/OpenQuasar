// Package native — Quasar Client для реального Linux-хоста: команды
// маршрутизируются в аппаратные адаптеры; по умолчанию адаптеры read-only
// или недоступны (безопасный старт).
package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/version"

	"openquasar/client/adapters"
	"openquasar/client/pkg/alarms"
	"openquasar/client/pkg/device"
	"openquasar/pkg/wire"
)

// TimersController exposes local persisted timers and alarms to native Wire commands.
type TimersController interface {
	ActiveTimers() []alarms.TimerInfo
	IsRinging() bool
	SetTimer(durationSec int, label string) string
	SetAlarm(targetTime time.Time, label string) string
	SetRecurringAlarm(id string, hours, minutes int, daysOfWeek []int, tz string, label string) (string, error)
	PauseTimer(id string) bool
	ResumeTimer(id string) bool
	Snooze(id string, durationSec int) bool
	CancelTimer(id string) bool
	CancelAllTimers() int
	StopRinging() bool
	PersistenceError() error
	MissedAlerts() []alarms.MissedAlert
	DismissMissedAlerts() int
}

// CommandRouter маршрутизирует команды плагинов и расширений.
type CommandRouter interface {
	HandleCommand(ctx context.Context, command string, params json.RawMessage) (res json.RawMessage, handled bool, err error)
}

// MultiroomController exposes opt-in experimental multiroom orchestration over Wire.
type MultiroomController interface {
	Configure(ctx context.Context, params json.RawMessage) (json.RawMessage, *device.CommandError)
	Status(ctx context.Context) (json.RawMessage, *device.CommandError)
	Stop(ctx context.Context) (json.RawMessage, *device.CommandError)
}

// Deps — внедряемые адаптеры native-режима.
type Deps struct {
	Audio      adapters.AudioAdapter
	Stream     adapters.AudioStreamAdapter
	LED        adapters.LEDAdapter
	Input      adapters.InputAdapter
	Display    interface{ IsAvailable() bool }
	Timers     TimersController
	Multiroom  MultiroomController
	Info       adapters.DeviceInfoAdapter
	Sys        adapters.SystemStateAdapter
	ExtraState func() map[string]string
	TrackState func() map[string]string
	Router     CommandRouter
	Addon      adapters.PlaybackAddon
	Features   []string
	Log        *log.Logger
}

func New(d Deps) *Device {
	if d.Audio == nil {
		d.Audio = adapters.NoopAudio{}
	}
	if d.LED == nil {
		d.LED = adapters.NoopLED{}
	}
	if d.Input == nil {
		d.Input = adapters.NoopInput{}
	}
	if d.Info == nil {
		d.Info = adapters.HostInfo{}
	}
	if d.Sys == nil {
		d.Sys = noSystemState{}
	}
	if d.Log == nil {
		d.Log = log.Default()
	}
	return &Device{d: d, stateChanged: make(chan struct{}, 1)}
}

type Device struct {
	d            Deps
	mu           sync.Mutex
	link         device.Link
	inputCancel  context.CancelFunc
	stateChanged chan struct{}
}

// SetAddon sets or updates the optional PlaybackAddon.
func (dev *Device) SetAddon(addon adapters.PlaybackAddon) {
	dev.mu.Lock()
	defer dev.mu.Unlock()
	dev.d.Addon = addon
}

// NotifyStateChanged publishes state changes originating outside Wire commands.
func (dev *Device) NotifyStateChanged() {
	select {
	case dev.stateChanged <- struct{}{}:
	default:
	}
}

func (dev *Device) Capabilities() map[string]bool {
	caps := map[string]bool{
		wire.CapDeviceState: true,
		wire.CapDiagnostics: true,
	}
	caps[wire.CapAudioVolume] = dev.d.Audio.AudioAvailable()
	if pa, ok := dev.d.Audio.(interface{ PlaybackAvailable() bool }); ok {
		caps[wire.CapAudioPlayback] = pa.PlaybackAvailable()
	} else {
		caps[wire.CapAudioPlayback] = false
	}
	if la, ok := dev.d.LED.(interface{ RGBAvailable() bool }); ok {
		caps[wire.CapLED] = la.RGBAvailable()
	} else {
		caps[wire.CapLED] = dev.d.LED.LEDAvailable()
	}
	if cr, ok := dev.d.Router.(interface{ Commands() []string }); ok {
		for _, cmd := range cr.Commands() {
			caps[cmd] = true
		}
	}
	for _, feat := range dev.d.Features {
		if feat == "" {
			continue
		}
		if _, exists := caps[feat]; exists {
			continue
		}
		switch feat {
		case "led.ring":
			caps[feat] = caps[wire.CapLED]
		case "led.patterns":
			lp, ok := dev.d.LED.(interface{ PatternAvailable() bool })
			caps[feat] = ok && lp.PatternAvailable()
		case "audio.capture":
			caps[feat] = dev.d.Stream != nil && dev.d.Stream.CaptureAvailable()
		case "audio.aec_reference":
			if dev.d.Stream != nil {
				aec, ok := dev.d.Stream.(adapters.AECCaptureController)
				caps[feat] = ok && aec.AECCaptureAvailable()
			} else {
				caps[feat] = false
			}
		case "audio.mute":
			caps[feat] = dev.audioMuteAvailable()
		case "display.text":
			caps[feat] = dev.d.Display != nil && dev.d.Display.IsAvailable()
		case wire.CapMultiroom:
			caps[feat] = dev.d.Multiroom != nil
		default:
			caps[feat] = true
		}
	}
	if _, exists := caps[wire.CapAudioMute]; !exists {
		caps[wire.CapAudioMute] = dev.audioMuteAvailable()
	}
	if _, exists := caps[wire.CapDisplayText]; !exists && dev.d.Display != nil {
		caps[wire.CapDisplayText] = dev.d.Display.IsAvailable()
	}
	if _, exists := caps[wire.CapTimers]; !exists {
		caps[wire.CapTimers] = dev.d.Timers != nil
	}
	if _, exists := caps[wire.CapMultiroom]; !exists {
		caps[wire.CapMultiroom] = dev.d.Multiroom != nil
	}
	return caps
}

func (dev *Device) audioMuteAvailable() bool {
	if !dev.d.Audio.AudioAvailable() {
		return false
	}
	if ma, ok := dev.d.Audio.(interface{ MuteAvailable() bool }); ok {
		return ma.MuteAvailable()
	}
	if ma, ok := dev.d.Audio.(interface{ IsMuted() (bool, error) }); ok {
		_, err := ma.IsMuted()
		return !errors.Is(err, adapters.ErrUnsupported) && !errors.Is(err, adapters.ErrUnavailable)
	}
	return false
}

func (dev *Device) State() *wire.DeviceState {
	st := &wire.DeviceState{Extra: map[string]string{"mode": "native", "yass_sdk_version": version.SDK}}
	if dev.d.Audio.AudioAvailable() {
		if v, err := dev.d.Audio.Volume(); err == nil {
			vv := v
			st.Volume = &vv
		}
		if ma, ok := dev.d.Audio.(interface{ IsMuted() (bool, error) }); ok {
			if m, err := ma.IsMuted(); err == nil {
				mm := m
				st.Muted = &mm
			}
		}
		if ms, ok := dev.d.Audio.(interface{ MuteStatus() hal.MuteState }); ok {
			mst := ms.MuteStatus()
			if mst.Mode != "" {
				st.Extra["mute_mode"] = string(mst.Mode)
			}
			if mst.Software {
				st.Extra["mute_software"] = "true"
			}
		}
	}
	if pa, ok := dev.d.Audio.(interface{ PlaybackAvailable() bool }); ok && pa.PlaybackAvailable() {
		if p, err := dev.d.Audio.Playing(); err == nil {
			st.Playing = &p
		}
	}
	if m, err := dev.d.Sys.Snapshot(); err == nil {
		var bat wire.BatteryState
		for k, v := range m {
			st.Extra[k] = v
		}
		if pctRaw, ok := m["battery_percent"]; ok {
			if pct, err := strconv.Atoi(pctRaw); err == nil && pct >= 0 && pct <= 100 {
				bat.CapacityPercent = &pct
			}
		}
		if status := m["battery_status"]; status != "" {
			bat.Status = status
		}
		if v, ok := m["battery_health_percent"]; ok {
			if pct, err := strconv.Atoi(v); err == nil && pct >= 0 && pct <= 100 {
				bat.HealthPercent = &pct
			}
		}
		if v, ok := m["battery_cycles"]; ok {
			if c, err := strconv.Atoi(v); err == nil && c >= 0 {
				bat.CycleCount = &c
			}
		}
		if v, ok := m["battery_is_pd"]; ok {
			if b, err := strconv.ParseBool(v); err == nil {
				bat.IsPD = &b
			}
		}
		if proto := m["battery_pd_protocol"]; proto != "" {
			bat.PDProtocol = proto
		}
		if bat.CapacityPercent != nil || bat.Status != "" || bat.HealthPercent != nil ||
			bat.CycleCount != nil || bat.IsPD != nil || bat.PDProtocol != "" {
			st.Battery = &bat
		}
	}
	micMuted, micKnown := false, false
	if mm, ok := dev.d.LED.(interface{ MicMuteState() (bool, bool) }); ok {
		micMuted, micKnown = mm.MicMuteState()
	} else if im, ok := dev.d.Input.(interface{ MicMuteState() (bool, bool) }); ok {
		micMuted, micKnown = im.MicMuteState()
	} else if mm, ok := dev.d.LED.(interface{ MicMuted() bool }); ok {
		micMuted, micKnown = mm.MicMuted(), true
	}
	if micKnown {
		if micMuted {
			st.Extra["mic_muted"] = "true"
		} else {
			st.Extra["mic_muted"] = "false"
		}
	}
	if dm, ok := dev.d.Display.(interface{ Mode() string }); ok {
		if m := dm.Mode(); m != "" && m != "off" {
			st.Extra["display_mode"] = m
		}
	}
	if dev.d.Timers != nil {
		st.Extra["timers_active"] = strconv.Itoa(len(dev.d.Timers.ActiveTimers()))
		st.Extra["alarm_ringing"] = strconv.FormatBool(dev.d.Timers.IsRinging())
		if missed := len(dev.d.Timers.MissedAlerts()); missed > 0 {
			st.Extra["missed_alerts"] = strconv.Itoa(missed)
		}
		if perr := dev.d.Timers.PersistenceError(); perr != nil {
			st.Extra["timers_persist_error"] = perr.Error()
		}
	}
	if dev.d.TrackState != nil {
		if track := dev.d.TrackState(); len(track) > 0 {
			st.Track = track
		}
	}
	if dev.d.ExtraState != nil {
		for k, v := range dev.d.ExtraState() {
			if k != "" && v != "" {
				st.Extra[k] = v
			}
		}
	}
	return st
}

func (dev *Device) OnLink(ctx context.Context, link device.Link) {
	dev.mu.Lock()
	if dev.inputCancel != nil {
		dev.inputCancel()
	}
	inputCtx, cancel := context.WithCancel(ctx)
	dev.inputCancel = cancel
	dev.link = link
	dev.mu.Unlock()
	ctx = inputCtx

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-dev.stateChanged:
				if ctx.Err() != nil {
					return
				}
				if err := link.SendState(dev.State(), false); err != nil && ctx.Err() == nil {
					dev.d.Log.Printf("native: publish state: %v", err)
				}
			}
		}
	}()

	if !dev.d.Input.InputAvailable() {
		return
	}
	// Трансляция аппаратного ввода в события устройства.
	var ch <-chan adapters.InputEvent
	var err error
	if input, ok := dev.d.Input.(interface {
		EventsContext(context.Context) (<-chan adapters.InputEvent, error)
	}); ok {
		ch, err = input.EventsContext(ctx)
	} else {
		ch, err = dev.d.Input.Events()
	}
	if err != nil {
		dev.d.Log.Printf("native: input unavailable: %v", err)
		return
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-ch:
				if !ok || ctx.Err() != nil {
					return
				}
				data, _ := json.Marshal(map[string]any{
					"key": ev.Key, "pressed": ev.Pressed, "time": ev.Time,
				})
				if err := link.SendEvent("input.button", data); err != nil {
					dev.d.Log.Printf("native: input event: %v", err)
				}
			}
		}
	}()
}

func (dev *Device) OnUnlink() {
	dev.mu.Lock()
	dev.link = nil
	if dev.inputCancel != nil {
		dev.inputCancel()
		dev.inputCancel = nil
	}
	dev.mu.Unlock()
}

func (dev *Device) HandleCommand(ctx context.Context, command string, params json.RawMessage) (res json.RawMessage, changed bool, cmdErr *device.CommandError) {
	defer func() {
		if changed {
			dev.mu.Lock()
			lnk := dev.link
			dev.mu.Unlock()
			if lnk != nil {
				lnk.SendState(dev.State(), false)
			}
		}
	}()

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
		if err := dev.d.Audio.SetVolume(*p.Volume); err != nil {
			return nil, false, hardwareErr(err)
		}
		actualVol := *p.Volume
		if v, err := dev.d.Audio.Volume(); err == nil {
			actualVol = v
		}
		if dev.d.Addon != nil {
			_ = dev.d.Addon.SetVolume(actualVol)
		}
		return mustJSON(map[string]any{"volume": actualVol}), true, nil

	case wire.CmdAudioSetMute:
		var p struct {
			Muted *bool `json:"muted"`
		}
		if err := json.Unmarshal(params, &p); err != nil || p.Muted == nil {
			return nil, false, device.ErrPayload("audio.setMute requires boolean payload.muted")
		}
		if !dev.d.Audio.AudioAvailable() {
			return nil, false, hardwareErr(adapters.ErrUnavailable)
		}
		if ma, ok := dev.d.Audio.(interface{ MuteAvailable() bool }); ok && !ma.MuteAvailable() {
			return nil, false, hardwareErr(hal.ErrUnsupported)
		}
		sm, ok := dev.d.Audio.(interface{ SetMuted(bool) error })
		if !ok {
			return nil, false, hardwareErr(hal.ErrUnsupported)
		}
		if err := sm.SetMuted(*p.Muted); err != nil {
			return nil, false, hardwareErr(err)
		}
		im, ok := dev.d.Audio.(interface{ IsMuted() (bool, error) })
		if !ok {
			return nil, false, hardwareErr(fmt.Errorf("%w: mute readback interface unavailable", hal.ErrMuteUnverified))
		}
		actualMuted, err := im.IsMuted()
		if err != nil {
			return nil, false, hardwareErr(err)
		}
		if actualMuted != *p.Muted {
			return nil, false, hardwareErr(fmt.Errorf("%w: requested muted=%v, actual muted=%v", hal.ErrMuteUnverified, *p.Muted, actualMuted))
		}
		res := map[string]any{"muted": actualMuted}
		if ms, ok := dev.d.Audio.(interface{ MuteStatus() hal.MuteState }); ok {
			mst := ms.MuteStatus()
			if mst.Mode != "" {
				res["mode"] = string(mst.Mode)
			}
			res["hardware"] = mst.Hardware
			res["software"] = mst.Software
		}
		return mustJSON(res), true, nil

	case wire.CmdPlaybackPlay:
		if err := dev.d.Audio.Play(); err != nil {
			return nil, false, hardwareErr(err)
		}
		return mustJSON(map[string]any{"playing": true}), true, nil

	case wire.CmdPlaybackPause:
		if err := dev.d.Audio.Pause(); err != nil {
			return nil, false, hardwareErr(err)
		}
		return mustJSON(map[string]any{"playing": false}), true, nil

	case wire.CmdPlaybackStop:
		if err := dev.d.Audio.Stop(); err != nil {
			return nil, false, hardwareErr(err)
		}
		return mustJSON(map[string]any{"playing": false}), true, nil

	case wire.CmdPlaybackNext:
		if err := dev.d.Audio.Next(); err != nil {
			return nil, false, hardwareErr(err)
		}
		return mustJSON(map[string]any{"action": "next"}), true, nil

	case wire.CmdPlaybackPrev:
		if err := dev.d.Audio.Prev(); err != nil {
			return nil, false, hardwareErr(err)
		}
		return mustJSON(map[string]any{"action": "prev"}), true, nil

	case wire.CmdLEDSetRGB:
		var p struct {
			R *int `json:"r"`
			G *int `json:"g"`
			B *int `json:"b"`
		}
		if err := json.Unmarshal(params, &p); err != nil || p.R == nil || p.G == nil || p.B == nil {
			return nil, false, device.ErrPayload("led.setRGB requires integer payload.r, payload.g, payload.b")
		}
		if *p.R < 0 || *p.R > 255 || *p.G < 0 || *p.G > 255 || *p.B < 0 || *p.B > 255 {
			return nil, false, device.ErrPayload("led.setRGB channels must be 0..255")
		}
		if la, ok := dev.d.LED.(interface{ RGBAvailable() bool }); ok && !la.RGBAvailable() {
			return nil, false, hardwareErr(adapters.ErrUnsupported)
		}
		if mm, ok := dev.d.LED.(interface{ MicMuted() bool }); ok && mm.MicMuted() {
			return nil, false, hardwareErr(hal.ErrBusy)
		}
		if err := dev.d.LED.SetRGB(uint8(*p.R), uint8(*p.G), uint8(*p.B)); err != nil {
			return nil, false, hardwareErr(err)
		}
		return mustJSON(map[string]any{"r": *p.R, "g": *p.G, "b": *p.B}), false, nil

	case wire.CmdLEDSetState:
		var p struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal(params, &p); err != nil || strings.TrimSpace(p.State) == "" {
			return nil, false, device.ErrPayload("led.setState requires non-empty payload.state")
		}
		if la, ok := dev.d.LED.(interface{ RGBAvailable() bool }); ok && !la.RGBAvailable() {
			return nil, false, hardwareErr(adapters.ErrUnsupported)
		}
		if mm, ok := dev.d.LED.(interface{ MicMuted() bool }); ok && mm.MicMuted() {
			return nil, false, hardwareErr(hal.ErrBusy)
		}
		stLED, ok := dev.d.LED.(interface{ SetState(string) error })
		if !ok {
			return nil, false, hardwareErr(adapters.ErrUnsupported)
		}
		state := strings.TrimSpace(p.State)
		if err := stLED.SetState(state); err != nil {
			return nil, false, hardwareErr(err)
		}
		return mustJSON(map[string]any{"state": state}), false, nil

	case wire.CmdDisplaySetText:
		var p struct {
			Text *string `json:"text"`
		}
		if err := json.Unmarshal(params, &p); err != nil || p.Text == nil {
			return nil, false, device.ErrPayload("display.setText requires string payload.text")
		}
		if len(*p.Text) > 256 {
			return nil, false, device.ErrPayload("display.setText text too long (max 256 bytes)")
		}
		dc, ok := dev.d.Display.(interface {
			IsAvailable() bool
			SetText(string) error
		})
		if !ok || !dc.IsAvailable() {
			return nil, false, hardwareErr(hal.ErrUnsupported)
		}
		if err := dc.SetText(*p.Text); err != nil {
			return nil, false, hardwareErr(err)
		}
		return mustJSON(map[string]any{"text": *p.Text}), true, nil

	case wire.CmdDisplayClear:
		var p struct {
			Mode string `json:"mode"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, false, device.ErrPayload("display.clear invalid payload")
			}
		}
		mode := strings.ToLower(strings.TrimSpace(p.Mode))
		if mode != "" && mode != "auto" && mode != "clock" && mode != "blank" {
			return nil, false, device.ErrPayload("display.clear mode must be 'auto', 'clock', or 'blank'")
		}
		if cm, ok := dev.d.Display.(interface {
			IsAvailable() bool
			ClearMode(string) error
		}); ok {
			if !cm.IsAvailable() {
				return nil, false, hardwareErr(hal.ErrUnsupported)
			}
			if err := cm.ClearMode(mode); err != nil {
				return nil, false, hardwareErr(err)
			}
			return mustJSON(map[string]any{"cleared": true, "mode": mode}), true, nil
		}
		dc, ok := dev.d.Display.(interface {
			IsAvailable() bool
			Clear() error
		})
		if !ok || !dc.IsAvailable() {
			return nil, false, hardwareErr(hal.ErrUnsupported)
		}
		if err := dc.Clear(); err != nil {
			return nil, false, hardwareErr(err)
		}
		return mustJSON(map[string]any{"cleared": true}), true, nil

	case wire.CmdTimersList:
		if dev.d.Timers == nil {
			return nil, false, hardwareErr(hal.ErrUnsupported)
		}
		payload := map[string]any{
			"ringing": dev.d.Timers.IsRinging(),
			"items":   dev.d.Timers.ActiveTimers(),
		}
		if missed := dev.d.Timers.MissedAlerts(); len(missed) > 0 {
			payload["missed_alerts"] = missed
		}
		if perr := dev.d.Timers.PersistenceError(); perr != nil {
			payload["persist_error"] = perr.Error()
		}
		return mustJSON(payload), false, nil

	case wire.CmdTimerSet:
		if dev.d.Timers == nil {
			return nil, false, hardwareErr(hal.ErrUnsupported)
		}
		var p struct {
			DurationSec *int   `json:"duration_sec"`
			Label       string `json:"label"`
		}
		if err := json.Unmarshal(params, &p); err != nil || p.DurationSec == nil {
			return nil, false, device.ErrPayload("timers.set requires integer payload.duration_sec")
		}
		if *p.DurationSec <= 0 || *p.DurationSec > 7*24*3600 {
			return nil, false, device.ErrPayload("duration_sec must be 1..604800")
		}
		label := strings.TrimSpace(p.Label)
		id := dev.d.Timers.SetTimer(*p.DurationSec, label)
		if id == "" {
			return nil, false, hardwareErr(hal.ErrUnavailable)
		}
		return persistErrOr(dev.d.Timers, mustJSON(map[string]any{"id": id, "duration_sec": *p.DurationSec, "label": label}))

	case wire.CmdAlarmSet:
		if dev.d.Timers == nil {
			return nil, false, hardwareErr(hal.ErrUnsupported)
		}
		var p struct {
			TargetTime string `json:"target_time"`
			Hours      *int   `json:"hours"`
			Minutes    *int   `json:"minutes"`
			DaysOfWeek []int  `json:"days_of_week"`
			Timezone   string `json:"timezone"`
			Label      string `json:"label"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, false, device.ErrPayload("alarms.set invalid payload")
		}
		label := strings.TrimSpace(p.Label)
		if ts := strings.TrimSpace(p.TargetTime); ts != "" {
			target, err := time.Parse(time.RFC3339, ts)
			if err != nil {
				return nil, false, device.ErrPayload("alarms.set target_time must be RFC3339")
			}
			if !target.After(time.Now()) {
				return nil, false, device.ErrPayload("alarms.set target_time must be in the future")
			}
			id := dev.d.Timers.SetAlarm(target, label)
			if id == "" {
				return nil, false, hardwareErr(hal.ErrUnavailable)
			}
			return persistErrOr(dev.d.Timers, mustJSON(map[string]any{"id": id, "target_time": target.Format(time.RFC3339), "label": label}))
		}
		if p.Hours == nil || p.Minutes == nil {
			return nil, false, device.ErrPayload("alarms.set requires target_time or integer payload.hours and payload.minutes")
		}
		if *p.Hours < 0 || *p.Hours > 23 || *p.Minutes < 0 || *p.Minutes > 59 {
			return nil, false, device.ErrPayload("alarms.set hours must be 0..23 and minutes 0..59")
		}
		for _, d := range p.DaysOfWeek {
			if d < 1 || d > 7 {
				return nil, false, device.ErrPayload("days_of_week entries must be 1..7")
			}
		}
		if tz := strings.TrimSpace(p.Timezone); tz != "" {
			if _, err := time.LoadLocation(tz); err != nil {
				return nil, false, device.ErrPayload("invalid timezone")
			}
			p.Timezone = tz
		}
		id, err := dev.d.Timers.SetRecurringAlarm("", *p.Hours, *p.Minutes, p.DaysOfWeek, p.Timezone, label)
		if err != nil {
			return nil, false, hardwareErr(hal.ErrUnavailable)
		}
		return persistErrOr(dev.d.Timers, mustJSON(map[string]any{
			"id": id, "hours": *p.Hours, "minutes": *p.Minutes, "days_of_week": p.DaysOfWeek, "timezone": p.Timezone, "label": label,
		}))

	case wire.CmdTimerControl:
		if dev.d.Timers == nil {
			return nil, false, hardwareErr(hal.ErrUnsupported)
		}
		var p struct {
			Action    string `json:"action"`
			ID        string `json:"id"`
			SnoozeSec int    `json:"snooze_sec"`
		}
		if err := json.Unmarshal(params, &p); err != nil || strings.TrimSpace(p.Action) == "" {
			return nil, false, device.ErrPayload("timers.control requires payload.action")
		}
		id := strings.TrimSpace(p.ID)
		switch strings.ToLower(strings.TrimSpace(p.Action)) {
		case "pause":
			if id == "" || !dev.d.Timers.PauseTimer(id) {
				return nil, false, device.ErrPayload("timer not found or already paused")
			}
			return persistErrOr(dev.d.Timers, mustJSON(map[string]any{"action": "pause", "id": id, "ok": true}))
		case "resume":
			if id == "" || !dev.d.Timers.ResumeTimer(id) {
				return nil, false, device.ErrPayload("timer not found or not paused")
			}
			return persistErrOr(dev.d.Timers, mustJSON(map[string]any{"action": "resume", "id": id, "ok": true}))
		case "cancel":
			if id == "" || !dev.d.Timers.CancelTimer(id) {
				return nil, false, device.ErrPayload("timer or alarm not found")
			}
			return persistErrOr(dev.d.Timers, mustJSON(map[string]any{"action": "cancel", "id": id, "ok": true}))
		case "snooze":
			if p.SnoozeSec < 0 || p.SnoozeSec > 24*3600 {
				return nil, false, device.ErrPayload("snooze_sec must be 0..86400")
			}
			if !dev.d.Timers.Snooze(id, p.SnoozeSec) {
				if id != "" {
					return nil, false, device.ErrPayload("timer or alarm not found for snooze")
				}
				return nil, false, hardwareErr(hal.ErrUnavailable)
			}
			return persistErrOr(dev.d.Timers, mustJSON(map[string]any{"action": "snooze", "id": id, "ok": true}))
		case "cancel_all":
			count := dev.d.Timers.CancelAllTimers()
			res := mustJSON(map[string]any{"action": "cancel_all", "cancelled": count})
			if count > 0 {
				return persistErrOr(dev.d.Timers, res)
			}
			return res, false, nil
		case "stop_ringing":
			stopped := dev.d.Timers.StopRinging()
			return mustJSON(map[string]any{"action": "stop_ringing", "stopped": stopped}), stopped, nil
		case "dismiss_missed":
			cleared := dev.d.Timers.DismissMissedAlerts()
			res := mustJSON(map[string]any{"action": "dismiss_missed", "dismissed": cleared})
			if cleared > 0 {
				return persistErrOr(dev.d.Timers, res)
			}
			return res, false, nil
		default:
			return nil, false, device.ErrPayload("unsupported timers.control action")
		}

	case wire.CmdMultiroomConfigure:
		if dev.d.Multiroom == nil {
			return nil, false, device.ErrUnsupported("multiroom is disabled (start client with -multiroom)")
		}
		res, cmdErr := dev.d.Multiroom.Configure(ctx, params)
		return res, cmdErr == nil, cmdErr

	case wire.CmdMultiroomStatus:
		if dev.d.Multiroom == nil {
			return nil, false, device.ErrUnsupported("multiroom is disabled (start client with -multiroom)")
		}
		res, cmdErr := dev.d.Multiroom.Status(ctx)
		return res, false, cmdErr

	case wire.CmdMultiroomStop:
		if dev.d.Multiroom == nil {
			return nil, false, device.ErrUnsupported("multiroom is disabled (start client with -multiroom)")
		}
		res, cmdErr := dev.d.Multiroom.Stop(ctx)
		return res, cmdErr == nil, cmdErr

	case wire.CmdDeviceGetState:
		b, _ := json.Marshal(dev.State())
		return b, false, nil

	case wire.CmdPing:
		info, _ := dev.d.Info.Info()
		return mustJSON(map[string]any{"pong": true, "mode": "native", "host": info}), false, nil

	default:
		if dev.d.Router != nil {
			res, handled, err := dev.d.Router.HandleCommand(ctx, command, params)
			if handled {
				if err != nil {
					return nil, false, &device.CommandError{Code: wire.ErrInternal, Message: err.Error()}
				}
				return res, false, nil
			}
		}
		return nil, false, device.ErrUnsupported("native device does not implement " + command)
	}
}

func persistErrOr(timers TimersController, res json.RawMessage) (json.RawMessage, bool, *device.CommandError) {
	if perr := timers.PersistenceError(); perr != nil {
		return nil, true, &device.CommandError{Code: wire.ErrPersistence, Message: "timer persistence failed: " + perr.Error()}
	}
	return res, true, nil
}

func hardwareErr(err error) *device.CommandError {
	code := wire.ErrInternal
	if errors.Is(err, hal.ErrBusy) {
		code = wire.ErrBusy
	} else if errors.Is(err, adapters.ErrUnavailable) || errors.Is(err, adapters.ErrUnsupported) ||
		errors.Is(err, hal.ErrUnavailable) || errors.Is(err, hal.ErrUnsupported) {
		code = wire.ErrCommandUnsupported
	}
	return &device.CommandError{Code: code, Message: "hardware adapter: " + err.Error()}
}

// noSystemState — резервный адаптер системных метрик, когда хаб приложения
// не передал реальный (аппаратные метрики собирает YASS; см. client/hardware).
type noSystemState struct{}

func (noSystemState) Snapshot() (map[string]string, error) { return nil, adapters.ErrUnavailable }

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
