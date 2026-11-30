package bluetooth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"openquasar/sdk/plugin"
)

// Plugin реализует контракт sdk/plugin.Plugin для управления Bluetooth в OpenQuasar.
type Plugin struct {
	manager *Manager
}

var _ plugin.Plugin = (*Plugin)(nil)

// NewPlugin создает плагин Bluetooth для регистрации в plugin.Manager.
func NewPlugin(manager *Manager) *Plugin {
	return &Plugin{
		manager: manager,
	}
}

func (p *Plugin) ID() string {
	return "bluetooth"
}

func (p *Plugin) Name() string {
	return "Bluetooth Controller (BlueZ)"
}

func (p *Plugin) Version() string {
	return "1.0.0"
}

func (p *Plugin) statusJSON(ctx context.Context) (json.RawMessage, error) {
	st, err := p.manager.getStatus(ctx)
	if err != nil {
		return nil, err
	}
	return json.Marshal(st)
}

func (p *Plugin) Init(ctx context.Context, env plugin.Environment) error {
	if p.manager == nil {
		return errors.New("bluetooth: manager is nil")
	}

	// 1. bluetooth.status
	env.RegisterCommand("bluetooth.status", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return p.statusJSON(ctx)
	})

	// 2. bluetooth.power (раздельное управление питанием контроллера)
	env.RegisterCommand("bluetooth.power", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Powered bool `json:"powered"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, fmt.Errorf("invalid params: %w", err)
			}
		}
		if err := p.manager.setPower(ctx, req.Powered); err != nil {
			return nil, err
		}
		return p.statusJSON(ctx)
	})

	// 3. bluetooth.start_pairing (запуск режима сопряжения с валидацией таймаута)
	env.RegisterCommand("bluetooth.start_pairing", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			TimeoutSec int `json:"timeout_sec,omitempty"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, fmt.Errorf("invalid params: %w", err)
			}
		}
		dur, err := ValidateTimeoutSec(req.TimeoutSec)
		if err != nil {
			return nil, err
		}
		if err := p.manager.startPairing(ctx, dur); err != nil {
			return nil, err
		}
		return p.statusJSON(ctx)
	})

	// 4. bluetooth.stop_pairing (остановка сопряжения без отключения питания)
	env.RegisterCommand("bluetooth.stop_pairing", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if err := p.manager.stopPairing(ctx); err != nil {
			return nil, err
		}
		return p.statusJSON(ctx)
	})

	// 5. bluetooth.enable (обратная совместимость — запуск сопряжения)
	env.RegisterCommand("bluetooth.enable", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			TimeoutSec int `json:"timeout_sec,omitempty"`
		}
		if len(params) > 0 {
			_ = json.Unmarshal(params, &req)
		}
		dur, err := ValidateTimeoutSec(req.TimeoutSec)
		if err != nil {
			return nil, err
		}
		if err := p.manager.startPairing(ctx, dur); err != nil {
			return nil, err
		}
		return p.statusJSON(ctx)
	})

	// 6. bluetooth.disable (обратная совместимость — остановка сопряжения)
	env.RegisterCommand("bluetooth.disable", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if err := p.manager.stopPairing(ctx); err != nil {
			return nil, err
		}
		return p.statusJSON(ctx)
	})

	// 7. bluetooth.discoverable (раздельное управление режимом обнаружения)
	env.RegisterCommand("bluetooth.discoverable", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Enabled    bool `json:"enabled"`
			TimeoutSec int  `json:"timeout_sec,omitempty"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, fmt.Errorf("invalid params: %w", err)
			}
		}
		if req.Enabled && req.TimeoutSec > 0 {
			if _, err := ValidateTimeoutSec(req.TimeoutSec); err != nil {
				return nil, err
			}
		}
		if err := p.manager.setDiscoverable(ctx, req.Enabled, req.TimeoutSec); err != nil {
			return nil, err
		}
		return p.statusJSON(ctx)
	})

	// 8. bluetooth.pairable (раздельное управление возможностью спаривания)
	env.RegisterCommand("bluetooth.pairable", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Enabled bool `json:"enabled"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, fmt.Errorf("invalid params: %w", err)
			}
		}
		if err := p.manager.setPairable(ctx, req.Enabled); err != nil {
			return nil, err
		}
		return p.statusJSON(ctx)
	})

	// 9. bluetooth.connect
	env.RegisterCommand("bluetooth.connect", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			MAC string `json:"mac"`
		}
		if err := json.Unmarshal(params, &req); err != nil || req.MAC == "" {
			return nil, errors.New("bluetooth.connect requires mac address")
		}
		if err := p.manager.connect(ctx, req.MAC); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"connected": req.MAC})
	})

	// 10. bluetooth.devices
	env.RegisterCommand("bluetooth.devices", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		devices, err := p.manager.listDevices(ctx)
		if err != nil {
			return nil, err
		}
		return json.Marshal(devices)
	})

	// 11. bluetooth.disconnect
	env.RegisterCommand("bluetooth.disconnect", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			MAC string `json:"mac"`
		}
		if err := json.Unmarshal(params, &req); err != nil || req.MAC == "" {
			return nil, errors.New("bluetooth.disconnect requires mac address")
		}
		if err := p.manager.disconnect(ctx, req.MAC); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"disconnected": req.MAC})
	})

	// 12. bluetooth.diagnostics
	env.RegisterCommand("bluetooth.diagnostics", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return p.statusJSON(ctx)
	})

	// 13. bluetooth.confirm_audible (физическое подтверждение слышимого звука владельцем)
	env.RegisterCommand("bluetooth.confirm_audible", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Confirmed bool `json:"confirmed"`
		}
		if len(params) > 0 {
			_ = json.Unmarshal(params, &req)
		}
		p.manager.SetAudibleConfirmed(req.Confirmed)
		return p.statusJSON(ctx)
	})

	return nil
}

func (p *Plugin) Start(ctx context.Context) error {
	return nil
}

func (p *Plugin) Stop() error {
	if p.manager != nil {
		return p.manager.Close()
	}
	return nil
}

func (p *Plugin) Settings() []plugin.Setting {
	return nil
}

func (p *Plugin) ApplySetting(id string, value json.RawMessage) error {
	return nil
}
