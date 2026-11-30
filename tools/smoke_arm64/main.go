package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
)

// DiagnosticInfo содержит безопасные неконфиденциальные факты выполнения дымового теста.
type DiagnosticInfo struct {
	Status         string
	OS             string
	Arch           string
	NumCPU         int
	GoVersion      string
	PID            int
	PPID           int
	Model          string
	MemAvailableKB string
}

// FileReader абстрагирует чтение псевдофайлов для безопасного модульного тестирования.
type FileReader interface {
	ReadFile(name string) ([]byte, error)
}

type osFileReader struct{}

func (osFileReader) ReadFile(name string) ([]byte, error) {
	return os.ReadFile(name)
}

func readDeviceModel(fs FileReader) string {
	data, err := fs.ReadFile("/proc/device-tree/model")
	if err != nil {
		return "UNKNOWN"
	}
	cleaned := bytes.TrimRight(data, "\x00\r\n ")
	if len(cleaned) == 0 {
		return "UNKNOWN"
	}
	return string(cleaned)
}

func readMemAvailable(fs FileReader) string {
	data, err := fs.ReadFile("/proc/meminfo")
	if err != nil {
		return "UNKNOWN"
	}
	lines := strings.Split(string(data), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "MemAvailable:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				return fields[1] + " kB"
			}
		}
	}
	return "UNKNOWN"
}

// CollectDiagnostics собирает параметры среды без каких-либо побочных эффектов.
// Не открывает сокетов, не использует ALSA, LED, evdev или системные вызовы изменения состояния.
func CollectDiagnostics(fs FileReader) DiagnosticInfo {
	return DiagnosticInfo{
		Status:         "SMOKE_TEST_OK",
		OS:             runtime.GOOS,
		Arch:           runtime.GOARCH,
		NumCPU:         runtime.NumCPU(),
		GoVersion:      runtime.Version(),
		PID:            os.Getpid(),
		PPID:           os.Getppid(),
		Model:          readDeviceModel(fs),
		MemAvailableKB: readMemAvailable(fs),
	}
}

// FormatOutput форматирует результаты проверки в простой детерминированный текстовый формат.
func FormatOutput(info DiagnosticInfo, w io.Writer) {
	fmt.Fprintf(w, "STATUS: %s\n", info.Status)
	fmt.Fprintf(w, "GOOS: %s\n", info.OS)
	fmt.Fprintf(w, "GOARCH: %s\n", info.Arch)
	fmt.Fprintf(w, "NUM_CPU: %d\n", info.NumCPU)
	fmt.Fprintf(w, "GO_VERSION: %s\n", info.GoVersion)
	fmt.Fprintf(w, "PID: %d\n", info.PID)
	fmt.Fprintf(w, "PPID: %d\n", info.PPID)
	fmt.Fprintf(w, "MODEL: %s\n", info.Model)
	fmt.Fprintf(w, "MEM_AVAILABLE: %s\n", info.MemAvailableKB)
}

func main() {
	info := CollectDiagnostics(osFileReader{})
	FormatOutput(info, os.Stdout)
}
