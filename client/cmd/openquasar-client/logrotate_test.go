package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBoundedLogFileRotatesSingleBackup(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "client.log")

	w, err := openBoundedLogFile(logPath, 64)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	line := strings.Repeat("A", 30) + "\n"
	for i := 0; i < 6; i++ {
		if _, err := w.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	curInfo, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("active log missing: %v", err)
	}
	prevInfo, err := os.Stat(logPath + ".prev")
	if err != nil {
		t.Fatalf("rotated backup missing: %v", err)
	}
	if curInfo.Size() > 64 {
		t.Fatalf("active log exceeded cap: %d > 64", curInfo.Size())
	}
	if prevInfo.Size() > 64 {
		t.Fatalf("previous log exceeded cap: %d > 64", prevInfo.Size())
	}
}
