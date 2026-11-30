package spotify

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestEnforceCacheLimitPrunesOldestAndPreservesDataDir(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "cache")
	dataDir := filepath.Join(root, "data")
	subDir := filepath.Join(cacheDir, "cache", "3a")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Write three ~600 KiB cached files (> 1 MB total limit = 1 MiB).
	payload := make([]byte, 600*1024)
	oldFile := filepath.Join(subDir, "old.file")
	midFile := filepath.Join(subDir, "mid.file")
	newFile := filepath.Join(cacheDir, "new.file")
	sessionFile := filepath.Join(dataDir, "credentials.json")

	for _, f := range []string{oldFile, midFile, newFile} {
		if err := os.WriteFile(f, payload, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(sessionFile, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	if err := os.Chtimes(oldFile, now.Add(-3*time.Hour), now.Add(-3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(midFile, now.Add(-2*time.Hour), now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(newFile, now.Add(-1*time.Hour), now.Add(-1*time.Hour)); err != nil {
		t.Fatal(err)
	}

	// 1 MiB limit: oldFile + midFile + newFile = 1800 KiB > 1024 KiB.
	// Deleting oldest two leaves newFile (600 KiB <= 1024 KiB) and empty subDir cleaned.
	enforceCacheLimit(cacheDir, dataDir, 1, nil)

	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("expected oldest cache file removed, stat err=%v", err)
	}
	if _, err := os.Stat(midFile); !os.IsNotExist(err) {
		t.Fatalf("expected second oldest cache file removed, stat err=%v", err)
	}
	if _, err := os.Stat(newFile); err != nil {
		t.Fatalf("expected newest cache file preserved: %v", err)
	}
	if _, err := os.Stat(subDir); !os.IsNotExist(err) {
		t.Fatalf("expected empty cache subdir removed, stat err=%v", err)
	}
	if _, err := os.Stat(sessionFile); err != nil {
		t.Fatalf("data_dir session file must never be deleted: %v", err)
	}
}

func TestEnforceCacheLimitSkipsWhenEqualToDataDir(t *testing.T) {
	dir := t.TempDir()
	session := filepath.Join(dir, "session.json")
	if err := os.WriteFile(session, make([]byte, 2<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	enforceCacheLimit(dir, dir, 1, nil)
	if _, err := os.Stat(session); err != nil {
		t.Fatalf("data_dir matching cache_dir must not be pruned: %v", err)
	}
}

func TestEnforceCacheLimitSkipsOverlappingDirectories(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "cache")
	dataDir := filepath.Join(cacheDir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}

	payload := make([]byte, 2<<20)
	cacheFile := filepath.Join(cacheDir, "cache.chunk")
	credsFile := filepath.Join(dataDir, "credentials.json")
	for _, f := range []string{cacheFile, credsFile} {
		if err := os.WriteFile(f, payload, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	enforceCacheLimit(cacheDir, dataDir, 1, nil)
	enforceCacheLimit(dataDir, cacheDir, 1, nil)
	if _, err := os.Stat(cacheFile); err != nil {
		t.Fatalf("expected overlapping cache preserved, got err=%v", err)
	}
	if _, err := os.Stat(credsFile); err != nil {
		t.Fatalf("expected credentials preserved, got err=%v", err)
	}
}
