package settingsapi

import "encoding/json"

const Version = 1

type Entry struct {
	Schema
	PluginID       string          `json:"plugin_id,omitempty"`
	Value          json.RawMessage `json:"value,omitempty"`
	Effective      json.RawMessage `json:"effective,omitempty"`
	PendingRestart bool            `json:"pending_restart"`
	Writable       bool            `json:"writable"`
	WriteOnly      bool            `json:"write_only,omitempty"`
}

type Plugin struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Version      string   `json:"version"`
	APIVersion   int      `json:"api_version"`
	Status       string   `json:"status"`
	Enabled      bool     `json:"enabled"`
	Required     bool     `json:"required"`
	FailureStage string   `json:"failure_stage,omitempty"`
	Commands     []string `json:"commands"`
}

type Snapshot struct {
	Version  int      `json:"version"`
	Revision string   `json:"revision"`
	Settings []Entry  `json:"settings"`
	Plugins  []Plugin `json:"plugins"`
}

type ApplyRequest struct {
	ID         string          `json:"id"`
	Value      json.RawMessage `json:"value"`
	IfRevision string          `json:"if_revision,omitempty"`
}

type ApplyResult struct {
	Version        int    `json:"version"`
	ID             string `json:"id"`
	Revision       string `json:"revision"`
	PendingRestart bool   `json:"pending_restart"`
	Changed        bool   `json:"changed"`
}

const (
	InvalidRequest   = "settings_invalid_request"
	InvalidValue     = "settings_invalid_value"
	UnknownSetting   = "settings_unknown_setting"
	ReadOnly         = "settings_read_only"
	RevisionConflict = "settings_revision_conflict"
	ApplyFailed      = "settings_apply_failed"
	PersistFailed    = "settings_persist_failed"
	RollbackFailed   = "settings_rollback_failed"
)

type Error struct {
	Code    string `json:"code"`
	Message string `json:"error"`
}

func (e *Error) Error() string { return e.Message }
