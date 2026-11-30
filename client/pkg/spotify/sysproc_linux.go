//go:build linux

package spotify

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

func applySysProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}

func extractionStorage(dir string) error {
	var stat unix.Statfs_t
	if err := unix.Statfs(dir, &stat); err != nil {
		return err
	}
	// Linux filesystem magic values are 32-bit even when statfs uses a long.
	magic := uint32(stat.Type)
	if magic == unix.TMPFS_MAGIC || magic == unix.RAMFS_MAGIC {
		return errRAMStorage
	}
	return nil
}
