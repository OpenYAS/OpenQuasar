package plugin

import (
	"encoding/json"
	"fmt"

	"openquasar/pkg/settingsapi"
)

type SettingType = settingsapi.SettingType
type Setting = settingsapi.Schema

const (
	Boolean = settingsapi.Boolean
	Integer = settingsapi.Integer
	String  = settingsapi.String
	Float   = settingsapi.Float
)

func IntSetting(id, description string, def, min, max int) Setting {
	return settingsapi.IntSetting(id, description, def, min, max)
}

// Configurable is an optional extension. ApplySetting runs before Init for saved
// values, or during Running for settings advertised as Runtime. Implementations
// must leave their previous value in place on error.
type Configurable interface {
	Settings() []Setting
	ApplySetting(id string, value json.RawMessage) error
}

type PluginSettings struct {
	ID             string
	Required       bool
	DefaultEnabled bool
	Settings       []Setting
}

func (m *Manager) Settings() []PluginSettings {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	var result []PluginSettings
	for _, e := range m.order {
		info := PluginSettings{ID: e.info.ID, Required: e.info.Required, DefaultEnabled: e.defaultEnabled}
		if p, ok := e.p.(Configurable); ok {
			info.Settings = p.Settings()
		}
		result = append(result, info)
	}
	return result
}

func (m *Manager) SetInitialEnabled(id string, enabled bool) error {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	e := m.plugins[id]
	if e == nil || e.info.Required || e.env != nil || m.started {
		return fmt.Errorf("plugin %q: cannot change boot enablement", id)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e.info.Enabled = enabled
	e.info.Status = Disabled
	if enabled {
		e.info.Status = Stopped
	}
	return nil
}

func (m *Manager) ApplySetting(id, key string, raw json.RawMessage) error {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	e := m.plugins[id]
	if e == nil {
		return fmt.Errorf("unknown plugin %q", id)
	}
	p, ok := e.p.(Configurable)
	if !ok {
		return fmt.Errorf("plugin %q has no settings", id)
	}
	for _, s := range p.Settings() {
		if s.ID != key {
			continue
		}
		value, err := s.Validate(raw)
		if err != nil {
			return err
		}
		if m.started && (!s.Runtime || s.RestartRequired || !e.info.Active) {
			return fmt.Errorf("plugin %q: setting %q is unavailable at runtime", id, key)
		}
		if err := p.ApplySetting(key, value); err != nil {
			if s.Secret {
				return fmt.Errorf("plugin %q: apply secret setting %q failed", id, key)
			}
			return fmt.Errorf("plugin %q: apply setting %q: %w", id, key, err)
		}
		return nil
	}
	return fmt.Errorf("plugin %q: unknown setting %q", id, key)
}

// ConfigurationFailed records a boot configuration error without invoking a
// plugin whose initialization prerequisites have not been met.
func (m *Manager) ConfigurationFailed(id string, cause error) {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.plugins[id]
	if e == nil || e.env != nil || m.started {
		return
	}
	e.info.Status, e.info.FailureStage = Failed, "configuration"
	m.lg.Printf("[plugin-mgr] plugin=%q lifecycle=configuration: %v", id, cause)
}
