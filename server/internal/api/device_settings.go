package api

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"regexp"
	"strings"

	"openquasar/pkg/settingsapi"
	"openquasar/pkg/wire"
	"openquasar/server/internal/commands"
)

func settingsTrustedConnection(r *http.Request) bool {
	return r.TLS != nil || net.ParseIP(ExtractIP(r.RemoteAddr)).IsLoopback()
}

var settingID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,255}$`)

func (s *Server) getDeviceSettings(w http.ResponseWriter, r *http.Request) {
	sessionID, ok := s.settingsDevice(w, r, false)
	if !ok {
		return
	}
	if snapshot, ok := s.settingsSnapshot(w, r, sessionID); ok {
		writeJSON(w, http.StatusOK, snapshot)
	}
}

func (s *Server) putDeviceSetting(w http.ResponseWriter, r *http.Request) {
	sessionID, ok := s.settingsDevice(w, r, true)
	if !ok {
		return
	}
	var req settingsapi.ApplyRequest
	if !s.decodeBody(w, r, &req) {
		return
	}
	if !settingID.MatchString(req.ID) || len(req.Value) == 0 || req.IfRevision == "" || len(req.IfRevision) > 128 {
		failJSON(w, 400, settingsapi.InvalidRequest, "setting id, value and revision are required")
		return
	}
	if knownSecret(req.ID) {
		denySetting(w)
		return
	}
	snapshot, ok := s.settingsSnapshot(w, r, sessionID)
	if !ok {
		return
	}
	for _, candidate := range snapshot.Settings {
		if candidate.ID != req.ID {
			continue
		}
		if candidate.Secret || candidate.WriteOnly || !candidate.Writable {
			denySetting(w)
			return
		}
		if snapshot.Revision != req.IfRevision {
			failJSON(w, 409, settingsapi.RevisionConflict, "settings revision changed; refresh the snapshot")
			return
		}
		value, err := candidate.Validate(req.Value)
		if err != nil {
			failJSON(w, 400, settingsapi.InvalidValue, "value does not satisfy the setting schema")
			return
		}
		req.Value = value
		payload, _ := json.Marshal(req)
		reply, ok := s.routeSetting(w, r, sessionID, wire.CmdSettingsApply, payload)
		if !ok {
			return
		}
		var result settingsapi.ApplyResult
		if json.Unmarshal(reply, &result) != nil || result.Version != settingsapi.Version || result.ID != req.ID || result.Revision == "" || len(result.Revision) > 128 {
			failJSON(w, 502, wire.ErrInvalidMessage, "client returned an invalid apply result")
			return
		}
		writeJSON(w, 200, result)
		return
	}
	failJSON(w, 404, settingsapi.UnknownSetting, "unknown setting")
}

func knownSecret(id string) bool {
	return strings.EqualFold(id, "plugins.spotify.user_refresh_token")
}

func denySetting(w http.ResponseWriter) {
	failJSON(w, 403, settingsapi.ReadOnly, "this setting cannot be modified over Wire")
}

func (s *Server) settingsDevice(w http.ResponseWriter, r *http.Request, write bool) (string, bool) {
	d, err := s.deps.Reg.Get(r.PathValue("id"))
	switch {
	case err != nil:
		failJSON(w, 404, wire.ErrUnknownDevice, "device not found")
	case !d.Online || d.SessionID == "":
		failJSON(w, 409, wire.ErrDeviceOffline, "device is offline")
	case !d.Capabilities[wire.CmdSettingsGet]:
		failJSON(w, 422, wire.ErrCommandUnsupported, "client does not support settings discovery")
	case write && (!d.SettingsTrusted || !d.Capabilities[wire.CmdSettingsApply]):
		failJSON(w, 403, wire.ErrForbidden, "remote settings writes require client opt-in and a trusted connection")
	default:
		return d.SessionID, true
	}
	return "", false
}

func (s *Server) settingsSnapshot(w http.ResponseWriter, r *http.Request, sessionID string) (settingsapi.Snapshot, bool) {
	var snapshot settingsapi.Snapshot
	reply, ok := s.routeSetting(w, r, sessionID, wire.CmdSettingsGet, nil)
	if !ok {
		return snapshot, false
	}
	if json.Unmarshal(reply, &snapshot) != nil || snapshot.Version != settingsapi.Version || snapshot.Revision == "" || len(snapshot.Revision) > 128 || snapshot.Settings == nil || snapshot.Plugins == nil {
		failJSON(w, 502, wire.ErrInvalidMessage, "client returned an invalid settings snapshot")
		return snapshot, false
	}
	d, err := s.deps.Reg.Get(r.PathValue("id"))
	if err != nil || !d.Online || d.SessionID != sessionID {
		failJSON(w, 409, wire.ErrDeviceOffline, "device connection changed")
		return snapshot, false
	}
	seen := make(map[string]bool, len(snapshot.Settings))
	for i := range snapshot.Settings {
		e := &snapshot.Settings[i]
		if !settingID.MatchString(e.ID) || seen[e.ID] {
			failJSON(w, 502, wire.ErrInvalidMessage, "client returned an invalid settings schema")
			return snapshot, false
		}
		seen[e.ID] = true
		if e.Secret || e.WriteOnly || knownSecret(e.ID) {
			e.Secret, e.WriteOnly, e.Writable = true, true, false
			e.Default, e.Value, e.Effective, e.Options = nil, nil, nil, nil
			e.Min, e.Max, e.MinFloat, e.MaxFloat = nil, nil, nil, nil
			e.Description = "Local write-only setting"
		}
		if !d.SettingsTrusted || !d.Capabilities[wire.CmdSettingsApply] {
			e.Writable = false
		}
	}
	return snapshot, true
}

func (s *Server) routeSetting(w http.ResponseWriter, r *http.Request, sessionID, command string, payload json.RawMessage) (json.RawMessage, bool) {
	reply, err := s.deps.Router.SubmitSettings(r.Context(), s.deps.Reg, r.PathValue("id"), sessionID, command, payload, s.deps.Cfg.CommandTimeoutDur())
	switch {
	case errors.Is(err, commands.ErrOffline):
		failJSON(w, 409, wire.ErrDeviceOffline, "device connection changed")
	case errors.Is(err, commands.ErrTimeout):
		failJSON(w, 504, wire.ErrCommandTimeout, "client did not respond; refresh the settings")
	case err != nil:
		failJSON(w, 502, wire.ErrInternal, "settings command failed")
	case reply.Status == wire.StatusOK:
		return reply.Result, true
	default:
		switch reply.ErrCode {
		case settingsapi.RevisionConflict:
			failJSON(w, 409, settingsapi.RevisionConflict, "settings revision changed; refresh the snapshot")
		case settingsapi.ReadOnly, wire.ErrForbidden:
			denySetting(w)
		case settingsapi.InvalidValue, settingsapi.InvalidRequest, wire.ErrInvalidPayload:
			failJSON(w, 400, settingsapi.InvalidValue, "client rejected the setting value")
		case settingsapi.UnknownSetting:
			failJSON(w, 404, settingsapi.UnknownSetting, "client no longer supports this setting")
		case settingsapi.ApplyFailed, settingsapi.PersistFailed, settingsapi.RollbackFailed:
			failJSON(w, 502, reply.ErrCode, "client could not commit the setting; refresh the snapshot")
		default:
			failJSON(w, 502, wire.ErrInternal, "client rejected the settings command")
		}
	}
	return nil, false
}
