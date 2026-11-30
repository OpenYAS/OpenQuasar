package api

import (
	"errors"
	"net/http"
	"strconv"

	"openquasar/server/internal/speech"
)

func (s *Server) ttsAvailable(w http.ResponseWriter, r *http.Request) bool {
	switch {
	case !settingsTrustedConnection(r):
		failJSON(w, http.StatusForbidden, "TTS_TRANSPORT_FORBIDDEN", "TTS requires HTTPS or loopback")
	case s.deps.TTS == nil:
		failJSON(w, http.StatusServiceUnavailable, "TTS_DISABLED", "TTS is not configured")
	case !s.adminAuthorized(r) && !s.deps.TTS.AllowsDevice(r.Header.Get("X-Device-ID")):
		failJSON(w, http.StatusForbidden, "TTS_DEVICE_FORBIDDEN", "device is not authorized for TTS")
	default:
		return true
	}
	return false
}

func (s *Server) ttsCapabilities(w http.ResponseWriter, r *http.Request) {
	if !s.ttsAvailable(w, r) {
		return
	}
	res := map[string]any{"synthesize": true, "formats": []string{"wav"}, "streaming": false}
	if m := s.deps.TTS.Model(); m != "" {
		res["model"] = m
	}
	if v := s.deps.TTS.Voice(); v != "" {
		res["voice"] = v
	}
	if dp := s.deps.TTS.DefaultProfile(); dp != "" {
		res["default_profile"] = dp
	}
	if tel, ok := s.deps.TTS.Telemetry(); ok {
		res["telemetry"] = tel
	}
	writeJSON(w, 200, res)
}

func (s *Server) ttsSynthesize(w http.ResponseWriter, r *http.Request) {
	if !s.ttsAvailable(w, r) {
		return
	}
	var req struct {
		ProfileID string `json:"profile_id"`
		Text      string `json:"text"`
	}
	if !s.decodeBody(w, r, &req) {
		return
	}
	if !s.deps.TTS.AllowsProfile(req.ProfileID) {
		failJSON(w, http.StatusForbidden, "TTS_PROFILE_FORBIDDEN", "profile is not authorized for TTS")
		return
	}
	audio, err := s.deps.TTS.Synthesize(r.Context(), req.Text)
	if err != nil {
		switch {
		case errors.Is(err, speech.ErrInvalidText):
			failJSON(w, http.StatusBadRequest, "TTS_INVALID_TEXT", "invalid synthesis text")
		case errors.Is(err, speech.ErrBusy):
			failJSON(w, http.StatusTooManyRequests, "TTS_BUSY", "too many TTS requests")
		default:
			failJSON(w, http.StatusBadGateway, "TTS_UPSTREAM_ERROR", "TTS upstream did not return valid audio")
		}
		return
	}
	w.Header().Set("Content-Type", "audio/wav")
	w.Header().Set("X-Audio-Sample-Rate", strconv.Itoa(audio.Format.SampleRate))
	w.Header().Set("X-Audio-Channels", strconv.Itoa(audio.Format.Channels))
	w.Header().Set("Content-Length", strconv.Itoa(len(audio.WAV)))
	_, _ = w.Write(audio.WAV)
}
