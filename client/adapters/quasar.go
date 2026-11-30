// Package adapters — QuasarAdapter для работы OpenQuasar Client непосредственно
// со штатной платформой Yandex Quasar на устройстве (или эмуляторе).
package adapters

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"openquasar/client/pkg/paths"
	"openquasar/compatibility/quasarcfg"
)

// QuasarAudioAdapter управляет громкостью через штатный скрипт
// /system/vendor/quasar/set_volume.sh и ALSA amixer.
type QuasarAudioAdapter struct{}

func (QuasarAudioAdapter) AudioAvailable() bool {
	// Проверяем наличие amixer или set_volume.sh
	if _, err := os.Stat(paths.QuasarVendorPath("set_volume.sh")); err == nil {
		return true
	}
	_, err := exec.LookPath("amixer")
	return err == nil
}

func (QuasarAudioAdapter) SetVolume(v int) error {
	if v < 0 || v > 100 {
		return errors.New("volume must be 0..100")
	}
	// Сначала пробуем штатный set_volume.sh
	if _, err := os.Stat(paths.QuasarVendorPath("set_volume.sh")); err == nil {
		cmd := exec.Command(paths.QuasarVendorPath("set_volume.sh"), strconv.Itoa(v))
		if out, err := cmd.CombinedOutput(); err == nil {
			return nil
		} else {
			_ = out
		}
	}
	// Запасной прямой amixer
	cmd := exec.Command("amixer", "set", "Master", fmt.Sprintf("%d%%", v))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("amixer set: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (QuasarAudioAdapter) Volume() (int, error) {
	cmd := exec.Command("amixer", "get", "Master")
	out, err := cmd.Output()
	if err != nil {
		return 0, fmt.Errorf("amixer get: %w", err)
	}
	// Ищем паттерн "[42%]"
	s := string(out)
	idx := strings.Index(s, "[")
	if idx >= 0 {
		end := strings.Index(s[idx:], "%]")
		if end > 0 {
			val := s[idx+1 : idx+end]
			if v, err := strconv.Atoi(val); err == nil {
				return v, nil
			}
		}
	}
	return 0, errors.New("failed to parse amixer volume")
}

func (QuasarAudioAdapter) Play() error             { return ErrUnsupported }
func (QuasarAudioAdapter) Pause() error            { return ErrUnsupported }
func (QuasarAudioAdapter) Stop() error             { return ErrUnsupported }
func (QuasarAudioAdapter) Next() error             { return ErrUnsupported }
func (QuasarAudioAdapter) Prev() error             { return ErrUnsupported }
func (QuasarAudioAdapter) Playing() (bool, error)  { return false, ErrUnsupported }
func (QuasarAudioAdapter) PlaybackAvailable() bool { return false }

// QuasarInfoAdapter запрашивает параметры устройства у оригинального quasar.cfg
// и/или бинарника /system/vendor/quasar/maind.
type QuasarInfoAdapter struct {
	Cfg      *quasarcfg.QuasarConfig
	CfgPath  string
	Platform string
}

func (q QuasarInfoAdapter) Info() (map[string]string, error) {
	plat := strings.TrimSpace(q.Platform)
	if plat == "" {
		plat = "yandexmicro"
	}
	m := map[string]string{
		"platform": plat,
		"backend":  "original-quasar",
	}

	if q.Cfg != nil {
		m["yandex_uniproxy_url"] = q.Cfg.Aliced.UniProxyUrl
		m["yandex_uniproxy_quic_url"] = q.Cfg.Aliced.UniProxyQuicUrl
		m["yandex_backend_url"] = q.Cfg.Common.BackendUrl
		m["yandex_arpc_server_url"] = q.Cfg.ArpcClient.ServerUrl
		m["yandex_device_name"] = q.Cfg.Authd.DeviceName
		m["yandex_authd_port"] = strconv.Itoa(q.Cfg.Authd.Port)
		m["yandex_glagold_external_port"] = strconv.Itoa(q.Cfg.Glagold.ExternalPort)
		m["yandex_glagold_port"] = strconv.Itoa(q.Cfg.Glagold.Port)
		m["yandex_passport_url"] = q.Cfg.Authd.PassportUrl
		m["yandex_login_url"] = q.Cfg.Authd.LoginUrl
		m["firmware"] = q.Cfg.Common.SoftwareVersion

		// Проверяем наличие account_storage.dat
		candidates := []string{
			"/data/quasar/account_storage.dat",
			q.Cfg.Authd.AccountStorageFile,
			paths.QuasarVendorPath(q.Cfg.Authd.AccountStorageFile),
		}
		for _, cand := range candidates {
			if cand == "" {
				continue
			}
			if acc, err := quasarcfg.ParseAccountStorage(cand); err == nil && acc.Present {
				m["yandex_account_present"] = "true"
				if acc.XToken != "" {
					m["yandex_account_xtoken_present"] = "true"
				}
				break
			}
		}

		// Выполняем опрос доступности эндпоинтов
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		probes := quasarcfg.ProbeEndpoints(ctx, q.Cfg)
		for k, p := range probes {
			m["probe_"+k] = p.Status
		}
	}

	// Безопасное определение версии и параметров прошивки.
	// Не запускаем недокументированный maind --device-id (нет подтверждённых побочных эффектов).
	// Все идентификаторы устройства маскируются при выводе.
	if verBytes, err := os.ReadFile(paths.QuasarVendorPath("version_full")); err == nil {
		m["firmware"] = strings.TrimSpace(string(verBytes))
	} else if _, err := os.Stat(paths.QuasarVendorPath("maind")); err == nil {
		cmd := exec.Command(paths.QuasarVendorPath("maind"), "--version")
		cmd.Env = append(os.Environ(), "LD_LIBRARY_PATH="+paths.QuasarVendorPath("libs"))
		if out, err := cmd.Output(); err == nil {
			for _, line := range strings.Split(string(out), "\n") {
				if strings.HasPrefix(line, "Quasar Software Version:") {
					m["firmware"] = strings.TrimSpace(strings.TrimPrefix(line, "Quasar Software Version:"))
				}
				if strings.HasPrefix(line, "Software Revision:") {
					m["revision"] = strings.TrimSpace(strings.TrimPrefix(line, "Software Revision:"))
				}
			}
		}
	}

	if rawID, ok := m["device_id"]; ok {
		m["device_id"] = MaskIdentifier(rawID)
	}

	// Проверяем живую доступность ASIO IPC (порт 9899 glagold)
	if conn, err := net.DialTimeout("tcp", "127.0.0.1:9899", 500*time.Millisecond); err == nil {
		conn.Close()
		m["quasar_asio_glagold"] = "active"
	} else {
		m["quasar_asio_glagold"] = "offline"
	}

	// Проверяем живую доступность Glagol WS (порт 1961)
	dialer := websocket.Dialer{
		TLSClientConfig:  &tls.Config{InsecureSkipVerify: true, ServerName: "localhost"},
		HandshakeTimeout: 500 * time.Millisecond,
	}
	if conn, resp, err := dialer.Dial(fmt.Sprintf("wss://127.0.0.1:%d/", paths.GlagolPort), http.Header{}); err == nil {
		conn.Close()
		m["quasar_glagol_ws"] = "active (HTTP 101 WebSocket++)"
	} else {
		if resp != nil {
			m["quasar_glagol_ws"] = fmt.Sprintf("reachable (HTTP %d)", resp.StatusCode)
		} else {
			m["quasar_glagol_ws"] = "offline"
		}
	}

	return m, nil
}

// MaskIdentifier маскирует чувствительные идентификаторы (device_id, серийные номера)
// перед сохранением или выводом. Делегирует в quasarcfg.MaskIdentifier.
func MaskIdentifier(s string) string {
	return quasarcfg.MaskIdentifier(s)
}

// QuasarDiagQuery отключён в соответствии с правилом clean-room: поле 185 не входит
// в подтверждённый envelope и не имеет доказательства EV-xxxx.
func QuasarDiagQuery() (string, error) {
	return "", errors.New("quasar diag query: disabled per clean-room rules (field 185 has no EV proof)")
}

// QuasarLEDAdapter вызывает /system/vendor/quasar/led_util для воспроизведения анимаций.
type QuasarLEDAdapter struct{}

var patternNameRegex = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

// Переменные путей для возможности подмены в тестах
var (
	ledPatternsDir = paths.QuasarVendorPath("ledpatterns")
	ledUtilPath    = paths.QuasarVendorPath("led_util")
)

func (QuasarLEDAdapter) LEDAvailable() bool {
	// led_util присутствует, но прямое RGB-управление не поддерживается (только паттерны)
	return false
}

func (QuasarLEDAdapter) RGBAvailable() bool {
	return false
}

func (QuasarLEDAdapter) PatternAvailable() bool {
	_, err := os.Stat(ledUtilPath)
	return err == nil
}

func (QuasarLEDAdapter) SetRGB(r, g, b uint8) error {
	return ErrUnsupported
}

func (QuasarLEDAdapter) PlayPattern(patternName string) error {
	if !patternNameRegex.MatchString(patternName) {
		return fmt.Errorf("invalid pattern name: %q (must match ^[a-z0-9_-]{1,64}$)", patternName)
	}

	entries, err := os.ReadDir(ledPatternsDir)
	if err != nil {
		return fmt.Errorf("patterns directory unavailable: %w", err)
	}

	targetFile := patternName + ".led"
	found := false
	for _, entry := range entries {
		if !entry.IsDir() && entry.Name() == targetFile {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("pattern %q not found in %s", patternName, ledPatternsDir)
	}

	if _, err := os.Stat(ledUtilPath); err != nil {
		return fmt.Errorf("led_util binary not found: %w", err)
	}

	path := filepath.Join(ledPatternsDir, targetFile)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	cmd := exec.CommandContext(ctx, ledUtilPath, path)
	cmd.Env = append(os.Environ(), "LD_LIBRARY_PATH="+paths.QuasarVendorPath("libs"))

	if err := cmd.Start(); err != nil {
		cancel()
		return fmt.Errorf("start led_util: %w", err)
	}

	// Wait в отдельной горутине завершает процесс, предотвращая зомби,
	// а cancel() освобождает ресурсы контекста только после выхода процесса.
	go func() {
		defer cancel()
		_ = cmd.Wait()
	}()

	return nil
}
