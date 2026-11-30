package spotify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"openquasar/client/adapters"
	"openquasar/sdk/plugin"
)

// Plugin реализует контракт sdk/plugin.Plugin для интеграции Spotify в систему плагинов OpenQuasar.
type Plugin struct {
	adapter *Adapter
	manager *Manager
}

var _ plugin.Plugin = (*Plugin)(nil)

var playableURI = regexp.MustCompile(`^spotify:(track|album|playlist|episode):[A-Za-z0-9]{22}$`)

// NewPlugin создает плагин Spotify для регистрации в plugin.Manager.
func NewPlugin(manager *Manager, adapter *Adapter) *Plugin {
	return &Plugin{
		manager: manager,
		adapter: adapter,
	}
}

func (p *Plugin) ID() string {
	return "spotify"
}

func (p *Plugin) Name() string {
	return "Spotify Connect (Soloist)"
}

func (p *Plugin) Version() string {
	return "1.0.0"
}

func (p *Plugin) Init(ctx context.Context, env plugin.Environment) error {
	// Регистрация команд Wire v1
	env.RegisterCommand("spotify.play", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			URI   string `json:"uri,omitempty"`
			Query string `json:"query,omitempty"`
		}
		if len(params) > 0 {
			decoder := json.NewDecoder(bytes.NewReader(params))
			decoder.DisallowUnknownFields()
			if !json.Valid(params) || decoder.Decode(&req) != nil {
				return nil, errors.New("spotify.play expects an object with uri or query")
			}
		}
		req.URI, req.Query = strings.TrimSpace(req.URI), strings.TrimSpace(req.Query)
		if req.URI != "" && (req.Query != "" || !playableURI.MatchString(req.URI)) {
			return nil, errors.New("spotify.play expects either a playable Spotify URI or a query")
		}
		var err error
		if req.Query != "" {
			err = p.adapter.PlayQuery(ctx, req.Query)
		} else {
			err = p.adapter.playURI(ctx, req.URI)
		}
		if err != nil {
			return nil, err
		}

		st := p.adapter.State()
		return json.Marshal(st)
	})

	env.RegisterCommand("spotify.pause", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if err := p.adapter.Pause(); err != nil {
			return nil, err
		}
		st := p.adapter.State()
		return json.Marshal(st)
	})

	env.RegisterCommand("spotify.next", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if err := p.adapter.Next(); err != nil {
			return nil, err
		}
		st := p.adapter.State()
		return json.Marshal(st)
	})

	env.RegisterCommand("spotify.prev", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if err := p.adapter.Prev(); err != nil {
			return nil, err
		}
		st := p.adapter.State()
		return json.Marshal(st)
	})

	env.RegisterCommand("spotify.status", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		st := p.adapter.State()
		actions := []string{"spotify.status"}
		if st.Connected && st.LoggedIn {
			actions = append(actions, "spotify.play", "spotify.pause", "spotify.next", "spotify.prev")
		}
		pcmState := p.adapter.ProbePCMState()

		// Проверка достоверности воспроизведения:
		// Воспроизведение Spotify верифицировано ТОЛЬКО когда Soloist сообщает playing,
		// сессия активна на данной колонке (st.Active == true) и аппаратный ALSA PCM фактически
		// находится в состоянии running. Любой работающий ALSA PCM без активного воспроизведения
		// Soloist не признается воспроизведением Spotify.
		playbackVerified := (st.Status == "playing" && st.Active && pcmState == "running")

		var pcmWarning string
		if st.Status == "playing" && st.Active && pcmState == "closed" {
			pcmWarning = "stalled_pcm: soloist reports playing but hardware pcm is closed (YSE #148886)"
		} else if st.Status != "playing" && pcmState == "running" {
			pcmWarning = "hardware_pcm_occupied_by_other_source"
		}

		return json.Marshal(struct {
			adapters.AddonState
			AvailableActions []string      `json:"available_actions"`
			Runtime          RuntimeStatus `json:"runtime"`
			PCMState         string        `json:"pcm_state,omitempty"`
			PlaybackVerified bool          `json:"playback_verified"`
			PCMWarning       string        `json:"pcm_warning,omitempty"`
		}{
			AddonState:       st,
			AvailableActions: actions,
			Runtime:          p.manager.RuntimeStatus(),
			PCMState:         pcmState,
			PlaybackVerified: playbackVerified,
			PCMWarning:       pcmWarning,
		})
	})

	return nil
}

func (p *Plugin) Start(ctx context.Context) error {
	if p.manager == nil {
		return errors.New("spotify: manager not initialized")
	}
	return p.manager.Start(ctx)
}

func (p *Plugin) Stop() error {
	if p.manager != nil {
		return p.manager.Stop()
	}
	return nil
}

func (p *Plugin) Settings() []plugin.Setting {
	spec := []plugin.Setting{
		{ID: "user_refresh_token", Type: plugin.String, Default: "", Secret: true, Description: "Spotify OAuth refresh token for personal library access", RestartRequired: true},
	}
	if p.manager != nil && p.manager.cfg.AutoStart {
		spec = append(spec, plugin.Setting{
			ID: "device_name", Type: plugin.String, Default: DefaultConfig().DeviceName,
			Description: "Advertised name for the Client-managed Soloist", RestartRequired: true,
		})
	}
	return spec
}

func (p *Plugin) ApplySetting(id string, value json.RawMessage) error {
	if p.manager == nil {
		return errors.New("spotify: manager not initialized")
	}
	var text string
	if err := json.Unmarshal(value, &text); err != nil {
		return err
	}
	switch id {
	case "device_name":
		if text == "" {
			text = DefaultConfig().DeviceName
		}
		p.manager.cfg.DeviceName = text
	case "user_refresh_token":
		p.manager.resolver.SetUserRefreshToken(text)
	default:
		return errors.New("unknown Spotify setting")
	}
	return nil
}
