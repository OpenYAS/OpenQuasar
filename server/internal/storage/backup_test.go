package storage

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBackupPreservesExistingSnapshot(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	target := filepath.Join(t.TempDir(), "existing.db")
	const previous = "previous snapshot"
	if err := os.WriteFile(target, []byte(previous), 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.Backup(target); err == nil {
		t.Error("backup should reject an existing target")
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != previous {
		t.Fatalf("previous snapshot changed: %q, %v", got, err)
	}
}

func TestBackupPublishesReadableSnapshot(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	if err := store.UpsertDevice(DeviceRecord{ID: "fixture", FirstSeen: now, LastSeen: now}); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(t.TempDir(), "fixture's snapshot.db")
	if err := store.Backup(target); err != nil {
		t.Fatal(err)
	}
	backup, err := Open(target)
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	devices, err := backup.Devices()
	if err != nil || len(devices) != 1 || devices[0].ID != "fixture" {
		t.Fatalf("snapshot devices: %v, %v", devices, err)
	}
}
