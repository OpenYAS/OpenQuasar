package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"openquasar/pkg/wire"
	"openquasar/server/internal/bus"
)

const (
	maxBatchDevices   = 32
	maxHAEventStreams = 16
)

type batchCommandResult struct {
	DeviceID  string          `json:"device_id"`
	Status    string          `json:"status"`
	RequestID string          `json:"request_id,omitempty"`
	HTTPCode  int             `json:"http_status"`
	Result    json.RawMessage `json:"result,omitempty"`
	ErrorCode string          `json:"error_code,omitempty"`
	Error     string          `json:"error,omitempty"`
}

func normalizeBatchTargets(rawIDs []string) ([]string, int, string, string) {
	if len(rawIDs) == 0 {
		return nil, http.StatusBadRequest, wire.ErrInvalidPayload, "device_ids must explicitly list 1..32 target devices"
	}
	seen := make(map[string]struct{}, len(rawIDs))
	targets := make([]string, 0, len(rawIDs))
	for _, raw := range rawIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			return nil, http.StatusBadRequest, wire.ErrInvalidPayload, "device_ids must not contain empty entries"
		}
		if _, dup := seen[id]; !dup {
			seen[id] = struct{}{}
			targets = append(targets, id)
		}
	}
	if len(targets) > maxBatchDevices {
		return nil, http.StatusBadRequest, wire.ErrInvalidPayload, "device_ids exceeds maximum batch size of 32"
	}
	return targets, 0, "", ""
}

func (s *Server) executeBatchCommand(
	ctx context.Context,
	rawIDs []string,
	command string,
	payload json.RawMessage,
	timeoutSec int,
) (int, string, string, map[string]any) {
	if code, errCode, msg := s.validateCommandEnvelope(command); code != 0 {
		return code, errCode, msg, nil
	}
	targets, code, errCode, msg := normalizeBatchTargets(rawIDs)
	if code != 0 {
		return code, errCode, msg, nil
	}
	timeout := s.deps.Cfg.CommandTimeoutDur()
	if timeoutSec > 0 && timeoutSec <= 120 {
		timeout = time.Duration(timeoutSec) * time.Second
	}

	results := make([]batchCommandResult, len(targets))
	var wg sync.WaitGroup
	for idx, devID := range targets {
		wg.Add(1)
		go func(i int, target string) {
			defer wg.Done()
			c, ec, em, out := s.dispatchDeviceCommand(ctx, target, "", command, payload, timeout)
			if c != 200 {
				results[i] = batchCommandResult{
					DeviceID:  target,
					Status:    wire.StatusError,
					HTTPCode:  c,
					ErrorCode: ec,
					Error:     em,
				}
				return
			}
			item := batchCommandResult{
				DeviceID: target,
				HTTPCode: 200,
			}
			if status, ok := out["status"].(string); ok {
				item.Status = status
			}
			if reqID, ok := out["request_id"].(string); ok {
				item.RequestID = reqID
			}
			if resRaw, ok := out["result"].(json.RawMessage); ok {
				item.Result = resRaw
			}
			if ec2, ok := out["error_code"].(string); ok {
				item.ErrorCode = ec2
			}
			if e, ok := out["error"].(string); ok {
				item.Error = e
			}
			results[i] = item
		}(idx, devID)
	}
	wg.Wait()

	return http.StatusOK, "", "", map[string]any{
		"command": command,
		"results": results,
	}
}

// postBatchCommand dispatches one Wire command concurrently to an explicit list
// of target device IDs without implicitly broadcasting to all devices.
func (s *Server) postBatchCommand(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DeviceIDs  []string        `json:"device_ids"`
		Command    string          `json:"command"`
		Payload    json.RawMessage `json:"payload"`
		TimeoutSec int             `json:"timeout_sec"`
	}
	if !s.decodeBody(w, r, &in) {
		return
	}
	code, errCode, msg, out := s.executeBatchCommand(r.Context(), in.DeviceIDs, in.Command, in.Payload, in.TimeoutSec)
	if code != http.StatusOK {
		failJSON(w, code, errCode, msg)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type haEntityDescriptor struct {
	Domain       string `json:"domain"`
	ObjectID     string `json:"object_id"`
	Name         string `json:"name"`
	Command      string `json:"command,omitempty"`
	StatePath    string `json:"state_path,omitempty"`
	Icon         string `json:"icon,omitempty"`
	Availability string `json:"availability"`
}

type haNormalizedState struct {
	Volume                 *int              `json:"volume,omitempty"`
	Muted                  *bool             `json:"muted,omitempty"`
	Playing                *bool             `json:"playing,omitempty"`
	MicMuted               *bool             `json:"mic_muted,omitempty"`
	TimersActive           int               `json:"timers_active"`
	AlarmRinging           bool              `json:"alarm_ringing"`
	MissedAlerts           int               `json:"missed_alerts,omitempty"`
	DisplayMode            string            `json:"display_mode,omitempty"`
	BatteryPercent         *int              `json:"battery_percent,omitempty"`
	BatteryStatus          string            `json:"battery_status,omitempty"`
	BatteryCharging        *bool             `json:"battery_charging,omitempty"`
	BatteryHealth          *int              `json:"battery_health_percent,omitempty"`
	BatteryCycles          *int              `json:"battery_cycle_count,omitempty"`
	BatteryIsPD            *bool             `json:"battery_is_pd,omitempty"`
	BatteryPDProto         string            `json:"battery_pd_protocol,omitempty"`
	MediaSource            string            `json:"media_source,omitempty"`
	VoiceProvider          string            `json:"voice_provider,omitempty"`
	AssistantMode          string            `json:"assistant_mode,omitempty"`
	VoiceMode              string            `json:"voice_mode,omitempty"`
	ASRStatus              string            `json:"asr_status,omitempty"`
	TTSStatus              string            `json:"tts_status,omitempty"`
	VoiceLastPostMs        *float64          `json:"voice_last_post_speech_ms,omitempty"`
	MultiroomRole          string            `json:"multiroom_role,omitempty"`
	MultiroomEncrypted     *bool             `json:"multiroom_encrypted,omitempty"`
	MultiroomExperimental  *bool             `json:"multiroom_experimental,omitempty"`
	MultiroomSyncConverged *bool             `json:"multiroom_sync_converged,omitempty"`
	MultiroomSyncOffsetUs  string            `json:"multiroom_sync_offset_us,omitempty"`
	Track                  map[string]string `json:"track,omitempty"`
}

type haGroupDescriptor struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	DeviceIDs  []string `json:"device_ids"`
	CommandURL string   `json:"command_url"`
}

type haDeviceDescriptor struct {
	ID           string               `json:"id"`
	Name         string               `json:"name"`
	Model        string               `json:"model,omitempty"`
	Platform     string               `json:"platform,omitempty"`
	Online       bool                 `json:"online"`
	Capabilities map[string]bool      `json:"capabilities,omitempty"`
	State        haNormalizedState    `json:"state"`
	Entities     []haEntityDescriptor `json:"entities"`
}

func (s *Server) collectHADescriptors() ([]haDeviceDescriptor, []haGroupDescriptor) {
	list := s.deps.Reg.List()
	devices := make([]haDeviceDescriptor, 0, len(list))

	for _, d := range list {
		avail := "offline"
		if d.Online {
			avail = "online"
		}
		norm := haNormalizedState{}
		if len(d.State) > 0 {
			var parsed wire.DeviceState
			if err := json.Unmarshal(d.State, &parsed); err == nil {
				norm = haNormalizedFromWire(&parsed)
			}
		}

		label := d.Name
		if label == "" {
			label = d.ID
		}
		entities := []haEntityDescriptor{
			{
				Domain: "binary_sensor", ObjectID: d.ID + "_online", Name: label + " Online",
				StatePath: "online", Availability: avail,
			},
		}
		if d.Capabilities[wire.CapAudioVolume] || d.Capabilities[wire.CapAudioPlayback] {
			entities = append(entities, haEntityDescriptor{
				Domain: "media_player", ObjectID: d.ID + "_player", Name: label,
				Command: wire.CmdVolumeSet, StatePath: "state", Availability: avail,
			})
		}
		if d.Capabilities[wire.CapLED] {
			entities = append(entities, haEntityDescriptor{
				Domain: "light", ObjectID: d.ID + "_led", Name: label + " LED",
				Command: wire.CmdLEDSetRGB, Availability: avail,
			})
		}
		if d.Capabilities[wire.CapDisplayText] {
			entities = append(entities, haEntityDescriptor{
				Domain: "text", ObjectID: d.ID + "_display", Name: label + " Display",
				Command: wire.CmdDisplaySetText, Availability: avail,
			})
		}
		if d.Capabilities[wire.CapTimers] {
			entities = append(entities,
				haEntityDescriptor{
					Domain: "sensor", ObjectID: d.ID + "_timers", Name: label + " Active Timers",
					StatePath: "state.timers_active", Availability: avail,
				},
				haEntityDescriptor{
					Domain: "binary_sensor", ObjectID: d.ID + "_alarm_ringing", Name: label + " Alarm Ringing",
					StatePath: "state.alarm_ringing", Availability: avail,
				},
			)
		}
		if norm.MicMuted != nil {
			entities = append(entities, haEntityDescriptor{
				Domain: "binary_sensor", ObjectID: d.ID + "_mic_muted", Name: label + " Mic Muted",
				StatePath: "state.mic_muted", Availability: avail,
			})
		}
		if norm.BatteryPercent != nil {
			entities = append(entities, haEntityDescriptor{
				Domain: "sensor", ObjectID: d.ID + "_battery", Name: label + " Battery",
				StatePath: "state.battery_percent", Availability: avail,
			})
		}
		if norm.BatteryStatus != "" {
			entities = append(entities, haEntityDescriptor{
				Domain: "sensor", ObjectID: d.ID + "_battery_status", Name: label + " Battery Status",
				StatePath: "state.battery_status", Availability: avail,
			})
		}
		if norm.BatteryCharging != nil {
			entities = append(entities, haEntityDescriptor{
				Domain: "binary_sensor", ObjectID: d.ID + "_battery_charging", Name: label + " Battery Charging",
				StatePath: "state.battery_charging", Availability: avail,
			})
		}
		if norm.BatteryHealth != nil {
			entities = append(entities, haEntityDescriptor{
				Domain: "sensor", ObjectID: d.ID + "_battery_health", Name: label + " Battery Health",
				StatePath: "state.battery_health_percent", Availability: avail,
			})
		}
		if norm.BatteryCycles != nil {
			entities = append(entities, haEntityDescriptor{
				Domain: "sensor", ObjectID: d.ID + "_battery_cycles", Name: label + " Battery Cycles",
				StatePath: "state.battery_cycle_count", Availability: avail,
			})
		}
		if norm.BatteryIsPD != nil {
			entities = append(entities, haEntityDescriptor{
				Domain: "binary_sensor", ObjectID: d.ID + "_battery_pd", Name: label + " USB PD Active",
				StatePath: "state.battery_is_pd", Availability: avail,
			})
		}
		if norm.VoiceMode != "" {
			entities = append(entities, haEntityDescriptor{
				Domain: "sensor", ObjectID: d.ID + "_voice_mode", Name: label + " Voice Mode",
				StatePath: "state.voice_mode", Availability: avail,
			})
		}
		if norm.ASRStatus != "" {
			entities = append(entities, haEntityDescriptor{
				Domain: "sensor", ObjectID: d.ID + "_asr_status", Name: label + " ASR Status",
				StatePath: "state.asr_status", Availability: avail,
			})
		}
		if norm.TTSStatus != "" {
			entities = append(entities, haEntityDescriptor{
				Domain: "sensor", ObjectID: d.ID + "_tts_status", Name: label + " TTS Status",
				StatePath: "state.tts_status", Availability: avail,
			})
		}
		if norm.MediaSource != "" {
			entities = append(entities, haEntityDescriptor{
				Domain: "sensor", ObjectID: d.ID + "_media_source", Name: label + " Media Source",
				StatePath: "state.media_source", Availability: avail,
			})
		}
		if d.Capabilities[wire.CapMultiroom] || norm.MultiroomRole != "" {
			entities = append(entities, haEntityDescriptor{
				Domain: "sensor", ObjectID: d.ID + "_multiroom_role", Name: label + " Multiroom Role (Experimental)",
				StatePath: "state.multiroom_role", Availability: avail,
			})
			if norm.MultiroomEncrypted != nil {
				entities = append(entities, haEntityDescriptor{
					Domain: "binary_sensor", ObjectID: d.ID + "_multiroom_encrypted", Name: label + " Multiroom Encrypted",
					StatePath: "state.multiroom_encrypted", Availability: avail,
				})
			}
		}

		devices = append(devices, haDeviceDescriptor{
			ID: d.ID, Name: label, Model: d.Model, Platform: d.Platform,
			Online: d.Online, Capabilities: d.Capabilities, State: norm, Entities: entities,
		})
	}

	var groups []haGroupDescriptor
	if s.deps.Store != nil {
		if recs, err := s.deps.Store.ListDeviceGroups(); err == nil {
			groups = make([]haGroupDescriptor, 0, len(recs))
			for _, g := range recs {
				groups = append(groups, haGroupDescriptor{
					ID:         g.ID,
					Name:       g.Name,
					DeviceIDs:  g.DeviceIDs,
					CommandURL: "/api/v1/groups/" + g.ID + "/commands",
				})
			}
		}
	}
	return devices, groups
}

// homeAssistantDiscovery exposes capability-backed Home Assistant integration
// descriptors and normalized device state snapshots without proprietary dependencies.
func (s *Server) homeAssistantDiscovery(w http.ResponseWriter, r *http.Request) {
	devices, groups := s.collectHADescriptors()
	writeJSON(w, http.StatusOK, map[string]any{
		"integration":        "openquasar_rest",
		"protocol":           "openquasar.v1",
		"auth":               "Bearer <ADMIN_KEY>",
		"command_url":        "/api/v1/devices/{id}/commands",
		"batch_url":          "/api/v1/commands/batch",
		"state_poll_url":     "/api/v1/integrations/homeassistant",
		"events_stream_url":  "/api/v1/integrations/homeassistant/events",
		"config_yaml_url":    "/api/v1/integrations/homeassistant/config",
		"mqtt_discovery_url": "/api/v1/integrations/homeassistant/mqtt",
		"services_url":       "/api/v1/integrations/homeassistant/services",
		"devices":            devices,
		"groups":             groups,
		"supported_batch":    []string{wire.CmdVolumeSet, wire.CmdAudioSetMute, wire.CmdPlaybackPause, wire.CmdPlaybackStop, wire.CmdLEDSetRGB, wire.CmdDisplayClear, wire.CmdTimerControl},
	})
}

type haMQTTDiscoveryItem struct {
	Component      string         `json:"component"`
	DiscoveryTopic string         `json:"discovery_topic"`
	Payload        map[string]any `json:"payload"`
}

// homeAssistantMQTTDiscovery returns Home Assistant MQTT Discovery config
// topics/payloads gated by confirmed device capabilities (zero credentials).
func (s *Server) homeAssistantMQTTDiscovery(w http.ResponseWriter, r *http.Request) {
	prefix := strings.Trim(strings.TrimSpace(r.URL.Query().Get("prefix")), "/")
	if prefix == "" {
		prefix = "homeassistant"
	}
	devices, _ := s.collectHADescriptors()
	var items []haMQTTDiscoveryItem
	for _, d := range devices {
		slug := haSafeSlug(d.ID)
		devMeta := map[string]any{
			"identifiers":  []string{"openquasar_" + slug},
			"name":         d.Name,
			"model":        d.Model,
			"manufacturer": "OpenQuasar",
		}
		availTopic := "openquasar/devices/" + slug + "/availability"
		stateTopic := "openquasar/devices/" + slug + "/state"
		cmdTopic := "openquasar/devices/" + slug + "/command"

		items = append(items, haMQTTDiscoveryItem{
			Component:      "binary_sensor",
			DiscoveryTopic: fmt.Sprintf("%s/binary_sensor/openquasar_%s_online/config", prefix, slug),
			Payload: map[string]any{
				"name": d.Name + " Online", "unique_id": "openquasar_" + slug + "_online",
				"device_class": "connectivity", "state_topic": availTopic,
				"payload_on": "online", "payload_off": "offline", "device": devMeta,
			},
		})
		if d.Capabilities[wire.CapAudioVolume] {
			items = append(items,
				haMQTTDiscoveryItem{
					Component:      "number",
					DiscoveryTopic: fmt.Sprintf("%s/number/openquasar_%s_volume/config", prefix, slug),
					Payload: map[string]any{
						"name": d.Name + " Volume", "unique_id": "openquasar_" + slug + "_volume",
						"min": 0, "max": 100, "step": 5, "unit_of_measurement": "%",
						"state_topic": stateTopic, "value_template": "{{ value_json.volume }}",
						"command_topic": cmdTopic + "/volume", "availability_topic": availTopic, "device": devMeta,
					},
				},
				haMQTTDiscoveryItem{
					Component:      "switch",
					DiscoveryTopic: fmt.Sprintf("%s/switch/openquasar_%s_mute/config", prefix, slug),
					Payload: map[string]any{
						"name": d.Name + " Mute", "unique_id": "openquasar_" + slug + "_mute",
						"state_topic": stateTopic, "value_template": "{{ value_json.muted }}",
						"command_topic": cmdTopic + "/mute", "availability_topic": availTopic, "device": devMeta,
					},
				},
			)
		}
		if d.Capabilities[wire.CapAudioPlayback] {
			items = append(items, haMQTTDiscoveryItem{
				Component:      "binary_sensor",
				DiscoveryTopic: fmt.Sprintf("%s/binary_sensor/openquasar_%s_playing/config", prefix, slug),
				Payload: map[string]any{
					"name": d.Name + " Playing", "unique_id": "openquasar_" + slug + "_playing",
					"state_topic": stateTopic, "value_template": "{{ value_json.playing }}",
					"availability_topic": availTopic, "device": devMeta,
				},
			})
		}
		if d.Capabilities[wire.CapTimers] {
			items = append(items, haMQTTDiscoveryItem{
				Component:      "sensor",
				DiscoveryTopic: fmt.Sprintf("%s/sensor/openquasar_%s_timers/config", prefix, slug),
				Payload: map[string]any{
					"name": d.Name + " Active Timers", "unique_id": "openquasar_" + slug + "_timers",
					"state_topic": stateTopic, "value_template": "{{ value_json.timers_active }}",
					"availability_topic": availTopic, "device": devMeta,
				},
			})
		}
		if d.State.BatteryPercent != nil {
			items = append(items, haMQTTDiscoveryItem{
				Component:      "sensor",
				DiscoveryTopic: fmt.Sprintf("%s/sensor/openquasar_%s_battery/config", prefix, slug),
				Payload: map[string]any{
					"name": d.Name + " Battery", "unique_id": "openquasar_" + slug + "_battery",
					"device_class": "battery", "unit_of_measurement": "%",
					"state_topic": stateTopic, "value_template": "{{ value_json.battery_percent }}",
					"availability_topic": availTopic, "device": devMeta,
				},
			})
		}
		if d.State.BatteryStatus != "" {
			items = append(items, haMQTTDiscoveryItem{
				Component:      "sensor",
				DiscoveryTopic: fmt.Sprintf("%s/sensor/openquasar_%s_battery_status/config", prefix, slug),
				Payload: map[string]any{
					"name": d.Name + " Battery Status", "unique_id": "openquasar_" + slug + "_battery_status",
					"state_topic": stateTopic, "value_template": "{{ value_json.battery_status }}",
					"availability_topic": availTopic, "device": devMeta,
				},
			})
		}
		if d.State.BatteryCharging != nil {
			items = append(items, haMQTTDiscoveryItem{
				Component:      "binary_sensor",
				DiscoveryTopic: fmt.Sprintf("%s/binary_sensor/openquasar_%s_battery_charging/config", prefix, slug),
				Payload: map[string]any{
					"name": d.Name + " Battery Charging", "unique_id": "openquasar_" + slug + "_battery_charging",
					"device_class": "battery_charging",
					"state_topic":  stateTopic, "value_template": "{{ value_json.battery_charging }}",
					"availability_topic": availTopic, "device": devMeta,
				},
			})
		}
		if d.State.BatteryHealth != nil {
			items = append(items, haMQTTDiscoveryItem{
				Component:      "sensor",
				DiscoveryTopic: fmt.Sprintf("%s/sensor/openquasar_%s_battery_health/config", prefix, slug),
				Payload: map[string]any{
					"name": d.Name + " Battery Health", "unique_id": "openquasar_" + slug + "_battery_health",
					"unit_of_measurement": "%",
					"state_topic":         stateTopic, "value_template": "{{ value_json.battery_health_percent }}",
					"availability_topic": availTopic, "device": devMeta,
				},
			})
		}
		if d.State.VoiceMode != "" {
			items = append(items, haMQTTDiscoveryItem{
				Component:      "sensor",
				DiscoveryTopic: fmt.Sprintf("%s/sensor/openquasar_%s_voice_mode/config", prefix, slug),
				Payload: map[string]any{
					"name": d.Name + " Voice Mode", "unique_id": "openquasar_" + slug + "_voice_mode",
					"state_topic": stateTopic, "value_template": "{{ value_json.voice_mode }}",
					"availability_topic": availTopic, "device": devMeta,
				},
			})
		}
		if d.State.ASRStatus != "" {
			items = append(items, haMQTTDiscoveryItem{
				Component:      "sensor",
				DiscoveryTopic: fmt.Sprintf("%s/sensor/openquasar_%s_asr_status/config", prefix, slug),
				Payload: map[string]any{
					"name": d.Name + " ASR Status", "unique_id": "openquasar_" + slug + "_asr_status",
					"state_topic": stateTopic, "value_template": "{{ value_json.asr_status }}",
					"availability_topic": availTopic, "device": devMeta,
				},
			})
		}
		if d.State.TTSStatus != "" {
			items = append(items, haMQTTDiscoveryItem{
				Component:      "sensor",
				DiscoveryTopic: fmt.Sprintf("%s/sensor/openquasar_%s_tts_status/config", prefix, slug),
				Payload: map[string]any{
					"name": d.Name + " TTS Status", "unique_id": "openquasar_" + slug + "_tts_status",
					"state_topic": stateTopic, "value_template": "{{ value_json.tts_status }}",
					"availability_topic": availTopic, "device": devMeta,
				},
			})
		}
		if d.State.MediaSource != "" {
			items = append(items, haMQTTDiscoveryItem{
				Component:      "sensor",
				DiscoveryTopic: fmt.Sprintf("%s/sensor/openquasar_%s_media_source/config", prefix, slug),
				Payload: map[string]any{
					"name": d.Name + " Media Source", "unique_id": "openquasar_" + slug + "_media_source",
					"state_topic": stateTopic, "value_template": "{{ value_json.media_source }}",
					"availability_topic": availTopic, "device": devMeta,
				},
			})
		}
		if d.Capabilities[wire.CapMultiroom] || d.State.MultiroomRole != "" {
			items = append(items, haMQTTDiscoveryItem{
				Component:      "sensor",
				DiscoveryTopic: fmt.Sprintf("%s/sensor/openquasar_%s_multiroom_role/config", prefix, slug),
				Payload: map[string]any{
					"name": d.Name + " Multiroom Role (Experimental)", "unique_id": "openquasar_" + slug + "_multiroom_role",
					"state_topic": stateTopic, "value_template": "{{ value_json.multiroom_role }}",
					"availability_topic": availTopic, "device": devMeta,
				},
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"prefix":  prefix,
		"count":   len(items),
		"entries": items,
	})
}

// homeAssistantService translates normalized Home Assistant service invocations
// (volume_set, volume_mute, media_pause, media_stop, media_play, led_set_rgb)
// into capability-checked device or group Wire commands.
func (s *Server) homeAssistantService(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DeviceID string          `json:"device_id,omitempty"`
		GroupID  string          `json:"group_id,omitempty"`
		Service  string          `json:"service"`
		Data     json.RawMessage `json:"data,omitempty"`
	}
	if !s.decodeBody(w, r, &in) {
		return
	}
	var cmd string
	var payload json.RawMessage
	switch strings.TrimSpace(in.Service) {
	case "volume_set":
		cmd = wire.CmdVolumeSet
		payload = in.Data
	case "volume_mute":
		cmd = wire.CmdAudioSetMute
		payload = in.Data
	case "media_pause":
		cmd = wire.CmdPlaybackPause
	case "media_stop":
		cmd = wire.CmdPlaybackStop
	case "media_play", "media_play_pause":
		cmd = wire.CmdPlaybackPlay
	case "media_next_track":
		cmd = wire.CmdPlaybackNext
	case "media_previous_track":
		cmd = wire.CmdPlaybackPrev
	case "led_set_rgb":
		cmd = wire.CmdLEDSetRGB
		payload = in.Data
	case "display_clear":
		cmd = wire.CmdDisplayClear
	default:
		failJSON(w, http.StatusBadRequest, wire.ErrInvalidPayload, "unsupported Home Assistant service")
		return
	}
	if len(payload) == 0 {
		payload = json.RawMessage("{}")
	}

	if gID := strings.TrimSpace(in.GroupID); gID != "" {
		rec, ok, err := s.deps.Store.GetDeviceGroup(gID)
		if err != nil {
			failJSON(w, http.StatusInternalServerError, wire.ErrInternal, "failed to load group")
			return
		}
		if !ok {
			failJSON(w, http.StatusNotFound, wire.ErrUnknownDevice, "group not found")
			return
		}
		httpCode, errCode, msg, out := s.executeGroupBatch(r.Context(), rec, cmd, payload, 0, true)
		if httpCode != http.StatusOK {
			failJSON(w, httpCode, errCode, msg)
			return
		}
		writeJSON(w, http.StatusOK, out)
		return
	}

	dID := strings.TrimSpace(in.DeviceID)
	if dID == "" {
		failJSON(w, http.StatusBadRequest, wire.ErrInvalidPayload, "device_id or group_id is required")
		return
	}
	code, errCode, msg, out := s.dispatchDeviceCommand(r.Context(), dID, "", cmd, payload, s.deps.Cfg.CommandTimeoutDur())
	if code != http.StatusOK {
		failJSON(w, code, errCode, msg)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func haSafeSlug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	res := strings.Trim(b.String(), "_")
	if res == "" {
		return "device"
	}
	return res
}

func haDeviceSelector(deviceID string) string {
	return fmt.Sprintf("(value_json.devices | selectattr('id', 'equalto', %s) | list | first | default({}))", strconv.Quote(deviceID))
}

func renderHomeAssistantYAML(devices []haDeviceDescriptor, groups []haGroupDescriptor) string {
	var b strings.Builder
	b.WriteString("# OpenQuasar Home Assistant REST integration (non-secret template)\n")
	b.WriteString("# Set `openquasar_admin_key` in Home Assistant secrets.yaml and replace <OPENQUASAR_SERVER_URL>.\n")
	b.WriteString("rest:\n")
	b.WriteString("  - resource: \"<OPENQUASAR_SERVER_URL>/api/v1/integrations/homeassistant\"\n")
	b.WriteString("    scan_interval: 15\n")
	b.WriteString("    headers:\n")
	b.WriteString("      Authorization: !secret openquasar_admin_key\n")
	if len(devices) > 0 {
		var sensors strings.Builder
		for _, d := range devices {
			slug := haSafeSlug(d.ID)
			sel := haDeviceSelector(d.ID)
			if d.Capabilities[wire.CapAudioVolume] {
				sensors.WriteString(fmt.Sprintf("      - name: %s\n", strconv.Quote(d.Name+" Volume")))
				sensors.WriteString(fmt.Sprintf("        unique_id: %s\n", strconv.Quote("openquasar_"+slug+"_volume")))
				sensors.WriteString("        unit_of_measurement: \"%\"\n")
				sensors.WriteString("        value_template: >-\n")
				sensors.WriteString("          {% set d = " + sel + " %}\n")
				sensors.WriteString("          {{ (d.get('state') or {}).get('volume', '') }}\n")
			}
			if d.Capabilities[wire.CapTimers] {
				sensors.WriteString(fmt.Sprintf("      - name: %s\n", strconv.Quote(d.Name+" Active Timers")))
				sensors.WriteString(fmt.Sprintf("        unique_id: %s\n", strconv.Quote("openquasar_"+slug+"_timers")))
				sensors.WriteString("        value_template: >-\n")
				sensors.WriteString("          {% set d = " + sel + " %}\n")
				sensors.WriteString("          {{ (d.get('state') or {}).get('timers_active', 0) }}\n")
			}
		}
		if sensors.Len() > 0 {
			b.WriteString("    sensor:\n")
			b.WriteString(sensors.String())
		}

		b.WriteString("    binary_sensor:\n")
		for _, d := range devices {
			slug := haSafeSlug(d.ID)
			sel := haDeviceSelector(d.ID)
			b.WriteString(fmt.Sprintf("      - name: %s\n", strconv.Quote(d.Name+" Online")))
			b.WriteString(fmt.Sprintf("        unique_id: %s\n", strconv.Quote("openquasar_"+slug+"_online")))
			b.WriteString("        device_class: connectivity\n")
			b.WriteString("        value_template: >-\n")
			b.WriteString("          {% set d = " + sel + " %}\n")
			b.WriteString("          {{ d.get('online', false) }}\n")
			if d.Capabilities[wire.CapAudioPlayback] {
				b.WriteString(fmt.Sprintf("      - name: %s\n", strconv.Quote(d.Name+" Playing")))
				b.WriteString(fmt.Sprintf("        unique_id: %s\n", strconv.Quote("openquasar_"+slug+"_playing")))
				b.WriteString("        value_template: >-\n")
				b.WriteString("          {% set d = " + sel + " %}\n")
				b.WriteString("          {{ (d.get('state') or {}).get('playing', false) }}\n")
			}
			if d.Capabilities[wire.CapTimers] {
				b.WriteString(fmt.Sprintf("      - name: %s\n", strconv.Quote(d.Name+" Alarm Ringing")))
				b.WriteString(fmt.Sprintf("        unique_id: %s\n", strconv.Quote("openquasar_"+slug+"_alarm")))
				b.WriteString("        device_class: sound\n")
				b.WriteString("        value_template: >-\n")
				b.WriteString("          {% set d = " + sel + " %}\n")
				b.WriteString("          {{ (d.get('state') or {}).get('alarm_ringing', false) }}\n")
			}
			if d.State.MicMuted != nil {
				b.WriteString(fmt.Sprintf("      - name: %s\n", strconv.Quote(d.Name+" Microphone Muted")))
				b.WriteString(fmt.Sprintf("        unique_id: %s\n", strconv.Quote("openquasar_"+slug+"_mic_muted")))
				b.WriteString("        value_template: >-\n")
				b.WriteString("          {% set d = " + sel + " %}\n")
				b.WriteString("          {{ (d.get('state') or {}).get('mic_muted', false) }}\n")
			}
		}
	}
	b.WriteString("\nrest_command:\n")
	b.WriteString("  openquasar_device_command:\n")
	b.WriteString("    url: \"<OPENQUASAR_SERVER_URL>/api/v1/devices/{{ device_id }}/commands\"\n")
	b.WriteString("    method: POST\n")
	b.WriteString("    headers:\n")
	b.WriteString("      Authorization: !secret openquasar_admin_key\n")
	b.WriteString("      Content-Type: \"application/json\"\n")
	b.WriteString("    payload: '{\"command\": {{ command | tojson }}, \"payload\": {{ payload | default({}) | tojson }}}'\n")
	if len(groups) > 0 {
		b.WriteString("  openquasar_group_command:\n")
		b.WriteString("    url: \"<OPENQUASAR_SERVER_URL>/api/v1/groups/{{ group_id }}/commands\"\n")
		b.WriteString("    method: POST\n")
		b.WriteString("    headers:\n")
		b.WriteString("      Authorization: !secret openquasar_admin_key\n")
		b.WriteString("      Content-Type: \"application/json\"\n")
		b.WriteString("    payload: '{\"command\": {{ command | tojson }}, \"payload\": {{ payload | default({}) | tojson }}}'\n")
	}
	return b.String()
}

func (s *Server) homeAssistantConfig(w http.ResponseWriter, r *http.Request) {
	devices, groups := s.collectHADescriptors()
	yml := renderHomeAssistantYAML(devices, groups)
	if strings.EqualFold(r.URL.Query().Get("format"), "json") || strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeJSON(w, http.StatusOK, map[string]any{
			"format":       "yaml",
			"yaml":         yml,
			"device_count": len(devices),
			"group_count":  len(groups),
		})
		return
	}
	w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(yml))
}

func writeSSEFrame(w http.ResponseWriter, flusher http.Flusher, id, event string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if id != "" {
		if _, err := fmt.Fprintf(w, "id: %s\n", id); err != nil {
			return err
		}
	}
	if event != "" {
		if _, err := fmt.Fprintf(w, "event: %s\n", event); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
		return err
	}
	if flusher != nil {
		flusher.Flush()
	}
	return nil
}

func sanitizeHAEvent(ev bus.Event) (bus.Event, bool) {
	switch ev.Type {
	case "device.online", "device.offline":
		safe := ev
		if m, ok := ev.Data.(map[string]any); ok {
			out := make(map[string]any, 1)
			if reason, ok := m["reason"].(string); ok && reason != "" {
				out["reason"] = reason
			}
			safe.Data = out
		} else {
			safe.Data = nil
		}
		return safe, true
	case "state.updated":
		safe := ev
		safe.Data = nil
		if m, ok := ev.Data.(map[string]any); ok {
			out := map[string]any{}
			if st, ok := m["state"].(*wire.DeviceState); ok && st != nil {
				out["state"] = haNormalizedFromWire(st)
			} else if stVal, ok := m["state"].(wire.DeviceState); ok {
				out["state"] = haNormalizedFromWire(&stVal)
			}
			if len(out) > 0 {
				safe.Data = out
			}
		}
		return safe, true
	case "command.sent", "command.completed", "command.failed":
		safe := ev
		if m, ok := ev.Data.(map[string]any); ok {
			if cmd, ok := m["command"].(string); ok && strings.HasPrefix(cmd, "settings.") {
				return bus.Event{}, false
			}
			out := map[string]any{}
			for _, k := range []string{"request_id", "command", "error", "error_code"} {
				if v, ok := m[k]; ok {
					out[k] = v
				}
			}
			safe.Data = out
		} else {
			safe.Data = nil
		}
		return safe, true
	default:
		return bus.Event{}, false
	}
}

func haNormalizedFromWire(st *wire.DeviceState) haNormalizedState {
	norm := haNormalizedState{
		Volume:  st.Volume,
		Muted:   st.Muted,
		Playing: st.Playing,
	}
	if st.Track != nil {
		norm.Track = map[string]string{}
		for _, k := range []string{"title", "artist", "album", "provider"} {
			if v := strings.TrimSpace(st.Track[k]); v != "" {
				norm.Track[k] = v
			}
		}
		if src := strings.TrimSpace(st.Track["provider"]); src != "" {
			norm.MediaSource = src
		}
		if len(norm.Track) == 0 {
			norm.Track = nil
		}
	}
	if st.Battery != nil {
		if st.Battery.CapacityPercent != nil && *st.Battery.CapacityPercent >= 0 && *st.Battery.CapacityPercent <= 100 {
			pct := *st.Battery.CapacityPercent
			norm.BatteryPercent = &pct
		}
		norm.BatteryStatus = strings.TrimSpace(st.Battery.Status)
		if st.Battery.HealthPercent != nil && *st.Battery.HealthPercent >= 0 && *st.Battery.HealthPercent <= 100 {
			h := *st.Battery.HealthPercent
			norm.BatteryHealth = &h
		}
		if st.Battery.CycleCount != nil && *st.Battery.CycleCount >= 0 {
			cyc := *st.Battery.CycleCount
			norm.BatteryCycles = &cyc
		}
		if st.Battery.IsPD != nil {
			pd := *st.Battery.IsPD
			norm.BatteryIsPD = &pd
		}
		norm.BatteryPDProto = strings.TrimSpace(st.Battery.PDProtocol)
	}
	if st.Extra != nil {
		if v := strings.TrimSpace(st.Extra["mic_muted"]); v != "" {
			bVal := v == "true" || v == "1"
			norm.MicMuted = &bVal
		}
		if v := strings.TrimSpace(st.Extra["timers_active"]); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				norm.TimersActive = n
			}
		}
		norm.AlarmRinging = st.Extra["alarm_ringing"] == "true" || st.Extra["alarm_ringing"] == "1"
		if v := strings.TrimSpace(st.Extra["missed_alerts"]); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				norm.MissedAlerts = n
			}
		}
		norm.DisplayMode = strings.TrimSpace(st.Extra["display_mode"])
		if norm.BatteryPercent == nil {
			if v := strings.TrimSpace(st.Extra["battery_percent"]); v != "" {
				if pct, err := strconv.Atoi(v); err == nil && pct >= 0 && pct <= 100 {
					norm.BatteryPercent = &pct
				}
			}
		}
		if norm.BatteryStatus == "" {
			norm.BatteryStatus = strings.TrimSpace(st.Extra["battery_status"])
		}
		if norm.BatteryHealth == nil {
			if v := strings.TrimSpace(st.Extra["battery_health_percent"]); v != "" {
				if h, err := strconv.Atoi(v); err == nil && h >= 0 && h <= 100 {
					norm.BatteryHealth = &h
				}
			}
		}
		if norm.BatteryCycles == nil {
			if v := strings.TrimSpace(st.Extra["battery_cycle_count"]); v != "" {
				if cyc, err := strconv.Atoi(v); err == nil && cyc >= 0 {
					norm.BatteryCycles = &cyc
				}
			}
		}
		if norm.BatteryIsPD == nil {
			if v := strings.TrimSpace(st.Extra["battery_is_pd"]); v != "" {
				pd := v == "true" || v == "1"
				norm.BatteryIsPD = &pd
			}
		}
		if norm.BatteryPDProto == "" {
			norm.BatteryPDProto = strings.TrimSpace(st.Extra["battery_pd_protocol"])
		}
		if norm.MediaSource == "" {
			norm.MediaSource = strings.TrimSpace(st.Extra["media_source"])
		}
		norm.VoiceProvider = strings.TrimSpace(st.Extra["voice_provider"])
		norm.AssistantMode = strings.TrimSpace(st.Extra["assistant_mode"])
		if norm.AssistantMode != "" {
			norm.VoiceMode = norm.AssistantMode
		} else {
			norm.VoiceMode = norm.VoiceProvider
		}
		if s := strings.TrimSpace(st.Extra["asr_status"]); s != "" {
			norm.ASRStatus = s
		} else if p := strings.TrimSpace(st.Extra["asr_provider"]); p != "" {
			norm.ASRStatus = p
		}
		if s := strings.TrimSpace(st.Extra["tts_status"]); s != "" {
			norm.TTSStatus = s
		} else if p := strings.TrimSpace(st.Extra["tts_provider"]); p != "" {
			norm.TTSStatus = p
		}
		if v := strings.TrimSpace(st.Extra["voice_last_turn_post_speech_ms"]); v != "" {
			if f, err := strconv.ParseFloat(v, 64); err == nil && f >= 0 {
				norm.VoiceLastPostMs = &f
			}
		}
		norm.MultiroomRole = strings.TrimSpace(st.Extra["multiroom_role"])
		if v := strings.TrimSpace(st.Extra["multiroom_payload_encrypted"]); v != "" {
			bVal := v == "true" || v == "1"
			norm.MultiroomEncrypted = &bVal
		}
		if v := strings.TrimSpace(st.Extra["multiroom_experimental"]); v != "" {
			bVal := v == "true" || v == "1"
			norm.MultiroomExperimental = &bVal
		}
		if v := strings.TrimSpace(st.Extra["multiroom_sync_converged"]); v != "" {
			bVal := v == "true" || v == "1"
			norm.MultiroomSyncConverged = &bVal
		}
		norm.MultiroomSyncOffsetUs = strings.TrimSpace(st.Extra["multiroom_sync_offset_us"])
	}
	if norm.BatteryStatus != "" {
		lower := strings.ToLower(norm.BatteryStatus)
		if strings.Contains(lower, "discharg") || strings.Contains(lower, "not charging") {
			b := false
			norm.BatteryCharging = &b
		} else if strings.Contains(lower, "charg") || lower == "full" {
			b := true
			norm.BatteryCharging = &b
		}
	}
	return norm
}

func (s *Server) homeAssistantEvents(w http.ResponseWriter, r *http.Request) {
	if s.deps.Bus == nil {
		failJSON(w, http.StatusServiceUnavailable, wire.ErrInternal, "event bus unavailable")
		return
	}

	var since int64
	sinceRaw := strings.TrimSpace(r.URL.Query().Get("since"))
	if sinceRaw == "" {
		sinceRaw = strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	}
	if sinceRaw != "" {
		parsed, err := strconv.ParseInt(sinceRaw, 10, 64)
		if err != nil || parsed < 0 {
			failJSON(w, http.StatusBadRequest, wire.ErrInvalidPayload, "invalid since sequence")
			return
		}
		since = parsed
	}

	if s.haEventStreams.Add(1) > maxHAEventStreams {
		s.haEventStreams.Add(-1)
		failJSON(w, http.StatusTooManyRequests, "rate_limited", "too many concurrent Home Assistant event streams")
		return
	}
	defer s.haEventStreams.Add(-1)

	ch, unsub := s.deps.Bus.Subscribe()
	defer unsub()

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}

	devices, groups := s.collectHADescriptors()
	latestSeq := s.deps.Bus.LatestSeq()
	resyncNeeded := false
	if since > 0 && since < latestSeq {
		hist := s.deps.Bus.History(since)
		if len(hist) == 0 || hist[0].Seq > since+1 {
			resyncNeeded = true
		}
	}
	snapPayload := map[string]any{
		"latest_seq": latestSeq,
		"devices":    devices,
		"groups":     groups,
	}
	if resyncNeeded {
		snapPayload["resync_required"] = true
	}
	if err := writeSSEFrame(w, flusher, strconv.FormatInt(latestSeq, 10), "snapshot", snapPayload); err != nil {
		return
	}

	// Snapshot already reflects state through latestSeq; enforce strictly
	// monotonic strictly increasing sequences across all live SSE frames.
	lastSentSeq := latestSeq

	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()

	emitBusEvent := func(ev bus.Event) bool {
		if ev.Seq <= lastSentSeq {
			return true
		}
		safeEv, ok := sanitizeHAEvent(ev)
		if !ok {
			return true
		}
		if err := writeSSEFrame(w, flusher, strconv.FormatInt(safeEv.Seq, 10), safeEv.Type, safeEv); err != nil {
			return false
		}
		lastSentSeq = safeEv.Seq
		return true
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		case ev, ok := <-ch:
			if !ok {
				_ = writeSSEFrame(w, flusher, "", "resync", map[string]any{
					"resync_required": true,
					"reason":          "stream_overflow",
					"latest_seq":      s.deps.Bus.LatestSeq(),
				})
				return
			}
			if !emitBusEvent(ev) {
				return
			}
		}
	}
}
