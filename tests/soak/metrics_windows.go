//go:build windows

package soak

import (
	"syscall"
	"time"
	"unsafe"
)

var (
	modKernel32                 = syscall.NewLazyDLL("kernel32.dll")
	procGetProcessHandleCount   = modKernel32.NewProc("GetProcessHandleCount")
	procK32GetProcessMemoryInfo = modKernel32.NewProc("K32GetProcessMemoryInfo")
)

type processMemoryCounters struct {
	cb                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

type procStats struct {
	rssBytes uint64
	fdCount  int
	cpuTime  time.Duration
}

func readProcStats() procStats {
	var st procStats
	h, err := syscall.GetCurrentProcess()
	if err != nil {
		return st
	}

	var cnt uint32
	if r, _, _ := procGetProcessHandleCount.Call(uintptr(h), uintptr(unsafe.Pointer(&cnt))); r != 0 {
		st.fdCount = int(cnt)
	}

	var pmc processMemoryCounters
	pmc.cb = uint32(unsafe.Sizeof(pmc))
	if r, _, _ := procK32GetProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.cb)); r != 0 {
		st.rssBytes = uint64(pmc.WorkingSetSize)
	}

	var cTime, eTime, kTime, uTime syscall.Filetime
	if syscall.GetProcessTimes(h, &cTime, &eTime, &kTime, &uTime) == nil {
		// Filetimes from GetProcessTimes are durations in 100ns ticks, NOT 1601 wall timestamps.
		uTicks := uint64(uTime.HighDateTime)<<32 | uint64(uTime.LowDateTime)
		kTicks := uint64(kTime.HighDateTime)<<32 | uint64(kTime.LowDateTime)
		st.cpuTime = time.Duration(uTicks+kTicks) * 100 * time.Nanosecond
	}
	return st
}
