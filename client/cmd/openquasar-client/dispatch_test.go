package main

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"
)

func TestDispatchExecutable_MaindVersion(t *testing.T) {
	// Перехватываем stdout
	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	args := []string{"maind", "--version"}
	handled := dispatchExecutable(args)

	w.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	io.Copy(&buf, r)
	output := strings.TrimSpace(buf.String())

	if !handled {
		t.Errorf("expected maind to be handled")
	}
	if output == "" {
		t.Errorf("expected non-empty version output")
	}
}

func TestDispatchExecutable_MaindFullInfo(t *testing.T) {
	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	args := []string{"maind", "--full-info"}
	handled := dispatchExecutable(args)

	w.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	io.Copy(&buf, r)
	output := buf.String()

	if !handled {
		t.Errorf("expected maind to be handled")
	}
	if !strings.Contains(output, "device_id") || !strings.Contains(output, "platform") {
		t.Errorf("expected json with device_id and platform, got: %s", output)
	}
}

func TestDispatchExecutable_LedUtil(t *testing.T) {
	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	args := []string{"led_util"}
	handled := dispatchExecutable(args)

	w.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	io.Copy(&buf, r)
	output := buf.String()

	if !handled {
		t.Errorf("expected led_util to be handled")
	}
	if !strings.Contains(output, "Usage: led_util") {
		t.Errorf("expected usage output, got: %s", output)
	}
}
