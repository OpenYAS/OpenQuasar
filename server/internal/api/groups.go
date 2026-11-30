package api

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"openquasar/pkg/wire"
	"openquasar/server/internal/storage"
)

var groupIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type groupView struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	DeviceIDs   []string `json:"device_ids"`
	MemberCount int      `json:"member_count"`
	OnlineCount int      `json:"online_count"`
	CreatedAt   string   `json:"created_at"`
	UpdatedAt   string   `json:"updated_at"`
}

func (s *Server) toGroupView(rec storage.DeviceGroupRecord) groupView {
	online := 0
	for _, devID := range rec.DeviceIDs {
		if d, err := s.deps.Reg.Get(devID); err == nil && d.Online {
			online++
		}
	}
	return groupView{
		ID:          rec.ID,
		Name:        rec.Name,
		Description: rec.Description,
		DeviceIDs:   rec.DeviceIDs,
		MemberCount: len(rec.DeviceIDs),
		OnlineCount: online,
		CreatedAt:   rec.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:   rec.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

func validateGroupInput(id, name, desc string, rawDeviceIDs []string) (storage.DeviceGroupRecord, int, string, string) {
	id = strings.TrimSpace(strings.ToLower(id))
	if !groupIDPattern.MatchString(id) {
		return storage.DeviceGroupRecord{}, http.StatusBadRequest, wire.ErrInvalidPayload, "group id must match ^[a-z0-9][a-z0-9_-]{0,63}$"
	}
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 80 {
		return storage.DeviceGroupRecord{}, http.StatusBadRequest, wire.ErrInvalidPayload, "group name must be 1..80 characters"
	}
	desc = strings.TrimSpace(desc)
	if len([]rune(desc)) > 200 {
		return storage.DeviceGroupRecord{}, http.StatusBadRequest, wire.ErrInvalidPayload, "group description exceeds 200 characters"
	}
	targets, code, errCode, msg := normalizeBatchTargets(rawDeviceIDs)
	if code != 0 {
		return storage.DeviceGroupRecord{}, code, errCode, msg
	}
	return storage.DeviceGroupRecord{
		ID:          id,
		Name:        name,
		Description: desc,
		DeviceIDs:   targets,
	}, 0, "", ""
}

func (s *Server) listGroups(w http.ResponseWriter, r *http.Request) {
	recs, err := s.deps.Store.ListDeviceGroups()
	if err != nil {
		failJSON(w, http.StatusInternalServerError, wire.ErrInternal, "failed to load groups")
		return
	}
	views := make([]groupView, 0, len(recs))
	for _, rec := range recs {
		views = append(views, s.toGroupView(rec))
	}
	writeJSON(w, http.StatusOK, map[string]any{"groups": views})
}

func (s *Server) createGroup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID          string   `json:"id"`
		Name        string   `json:"name"`
		Description string   `json:"description"`
		DeviceIDs   []string `json:"device_ids"`
	}
	if !s.decodeBody(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.ID) == "" {
		in.ID = slugifyID(in.Name)
	}
	rec, code, errCode, msg := validateGroupInput(in.ID, in.Name, in.Description, in.DeviceIDs)
	if code != 0 {
		failJSON(w, code, errCode, msg)
		return
	}
	if _, exists, err := s.deps.Store.GetDeviceGroup(rec.ID); err != nil {
		failJSON(w, http.StatusInternalServerError, wire.ErrInternal, "failed to check group existence")
		return
	} else if exists {
		failJSON(w, http.StatusConflict, "conflict", "group already exists")
		return
	}
	now := time.Now().UTC()
	rec.CreatedAt = now
	rec.UpdatedAt = now
	if err := s.deps.Store.SaveDeviceGroup(rec); err != nil {
		failJSON(w, http.StatusInternalServerError, wire.ErrInternal, "failed to save group")
		return
	}
	writeJSON(w, http.StatusCreated, s.toGroupView(rec))
}

func (s *Server) getGroup(w http.ResponseWriter, r *http.Request) {
	rec, ok, err := s.deps.Store.GetDeviceGroup(r.PathValue("id"))
	if err != nil {
		failJSON(w, http.StatusInternalServerError, wire.ErrInternal, "failed to load group")
		return
	}
	if !ok {
		failJSON(w, http.StatusNotFound, wire.ErrUnknownDevice, "group not found")
		return
	}
	writeJSON(w, http.StatusOK, s.toGroupView(rec))
}

func (s *Server) updateGroup(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	existing, ok, err := s.deps.Store.GetDeviceGroup(id)
	if err != nil {
		failJSON(w, http.StatusInternalServerError, wire.ErrInternal, "failed to load group")
		return
	}
	if !ok {
		failJSON(w, http.StatusNotFound, wire.ErrUnknownDevice, "group not found")
		return
	}
	var in struct {
		Name        string   `json:"name"`
		Description string   `json:"description"`
		DeviceIDs   []string `json:"device_ids"`
	}
	if !s.decodeBody(w, r, &in) {
		return
	}
	rec, code, errCode, msg := validateGroupInput(id, in.Name, in.Description, in.DeviceIDs)
	if code != 0 {
		failJSON(w, code, errCode, msg)
		return
	}
	rec.CreatedAt = existing.CreatedAt
	rec.UpdatedAt = time.Now().UTC()
	if err := s.deps.Store.SaveDeviceGroup(rec); err != nil {
		failJSON(w, http.StatusInternalServerError, wire.ErrInternal, "failed to update group")
		return
	}
	writeJSON(w, http.StatusOK, s.toGroupView(rec))
}

func (s *Server) deleteGroup(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.stopAndClearGroupMultiroom(r.Context(), id)
	deleted, err := s.deps.Store.DeleteDeviceGroup(id)
	if err != nil {
		failJSON(w, http.StatusInternalServerError, wire.ErrInternal, "failed to delete group")
		return
	}
	if !deleted {
		failJSON(w, http.StatusNotFound, wire.ErrUnknownDevice, "group not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func requiredCapabilityForCommand(cmd string) string {
	switch {
	case cmd == wire.CmdVolumeSet:
		return wire.CapAudioVolume
	case cmd == wire.CmdAudioSetMute:
		return wire.CapAudioMute
	case strings.HasPrefix(cmd, "playback."):
		return wire.CapAudioPlayback
	case strings.HasPrefix(cmd, "led."):
		return wire.CapLED
	case strings.HasPrefix(cmd, "display."):
		return wire.CapDisplayText
	case strings.HasPrefix(cmd, "timer.") || strings.HasPrefix(cmd, "alarm."):
		return wire.CapTimers
	case strings.HasPrefix(cmd, "multiroom."):
		return wire.CapMultiroom
	default:
		return ""
	}
}

func (s *Server) executeGroupBatch(
	ctx context.Context,
	rec storage.DeviceGroupRecord,
	command string,
	payload json.RawMessage,
	timeoutSec int,
	filterCaps bool,
) (int, string, string, map[string]any) {
	if code, errCode, msg := s.validateCommandEnvelope(command); code != 0 {
		return code, errCode, msg, nil
	}
	targets, code, errCode, msg := normalizeBatchTargets(rec.DeviceIDs)
	if code != 0 {
		return code, errCode, msg, nil
	}
	timeout := s.deps.Cfg.CommandTimeoutDur()
	if timeoutSec > 0 && timeoutSec <= 120 {
		timeout = time.Duration(timeoutSec) * time.Second
	}
	reqCap := ""
	if filterCaps {
		reqCap = requiredCapabilityForCommand(command)
	}

	results := make([]batchCommandResult, len(targets))
	var wg sync.WaitGroup
	dispatched := 0
	skippedOffline := 0
	skippedUnsupported := 0

	for idx, devID := range targets {
		d, err := s.deps.Reg.Get(devID)
		if err != nil || !d.Online {
			skippedOffline++
			results[idx] = batchCommandResult{
				DeviceID:  devID,
				Status:    "skipped_offline",
				HTTPCode:  http.StatusConflict,
				ErrorCode: wire.ErrDeviceOffline,
				Error:     "device is offline",
			}
			continue
		}
		if reqCap != "" && len(d.Capabilities) > 0 && !d.Capabilities[reqCap] {
			skippedUnsupported++
			results[idx] = batchCommandResult{
				DeviceID:  devID,
				Status:    "skipped_unsupported",
				HTTPCode:  http.StatusUnprocessableEntity,
				ErrorCode: wire.ErrCommandUnsupported,
				Error:     "device lacks capability " + reqCap,
			}
			continue
		}

		dispatched++
		wg.Add(1)
		go func(i int, target string) {
			defer wg.Done()
			c, ec, em, out := s.dispatchDeviceCommand(ctx, target, "", command, payload, timeout)
			if c != http.StatusOK {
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
				HTTPCode: http.StatusOK,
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

	succeeded := 0
	failed := 0
	for _, res := range results {
		switch res.Status {
		case wire.StatusOK:
			succeeded++
		case "skipped_offline", "skipped_unsupported":
		default:
			failed++
		}
	}

	return http.StatusOK, "", "", map[string]any{
		"group_id":   rec.ID,
		"group_name": rec.Name,
		"command":    command,
		"results":    results,
		"summary": map[string]any{
			"total":               len(targets),
			"dispatched":          dispatched,
			"succeeded":           succeeded,
			"failed":              failed,
			"skipped_offline":     skippedOffline,
			"skipped_unsupported": skippedUnsupported,
			"partial_failure":     succeeded > 0 && (failed > 0 || skippedOffline > 0 || skippedUnsupported > 0),
		},
	}
}

func (s *Server) postGroupCommand(w http.ResponseWriter, r *http.Request) {
	rec, ok, err := s.deps.Store.GetDeviceGroup(r.PathValue("id"))
	if err != nil {
		failJSON(w, http.StatusInternalServerError, wire.ErrInternal, "failed to load group")
		return
	}
	if !ok {
		failJSON(w, http.StatusNotFound, wire.ErrUnknownDevice, "group not found")
		return
	}
	var in struct {
		Command            string          `json:"command"`
		Payload            json.RawMessage `json:"payload"`
		TimeoutSec         int             `json:"timeout_sec"`
		FilterCapabilities *bool           `json:"filter_capabilities,omitempty"`
	}
	if !s.decodeBody(w, r, &in) {
		return
	}
	filterCaps := true
	if in.FilterCapabilities != nil {
		filterCaps = *in.FilterCapabilities
	}
	httpCode, errCode, msg, out := s.executeGroupBatch(r.Context(), rec, in.Command, in.Payload, in.TimeoutSec, filterCaps)
	if httpCode != http.StatusOK {
		failJSON(w, httpCode, errCode, msg)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) pruneGroupOffline(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, ok, err := s.deps.Store.GetDeviceGroup(id)
	if err != nil {
		failJSON(w, http.StatusInternalServerError, wire.ErrInternal, "failed to load group")
		return
	}
	if !ok {
		failJSON(w, http.StatusNotFound, wire.ErrUnknownDevice, "group not found")
		return
	}
	var kept, pruned []string
	for _, devID := range rec.DeviceIDs {
		if d, err := s.deps.Reg.Get(devID); err == nil && d.Online {
			kept = append(kept, devID)
		} else {
			pruned = append(pruned, devID)
		}
	}
	if len(kept) == 0 {
		failJSON(w, http.StatusConflict, wire.ErrDeviceOffline, "cannot prune all devices: at least one online member must remain")
		return
	}
	if len(pruned) > 0 {
		rec.DeviceIDs = kept
		rec.UpdatedAt = time.Now().UTC()
		if err := s.deps.Store.SaveDeviceGroup(rec); err != nil {
			failJSON(w, http.StatusInternalServerError, wire.ErrInternal, "failed to update group")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pruned_ids": pruned,
		"group":      s.toGroupView(rec),
	})
}

func (s *Server) setGroupVolume(w http.ResponseWriter, r *http.Request) {
	rec, ok, err := s.deps.Store.GetDeviceGroup(r.PathValue("id"))
	if err != nil {
		failJSON(w, http.StatusInternalServerError, wire.ErrInternal, "failed to load group")
		return
	}
	if !ok {
		failJSON(w, http.StatusNotFound, wire.ErrUnknownDevice, "group not found")
		return
	}
	var in struct {
		Volume     *int  `json:"volume,omitempty"`
		Muted      *bool `json:"mute,omitempty"`
		TimeoutSec int   `json:"timeout_sec,omitempty"`
	}
	if !s.decodeBody(w, r, &in) {
		return
	}
	if in.Volume == nil && in.Muted == nil {
		failJSON(w, http.StatusBadRequest, wire.ErrInvalidPayload, "volume or mute must be specified")
		return
	}
	if in.Volume != nil && (*in.Volume < 0 || *in.Volume > 100) {
		failJSON(w, http.StatusBadRequest, wire.ErrInvalidPayload, "volume must be between 0 and 100")
		return
	}
	if in.Muted != nil && in.Volume == nil {
		raw, _ := json.Marshal(map[string]bool{"muted": *in.Muted})
		httpCode, errCode, msg, out := s.executeGroupBatch(r.Context(), rec, wire.CmdAudioSetMute, raw, in.TimeoutSec, true)
		if httpCode != http.StatusOK {
			failJSON(w, httpCode, errCode, msg)
			return
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	raw, _ := json.Marshal(map[string]int{"volume": *in.Volume})
	httpCode, errCode, msg, out := s.executeGroupBatch(r.Context(), rec, wire.CmdVolumeSet, raw, in.TimeoutSec, true)
	if httpCode != http.StatusOK {
		failJSON(w, httpCode, errCode, msg)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) stopGroupPlayback(w http.ResponseWriter, r *http.Request) {
	rec, ok, err := s.deps.Store.GetDeviceGroup(r.PathValue("id"))
	if err != nil {
		failJSON(w, http.StatusInternalServerError, wire.ErrInternal, "failed to load group")
		return
	}
	if !ok {
		failJSON(w, http.StatusNotFound, wire.ErrUnknownDevice, "group not found")
		return
	}
	httpCode, errCode, msg, out := s.executeGroupBatch(r.Context(), rec, wire.CmdPlaybackStop, json.RawMessage("{}"), 0, true)
	if httpCode != http.StatusOK {
		failJSON(w, httpCode, errCode, msg)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func slugifyID(name string) string {
	var b strings.Builder
	lastDash := true
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			lastDash = false
		case !lastDash:
			b.WriteByte('-')
			lastDash = true
		}
		if b.Len() >= 48 {
			break
		}
	}
	return strings.Trim(b.String(), "-_")
}
