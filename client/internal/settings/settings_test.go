package settings

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"openquasar/sdk/plugin"
)

func TestSettingsPersistenceAndRollback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "client.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	current := 10
	b := Binding{Schema: plugin.IntSetting("step", "Volume step", 10, 1, 25), Initial: 10,
		Apply: func(next, prev json.RawMessage) (func() error, error) {
			if Decode[int](next) == 7 {
				return nil, errors.New("apply failed")
			}
			current = Decode[int](next)
			return func() error { current = Decode[int](prev); return nil }, nil
		}}
	secret := Binding{Schema: plugin.Setting{ID: "secret", Type: plugin.String, Default: "old-secret", Secret: true, RestartRequired: true}, Initial: "old-secret"}
	for _, binding := range []Binding{b, secret} {
		if _, err := s.Bind(binding); err != nil {
			t.Fatal(err)
		}
	}
	if pending, err := s.Set("step", json.RawMessage("5")); err != nil || pending || current != 5 {
		t.Fatalf("step: %v %v %d", pending, err, current)
	}
	for _, value := range []string{"0", "26", "7", "null", "\"5\""} {
		if _, err := s.Set("step", json.RawMessage(value)); err == nil || current != 5 {
			t.Fatalf("accepted %s or changed runtime: %d", value, current)
		}
	}
	if pending, err := s.Set("secret", json.RawMessage(`"new-secret"`)); err != nil || !pending {
		t.Fatalf("secret: %v %v", pending, err)
	}
	assertRedacted := func(s *Service) {
		t.Helper()
		data, _ := json.Marshal(s.Snapshot())
		if strings.Contains(string(data), "new-secret") || strings.Contains(string(data), "old-secret") {
			t.Fatal("secret leaked in schema or values")
		}
	}
	assertRedacted(s)
	reloaded, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := reloaded.Bind(b); err != nil || Decode[int](raw) != 5 {
		t.Fatalf("reload step: %s %v", raw, err)
	}
	if raw, err := reloaded.Bind(secret); err != nil || Decode[string](raw) != "new-secret" {
		t.Fatal("secret override was not reloaded")
	}
	assertRedacted(reloaded)
	// Replacing the destination with a directory forces rename failure after apply.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Set("step", json.RawMessage("6")); err == nil || current != 5 {
		t.Fatalf("save rollback: %v, current=%d", err, current)
	}
}
