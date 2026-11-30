package ipc

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"

	"openquasar/pkg/settingsapi"
)

type SettingsService interface {
	Snapshot() any
	Set(id string, value json.RawMessage) (pendingRestart bool, err error)
}

type versionedSettingsService interface {
	ClientSnapshot() settingsapi.Snapshot
	ApplyLocal(settingsapi.ApplyRequest) (settingsapi.ApplyResult, *settingsapi.Error)
}

func (g *Gateway) handleSettings(w http.ResponseWriter, r *http.Request) {
	if g.cfg.Settings == nil {
		writeError(w, http.StatusNotFound, "settings unavailable")
		return
	}
	switch r.Method {
	case http.MethodGet:
		g.wrap(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if service, ok := g.cfg.Settings.(versionedSettingsService); ok {
				writeJSON(w, http.StatusOK, service.ClientSnapshot())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"settings": g.cfg.Settings.Snapshot()})
		}, false)(w, r)
	case http.MethodPut:
		g.wrap(g.updateSetting, true)(w, r)
	default:
		w.Header().Set("Allow", "GET, PUT")
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (g *Gateway) updateSetting(w http.ResponseWriter, r *http.Request) {
	if origin := r.Header.Get("Origin"); origin != "" && origin != "http://"+r.Host && origin != "https://"+r.Host {
		writeError(w, http.StatusForbidden, "invalid settings origin")
		return
	}
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if contentType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "expected application/json")
		return
	}
	var req settingsapi.ApplyRequest
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&req) != nil || req.ID == "" || len(req.Value) == 0 || decoder.Decode(new(any)) != io.EOF {
		writeError(w, http.StatusBadRequest, "expected a setting ID and a value")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if service, ok := g.cfg.Settings.(versionedSettingsService); ok {
		result, err := service.ApplyLocal(req)
		if err != nil {
			status := http.StatusBadRequest
			if err.Code == settingsapi.RevisionConflict {
				status = http.StatusConflict
			}
			writeJSON(w, status, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
		return
	}
	if req.IfRevision != "" {
		writeError(w, http.StatusNotImplemented, "settings revisions unavailable")
		return
	}
	pending, err := g.cfg.Settings.Set(req.ID, req.Value)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"pending_restart": pending})
}
