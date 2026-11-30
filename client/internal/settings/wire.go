package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/url"

	"openquasar/client/pkg/device"
	"openquasar/pkg/settingsapi"
	"openquasar/pkg/wire"
)

type wireHandler struct {
	device.Handler
	settings *Service
	write    bool
}

func (s *Service) WrapWire(next device.Handler, serverURL string, enableWrite bool) device.Handler {
	return &wireHandler{Handler: next, settings: s, write: enableWrite && trustedTransport(serverURL)}
}

func trustedTransport(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return false
	}
	if u.Scheme == "wss" {
		return true
	}
	return u.Scheme == "ws" && net.ParseIP(u.Hostname()).IsLoopback()
}

func (h *wireHandler) Capabilities() map[string]bool {
	caps := map[string]bool{}
	for capability, value := range h.Handler.Capabilities() {
		caps[capability] = value
	}
	delete(caps, wire.CmdSettingsApply)
	caps[wire.CmdSettingsGet] = true
	if h.write && h.settings.path != "" {
		caps[wire.CmdSettingsApply] = true
	}
	return caps
}

func (h *wireHandler) HandleCommand(ctx context.Context, command string, params json.RawMessage) (json.RawMessage, bool, *device.CommandError) {
	switch command {
	case wire.CmdSettingsGet:
		body := bytes.TrimSpace(params)
		if len(body) > 0 && !bytes.Equal(body, []byte("null")) && !emptyObject(body) {
			return nil, false, device.ErrPayload("settings discovery takes no parameters")
		}
		return encodeWire(h.settings.snapshot(true, h.write), false)
	case wire.CmdSettingsApply:
		if !h.write || h.settings.path == "" {
			return nil, false, &device.CommandError{Code: wire.ErrForbidden, Message: "remote settings writes are disabled for this connection"}
		}
		var req settingsapi.ApplyRequest
		d := json.NewDecoder(bytes.NewReader(params))
		d.DisallowUnknownFields()
		if len(params) > 64<<10 || d.Decode(&req) != nil || d.Decode(new(any)) != io.EOF {
			return nil, false, device.ErrPayload("expected one settings update object")
		}
		if ctx.Err() != nil {
			return nil, false, &device.CommandError{Code: wire.ErrDeviceOffline, Message: "settings connection closed"}
		}
		result, err := h.settings.apply(req, true)
		if err != nil {
			return nil, false, &device.CommandError{Code: err.Code, Message: err.Message}
		}
		return encodeWire(result, result.Changed && req.ID == "audio.maximum_volume")
	default:
		return h.Handler.HandleCommand(ctx, command, params)
	}
}

func emptyObject(raw []byte) bool {
	var fields map[string]json.RawMessage
	return json.Unmarshal(raw, &fields) == nil && fields != nil && len(fields) == 0
}

func encodeWire(value any, changed bool) (json.RawMessage, bool, *device.CommandError) {
	body, err := json.Marshal(value)
	if err != nil || len(body) > wire.MaxMessageSize-4096 {
		return nil, changed, &device.CommandError{Code: wire.ErrInternal, Message: "settings result is unavailable"}
	}
	return body, changed, nil
}
