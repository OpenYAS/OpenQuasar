//go:build unix

package soak

import (
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type procStats struct {
	rssBytes uint64
	fdCount  int
	cpuTime  time.Duration
}

func readProcStats() procStats {
	var st procStats
	if raw, err := os.ReadFile("/proc/self/statm"); err == nil {
		fields := strings.Fields(string(raw))
		if len(fields) >= 2 {
			if pages, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				st.rssBytes = pages * uint64(os.Getpagesize())
			}
		}
	}
	if entries, err := os.ReadDir("/proc/self/fd"); err == nil {
		st.fdCount = len(entries)
	}
	var ru syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) == nil {
		st.cpuTime = time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
	}
	return st
}
