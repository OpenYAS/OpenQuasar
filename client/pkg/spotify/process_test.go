package spotify

import (
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSoloistExpiredProcessIsReportedWithoutRestart(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m := NewManager(Config{RuntimeDir: t.TempDir()}, nil)
	m.superviseLoop(ctx, executable, []string{"-test.run=^TestSoloistExitFixture$", "--", "soloist-expired-fixture"})
	got := m.RuntimeStatus()
	if got.State != "expired" || got.PID != 0 || got.Restarts != 0 || got.LastExit == nil || *got.LastExit != 10 {
		t.Fatalf("unexpected supervisor status: %+v", got)
	}
}

func TestSoloistExitFixture(t *testing.T) {
	if os.Args[len(os.Args)-1] == "soloist-expired-fixture" {
		os.Exit(10)
	}
}

func TestCompressedSoloistFailsWithoutFileBackedOutput(t *testing.T) {
	dir := t.TempDir()
	blocked := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocked, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	compressed := filepath.Join(dir, "soloist.gz")
	input, err := os.Create(compressed)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(input)
	if _, err := gz.Write([]byte("executable fixture")); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	m := NewManager(Config{ExtractDir: filepath.Join(blocked, "not-a-directory")}, nil)
	if path, err := m.prepareBinary(compressed); path != "" || err == nil {
		t.Fatalf("expected file-backed preparation failure, got %q %v", path, err)
	}
}

func TestBundledSoloistDoesNotFallBackToHostLoader(t *testing.T) {
	m := NewManager(Config{LoaderPath: filepath.Join(t.TempDir(), "missing-loader")}, nil)
	if cmd, err := m.buildCmd(context.Background(), "soloist", nil); cmd != nil || err == nil {
		t.Fatalf("explicit loader was ignored: %v %v", cmd, err)
	}
}

func TestMaskArgs(t *testing.T) {
	cases := []struct {
		in   []string
		want string
	}{
		{
			in:   []string{"soloist", "--api-key", "super_secret_123", "--data-dir", "/data/spotify"},
			want: "soloist --api-key *** --data-dir /data/spotify",
		},
		{
			in:   []string{"soloist", "--api-key=secret_val", "--other", "ok"},
			want: "soloist --api-key=*** --other ok",
		},
		{
			in:   []string{"soloist", "--token", "tok123", "--password=pass456"},
			want: "soloist --token *** --password=***",
		},
	}

	for _, c := range cases {
		got := maskArgs(c.in)
		if got != c.want {
			t.Errorf("maskArgs(%v) = %q, want %q", c.in, got, c.want)
		}
		if strings.Contains(got, "secret") || strings.Contains(got, "pass456") || strings.Contains(got, "tok123") {
			t.Errorf("secret leaked in masked args: %s", got)
		}
	}
}

func TestBinaryHashCaching(t *testing.T) {
	tmpDir := t.TempDir()
	binFile := filepath.Join(tmpDir, "dummy_bin.gz")
	if err := os.WriteFile(binFile, []byte("content_v1"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}

	h1, err := fileSHA256(binFile)
	if err != nil || h1 == "" {
		t.Fatalf("fileSHA256: %v", err)
	}

	// Изменяем содержимое файла
	if err := os.WriteFile(binFile, []byte("content_v2_updated"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}

	h2, err := fileSHA256(binFile)
	if err != nil || h2 == "" {
		t.Fatalf("fileSHA256 v2: %v", err)
	}

	if h1 == h2 {
		t.Fatalf("hash did not change after content update")
	}
}
