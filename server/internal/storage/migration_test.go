package storage

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLegacySchemaMigrationAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	legacy, _, found := strings.Cut(schema, "CREATE TABLE IF NOT EXISTS ai_profiles")
	if !found {
		t.Fatal("legacy schema boundary missing")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(legacy); err != nil {
		db.Close()
		t.Fatal(err)
	}
	old := &Store{db: db}
	now := time.Now()
	if err := old.UpsertDevice(DeviceRecord{ID: "legacy", Name: "Existing speaker", FirstSeen: now, LastSeen: now}); err != nil {
		t.Fatal(err)
	}
	if err := old.SaveState("legacy", json.RawMessage(`{"volume":15}`), now); err != nil {
		t.Fatal(err)
	}
	if err := old.InsertCommand("legacy", "request-1", "ping", json.RawMessage("{}"), now); err != nil {
		t.Fatal(err)
	}
	if err := old.FinishCommand("legacy", "request-1", "ok", json.RawMessage("{\"value\":1}"), "", now); err != nil {
		t.Fatal(err)
	}
	if _, err := old.InsertEvent(now, "fixture.event", "legacy", json.RawMessage("{\"value\":2}")); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		devices, dErr := st.Devices()
		history, hErr := st.CommandHistory("legacy", 5)
		events, eErr := st.Events(0, 5)
		if dErr != nil || len(devices) != 1 || devices[0].ID != "legacy" ||
			hErr != nil || len(history) != 1 || history[0].Status != "ok" ||
			eErr != nil || len(events) != 1 || events[0].Type != "fixture.event" {
			t.Fatalf("legacy data failed after migration: %v %v %v", dErr, hErr, eErr)
		}
		state, _, ok, err := st.State("legacy")
		if err != nil || !ok || string(state) != `{"volume":15}` {
			t.Fatalf("legacy state did not persist: %v", err)
		}
		if i == 0 {
			if err := st.SaveAIProfile(AIProfileRecord{ID: "test-profile", Name: "Test", ProviderID: "test", ModelID: "fixture",
				AllowedToolsJSON: "[]", VoiceJSON: "{}", LimitsJSON: "{}", CreatedAt: now, UpdatedAt: now}); err != nil {
				t.Fatal(err)
			}
		}
		profiles, err := st.ListAIProfiles()
		if err != nil || len(profiles) != 1 || profiles[0].ID != "test-profile" {
			t.Fatalf("profile did not persist: %v", err)
		}
		var integrity string
		if err := st.db.QueryRow("PRAGMA quick_check").Scan(&integrity); err != nil || integrity != "ok" {
			t.Fatalf("SQLite quick_check: %s %v", integrity, err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
