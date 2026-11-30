package settings

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"openquasar/client/pkg/clientconf"
	"openquasar/client/pkg/device"
	"openquasar/client/pkg/mock"
	"openquasar/pkg/settingsapi"
	"openquasar/pkg/wire"
	"openquasar/sdk/plugin"
)

func TestWireSettingsReadOnlyPolicy(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Bind(Binding{Schema: plugin.Setting{ID: "example", Type: plugin.Boolean, RestartRequired: true}, Initial: false}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		url               string
		enabled, writable bool
	}{
		{"ws://127.0.0.1:8080", false, false},
		{"ws://10.0.0.3:8080", true, false},
		{"ws://localhost:8080", true, false},
		{"ws://[::1]:8080", true, true},
		{"wss://station-manager.example", true, true},
	}
	for _, tc := range cases {
		h := s.WrapWire(conflictingCapabilities{Handler: mock.New(clientconf.Default(), nil)}, tc.url, tc.enabled)
		if h.Capabilities()[wire.CmdSettingsApply] != tc.writable {
			t.Fatalf("bad capability for %+v", tc)
		}
		ctx := context.Background()
		body, _, err := h.HandleCommand(ctx, wire.CmdSettingsGet, nil)
		var snapshot settingsapi.Snapshot
		if err != nil || json.Unmarshal(body, &snapshot) != nil || len(snapshot.Settings) != 1 || snapshot.Settings[0].Writable != tc.writable {
			t.Fatalf("bad snapshot for %+v: %s %v", tc, body, err)
		}
		if !tc.writable {
			if _, _, err := h.HandleCommand(ctx, wire.CmdSettingsApply, nil); err == nil || err.Code != wire.ErrForbidden {
				t.Fatalf("write permitted for %+v", tc)
			}
		}
	}
}

type conflictingCapabilities struct{ device.Handler }

func (conflictingCapabilities) Capabilities() map[string]bool {
	return map[string]bool{wire.CmdSettingsApply: true, wire.CapDeviceState: true}
}
