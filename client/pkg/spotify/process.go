package spotify

// Жизненный цикл процесса Soloist: поиск бинарника, подготовка к запуску
// (распаковка на flash), bundled-загрузчик, супервизия с перезапуском
// и оптимизирующее окружение (glibc malloc, apulse).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// resolveBinary находит исполняемый файл soloist: явный путь из конфига,
// собственный runtime-каталог дополнения (в том числе сжатый soloist.gz)
// или PATH.
func (m *Manager) resolveBinary() string {
	if m.cfg.BinaryPath != "" {
		if _, err := os.Stat(m.cfg.BinaryPath); err == nil {
			return m.cfg.BinaryPath
		}
	}
	local := filepath.Join(m.cfg.RuntimeDir, "bin", "soloist")
	if _, err := os.Stat(local); err == nil {
		return local
	}
	if _, err := os.Stat(local + ".gz"); err == nil {
		return local + ".gz"
	}
	if p, err := exec.LookPath("soloist"); err == nil {
		return p
	}
	return ""
}

// prepareBinary готовит бинарник к запуску. Для сжатого дистрибутива
// (soloist.gz) предпочтительно распаковать на постоянный носитель (ExtractDir,
// напр. /data): исполняемый файл с флеша работает через page cache — ядро
// выгружает неактивные страницы, и образ не держит ~27 МБ shmem в RAM
// (критично для устройств с 238 МБ, где memfd приводил к OOM-kill Soloist).
// Ошибка хранения блокирует запуск вместо распаковки в память.
func (m *Manager) prepareBinary(binPath string) (string, error) {
	if !strings.HasSuffix(binPath, ".gz") {
		return binPath, nil
	}

	if m.cfg.ExtractDir != "" {
		out := filepath.Join(m.cfg.ExtractDir, "soloist.run")
		hashFile := out + ".sha256"
		binHash, errHash := fileSHA256(binPath)
		if errHash == nil && binHash != "" {
			cachedHash, errRead := os.ReadFile(hashFile)
			if errRead == nil && strings.TrimSpace(string(cachedHash)) == binHash {
				if st, statErr := os.Stat(out); statErr == nil && st.Size() > 1024*1024 {
					if err := extractionStorage(m.cfg.ExtractDir); err != nil {
						return "", err
					}
					return out, nil
				}
			}
		}
		if err := extractToFile(binPath, out); err != nil {
			return "", fmt.Errorf("spotify: file-backed runtime unavailable: %w", err)
		}
		if binHash != "" {
			_ = os.WriteFile(hashFile, []byte(binHash), 0o644)
		}
		m.lg.Printf("[spotify] soloist extracted to %s (file-backed)", out)
		return out, nil
	}
	return "", fmt.Errorf("spotify: compressed Soloist requires an extraction directory")
}

// resolveLoader возвращает путь к bundled динамическому загрузчику, если
// дистрибутив soloist поставляется со своей libc (напр. сборки для прошивок
// со старым glibc). Явный конфиг имеет приоритет, затем авто-детект в lib64.
func (m *Manager) resolveLoader() (loader, libDir string) {
	libDir = m.cfg.LibDir
	loader = m.cfg.LoaderPath

	if libDir == "" {
		for _, dirName := range []string{"lib", "lib64"} {
			local := filepath.Join(m.cfg.RuntimeDir, dirName)
			if st, err := os.Stat(local); err == nil && st.IsDir() {
				libDir = local
				break
			}
		}
	}
	if loader == "" && libDir != "" {
		matches, _ := filepath.Glob(filepath.Join(libDir, "ld-linux-*.so.*"))
		if len(matches) > 0 {
			loader = matches[0]
		}
	}
	if loader != "" {
		if _, err := os.Stat(loader); err != nil {
			return "", ""
		}
	}
	if libDir != "" {
		if _, err := os.Stat(libDir); err != nil {
			libDir = ""
		}
	}
	return loader, libDir
}

// buildCmd формирует команду запуска Soloist: напрямую или через bundled
// загрузчик (дистрибутивы со собственным glibc).
func (m *Manager) buildCmd(ctx context.Context, execPath string, args []string) (*exec.Cmd, error) {
	loader, libDir := m.resolveLoader()
	if (m.cfg.LoaderPath != "" || m.cfg.LibDir != "") && (loader == "" || libDir == "") {
		return nil, fmt.Errorf("spotify: configured loader or library directory is unavailable")
	}
	var cmd *exec.Cmd
	if loader != "" && libDir != "" {
		loaderArgs := append([]string{"--inhibit-cache", "--library-path", libDir, execPath}, args...)
		m.lg.Printf("[spotify] launching via bundled loader %s %s", loader, maskArgs(loaderArgs))
		cmd = exec.CommandContext(ctx, loader, loaderArgs...)
	} else {
		m.lg.Printf("[spotify] launching %s %s", execPath, maskArgs(args))
		cmd = exec.CommandContext(ctx, execPath, args...)
	}
	return cmd, nil
}

// maskArgs скрывает секретные значения (--api-key, --token, --password) в логах (OQ-A19).
func maskArgs(args []string) string {
	out := make([]string, len(args))
	copy(out, args)
	for i, a := range out {
		lower := strings.ToLower(a)
		if (lower == "--api-key" || lower == "--token" || lower == "--password") && i+1 < len(out) {
			out[i+1] = "***"
		} else if strings.HasPrefix(lower, "--api-key=") {
			out[i] = "--api-key=***"
		} else if strings.HasPrefix(lower, "--token=") {
			out[i] = "--token=***"
		} else if strings.HasPrefix(lower, "--password=") {
			out[i] = "--password=***"
		}
	}
	return strings.Join(out, " ")
}

// envTuning возвращает оптимизирующие переменные окружения: glibc malloc
// тюнинг (одна арена и агрессивный возврат памяти ОС снижают RSS примерно
// вдвое) и apulse — PulseAudio-совместимый вывод напрямую в ALSA, если
// дистрибутив поставляется с lib64.
func (m *Manager) envTuning() []string {
	env := []string{
		"MALLOC_ARENA_MAX=1",
		"MALLOC_TRIM_THRESHOLD_=131072",
		"MALLOC_MMAP_THRESHOLD_=131072",
	}
	if _, err := os.Stat("/etc/ssl/certs/ca-certificates.crt"); err == nil {
		env = append(env, "SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt")
	}
	if _, libDir := m.resolveLoader(); libDir != "" {
		// ВАЖНО: без APULSE_EXTERNAL_VOLUME — иначе громкость Soloist (WS
		// set_volume и ползунок в приложении Spotify) уходит в «внешний
		// контроллер», которого нет, и не влияет на громкость динамика.
		// По умолчанию apulse мапит громкость на ALSA-микшер.
		env = append(env,
			"APULSE_PLAYBACK_DEVICE=plug:default",
			"APULSE_DIAG=0",
		)
		if _, err := os.Stat(filepath.Join(libDir, "alsa-lib")); err == nil {
			env = append(env, "ALSA_PLUGIN_DIR="+filepath.Join(libDir, "alsa-lib"))
		}
	}
	return env
}

// enableZram включает сжатый swap 64МБ на /dev/zram0 как страховку от OOM
// (Станция Лайт имеет всего ~238МБ RAM). Идемпотентно.
func (m *Manager) enableZram() {
	if !m.cfg.EnableZram {
		return
	}
	if _, err := os.Stat("/dev/zram0"); err != nil {
		return
	}
	if data, err := os.ReadFile("/sys/block/zram0/disksize"); err == nil {
		if size := strings.TrimSpace(string(data)); size != "" && size != "0" {
			return // уже активен
		}
	}
	_ = os.WriteFile("/sys/block/zram0/disksize", []byte("67108864"), 0o644)
	_ = exec.Command("mkswap", "/dev/zram0").Run()
	_ = exec.Command("swapon", "/dev/zram0").Run()
	_ = os.WriteFile("/proc/sys/vm/swappiness", []byte("20"), 0o644)
	_ = os.WriteFile("/proc/sys/vm/vfs_cache_pressure", []byte("150"), 0o644)
	m.lg.Printf("[spotify] zram swap 64MB enabled (swappiness=20)")
}

func (m *Manager) startProcess(ctx context.Context, binPath string) error {
	m.enableZram()

	_ = os.MkdirAll(m.cfg.DataDir, 0o755)
	_ = os.MkdirAll(m.cfg.CacheDir, 0o755)

	args := []string{
		"--device-name", m.cfg.DeviceName,
		"--ws", fmt.Sprintf("127.0.0.1:%d", m.cfg.WSPort),
	}
	apiKey := m.cfg.APIKey
	if apiKey == "" {
		for _, keyPath := range []string{
			filepath.Join(m.cfg.RuntimeDir, "api_key"),
			filepath.Join(filepath.Dir(m.cfg.RuntimeDir), "spotify", "api_key"),
			"/data/openquasar/spotify/api_key",
		} {
			if data, err := os.ReadFile(keyPath); err == nil {
				if k := strings.TrimSpace(string(data)); k != "" {
					apiKey = k
					break
				}
			}
		}
	}
	if apiKey != "" {
		args = append(args, "--api-key", apiKey)
	}
	if m.cfg.DataDir != "" {
		args = append(args, "--data-dir", m.cfg.DataDir)
	}
	if m.cfg.CacheDir != "" {
		args = append(args, "--cache-dir", m.cfg.CacheDir)
	}
	// Soloist принимает --cache-size только >= 100 МБ; меньшие (и большие)
	// значения CacheLimitMB (> 0) дополнительно контролирует OpenQuasar перед
	// запуском и после остановки Soloist.
	if m.cfg.CacheLimitMB >= 100 {
		args = append(args, "--cache-size", strconv.Itoa(m.cfg.CacheLimitMB))
	}
	if m.cfg.InitialVol > 0 {
		args = append(args, "--initial-volume", strconv.Itoa(m.cfg.InitialVol))
	}

	// Супервизия: при аварийном завершении перезапускаем демона (кроме
	// штатной остановки через Stop/ctx). Exit code 10 — истек 90-дневный
	// срок сборки Soloist, перезапуск бессмысленен до обновления бинарника.
	m.processDone = make(chan struct{})
	go func() {
		defer close(m.processDone)
		m.superviseLoop(ctx, binPath, args)
	}()

	return nil
}

func (m *Manager) superviseLoop(ctx context.Context, binPath string, args []string) {
	backoff := 2 * time.Second
	const maxFailures = 5
	status := RuntimeStatus{State: "starting"}
	publish := func(state string, pid int) {
		status.State, status.PID = state, pid
		copy := status
		m.runtime.Store(&copy)
	}
	defer func() {
		if ctx.Err() != nil {
			publish("stopped", 0)
		}
	}()
	for failures := 0; ctx.Err() == nil; failures++ {
		publish("starting", 0)
		enforceCacheLimit(m.cfg.CacheDir, m.cfg.DataDir, m.cfg.CacheLimitMB, m.lg)
		execPath, err := m.prepareBinary(binPath)
		if err != nil {
			publish("blocked", 0)
			m.lg.Printf("[spotify] prepare binary %s failed: %v", binPath, err)
			return
		} else {
			cmd, err := m.buildCmd(ctx, execPath, args)
			if err != nil {
				publish("blocked", 0)
				m.lg.Print(err)
				return
			}
			cmd.Env = append(os.Environ(), m.envTuning()...)
			applySysProcAttr(cmd)
			cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
			cmd.WaitDelay = 2 * time.Second
			logOut := m.lg.Writer()
			cmd.Stdout = logOut
			cmd.Stderr = logOut

			if err := cmd.Start(); err != nil {
				m.lg.Printf("[spotify] soloist start failed: %v", err)
			} else {
				publish("running", cmd.Process.Pid)
				m.lg.Printf("[spotify] soloist started, PID=%d", cmd.Process.Pid)

				started := time.Now()
				err = cmd.Wait()
				m.lg.Printf("[spotify] soloist process exited: %v", err)
				code := cmd.ProcessState.ExitCode()
				status.LastExit = &code
				if ctx.Err() != nil {
					publish("stopped", 0)
					return
				}
				if time.Since(started) >= time.Minute {
					failures, backoff = -1, 2*time.Second
				}

				if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 10 {
					publish("expired", 0)
					m.lg.Printf("[spotify] CRITICAL: Soloist binary has expired (90-day build limit). Download a fresh build from Spotify for Developers.")
					return
				}
			}
		}

		if ctx.Err() != nil {
			return
		}
		if failures+1 >= maxFailures {
			publish("failed", 0)
			m.lg.Printf("[spotify] restart budget exhausted after %d consecutive failures", maxFailures)
			return
		}
		publish("backoff", 0)

		m.lg.Printf("[spotify] soloist exited unexpectedly, restarting in %v...", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		status.Restarts++
		backoff = min(backoff*2, 30*time.Second)
	}
}
