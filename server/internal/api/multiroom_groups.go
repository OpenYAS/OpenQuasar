package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"openquasar/pkg/wire"
	"openquasar/server/internal/storage"
)

type groupMultiroomSession struct {
	GroupID         string   `json:"group_id"`
	SessionID       string   `json:"session_id"`
	MasterID        string   `json:"master_id"`
	SlaveIDs        []string `json:"slave_ids"`
	ExperimentalPCM bool     `json:"experimental_pcm"`
	EncryptPayload  bool     `json:"encrypt_payload"`
	Source          string   `json:"source,omitempty"`
	UpdatedAt       string   `json:"updated_at"`
}

func rejectUnsupportedMultiroomSource(source string) bool {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "spotify", "bluetooth", "bluetooth_capture":
		return true
	default:
		return false
	}
}

func (s *Server) getGroupMultiroom(w http.ResponseWriter, r *http.Request) {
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

	s.mu.Lock()
	var sess *groupMultiroomSession
	if s.multiroomGroups != nil {
		if existing, exists := s.multiroomGroups[id]; exists {
			cp := *existing
			cp.SlaveIDs = slices.Clone(existing.SlaveIDs)
			sess = &cp
		}
	}
	s.mu.Unlock()

	members := make([]map[string]any, 0, len(rec.DeviceIDs))
	for _, devID := range rec.DeviceIDs {
		entry := map[string]any{
			"device_id":         devID,
			"online":            false,
			"multiroom_capable": false,
			"role":              "standalone",
			"experimental":      true,
			"payload_encrypted": false,
			"sync_converged":    false,
		}
		if d, err := s.deps.Reg.Get(devID); err == nil {
			entry["name"] = d.Name
			entry["online"] = d.Online
			entry["multiroom_capable"] = d.Capabilities[wire.CapMultiroom]
			var st wire.DeviceState
			if len(d.State) > 0 && json.Unmarshal(d.State, &st) == nil && st.Extra != nil {
				ex := st.Extra
				if role := ex["multiroom_role"]; role != "" {
					entry["role"] = role
				}
				entry["payload_encrypted"] = ex["multiroom_payload_encrypted"] == "true"
				entry["experimental_pcm"] = ex["multiroom_experimental_pcm"] == "true"
				entry["sync_converged"] = ex["multiroom_sync_converged"] == "true"
				if off := ex["multiroom_sync_offset_us"]; off != "" {
					entry["sync_offset_us"] = off
				}
				if sent := ex["multiroom_pcm_frames_sent"]; sent != "" {
					entry["pcm_frames_sent"] = sent
				}
				if delay := ex["multiroom_output_delay_ms"]; delay != "" {
					entry["output_delay_ms"] = delay
				}
			}
		}
		members = append(members, entry)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"experimental":         true,
		"physical_hw_verified": false,
		"group":                s.toGroupView(rec),
		"active":               sess != nil,
		"session":              sess,
		"members":              members,
		"unsupported_sources":  []string{"spotify", "bluetooth_capture"},
	})
}

func (s *Server) configureGroupMultiroom(w http.ResponseWriter, r *http.Request) {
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

	var in struct {
		MasterID        string             `json:"master_id"`
		SlaveIDs        []string           `json:"slave_ids,omitempty"`
		Source          string             `json:"source,omitempty"`
		ExperimentalPCM *bool              `json:"experimental_pcm,omitempty"`
		EncryptPayload  *bool              `json:"encrypt_payload,omitempty"`
		PeerAddrs       map[string]string  `json:"peer_addrs,omitempty"`
		SlavePCMAddrs   map[string]string  `json:"slave_pcm_addrs,omitempty"`
		OutputDelaysMs  map[string]float64 `json:"output_delays_ms,omitempty"`
		TimeoutSec      int                `json:"timeout_sec,omitempty"`
	}
	if !s.decodeBody(w, r, &in) {
		return
	}
	if rejectUnsupportedMultiroomSource(in.Source) {
		failJSON(w, http.StatusUnprocessableEntity, wire.ErrCommandUnsupported,
			"Experimental multiroom does not support Spotify Connect or Bluetooth capture; use MediaPlayer URL/radio streams")
		return
	}

	masterID := strings.TrimSpace(in.MasterID)
	if masterID == "" || !slices.Contains(rec.DeviceIDs, masterID) {
		failJSON(w, http.StatusBadRequest, wire.ErrInvalidPayload, "master_id must belong to the target device group")
		return
	}

	var slaveIDs []string
	if len(in.SlaveIDs) > 0 {
		for _, sid := range in.SlaveIDs {
			sid = strings.TrimSpace(sid)
			if sid == "" || sid == masterID || !slices.Contains(rec.DeviceIDs, sid) {
				failJSON(w, http.StatusBadRequest, wire.ErrInvalidPayload, "all slave_ids must be distinct group members other than master_id")
				return
			}
			if !slices.Contains(slaveIDs, sid) {
				slaveIDs = append(slaveIDs, sid)
			}
		}
	} else {
		for _, member := range rec.DeviceIDs {
			if member != masterID {
				slaveIDs = append(slaveIDs, member)
			}
		}
	}
	if len(slaveIDs) == 0 {
		failJSON(w, http.StatusBadRequest, wire.ErrInvalidPayload, "multiroom requires at least one slave device in the group")
		return
	}

	expPCM := true
	if in.ExperimentalPCM != nil {
		expPCM = *in.ExperimentalPCM
	}
	encPayload := expPCM
	if in.EncryptPayload != nil {
		encPayload = *in.EncryptPayload
	}

	timeout := s.deps.Cfg.CommandTimeoutDur()
	if in.TimeoutSec > 0 && in.TimeoutSec <= 120 {
		timeout = time.Duration(in.TimeoutSec) * time.Second
	}

	allTargets := append([]string{masterID}, slaveIDs...)
	devHosts := make(map[string]string, len(allTargets))
	for _, devID := range allTargets {
		d, err := s.deps.Reg.Get(devID)
		if err != nil || !d.Online {
			failJSON(w, http.StatusConflict, wire.ErrDeviceOffline, fmt.Sprintf("device %s is offline", devID))
			return
		}
		if !d.Capabilities[wire.CapMultiroom] {
			failJSON(w, http.StatusUnprocessableEntity, wire.ErrCommandUnsupported,
				fmt.Sprintf("device %s does not advertise %s (-multiroom required)", devID, wire.CapMultiroom))
			return
		}
		host := "127.0.0.1"
		if h, _, err := net.SplitHostPort(d.RemoteAddr); err == nil && h != "" {
			host = h
		}
		devHosts[devID] = host
	}

	// Probe control UDP ports (when not supplied in peer_addrs) and stop previous group session cleanly.
	ctrlAddrs := make(map[string]string, len(allTargets))
	for _, devID := range allTargets {
		if explicit := strings.TrimSpace(in.PeerAddrs[devID]); explicit != "" {
			ctrlAddrs[devID] = explicit
			continue
		}
		port := 11124
		c, _, _, out := s.dispatchDeviceCommand(r.Context(), devID, "", wire.CmdMultiroomStatus, json.RawMessage(`{}`), timeout)
		if c == http.StatusOK {
			if raw, ok := out["result"].(json.RawMessage); ok {
				var st struct {
					ControlPort int `json:"control_port"`
				}
				if json.Unmarshal(raw, &st) == nil && st.ControlPort > 0 {
					port = st.ControlPort
				}
			}
		}
		ctrlAddrs[devID] = net.JoinHostPort(devHosts[devID], strconv.Itoa(port))
	}

	keyBytes := make([]byte, 32)
	if _, err := rand.Read(keyBytes); err != nil {
		failJSON(w, http.StatusInternalServerError, wire.ErrInternal, "failed to allocate multiroom key")
		return
	}
	keyHex := hex.EncodeToString(keyBytes)
	sessBytes := make([]byte, 8)
	_, _ = rand.Read(sessBytes)
	sessionID := "mr-" + id + "-" + hex.EncodeToString(sessBytes)

	masterCtrlAddr := ctrlAddrs[masterID]
	slaveResults := make([]map[string]any, 0, len(slaveIDs))
	pcmPeers := make([]string, 0, len(slaveIDs))
	slaveCtrlPeers := make([]string, 0, len(slaveIDs))

	// Configure Slaves first so Master binds to active slave PCM listeners and Master clock responders exist.
	masterInitPayload := map[string]any{
		"role":             "master",
		"session_id":       sessionID,
		"source":           strings.TrimSpace(in.Source),
		"peers":            []string{},
		"auth_key_hex":     keyHex,
		"experimental_pcm": false,
		"encrypt_payload":  encPayload,
	}
	if d, hasDelay := in.OutputDelaysMs[masterID]; hasDelay {
		masterInitPayload["output_delay_ms"] = d
	}
	rawMasterInit, _ := json.Marshal(masterInitPayload)
	if c, ec, em, out := s.dispatchDeviceCommand(r.Context(), masterID, "", wire.CmdMultiroomConfigure, rawMasterInit, timeout); c != http.StatusOK || out["status"] != wire.StatusOK {
		if ec == "" {
			ec, em = wire.ErrInternal, fmt.Sprint(out["error"])
			c = http.StatusBadGateway
		}
		failJSON(w, c, ec, "failed to prepare multiroom master: "+em)
		return
	}

	for _, sid := range slaveIDs {
		slaveCtrlPeers = append(slaveCtrlPeers, ctrlAddrs[sid])
		slavePayload := map[string]any{
			"role":             "slave",
			"session_id":       sessionID,
			"source":           strings.TrimSpace(in.Source),
			"peers":            []string{masterCtrlAddr},
			"auth_key_hex":     keyHex,
			"experimental_pcm": expPCM,
			"encrypt_payload":  encPayload,
			"slave_pcm_listen": expPCM,
		}
		if explicitPCM := strings.TrimSpace(in.SlavePCMAddrs[sid]); explicitPCM != "" {
			slavePayload["slave_pcm_addr"] = explicitPCM
		} else {
			slavePayload["slave_pcm_addr"] = net.JoinHostPort(devHosts[sid], "0")
		}
		if d, hasDelay := in.OutputDelaysMs[sid]; hasDelay {
			slavePayload["output_delay_ms"] = d
		}
		rawSlave, _ := json.Marshal(slavePayload)
		c, ec, em, out := s.dispatchDeviceCommand(r.Context(), sid, "", wire.CmdMultiroomConfigure, rawSlave, timeout)
		if c != http.StatusOK || out["status"] != wire.StatusOK {
			s.rollbackMultiroomDevices(r.Context(), allTargets, timeout)
			if ec == "" {
				ec, em = wire.ErrInternal, fmt.Sprint(out["error"])
				c = http.StatusBadGateway
			}
			failJSON(w, c, ec, fmt.Sprintf("failed to configure slave %s: %s", sid, em))
			return
		}
		var pcmAddr string
		if resRaw, ok := out["result"].(json.RawMessage); ok {
			var parsed struct {
				PCMListenAddr string `json:"pcm_listen_addr"`
			}
			if json.Unmarshal(resRaw, &parsed) == nil && parsed.PCMListenAddr != "" {
				pcmAddr = parsed.PCMListenAddr
				pcmPeers = append(pcmPeers, pcmAddr)
			}
		}
		slaveResults = append(slaveResults, map[string]any{
			"device_id":       sid,
			"pcm_listen_addr": pcmAddr,
			"control_addr":    ctrlAddrs[sid],
		})
	}

	masterFinalPayload := map[string]any{
		"role":             "master",
		"session_id":       sessionID,
		"source":           strings.TrimSpace(in.Source),
		"peers":            slaveCtrlPeers,
		"pcm_peers":        pcmPeers,
		"experimental_pcm": expPCM,
		"encrypt_payload":  encPayload,
	}
	rawMasterFinal, _ := json.Marshal(masterFinalPayload)
	if c, ec, em, out := s.dispatchDeviceCommand(r.Context(), masterID, "", wire.CmdMultiroomConfigure, rawMasterFinal, timeout); c != http.StatusOK || out["status"] != wire.StatusOK {
		s.rollbackMultiroomDevices(r.Context(), allTargets, timeout)
		if ec == "" {
			ec, em = wire.ErrInternal, fmt.Sprint(out["error"])
			c = http.StatusBadGateway
		}
		failJSON(w, c, ec, "failed to finalize multiroom master: "+em)
		return
	}

	sess := &groupMultiroomSession{
		GroupID:         id,
		SessionID:       sessionID,
		MasterID:        masterID,
		SlaveIDs:        slices.Clone(slaveIDs),
		ExperimentalPCM: expPCM,
		EncryptPayload:  encPayload,
		Source:          strings.TrimSpace(in.Source),
		UpdatedAt:       time.Now().UTC().Format(time.RFC3339),
	}
	s.mu.Lock()
	if s.multiroomGroups == nil {
		s.multiroomGroups = make(map[string]*groupMultiroomSession)
	}
	s.multiroomGroups[id] = sess
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"experimental":         true,
		"physical_hw_verified": false,
		"session":              sess,
		"master": map[string]any{
			"device_id":    masterID,
			"control_addr": masterCtrlAddr,
		},
		"slaves":              slaveResults,
		"unsupported_sources": []string{"spotify", "bluetooth_capture"},
	})
}

func (s *Server) rollbackMultiroomDevices(ctx context.Context, deviceIDs []string, timeout time.Duration) {
	for _, devID := range deviceIDs {
		_, _, _, _ = s.dispatchDeviceCommand(ctx, devID, "", wire.CmdMultiroomStop, json.RawMessage(`{}`), timeout)
	}
}

func (s *Server) playGroupMultiroom(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, sess, ok := s.loadGroupAndMultiroomSession(w, id)
	if !ok {
		return
	}
	var in struct {
		URL    string `json:"url"`
		Title  string `json:"title,omitempty"`
		Artist string `json:"artist,omitempty"`
		Source string `json:"source,omitempty"`
	}
	if !s.decodeBody(w, r, &in) {
		return
	}
	if rejectUnsupportedMultiroomSource(in.Source) {
		failJSON(w, http.StatusUnprocessableEntity, wire.ErrCommandUnsupported,
			"Experimental multiroom does not support Spotify Connect or Bluetooth capture; use MediaPlayer URL/radio streams")
		return
	}

	cmd := wire.CmdPlaybackPlay
	payload := json.RawMessage(`{}`)
	if strings.TrimSpace(in.URL) != "" {
		cmd = "media.play_url"
		payload, _ = json.Marshal(map[string]string{
			"url":    strings.TrimSpace(in.URL),
			"title":  strings.TrimSpace(in.Title),
			"artist": strings.TrimSpace(in.Artist),
		})
	}
	c, ec, em, out := s.dispatchDeviceCommand(r.Context(), sess.MasterID, "", cmd, payload, s.deps.Cfg.CommandTimeoutDur())
	if c != http.StatusOK || out["status"] != wire.StatusOK {
		if ec == "" {
			ec, em = wire.ErrInternal, fmt.Sprint(out["error"])
			c = http.StatusBadGateway
		}
		failJSON(w, c, ec, "multiroom master playback failed: "+em)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"experimental": true,
		"group_id":     rec.ID,
		"master_id":    sess.MasterID,
		"command":      cmd,
		"result":       out["result"],
	})
}

func (s *Server) pauseGroupMultiroom(w http.ResponseWriter, r *http.Request) {
	rec, sess, ok := s.loadGroupAndMultiroomSession(w, r.PathValue("id"))
	if !ok {
		return
	}
	targets := storage.DeviceGroupRecord{ID: rec.ID, Name: rec.Name, DeviceIDs: append([]string{sess.MasterID}, sess.SlaveIDs...)}
	code, errCode, msg, out := s.executeGroupBatch(r.Context(), targets, wire.CmdPlaybackPause, json.RawMessage(`{}`), 0, true)
	if code != http.StatusOK {
		failJSON(w, code, errCode, msg)
		return
	}
	out["experimental"] = true
	out["master_id"] = sess.MasterID
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) stopGroupMultiroom(w http.ResponseWriter, r *http.Request) {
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
	s.stopAndClearGroupMultiroom(r.Context(), id)
	code, errCode, msg, out := s.executeGroupBatch(r.Context(), rec, wire.CmdPlaybackStop, json.RawMessage(`{}`), 0, true)
	if code != http.StatusOK {
		failJSON(w, code, errCode, msg)
		return
	}
	out["experimental"] = true
	out["stopped"] = true
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) loadGroupAndMultiroomSession(w http.ResponseWriter, id string) (storage.DeviceGroupRecord, *groupMultiroomSession, bool) {
	rec, ok, err := s.deps.Store.GetDeviceGroup(id)
	if err != nil {
		failJSON(w, http.StatusInternalServerError, wire.ErrInternal, "failed to load group")
		return storage.DeviceGroupRecord{}, nil, false
	}
	if !ok {
		failJSON(w, http.StatusNotFound, wire.ErrUnknownDevice, "group not found")
		return storage.DeviceGroupRecord{}, nil, false
	}
	s.mu.Lock()
	var sess *groupMultiroomSession
	if s.multiroomGroups != nil {
		if existing, exists := s.multiroomGroups[id]; exists {
			cp := *existing
			cp.SlaveIDs = slices.Clone(existing.SlaveIDs)
			sess = &cp
		}
	}
	s.mu.Unlock()
	if sess == nil {
		failJSON(w, http.StatusConflict, wire.ErrInvalidPayload, "multiroom is not configured for this group; call POST /api/v1/groups/{id}/multiroom first")
		return storage.DeviceGroupRecord{}, nil, false
	}
	return rec, sess, true
}

func (s *Server) stopAndClearGroupMultiroom(ctx context.Context, id string) {
	s.mu.Lock()
	var sess *groupMultiroomSession
	if s.multiroomGroups != nil {
		sess = s.multiroomGroups[id]
		delete(s.multiroomGroups, id)
	}
	s.mu.Unlock()
	if sess == nil {
		return
	}
	targets := append([]string{sess.MasterID}, sess.SlaveIDs...)
	s.rollbackMultiroomDevices(ctx, targets, s.deps.Cfg.CommandTimeoutDur())
}
