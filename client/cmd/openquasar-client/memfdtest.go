//go:build linux

package main

import (
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"os/exec"

	"golang.org/x/sys/unix"
)

// memfdtest — диагностическая утилита: воспроизводит запуск gz-бинарника
// через memfd + bundled loader и печатает вывод ребенка.
// usage: openquasar-client memfdtest <bin.gz> <loader> <libdir> [args...]
func init() {
	memfdTestHook = runMemfdTest
}

func runMemfdTest(args []string) {
	if len(args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: memfdtest <bin.gz> <loader> <libdir> [args...]")
		os.Exit(2)
	}
	gzPath, loader, libDir := args[0], args[1], args[2]
	progArgs := args[3:]
	if len(progArgs) == 0 {
		progArgs = []string{"--version"}
	}

	f, err := os.Open(gzPath)
	if err != nil {
		fmt.Println("open:", err)
		return
	}
	defer f.Close()
	gzr, err := gzip.NewReader(f)
	if err != nil {
		fmt.Println("gzip:", err)
		return
	}
	defer gzr.Close()

	fd, err := unix.MemfdCreate("openquasar-soloist", unix.MFD_CLOEXEC)
	if err != nil {
		fmt.Println("memfd_create:", err)
		return
	}
	mem := os.NewFile(uintptr(fd), "memfd:soloist")
	n, err := io.Copy(mem, gzr)
	if err != nil {
		fmt.Println("copy:", err)
		return
	}
	fmt.Printf("[memfdtest] decompressed %d bytes into memfd fd=%d\n", n, fd)

	cmdArgs := append([]string{"--library-path", libDir, "/proc/self/fd/3"}, progArgs...)
	cmd := exec.Command(loader, cmdArgs...)
	cmd.ExtraFiles = []*os.File{mem}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err = cmd.Run()
	fmt.Printf("[memfdtest] exit: %v\n", err)
}
