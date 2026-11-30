package settingsapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"slices"
)

type SettingType string

const (
	Boolean SettingType = "boolean"
	Integer SettingType = "integer"
	String  SettingType = "string"
	Float   SettingType = "float"
)

type Schema struct {
	ID              string      `json:"id"`
	Type            SettingType `json:"type"`
	Default         any         `json:"default,omitempty"`
	Min             *int        `json:"min,omitempty"`
	Max             *int        `json:"max,omitempty"`
	MinFloat        *float64    `json:"min_float,omitempty"`
	MaxFloat        *float64    `json:"max_float,omitempty"`
	Options         []string    `json:"options,omitempty"`
	Description     string      `json:"description"`
	Secret          bool        `json:"secret"`
	Runtime         bool        `json:"runtime"`
	RestartRequired bool        `json:"restart_required"`
}

func IntSetting(id, description string, def, min, max int) Schema {
	return Schema{ID: id, Description: description, Type: Integer, Default: def, Min: &min, Max: &max, Runtime: true}
}

func (s Schema) Validate(raw json.RawMessage) (json.RawMessage, error) {
	var value any
	var err error
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, fmt.Errorf("%s: null is invalid", s.ID)
	}
	switch s.Type {
	case Boolean:
		var v bool
		err = json.Unmarshal(raw, &v)
		value = v
	case Integer:
		var v int
		err = json.Unmarshal(raw, &v)
		if (s.Min != nil && v < *s.Min) || (s.Max != nil && v > *s.Max) {
			return nil, fmt.Errorf("%s: value outside allowed range", s.ID)
		}
		value = v
	case Float:
		var v float64
		err = json.Unmarshal(raw, &v)
		if math.IsNaN(v) || math.IsInf(v, 0) || (s.MinFloat != nil && v < *s.MinFloat) ||
			(s.MaxFloat != nil && v > *s.MaxFloat) || (s.MinFloat == nil && s.Min != nil && v < float64(*s.Min)) ||
			(s.MaxFloat == nil && s.Max != nil && v > float64(*s.Max)) {
			return nil, fmt.Errorf("%s: value outside allowed range", s.ID)
		}
		value = v
	case String:
		var v string
		err = json.Unmarshal(raw, &v)
		if len(s.Options) > 0 && !slices.Contains(s.Options, v) {
			return nil, fmt.Errorf("%s: unsupported option", s.ID)
		}
		value = v
	default:
		return nil, fmt.Errorf("%s: unsupported setting type", s.ID)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: expected %s", s.ID, s.Type)
	}
	return json.Marshal(value)
}
