//go:build !linux

package spotify

import "os/exec"

func applySysProcAttr(cmd *exec.Cmd) {}

func extractionStorage(string) error { return nil }
