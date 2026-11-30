package settings

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"

	"openquasar/pkg/settingsapi"
	"openquasar/sdk/plugin"
)

type Apply func(value, previous json.RawMessage) (undo func() error, err error)

type Binding struct {
	Schema   plugin.Setting
	PluginID string
	Initial  any

	Apply     Apply
	Available func() bool
}

type Entry = settingsapi.Entry

type Service struct {
	mu        sync.Mutex
	epoch     string
	counter   uint64
	uncertain map[string]bool
	plugins   *plugin.Manager
	path      string
	saved     map[string]json.RawMessage
	effective map[string]json.RawMessage
	bindings  map[string]Binding
}

func Open(path string) (*Service, error) {
	s := &Service{path: path, epoch: rand.Text(), uncertain: make(map[string]bool), saved: make(map[string]json.RawMessage), effective: make(map[string]json.RawMessage), bindings: make(map[string]Binding)}
	if path == "" {
		return s, nil
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > 1<<20 || json.Unmarshal(data, &s.saved) != nil || s.saved == nil {
		return nil, errors.New("invalid client settings file")
	}
	return s, nil
}

// Bind validates a saved override before it is used during runtime setup.
func (s *Service) Bind(b Binding) (json.RawMessage, error) {
	id := b.Schema.ID
	if _, exists := s.bindings[id]; exists {
		return nil, fmt.Errorf("duplicate setting %q", id)
	}
	raw, err := json.Marshal(b.Initial)
	if err != nil {
		return nil, err
	}
	if saved, ok := s.saved[id]; ok {
		raw = saved
	}
	raw, err = b.Schema.Validate(raw)
	if err != nil {
		return nil, err
	}
	s.bindings[id], s.effective[id] = b, raw
	if _, ok := s.saved[id]; ok {
		s.saved[id] = raw
	}
	return raw, nil
}

func (s *Service) BindPlugins(m *plugin.Manager) {
	s.plugins = m
}

func (s *Service) Snapshot() any {
	return s.ClientSnapshot().Settings
}

func (s *Service) ClientSnapshot() settingsapi.Snapshot {
	return s.snapshot(false, true)
}

func (s *Service) revision() string {
	return s.epoch + "." + strconv.FormatUint(s.counter, 10)
}

func (s *Service) snapshot(remote, allowWrites bool) settingsapi.Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := settingsapi.Snapshot{
		Version: settingsapi.Version, Revision: s.revision(),
		Settings: make([]Entry, 0, len(s.bindings)), Plugins: []settingsapi.Plugin{},
	}
	for id, b := range s.bindings {
		effective := s.effective[id]
		value, ok := s.saved[id]
		if !ok {
			value = effective
		}
		e := Entry{
			Schema: b.Schema, PluginID: b.PluginID, WriteOnly: b.Schema.Secret,
			PendingRestart: b.Schema.RestartRequired && !bytes.Equal(value, effective),
			Writable:       s.path != "" && !s.uncertain[id] && b.writable() && allowWrites && !(remote && b.Schema.Secret),
		}
		if e.Secret {
			e.Default, e.Options = nil, nil
		} else {
			e.Value, e.Effective = slices.Clone(value), slices.Clone(effective)
		}
		result.Settings = append(result.Settings, e)
	}
	slices.SortFunc(result.Settings, func(a, b Entry) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	if s.plugins != nil {
		for _, p := range s.plugins.ListPlugins() {
			result.Plugins = append(result.Plugins, settingsapi.Plugin{
				ID: p.ID, Name: p.Name, Version: p.Version, APIVersion: p.APIVersion, Status: string(p.Status),
				Enabled: p.Enabled, Required: p.Required, FailureStage: p.FailureStage, Commands: p.Commands,
			})
		}
	}
	return result
}

func (s *Service) Set(id string, raw json.RawMessage) (bool, error) {
	result, err := s.ApplyLocal(settingsapi.ApplyRequest{ID: id, Value: raw})
	if err != nil {
		return false, err
	}
	return result.PendingRestart, nil
}

func (s *Service) ApplyLocal(req settingsapi.ApplyRequest) (settingsapi.ApplyResult, *settingsapi.Error) {
	return s.apply(req, false)
}

func (s *Service) apply(req settingsapi.ApplyRequest, remote bool) (settingsapi.ApplyResult, *settingsapi.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := settingsapi.ApplyResult{Version: settingsapi.Version, ID: req.ID, Revision: s.revision()}
	fail := func(code, message string) (settingsapi.ApplyResult, *settingsapi.Error) {
		return result, &settingsapi.Error{Code: code, Message: message}
	}
	if req.ID == "" || len(req.Value) == 0 || (remote && req.IfRevision == "") {
		return fail(settingsapi.InvalidRequest, "setting id, value and current revision are required for guarded writes")
	}
	if req.IfRevision != "" && req.IfRevision != result.Revision {
		return fail(settingsapi.RevisionConflict, "settings revision changed; refresh the snapshot")
	}
	b, ok := s.bindings[req.ID]
	if !ok {
		return fail(settingsapi.UnknownSetting, "unknown setting")
	}
	if s.path == "" || s.uncertain[req.ID] || !b.writable() || (remote && b.Schema.Secret) {
		return fail(settingsapi.ReadOnly, "setting is read-only for this caller")
	}
	value, err := b.Schema.Validate(req.Value)
	if err != nil {
		return fail(settingsapi.InvalidValue, err.Error())
	}
	previous := s.effective[req.ID]
	result.PendingRestart = b.Schema.RestartRequired && !bytes.Equal(previous, value)
	old, existed := s.saved[req.ID]
	if bytes.Equal(old, value) && (b.Schema.RestartRequired || bytes.Equal(previous, value)) {
		return result, nil
	}
	s.saved[req.ID] = value
	restore := func() {
		if existed {
			s.saved[req.ID] = old
		} else {
			delete(s.saved, req.ID)
		}
	}
	stage, err := s.stage()
	if err != nil {
		restore()
		return fail(settingsapi.PersistFailed, err.Error())
	}
	defer os.Remove(stage)
	var undo func() error
	if b.Apply != nil && !b.Schema.RestartRequired && !bytes.Equal(value, previous) {
		undo, err = b.Apply(value, previous)
		if err != nil {
			restore()
			return fail(settingsapi.ApplyFailed, "runtime rejected the setting")
		}
	}
	if err := os.Rename(stage, s.path); err != nil {
		restore()
		if undo != nil && undo() != nil {
			s.uncertain[req.ID] = true
			delete(s.effective, req.ID)
			s.counter++
			return fail(settingsapi.RollbackFailed, "could not restore the runtime value; restart required")
		}
		return fail(settingsapi.PersistFailed, "could not replace client settings file")
	}
	if !b.Schema.RestartRequired {
		s.effective[req.ID] = value
	}
	s.counter++
	result.Revision, result.Changed = s.revision(), true
	return result, nil
}

func (s *Service) stage() (string, error) {
	data, err := json.MarshalIndent(s.saved, "", "  ")
	if err != nil {
		return "", err
	}
	if len(data) > 1<<20 {
		return "", errors.New("client settings file exceeds size limit")
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", errors.New("could not create settings directory")
	}
	f, err := os.CreateTemp(dir, ".client-settings-*")
	if err != nil {
		return "", errors.New("could not create temporary settings file")
	}
	name := f.Name()
	_, writeErr := f.Write(data)
	err = errors.Join(writeErr, f.Sync(), f.Close())
	if err != nil {
		_ = os.Remove(name)
		return "", errors.New("could not write client settings file")
	}
	return name, nil
}

func Decode[T any](raw json.RawMessage) T {
	var value T
	// Only use values already validated against the binding's schema.
	_ = json.Unmarshal(raw, &value)
	return value
}

func (s *Service) HasOverride(id string) bool {
	_, ok := s.saved[id]
	return ok
}

func (s *Service) UseEffective(id string, value json.RawMessage) {
	s.effective[id] = value
}

func (b Binding) writable() bool {
	return b.Schema.RestartRequired || (b.Apply != nil && (b.Available == nil || b.Available()))
}
