package app

import (
	"encoding/json"
	"fmt"
	"log"
	"time"

	"openquasar/client/internal/settings"
	"openquasar/client/pkg/aigateway"
	"openquasar/client/pkg/alice"
	"openquasar/client/pkg/clientconf"
	"openquasar/client/pkg/device"
	"openquasar/sdk/plugin"

	"github.com/OpenYAS/yass/pkg/hal"
)

type limitedStation struct {
	hal.StationHAL
	audio hal.AudioController
	led   hal.LedController
}

func (s limitedStation) Audio() hal.AudioController { return s.audio }

func (s limitedStation) LED() hal.LedController {
	if s.led != nil {
		return s.led
	}
	return s.StationHAL.LED()
}

func bindRuntime[T any](srv *settings.Service, schema plugin.Setting, initial T, set func(T)) error {
	raw, err := srv.Bind(settings.Binding{Schema: schema, Initial: initial, Apply: func(next, prev json.RawMessage) (func() error, error) {
		set(settings.Decode[T](next))
		return func() error { set(settings.Decode[T](prev)); return nil }, nil
	}})
	if err != nil {
		return err
	}
	set(settings.Decode[T](raw))
	return nil
}

func bindAssistantSettings(srv *settings.Service, coord *alice.Coordinator, mgr *plugin.Manager, cfg *clientconf.Config, lg *log.Logger) error {
	var gateway alice.AssistantGateway
	if cfg.Voice.AIURL != "" {
		client, err := aigateway.New(aigateway.Config{BaseURL: cfg.Voice.AIURL, DeviceID: cfg.DeviceID, Token: cfg.Token, Timeout: 120 * time.Second})
		if err == nil {
			gateway = client
		} else {
			lg.Print("[app] assistant gateway configuration is unavailable")
		}
	}
	coord.ConfigureAssistant(gateway, mgr, cfg.Voice.PluginPhrases)
	policy := alice.AssistantPolicy{}
	publish := func() { coord.SetAssistantPolicy(policy) }
	stringSetting := func(id, description, def string, options ...string) plugin.Setting {
		return plugin.Setting{ID: "assistant." + id, Type: plugin.String, Default: def, Options: options, Runtime: true, Description: description}
	}
	mode := string(alice.OriginalAlice)
	if err := bindRuntime(srv, stringSetting("mode", "Assistant route. Custom AI requires an explicitly configured Gateway", mode,
		mode, string(alice.CustomAI), string(alice.Hybrid), string(alice.LocalCommands)), mode, func(value string) {
		policy.Mode = alice.AssistantMode(value)
		publish()
	}); err != nil {
		return err
	}
	profile := stringSetting("profile_id", "AI profile ID. An empty value uses the Gateway default", "")
	setProfile := func(value string) { policy.Profile = value; publish() }
	raw, err := srv.Bind(settings.Binding{Schema: profile, Initial: "", Apply: func(next, prev json.RawMessage) (func() error, error) {
		value := settings.Decode[string](next)
		if !alice.ValidAssistantProfile(value) {
			return nil, fmt.Errorf("invalid AI profile ID")
		}
		setProfile(value)
		return func() error { setProfile(settings.Decode[string](prev)); return nil }, nil
	}})
	if err != nil {
		return err
	}
	if value := settings.Decode[string](raw); alice.ValidAssistantProfile(value) {
		setProfile(value)
	} else {
		srv.UseEffective(profile.ID, json.RawMessage(`""`))
	}
	if err := bindRuntime(srv, plugin.IntSetting("assistant.timeout_seconds", "Overall AI request timeout in seconds", 30, 1, 120), 30, func(seconds int) {
		policy.Timeout = time.Duration(seconds) * time.Second
		publish()
	}); err != nil {
		return err
	}
	if err := bindRuntime(srv, stringSetting("session_policy", "Reuse a dialogue session or start a fresh session for each turn", "per_request", "per_request", "continuous"), "per_request", func(value string) {
		policy.KeepSession = value == "continuous"
		publish()
	}); err != nil {
		return err
	}
	if err := bindRuntime(srv, stringSetting("fallback_policy", "Allow forwarding a failed AI request to Original Alice", "none", "none", "original_alice"), "none", func(value string) {
		policy.FallbackAlice = value == "original_alice"
		publish()
	}); err != nil {
		return err
	}
	return bindRuntime(srv, stringSetting("tts_policy", "Use Gateway TTS for voice requests in Custom AI and Hybrid", "none", "none", "gateway"), "none", func(value string) {
		policy.Speak = value == "gateway"
		publish()
	})
}

func bindPluginSettings(srv *settings.Service, mgr *plugin.Manager, cfg *clientconf.Config) error {
	for _, p := range mgr.Settings() {
		if err := bindPlugin(srv, mgr, cfg, p); err != nil {
			if p.Required {
				return err
			}
			mgr.ConfigurationFailed(p.ID, err)
		}
	}
	return nil
}

func bindPlugin(srv *settings.Service, mgr *plugin.Manager, cfg *clientconf.Config, p plugin.PluginSettings) error {
	prefix := "plugins." + p.ID + "."
	if !p.Required {
		raw, err := srv.Bind(settings.Binding{
			Schema:  plugin.Setting{ID: prefix + "enabled", Type: plugin.Boolean, Default: p.DefaultEnabled, Description: "Enable this optional plugin", RestartRequired: true},
			Initial: p.DefaultEnabled, PluginID: p.ID,
		})
		if err != nil {
			return err
		}
		if err := mgr.SetInitialEnabled(p.ID, settings.Decode[bool](raw)); err != nil {
			return err
		}
	}
	for _, spec := range p.Settings {
		key := spec.ID
		spec.ID = prefix + key
		initial := spec.Default
		if p.ID == "spotify" {
			switch key {
			case "device_name":
				if cfg.Spotify.DeviceName != "" {
					initial = cfg.Spotify.DeviceName
				}
			case "user_refresh_token":
				initial = cfg.Spotify.UserRefreshToken
			}
		}
		binding := settings.Binding{Schema: spec, Initial: initial, PluginID: p.ID}
		if spec.Runtime && !spec.RestartRequired {
			binding.Available = func() bool { return mgr.IsRunning(p.ID) }
			binding.Apply = func(next, prev json.RawMessage) (func() error, error) {
				if err := mgr.ApplySetting(p.ID, key, next); err != nil {
					return nil, err
				}
				return func() error { return mgr.ApplySetting(p.ID, key, prev) }, nil
			}
		}
		raw, err := srv.Bind(binding)
		if err != nil {
			return err
		}
		if err := mgr.ApplySetting(p.ID, key, raw); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runtime) bindRuntimeSettings(srv *settings.Service, cfg *clientconf.Config) error {
	if err := bindRuntime(srv, plugin.IntSetting("audio.volume_step", "Volume step for buttons and relative voice commands", 10, 1, 25), 10, func(step int) {
		r.ButtonCtrl.SetVolumeStep(step)
		if r.AliceCoord != nil {
			r.AliceCoord.SetVolumeStep(step)
		}
	}); err != nil {
		return err
	}

	if r.AliceCoord != nil {
		if r.SpotterEngine != nil && (cfg.Voice.ASRProvider == "openquasar-server" || cfg.Voice.ASRURL != "" || cfg.Voice.Provider == "openquasar" || cfg.Voice.Provider == "local") {
			if err := bindRuntime(srv, plugin.IntSetting("voice.vad_silence_ms", "Trailing silence in the local utterance recorder, applied to the next recording", 1200, 100, 3000), 1200, r.AliceCoord.SetVADSilenceTimeout); err != nil {
				return err
			}
		}
		if r.TimerMgr != nil {
			if err := bindRuntime(srv, plugin.IntSetting("timers.default_snooze_minutes", "Default snooze duration in minutes for voice snooze commands", 10, 1, 60), 10, func(minutes int) {
				r.AliceCoord.SetDefaultSnoozeSec(minutes * 60)
			}); err != nil {
				return err
			}
		}
		provider := cfg.Media.DefaultProvider
		if provider != "spotify" || r.PlaybackAddon == nil {
			provider = "yandex"
		}
		schema := plugin.Setting{ID: "media.default_provider", Type: plugin.String, Default: "yandex", Options: []string{"yandex", "spotify"}, Description: "Default provider for supported voice music routing", Runtime: true}
		setProvider := func(value string) error {
			if value == "spotify" && r.PlaybackAddon == nil {
				return fmt.Errorf("Spotify plugin is not running")
			}
			r.AliceCoord.SetMusicProvider(value)
			return nil
		}
		raw, err := srv.Bind(settings.Binding{Schema: schema, Initial: provider, Apply: func(next, prev json.RawMessage) (func() error, error) {
			if err := setProvider(settings.Decode[string](next)); err != nil {
				return nil, err
			}
			return func() error { return setProvider(settings.Decode[string](prev)) }, nil
		}})
		if err != nil {
			return err
		}
		if err := setProvider(settings.Decode[string](raw)); err != nil {
			r.lg.Printf("[app] music provider fallback: %v", err)
			srv.UseEffective(schema.ID, json.RawMessage(`"yandex"`))
		}
	}

	if e := r.SpotterEngine; e != nil {
		schema := plugin.Setting{ID: "spotter.sensitivity", Type: plugin.String, Default: "medium", Options: []string{"low", "medium", "high"}, Description: "Wake-word sensitivity profile, including its threshold and minimum amplitude", Runtime: true}
		raw, err := srv.Bind(settings.Binding{Schema: schema, Initial: e.Config().Sensitivity, Apply: func(next, _ json.RawMessage) (func() error, error) {
			previous := e.Config()
			e.SetSensitivity(settings.Decode[string](next))
			return func() error {
				e.SetSensitivity(previous.Sensitivity)
				e.SetThreshold(previous.Threshold)
				e.SetMinAmplitude(previous.MinAmplitude)
				return nil
			}, nil
		}})
		if err != nil {
			return err
		}
		if srv.HasOverride(schema.ID) {
			e.SetSensitivity(settings.Decode[string](raw))
		}
	}
	return nil
}

// WireHandler keeps the settings bridge scoped to the configured Wire session.
func (r *Runtime) WireHandler(serverURL string, enableWrite bool) device.Handler {
	return r.settings.WrapWire(r.Handler, serverURL, enableWrite)
}
