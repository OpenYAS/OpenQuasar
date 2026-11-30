// Package bluetooth реализует универсальную подсистему управления Bluetooth (BlueZ / BlueALSA)
// для OpenQuasar на поддерживаемых устройствах и аппаратных платформах.
package bluetooth

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/OpenYAS/yass/pkg/hal"

	"openquasar/client/adapters"
)

// Device описывает спаренное или подключенное Bluetooth-устройство.
func setBluetoothPairingLED(led interface{ SetRGB(r, g, b uint8) error }) {
	if pp, ok := led.(interface{ PlayPattern(string) error }); ok && pp.PlayPattern("bluetooth_pairing") == nil {
		return
	}
	_ = led.SetRGB(0, 0, 255)
}

type Device struct {
	MAC       string `json:"mac"`
	Name      string `json:"name"`
	Connected bool   `json:"connected"`
	Paired    bool   `json:"paired"`
}

// Status описывает текущее состояние Bluetooth-контроллера, профилей и устройств.
type Status struct {
	// 1. Controller State
	ControllerPresent bool `json:"controller_present"`
	Powered           bool `json:"powered"`
	Discoverable      bool `json:"discoverable"`
	Pairable          bool `json:"pairable"`

	// 2. Profile Registration
	ProfileRegistered bool `json:"profile_registered"`
	A2DPSinkReady     bool `json:"a2dp_sink_ready"`
	A2DPSourceReady   bool `json:"a2dp_source_ready"`
	AgentRunning      bool `json:"agent_running"`
	BlueALSARunning   bool `json:"bluealsa_running"`

	// 3. Connection State
	Connected       bool     `json:"connected"`
	ActiveDeviceMAC string   `json:"active_device_mac,omitempty"`
	Devices         []Device `json:"devices"`

	// 4. Audio Transport & PCM
	TransportAcquired bool   `json:"transport_acquired"`
	PCMActive         bool   `json:"pcm_active"`
	PlaybackState     string `json:"playback_state"` // "idle" | "connected" | "streaming"

	// 5. Audible Verification (требуется явное аппаратное подтверждение владельцем)
	AudibleConfirmed bool   `json:"audible_confirmed"`
	AudibleWarning   string `json:"audible_warning,omitempty"`
}

const (
	// DefaultKnownDevicesPath — канонический путь хранения известных устройств OpenQuasar (clean-room).
	// Оригинальный /data/quasar/data/bt_known_devices.dat не модифицируется.
	DefaultKnownDevicesPath  = "/data/openquasar/bluetooth/known_devices.json"
	MinPairingTimeoutSec     = 10
	MaxPairingTimeoutSec     = 600
	DefaultPairingTimeoutSec = 180
)

var macRegex = regexp.MustCompile(`^([0-9A-Fa-f]{2}[:-]){5}([0-9A-Fa-f]{2})$`)

// ValidateTimeoutSec валидирует интервал таймаута сопряжения (10с - 600с).
func ValidateTimeoutSec(sec int) (time.Duration, error) {
	if sec <= 0 {
		return time.Duration(DefaultPairingTimeoutSec) * time.Second, nil
	}
	if sec < MinPairingTimeoutSec || sec > MaxPairingTimeoutSec {
		return 0, fmt.Errorf("timeout_sec must be between %d and %d seconds, got %d",
			MinPairingTimeoutSec, MaxPairingTimeoutSec, sec)
	}
	return time.Duration(sec) * time.Second, nil
}

// Manager управляет контроллером Bluetooth, режимами обнаружения и спаривания.
type Manager struct {
	persistPath         string
	audio               adapters.AudioAdapter
	led                 hal.LedController
	lg                  *log.Logger
	ctx                 context.Context
	cancel              context.CancelFunc
	execRun             func(ctx context.Context, args ...string) ([]byte, error)
	dbusRun             func(ctx context.Context, args ...string) ([]byte, error)
	mu                  sync.Mutex
	volumeMu            sync.Mutex
	status              Status
	pairingTimer        *time.Timer
	mockMode            bool
	closed              bool
	audibleConfirmed    bool
	duckDepth           int
	origVolume          int
	userChangedVol      bool
	userVol             int
	sharedHardwareAudio bool
	focusDepth          int
	focusEpoch          uint64
	focusEpochSnapshot  uint64
	focusPausedByUs     bool
	focusDevPath        string
	focusPlayerPath     string
	focusMAC            string
	focusPCMPath        string
	focusPCMOrigVol     uint16
	focusPCMMutedByUs   bool
	normalizedPCMPath   string
	lastBTVol127        int
	onVolumeChanged     func(int)
	monitorOnce         sync.Once
}

// SetSharedHardwareAudio marks that Manager.audio controls the single shared
// speaker mixer used by Alice TTS and Timer Alarms (single-card stations).
// When true, Suspend refuses to lower global speaker volume so TTS/Alarms
// remain audible instead of being attenuated to ducked levels.
func (m *Manager) SetSharedHardwareAudio(shared bool) {
	m.mu.Lock()
	m.sharedHardwareAudio = shared
	m.mu.Unlock()
}

// SetOnVolumeChanged registers an optional callback invoked when Bluetooth
// AVRCP transport volume changes are synchronized onto the station mixer.
func (m *Manager) SetOnVolumeChanged(fn func(int)) {
	m.mu.Lock()
	m.onVolumeChanged = fn
	m.mu.Unlock()
}

// NewManager создает новый менеджер Bluetooth.
func NewManager(
	persistPath string,
	audio adapters.AudioAdapter,
	led hal.LedController,
	lg *log.Logger,
) *Manager {
	if persistPath == "" {
		persistPath = DefaultKnownDevicesPath
	}
	if lg == nil {
		lg = log.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())

	return &Manager{
		persistPath:  persistPath,
		audio:        audio,
		led:          led,
		lg:           lg,
		ctx:          ctx,
		cancel:       cancel,
		lastBTVol127: -1,
		status: Status{
			AudibleWarning: "hardware audio output requires audible confirmation by owner",
		},
	}
}

// SetMockMode переключает менеджер в тестовый режим без вызова внешних утилит.
func (m *Manager) SetMockMode(mock bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mockMode = mock
}

// SetMockStatus устанавливает состояние для mockMode в тестах.
func (m *Manager) SetMockStatus(st Status) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status = st
	m.mockMode = true
}

const (
	btCommandTimeout      = 5 * time.Second
	maxSegfaultAttempts   = 5
	segfaultRetryInterval = 40 * time.Millisecond
)

func (m *Manager) opContext(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	opCtx, cancel := context.WithCancel(parent)
	m.mu.Lock()
	mgrCtx := m.ctx
	closed := m.closed
	m.mu.Unlock()
	if closed {
		cancel()
		return opCtx, cancel
	}
	if mgrCtx != nil {
		stop := context.AfterFunc(mgrCtx, cancel)
		return opCtx, func() {
			stop()
			cancel()
		}
	}
	return opCtx, cancel
}

func (m *Manager) execBluetoothctl(ctx context.Context, args ...string) ([]byte, error) {
	if m.execRun != nil {
		return m.execRun(ctx, args...)
	}
	return exec.CommandContext(ctx, "bluetoothctl", args...).CombinedOutput()
}

func isSegfaultError(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "segmentation fault")
}

func hasBluetoothctlFailure(out string) bool {
	lower := strings.ToLower(out)
	return strings.Contains(lower, "failed") ||
		strings.Contains(lower, "no default controller") ||
		strings.Contains(lower, "not available")
}

func isRetrySafeCommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "show", "devices", "power", "pairable", "discoverable", "connect", "disconnect":
		return true
	default:
		return false
	}
}

func completedBeforeSegfault(args []string, out string) bool {
	if len(args) == 0 || hasBluetoothctlFailure(out) {
		return false
	}
	lower := strings.ToLower(out)
	switch args[0] {
	case "power", "pairable", "discoverable":
		return strings.Contains(lower, "succeeded")
	case "connect":
		return strings.Contains(lower, "connection successful")
	case "disconnect":
		return strings.Contains(lower, "successful disconnected")
	default:
		return false
	}
}

func (m *Manager) runCommandContext(parent context.Context, args ...string) (string, error) {
	m.mu.Lock()
	mock := m.mockMode
	m.mu.Unlock()

	if mock {
		return "", nil
	}

	opCtx, opCancel := m.opContext(parent)
	defer opCancel()
	cmdCtx, timeoutCancel := context.WithTimeout(opCtx, btCommandTimeout)
	defer timeoutCancel()

	attempts := 1
	if isRetrySafeCommand(args) {
		attempts = maxSegfaultAttempts
	}

	var out []byte
	var err error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			// For connect/disconnect, verify if BlueZ already applied state before SIGSEGV teardown.
			if len(args) >= 2 && (args[0] == "connect" || args[0] == "disconnect") {
				connected, checkErr := m.deviceConnectedContext(cmdCtx, args[1])
				if checkErr == nil && ((args[0] == "connect" && connected) || (args[0] == "disconnect" && !connected)) {
					return string(out), nil
				}
			}
		}

		attemptOut, attemptErr := m.execBluetoothctl(cmdCtx, args...)
		out, err = attemptOut, attemptErr
		outStr := string(out)

		if err == nil {
			if hasBluetoothctlFailure(outStr) {
				return outStr, fmt.Errorf("bluetoothctl %s rejected: %s", strings.Join(args, " "), strings.TrimSpace(outStr))
			}
			return outStr, nil
		}
		if cmdCtx.Err() != nil {
			return outStr, fmt.Errorf("bluetoothctl %s: %w", strings.Join(args, " "), cmdCtx.Err())
		}
		if isSegfaultError(err) && completedBeforeSegfault(args, outStr) {
			return outStr, nil
		}
		if !isSegfaultError(err) || hasBluetoothctlFailure(outStr) || attempt+1 >= attempts {
			break
		}
		select {
		case <-cmdCtx.Done():
			return outStr, fmt.Errorf("bluetoothctl %s: %w", strings.Join(args, " "), cmdCtx.Err())
		case <-time.After(segfaultRetryInterval):
		}
	}

	outStr := string(out)
	if cmdCtx.Err() != nil {
		return outStr, fmt.Errorf("bluetoothctl %s: %w", strings.Join(args, " "), cmdCtx.Err())
	}
	return outStr, fmt.Errorf("bluetoothctl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(outStr))
}

func (m *Manager) deviceConnectedContext(ctx context.Context, mac string) (bool, error) {
	out, err := m.runCommandContext(ctx, "devices", "Connected")
	if err != nil {
		return false, err
	}
	target := strings.ToUpper(strings.TrimSpace(mac))
	for _, line := range strings.Split(out, "\n") {
		parts := strings.Fields(line)
		if len(parts) >= 2 && parts[0] == "Device" && strings.ToUpper(parts[1]) == target {
			return true, nil
		}
	}
	return false, nil
}

// SetPower управляет питанием Bluetooth-контроллера (power on / power off).
func (m *Manager) SetPower(on bool) error {
	return m.setPower(nil, on)
}

func (m *Manager) setPower(ctx context.Context, on bool) error {
	arg := "off"
	if on {
		arg = "on"
	}
	if _, err := m.runCommandContext(ctx, "power", arg); err != nil {
		return err
	}

	m.mu.Lock()
	m.status.Powered = on
	if !on {
		m.invalidateFocusLocked()
		m.status.Discoverable = false
		m.status.Pairable = false
		if m.pairingTimer != nil {
			m.pairingTimer.Stop()
			m.pairingTimer = nil
		}
	}
	led := m.led
	m.mu.Unlock()

	if !on && led != nil {
		if err := led.SetState("off"); err != nil {
			_ = led.Stop()
		}
	}

	m.lg.Printf("[bluetooth] power set to %s", arg)
	return nil
}

// StartPairing переводит контроллер в режим сопряжения: включает питание,
// pairable и discoverable на заданный таймаут (10с - 600с).
func (m *Manager) StartPairing(timeout time.Duration) error {
	return m.startPairing(nil, timeout)
}

func (m *Manager) startPairing(ctx context.Context, timeout time.Duration) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return fmt.Errorf("bluetooth manager closed")
	}
	m.mu.Unlock()

	if timeout <= 0 {
		timeout = time.Duration(DefaultPairingTimeoutSec) * time.Second
	}
	sec := int(timeout.Seconds())
	if sec < MinPairingTimeoutSec || sec > MaxPairingTimeoutSec {
		return fmt.Errorf("pairing timeout must be between %d and %d seconds, got %d",
			MinPairingTimeoutSec, MaxPairingTimeoutSec, sec)
	}

	for _, cmd := range []string{"power", "pairable", "discoverable"} {
		if _, err := m.runCommandContext(ctx, cmd, "on"); err != nil {
			return err
		}
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.status.Powered = true
	m.status.Discoverable = true
	m.status.Pairable = true

	if m.pairingTimer != nil {
		m.pairingTimer.Stop()
		m.pairingTimer = nil
	}

	m.pairingTimer = time.AfterFunc(timeout, func() {
		m.mu.Lock()
		closed := m.closed
		m.mu.Unlock()
		if closed {
			return
		}
		m.lg.Printf("[bluetooth] pairing window expired (%v), stopping pairing", timeout)
		_ = m.StopPairing()
	})
	led := m.led
	m.mu.Unlock()

	if led != nil {
		setBluetoothPairingLED(led)
	}

	m.lg.Printf("[bluetooth] pairing started: powered=on, pairable=on, discoverable=on (timeout: %v)", timeout)
	return nil
}

// StopPairing выключает режим сопряжения (discoverable off, pairable off),
// но оставляет контроллер включённым (power on) для поддержания активных подключений.
func (m *Manager) StopPairing() error {
	return m.stopPairing(nil)
}

func (m *Manager) stopPairing(ctx context.Context) error {
	m.mu.Lock()
	if m.pairingTimer != nil {
		m.pairingTimer.Stop()
		m.pairingTimer = nil
	}
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	led := m.led
	m.mu.Unlock()

	var firstErr error
	if _, err := m.runCommandContext(ctx, "discoverable", "off"); err != nil && firstErr == nil {
		firstErr = err
	}
	if _, err := m.runCommandContext(ctx, "pairable", "off"); err != nil && firstErr == nil {
		firstErr = err
	}

	m.mu.Lock()
	m.status.Discoverable = false
	m.status.Pairable = false
	m.mu.Unlock()

	if led != nil {
		if err := led.SetState("off"); err != nil {
			_ = led.Stop()
		}
	}

	m.lg.Printf("[bluetooth] pairing stopped: discoverable=off, pairable=off")
	return firstErr
}

// Enable включает Bluetooth и активирует сопряжение на 180с (обратная совместимость).
func (m *Manager) Enable() error {
	return m.StartPairing(time.Duration(DefaultPairingTimeoutSec) * time.Second)
}

// EnableWithTimeout включает сопряжение на заданный интервал (обратная совместимость).
func (m *Manager) EnableWithTimeout(timeout time.Duration) error {
	return m.StartPairing(timeout)
}

// Disable выключает режим сопряжения (обратная совместимость).
func (m *Manager) Disable() error {
	return m.StopPairing()
}

// SetDiscoverable включает или отключает обнаружение с опциональным таймаутом в секундах.
func (m *Manager) SetDiscoverable(on bool, timeoutSec int) error {
	return m.setDiscoverable(nil, on, timeoutSec)
}

func (m *Manager) setDiscoverable(ctx context.Context, on bool, timeoutSec int) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.mu.Unlock()

	if on && timeoutSec > 0 {
		if timeoutSec < MinPairingTimeoutSec || timeoutSec > MaxPairingTimeoutSec {
			return fmt.Errorf("discoverable timeout must be between %d and %d seconds, got %d",
				MinPairingTimeoutSec, MaxPairingTimeoutSec, timeoutSec)
		}
	}

	arg := "off"
	if on {
		arg = "on"
	}
	if _, err := m.runCommandContext(ctx, "discoverable", arg); err != nil {
		return err
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.status.Discoverable = on
	if m.pairingTimer != nil {
		m.pairingTimer.Stop()
		m.pairingTimer = nil
	}
	if on && timeoutSec > 0 {
		m.pairingTimer = time.AfterFunc(time.Duration(timeoutSec)*time.Second, func() {
			m.mu.Lock()
			closed := m.closed
			m.mu.Unlock()
			if closed {
				return
			}
			m.lg.Printf("[bluetooth] discoverable timeout expired (%ds)", timeoutSec)
			_ = m.SetDiscoverable(false, 0)
		})
	}
	led := m.led
	m.mu.Unlock()

	if led != nil {
		if on {
			setBluetoothPairingLED(led)
		} else {
			if err := led.SetState("off"); err != nil {
				_ = led.Stop()
			}
		}
	}

	return nil
}

// SetPairable включает или выключает возможность сопряжения.
func (m *Manager) SetPairable(on bool) error {
	return m.setPairable(nil, on)
}

func (m *Manager) setPairable(ctx context.Context, on bool) error {
	arg := "off"
	if on {
		arg = "on"
	}
	if _, err := m.runCommandContext(ctx, "pairable", arg); err != nil {
		return err
	}

	m.mu.Lock()
	m.status.Pairable = on
	m.mu.Unlock()

	return nil
}

// Connect подключается к спаренному устройству по MAC адресу.
func (m *Manager) Connect(mac string) error {
	return m.connect(nil, mac)
}

func (m *Manager) connect(ctx context.Context, mac string) error {
	mac = strings.TrimSpace(mac)
	if !macRegex.MatchString(mac) {
		return fmt.Errorf("invalid MAC address: %q", mac)
	}

	out, err := m.runCommandContext(ctx, "connect", mac)
	if err != nil {
		return fmt.Errorf("connect %s: %w", mac, err)
	}
	m.mu.Lock()
	m.invalidateFocusLocked()
	m.normalizedPCMPath = ""
	m.lastBTVol127 = -1
	m.mu.Unlock()
	if devPath := bluezDeviceObjectPath(mac); devPath != "" {
		m.reconcileTransportAudio(ctx, devPath)
	}
	m.lg.Printf("[bluetooth] connected %s: %s", mac, strings.TrimSpace(out))
	return nil
}

// Disconnect отключает спаренное устройство по MAC адресу.
func (m *Manager) Disconnect(mac string) error {
	return m.disconnect(nil, mac)
}

func (m *Manager) disconnect(ctx context.Context, mac string) error {
	mac = strings.TrimSpace(mac)
	if !macRegex.MatchString(mac) {
		return fmt.Errorf("invalid MAC address: %q", mac)
	}

	out, err := m.runCommandContext(ctx, "disconnect", mac)
	if err != nil {
		return fmt.Errorf("disconnect %s: %w", mac, err)
	}
	m.mu.Lock()
	m.invalidateFocusLocked()
	m.normalizedPCMPath = ""
	m.lastBTVol127 = -1
	m.mu.Unlock()
	m.lg.Printf("[bluetooth] disconnected %s: %s", mac, strings.TrimSpace(out))
	return nil
}

// ListDevices возвращает список известных спаренных и подключенных устройств.
func (m *Manager) ListDevices() ([]Device, error) {
	return m.listDevices(nil)
}

func (m *Manager) listDevices(ctx context.Context) ([]Device, error) {
	m.mu.Lock()
	if m.mockMode {
		devs := append([]Device(nil), m.status.Devices...)
		m.mu.Unlock()
		return devs, nil
	}
	m.mu.Unlock()

	pairedOut, err := m.runCommandContext(ctx, "devices", "Paired")
	if err != nil {
		// Fallback к обычному devices, если BlueZ старой версии
		pairedOut, err = m.runCommandContext(ctx, "devices")
		if err != nil {
			return nil, err
		}
	}

	connectedOut, _ := m.runCommandContext(ctx, "devices", "Connected")
	connectedMap := make(map[string]bool)
	for _, line := range strings.Split(connectedOut, "\n") {
		parts := strings.Fields(line)
		if len(parts) >= 2 && parts[0] == "Device" {
			connectedMap[strings.ToUpper(parts[1])] = true
		}
	}

	var res []Device
	seen := make(map[string]bool)
	for _, line := range strings.Split(pairedOut, "\n") {
		parts := strings.Fields(line)
		if len(parts) >= 3 && parts[0] == "Device" {
			mac := strings.ToUpper(parts[1])
			if seen[mac] {
				continue
			}
			seen[mac] = true
			name := strings.Join(parts[2:], " ")
			res = append(res, Device{
				MAC:       mac,
				Name:      name,
				Paired:    true,
				Connected: connectedMap[mac],
			})
		}
	}

	m.mu.Lock()
	m.status.Devices = res
	m.mu.Unlock()

	return res, nil
}

// probeLinuxBluetoothDaemons сканирует /proc на наличие BlueALSA и BlueZ-агента.
// Не зависит от конкретных имен init-скриптов (S40 vs S51) (YSE #58046, #148176).
func probeLinuxBluetoothDaemons() (agentRunning, bluealsaRunning bool) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if len(name) == 0 || name[0] < '0' || name[0] > '9' {
			continue
		}
		cmdlineBytes, err := os.ReadFile(filepath.Join("/proc", name, "cmdline"))
		if err != nil {
			continue
		}
		cmdline := string(cmdlineBytes)
		if strings.Contains(cmdline, "bluealsa") {
			bluealsaRunning = true
		}
		if strings.Contains(cmdline, "bluez-agent") || strings.Contains(cmdline, "bluetooth-agent") {
			agentRunning = true
		}
	}
	return
}

// probeProfileRegistration проверяет подтвержденную регистрацию профилей A2DP в BlueZ и BlueALSA.
// Регистрация A2DP Sink подтверждается ТОЛЬКО при наличии зарегистрированного UUID в контроллере
// (Audio Sink: 0000110b), а не просто наличием утилиты bluealsa-aplay или флага процесса.
func probeProfileRegistration(showOutput string, bluealsaRunning bool) (sinkReady, sourceReady, profileRegistered bool) {
	if !bluealsaRunning {
		return false, false, false
	}
	lower := strings.ToLower(showOutput)
	sinkReady = strings.Contains(lower, "0000110b") || strings.Contains(lower, "audio sink")
	sourceReady = strings.Contains(lower, "0000110a") || strings.Contains(lower, "audio source")
	profileRegistered = sinkReady || sourceReady
	return sinkReady, sourceReady, profileRegistered
}

func (m *Manager) probeBlueALSATransportContext(parent context.Context) (transportAcquired, pcmActive bool, activeMAC string) {
	m.mu.Lock()
	mock := m.mockMode
	if mock {
		st := m.status
		m.mu.Unlock()
		return st.TransportAcquired, st.PCMActive, st.ActiveDeviceMAC
	}
	m.mu.Unlock()

	opCtx, opCancel := m.opContext(parent)
	defer opCancel()
	ctx, cancel := context.WithTimeout(opCtx, 2*time.Second)
	defer cancel()

	out, err := exec.CommandContext(ctx, "bluealsa-aplay", "-L").CombinedOutput()
	if err != nil {
		return false, false, ""
	}
	outStr := string(out)
	for _, line := range strings.Split(outStr, "\n") {
		line = strings.TrimSpace(line)
		if strings.Contains(line, "DEV=") {
			transportAcquired = true
			pcmActive = true
			parts := strings.Split(line, ",")
			for _, part := range parts {
				if strings.HasPrefix(part, "DEV=") {
					activeMAC = strings.TrimPrefix(part, "DEV=")
					break
				}
			}
			break
		}
	}
	return transportAcquired, pcmActive, activeMAC
}

// SetAudibleConfirmed устанавливает флаг физической слышимости звука Bluetooth на колонке.
// Вызывается только при явном подтверждении владельца.
func (m *Manager) SetAudibleConfirmed(confirmed bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.audibleConfirmed = confirmed
	m.status.AudibleConfirmed = confirmed
	if !confirmed {
		m.status.AudibleWarning = "hardware audio output requires audible confirmation by owner"
	} else {
		m.status.AudibleWarning = ""
	}
}

// GetStatus возвращает актуальный снимок состояния контроллера, демонов, профилей, соединений и транспорта.
func (m *Manager) GetStatus() (Status, error) {
	return m.getStatus(nil)
}

func (m *Manager) getStatus(ctx context.Context) (Status, error) {
	m.mu.Lock()
	if m.mockMode {
		st := m.status
		st.Devices = append([]Device(nil), st.Devices...)
		st.AudibleConfirmed = m.audibleConfirmed
		if !st.AudibleConfirmed {
			st.AudibleWarning = "hardware audio output requires audible confirmation by owner"
		} else {
			st.AudibleWarning = ""
		}
		m.mu.Unlock()
		return st, nil
	}
	m.mu.Unlock()

	agentRunning, bluealsaRunning := probeLinuxBluetoothDaemons()
	transportAcquired, pcmActive, activeMAC := m.probeBlueALSATransportContext(ctx)

	out, err := m.runCommandContext(ctx, "show")
	if err != nil {
		m.mu.Lock()
		m.status.ControllerPresent = false
		m.status.AgentRunning = agentRunning
		m.status.BlueALSARunning = bluealsaRunning
		m.status.A2DPSinkReady = false
		m.status.A2DPSourceReady = false
		m.status.ProfileRegistered = false
		m.status.TransportAcquired = transportAcquired
		m.status.PCMActive = pcmActive
		m.status.ActiveDeviceMAC = activeMAC
		m.status.PlaybackState = "idle"
		m.status.AudibleConfirmed = m.audibleConfirmed
		if !m.audibleConfirmed {
			m.status.AudibleWarning = "hardware audio output requires audible confirmation by owner"
		} else {
			m.status.AudibleWarning = ""
		}
		st := m.status
		m.mu.Unlock()
		return st, fmt.Errorf("bluetoothctl show: %w", err)
	}

	sinkReady, sourceReady, profileRegistered := probeProfileRegistration(out, bluealsaRunning)
	hasController := strings.Contains(out, "Powered:")
	devices, err := m.listDevices(ctx)
	if err != nil {
		m.lg.Printf("[bluetooth] warning: could not query devices: %v", err)
	}

	anyConnected := false
	for _, d := range devices {
		if d.Connected {
			anyConnected = true
			if activeMAC == "" {
				activeMAC = d.MAC
			}
		}
	}

	playbackState := "idle"
	if pcmActive {
		playbackState = "streaming"
	} else if anyConnected {
		playbackState = "connected"
	}

	m.mu.Lock()
	if m.focusDepth > 0 && m.focusMAC != "" && activeMAC != "" && !strings.EqualFold(activeMAC, m.focusMAC) {
		m.invalidateFocusLocked()
	}
	m.status.ControllerPresent = hasController
	m.status.Powered = strings.Contains(out, "Powered: yes")
	m.status.Discoverable = strings.Contains(out, "Discoverable: yes")
	m.status.Pairable = strings.Contains(out, "Pairable: yes")
	m.status.AgentRunning = agentRunning
	m.status.BlueALSARunning = bluealsaRunning
	m.status.A2DPSinkReady = sinkReady
	m.status.A2DPSourceReady = sourceReady
	m.status.ProfileRegistered = profileRegistered
	m.status.Connected = anyConnected
	m.status.TransportAcquired = transportAcquired
	m.status.PCMActive = pcmActive
	m.status.ActiveDeviceMAC = activeMAC
	m.status.PlaybackState = playbackState
	m.status.Devices = devices
	m.status.AudibleConfirmed = m.audibleConfirmed
	if !m.audibleConfirmed {
		m.status.AudibleWarning = "hardware audio output requires audible confirmation by owner"
	} else {
		m.status.AudibleWarning = ""
	}
	st := m.status
	m.mu.Unlock()

	if pcmActive && activeMAC != "" {
		if devPath := bluezDeviceObjectPath(activeMAC); devPath != "" {
			m.reconcileTransportAudio(ctx, devPath)
		}
	}

	return st, nil
}

// NotifyUserVolumeChanged updates volume restoration state if the user manually
// adjusted volume while Bluetooth A2DP audio was ducked by voice/alarm focus.
func (m *Manager) NotifyUserVolumeChanged(vol int) {
	m.mu.Lock()
	if m.duckDepth > 0 {
		m.userChangedVol = true
		m.userVol = vol
	}
	m.mu.Unlock()
}

func (m *Manager) invalidateFocusLocked() {
	m.focusEpoch++
	m.focusPausedByUs = false
	m.focusDevPath = ""
	m.focusPlayerPath = ""
	m.focusMAC = ""
	m.focusPCMPath = ""
	m.focusPCMOrigVol = 0
	m.focusPCMMutedByUs = false
}

func (m *Manager) runDBus(parent context.Context, args ...string) (string, error) {
	opCtx, opCancel := m.opContext(parent)
	defer opCancel()
	ctx, cancel := context.WithTimeout(opCtx, 2*time.Second)
	defer cancel()
	var (
		out []byte
		err error
	)
	if m.dbusRun != nil {
		out, err = m.dbusRun(ctx, args...)
	} else {
		full := append([]string{"--system", "--print-reply"}, args...)
		out, err = exec.CommandContext(ctx, "dbus-send", full...).CombinedOutput()
	}
	return string(out), err
}

func bluezDeviceObjectPath(mac string) string {
	clean := strings.ToUpper(strings.TrimSpace(mac))
	if !macRegex.MatchString(clean) {
		return ""
	}
	return "/org/bluez/hci0/dev_" + strings.ReplaceAll(clean, ":", "_")
}

var dbusObjectPathRe = regexp.MustCompile(`object path\s+"([^"]+)"`)
var dbusStringRe = regexp.MustCompile(`string\s+"([^"]*)"`)
var dbusUint16Re = regexp.MustCompile(`uint16\s+(\d+)`)
var dbusBoolRe = regexp.MustCompile(`boolean\s+(true|false)`)

func btVol127ToPct(vol uint16) int {
	level := int(vol & 0x7f)
	if level >= 127 {
		return 100
	}
	if level <= 0 {
		return 0
	}
	return (level*100 + 63) / 127
}

func parseBlueALSAPCMVolume(managedObjectsOut, devPath string) (pcmPath string, softVol bool, vol uint16, ok bool) {
	if managedObjectsOut == "" {
		return "", false, 0, false
	}
	blocks := strings.Split(managedObjectsOut, `object path "/org/bluealsa/`)
	for i := 1; i < len(blocks); i++ {
		blk := blocks[i]
		end := strings.Index(blk, `"`)
		if end <= 0 {
			continue
		}
		path := "/org/bluealsa/" + blk[:end]
		if !strings.Contains(path, "/a2dpsnk/") {
			continue
		}
		if devPath != "" && !strings.Contains(blk, `object path "`+devPath+`"`) {
			continue
		}
		svIdx := strings.Index(blk, `string "SoftVolume"`)
		vIdx := strings.Index(blk, `string "Volume"`)
		if svIdx < 0 || vIdx < 0 {
			continue
		}
		svMatch := dbusBoolRe.FindStringSubmatch(blk[svIdx:])
		vMatch := dbusUint16Re.FindStringSubmatch(blk[vIdx:])
		if len(svMatch) != 2 || len(vMatch) != 2 {
			continue
		}
		var parsed uint64
		if _, err := fmt.Sscanf(vMatch[1], "%d", &parsed); err != nil || parsed > 0xffff {
			continue
		}
		return path, svMatch[1] == "true", uint16(parsed), true
	}
	return "", false, 0, false
}

func parseBlueZMediaTransportVolume(managedObjectsOut, devPath string) (vol uint16, ok bool) {
	if managedObjectsOut == "" {
		return 0, false
	}
	blocks := strings.Split(managedObjectsOut, `object path "/org/bluez/`)
	for i := 1; i < len(blocks); i++ {
		blk := blocks[i]
		mtIdx := strings.Index(blk, `string "org.bluez.MediaTransport1"`)
		if mtIdx < 0 {
			continue
		}
		if devPath != "" && !strings.Contains(blk[mtIdx:], `object path "`+devPath+`"`) {
			continue
		}
		vIdx := strings.Index(blk[mtIdx:], `string "Volume"`)
		if vIdx < 0 {
			continue
		}
		vMatch := dbusUint16Re.FindStringSubmatch(blk[mtIdx+vIdx:])
		if len(vMatch) != 2 {
			continue
		}
		var parsed uint64
		if _, err := fmt.Sscanf(vMatch[1], "%d", &parsed); err != nil || parsed > 127 {
			continue
		}
		return uint16(parsed), true
	}
	return 0, false
}

func (m *Manager) findBlueALSAPCMFull(ctx context.Context, devPath string) (pcmPath string, softVol bool, vol uint16, ok bool) {
	out, err := m.runDBus(ctx,
		"--dest=org.bluealsa", "/org/bluealsa",
		"org.freedesktop.DBus.ObjectManager.GetManagedObjects",
	)
	if err != nil {
		return "", false, 0, false
	}
	return parseBlueALSAPCMVolume(out, devPath)
}

func (m *Manager) findBlueALSAPCM(ctx context.Context, devPath string) (pcmPath string, vol uint16, ok bool) {
	path, _, v, found := m.findBlueALSAPCMFull(ctx, devPath)
	return path, v, found
}

func (m *Manager) findBlueZMediaTransportVolume(ctx context.Context, devPath string) (uint16, bool) {
	out, err := m.runDBus(ctx,
		"--dest=org.bluez", "/",
		"org.freedesktop.DBus.ObjectManager.GetManagedObjects",
	)
	if err != nil {
		return 0, false
	}
	return parseBlueZMediaTransportVolume(out, devPath)
}

func (m *Manager) setBlueALSAPCMSoftVolume(ctx context.Context, pcmPath string, enabled bool) error {
	if pcmPath == "" {
		return fmt.Errorf("empty BlueALSA PCM path")
	}
	valStr := "false"
	if enabled {
		valStr = "true"
	}
	_, err := m.runDBus(ctx,
		"--dest=org.bluealsa", pcmPath,
		"org.freedesktop.DBus.Properties.Set",
		"string:org.bluealsa.PCM1", "string:SoftVolume",
		"variant:boolean:"+valStr,
	)
	if err != nil {
		return err
	}
	out, err := m.runDBus(ctx,
		"--dest=org.bluealsa", pcmPath,
		"org.freedesktop.DBus.Properties.Get",
		"string:org.bluealsa.PCM1", "string:SoftVolume",
	)
	if err != nil {
		return err
	}
	match := dbusBoolRe.FindStringSubmatch(out)
	if len(match) != 2 {
		return fmt.Errorf("BlueALSA PCM1 SoftVolume readback unavailable on %s", pcmPath)
	}
	if (match[1] == "true") != enabled {
		return fmt.Errorf("BlueALSA PCM1 SoftVolume mismatch on %s: set %v read %s", pcmPath, enabled, match[1])
	}
	return nil
}

// reconcileTransportAudio removes duplicate BlueALSA PCM SoftVolume scaling when
// the station master mixer controls speaker output, preventing sudden connect jumps
// and synchronizing phone AVRCP volume updates onto the station mixer without
// writing 100% / max volume to the remote device.
func (m *Manager) reconcileTransportAudio(ctx context.Context, devPath string) {
	m.volumeMu.Lock()
	defer m.volumeMu.Unlock()
	m.reconcileTransportAudioLocked(ctx, devPath)
}

func (m *Manager) reconcileTransportAudioLocked(ctx context.Context, devPath string) {
	m.mu.Lock()
	closed := m.closed
	mock := m.mockMode
	hasDBus := m.dbusRun != nil
	sharedAudio := m.sharedHardwareAudio
	audio := m.audio
	normPath := m.normalizedPCMPath
	lastBT := m.lastBTVol127
	m.mu.Unlock()

	if closed || audio == nil || !sharedAudio || (mock && !hasDBus) {
		return
	}
	if ctx == nil {
		ctx = m.ctx
	}
	pcmPath, softVol, pcmVol, ok := m.findBlueALSAPCMFull(ctx, devPath)
	if !ok {
		if devPath == "" && normPath != "" {
			m.mu.Lock()
			m.normalizedPCMPath = ""
			m.lastBTVol127 = -1
			m.mu.Unlock()
		}
		return
	}
	vol127 := pcmVol & 0x7f
	if mtVol, mtOK := m.findBlueZMediaTransportVolume(ctx, devPath); mtOK {
		vol127 = mtVol & 0x7f
	}
	if normPath != pcmPath {
		if softVol {
			stationVol, vErr := audio.Volume()
			btPct := btVol127ToPct(vol127)
			var cb func(int)
			adjusted := false
			if vErr == nil && btPct < stationVol {
				if err := audio.SetVolume(btPct); err == nil {
					adjusted = true
					if actual, rErr := audio.Volume(); rErr == nil {
						btPct = actual
					}
					m.mu.Lock()
					if m.duckDepth > 0 {
						m.userChangedVol = true
						m.userVol = btPct
					}
					cb = m.onVolumeChanged
					m.mu.Unlock()
				}
			}
			if err := m.setBlueALSAPCMSoftVolume(ctx, pcmPath, false); err != nil {
				m.lg.Printf("[bluetooth] warning: disable BlueALSA SoftVolume on %s failed: %v", pcmPath, err)
				if adjusted && cb != nil {
					cb(btPct)
				}
				return
			}
			m.lg.Printf("[bluetooth] normalized transport %s (SoftVolume=false, bt=%d/127, station=%d%%)", pcmPath, vol127, btPct)
			if adjusted && cb != nil {
				cb(btPct)
			}
		}
		m.mu.Lock()
		m.normalizedPCMPath = pcmPath
		m.lastBTVol127 = int(vol127)
		m.mu.Unlock()
		return
	}

	if !softVol && lastBT >= 0 && int(vol127) != lastBT {
		targetPct := btVol127ToPct(vol127)
		m.mu.Lock()
		m.lastBTVol127 = int(vol127)
		cb := m.onVolumeChanged
		m.mu.Unlock()
		if err := audio.SetVolume(targetPct); err == nil {
			actualVol := targetPct
			if actual, rErr := audio.Volume(); rErr == nil {
				actualVol = actual
			}
			m.mu.Lock()
			if m.duckDepth > 0 {
				m.userChangedVol = true
				m.userVol = actualVol
			}
			m.mu.Unlock()
			if cb != nil {
				cb(actualVol)
			}
		}
	}
}

// StartTransportMonitor launches an event-driven D-Bus signal watcher (no polling)
// for BlueZ MediaTransport1 / BlueALSA InterfacesAdded updates on Linux hosts.
func (m *Manager) StartTransportMonitor() {
	m.monitorOnce.Do(func() {
		m.mu.Lock()
		mock := m.mockMode
		closed := m.closed
		m.mu.Unlock()
		if closed || mock {
			return
		}
		if _, err := exec.LookPath("dbus-monitor"); err != nil {
			return
		}
		go m.runTransportMonitor()
	})
}

func (m *Manager) runTransportMonitor() {
	cmd := exec.CommandContext(m.ctx,
		"dbus-monitor", "--system",
		"type='signal',interface='org.freedesktop.DBus.Properties',member='PropertiesChanged',arg0='org.bluez.MediaTransport1'",
		"type='signal',sender='org.bluealsa',interface='org.freedesktop.DBus.ObjectManager',member='InterfacesAdded'",
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return
	}
	if err := cmd.Start(); err != nil {
		return
	}
	events := make(chan struct{}, 1)
	go func() {
		defer close(events)
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			line := sc.Text()
			if strings.Contains(line, "member=PropertiesChanged") || strings.Contains(line, "member=InterfacesAdded") {
				select {
				case events <- struct{}{}:
				default:
				}
			}
		}
	}()
	for {
		select {
		case <-m.ctx.Done():
			_ = cmd.Wait()
			return
		case _, ok := <-events:
			if !ok {
				_ = cmd.Wait()
				return
			}
			// Coalesce burst property changes before inspecting BlueALSA/BlueZ.
			timer := time.NewTimer(40 * time.Millisecond)
			select {
			case <-m.ctx.Done():
				timer.Stop()
				_ = cmd.Wait()
				return
			case <-timer.C:
			}
			m.mu.Lock()
			devPath := bluezDeviceObjectPath(m.firstConnectedMACLocked())
			m.mu.Unlock()
			m.reconcileTransportAudio(m.ctx, devPath)
		}
	}
}

func (m *Manager) getBlueALSAPCMVolume(ctx context.Context, pcmPath string) (uint16, bool) {
	if pcmPath == "" {
		return 0, false
	}
	out, err := m.runDBus(ctx,
		"--dest=org.bluealsa", pcmPath,
		"org.freedesktop.DBus.Properties.Get",
		"string:org.bluealsa.PCM1", "string:Volume",
	)
	if err != nil {
		return 0, false
	}
	if match := dbusUint16Re.FindStringSubmatch(out); len(match) == 2 {
		var parsed uint64
		if _, err := fmt.Sscanf(match[1], "%d", &parsed); err == nil && parsed <= 0xffff {
			return uint16(parsed), true
		}
	}
	return 0, false
}

func (m *Manager) setBlueALSAPCMVolume(ctx context.Context, pcmPath string, vol uint16) error {
	if pcmPath == "" {
		return fmt.Errorf("empty BlueALSA PCM path")
	}
	_, err := m.runDBus(ctx,
		"--dest=org.bluealsa", pcmPath,
		"org.freedesktop.DBus.Properties.Set",
		"string:org.bluealsa.PCM1", "string:Volume",
		fmt.Sprintf("variant:uint16:%d", vol),
	)
	if err != nil {
		return err
	}
	got, ok := m.getBlueALSAPCMVolume(ctx, pcmPath)
	if !ok {
		return fmt.Errorf("BlueALSA PCM1 volume readback unavailable on %s", pcmPath)
	}
	if got != vol {
		return fmt.Errorf("BlueALSA PCM1 volume mismatch on %s: set %d read %d", pcmPath, vol, got)
	}
	return nil
}

func (m *Manager) avrcpPlayerPath(ctx context.Context, devPath string) string {
	if devPath == "" {
		return ""
	}
	out, err := m.runDBus(ctx,
		"--dest=org.bluez", devPath,
		"org.freedesktop.DBus.Properties.Get",
		"string:org.bluez.MediaControl1", "string:Player",
	)
	if err != nil {
		return ""
	}
	if match := dbusObjectPathRe.FindStringSubmatch(out); len(match) == 2 {
		return strings.TrimSpace(match[1])
	}
	return ""
}

func (m *Manager) avrcpPlayerStatus(ctx context.Context, playerPath string) string {
	if playerPath == "" {
		return ""
	}
	out, err := m.runDBus(ctx,
		"--dest=org.bluez", playerPath,
		"org.freedesktop.DBus.Properties.Get",
		"string:org.bluez.MediaPlayer1", "string:Status",
	)
	if err != nil {
		return ""
	}
	if match := dbusStringRe.FindStringSubmatch(out); len(match) == 2 {
		return strings.ToLower(strings.TrimSpace(match[1]))
	}
	return ""
}

func (m *Manager) avrcpSendCommand(ctx context.Context, devPath, playerPath, method string) error {
	if playerPath != "" {
		if _, err := m.runDBus(ctx, "--dest=org.bluez", playerPath, "org.bluez.MediaPlayer1."+method); err == nil {
			return nil
		}
	}
	if devPath == "" {
		return fmt.Errorf("no BlueZ device path for AVRCP %s", method)
	}
	_, err := m.runDBus(ctx, "--dest=org.bluez", devPath, "org.bluez.MediaControl1."+method)
	return err
}

func (m *Manager) firstConnectedMACLocked() string {
	if m.status.ActiveDeviceMAC != "" {
		return m.status.ActiveDeviceMAC
	}
	for _, d := range m.status.Devices {
		if d.Connected && d.MAC != "" {
			return d.MAC
		}
	}
	return ""
}

func (m *Manager) acquireSharedFocus() func() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return func() {}
	}
	mock := m.mockMode
	hasDBus := m.dbusRun != nil
	activeMAC := m.firstConnectedMACLocked()
	firstHold := m.focusDepth == 0
	m.focusDepth++
	ep := m.focusEpoch
	m.mu.Unlock()

	if firstHold && (!mock || hasDBus) {
		if !mock && activeMAC == "" {
			_, _, acqMAC := m.probeBlueALSATransportContext(m.ctx)
			activeMAC = acqMAC
		}
		if devPath := bluezDeviceObjectPath(activeMAC); devPath != "" {
			playerPath := m.avrcpPlayerPath(m.ctx, devPath)
			status := m.avrcpPlayerStatus(m.ctx, playerPath)
			if status == "paused" || status == "stopped" {
				// User/source already paused or stopped; never pause or auto-resume on release.
				m.lg.Printf("[bluetooth] Suspend: AVRCP player %s already %q, leaving paused", activeMAC, status)
			} else {
				pausedByUs := false
				if err := m.avrcpSendCommand(m.ctx, devPath, playerPath, "Pause"); err == nil {
					pausedByUs = true
					m.lg.Printf("[bluetooth] Suspend: sent AVRCP Pause for %s", activeMAC)
				} else {
					m.lg.Printf("[bluetooth] Suspend: AVRCP Pause failed for %s: %v", activeMAC, err)
				}
				// Also mute BlueALSA per-transport PCM1 Volume (bit 0x8080) when available.
				// Some phones/apps accept AVRCP Pause with OK yet continue streaming A2DP audio;
				// muting org.bluealsa.PCM1 isolates BT silence without altering global ALSA Master.
				pcmPath := ""
				var origVol uint16
				pcmMutedByUs := false
				if pPath, curVol, ok := m.findBlueALSAPCM(m.ctx, devPath); ok && (curVol&0x8080) != 0x8080 {
					mutedVol := curVol | 0x8080
					if err := m.setBlueALSAPCMVolume(m.ctx, pPath, mutedVol); err == nil {
						pcmPath = pPath
						origVol = curVol
						pcmMutedByUs = true
						m.lg.Printf("[bluetooth] Suspend: muted BlueALSA transport %s (vol 0x%04x -> 0x%04x)", pPath, curVol, mutedVol)
					} else {
						m.lg.Printf("[bluetooth] Suspend: BlueALSA PCM mute skipped for %s: %v", pPath, err)
					}
				}
				if pausedByUs || pcmMutedByUs {
					m.mu.Lock()
					if m.focusDepth > 0 && m.focusEpoch == ep && !m.closed {
						m.focusPausedByUs = pausedByUs
						m.focusEpochSnapshot = ep
						m.focusDevPath = devPath
						m.focusPlayerPath = playerPath
						m.focusMAC = activeMAC
						m.focusPCMPath = pcmPath
						m.focusPCMOrigVol = origVol
						m.focusPCMMutedByUs = pcmMutedByUs
					}
					m.mu.Unlock()
				}
			}
		}
	}

	return sync.OnceFunc(func() {
		m.volumeMu.Lock()
		defer m.volumeMu.Unlock()

		m.mu.Lock()
		if m.focusDepth > 0 {
			m.focusDepth--
		}
		if m.focusDepth > 0 {
			m.mu.Unlock()
			return
		}
		pausedByUs := m.focusPausedByUs
		pcmMutedByUs := m.focusPCMMutedByUs
		pcmPath := m.focusPCMPath
		pcmOrigVol := m.focusPCMOrigVol
		epSnap := m.focusEpochSnapshot
		curEp := m.focusEpoch
		devPath := m.focusDevPath
		playerPath := m.focusPlayerPath
		mac := m.focusMAC
		closed := m.closed
		isMock := m.mockMode
		hasDBus := m.dbusRun != nil
		powered := m.status.Powered
		currentMAC := m.firstConnectedMACLocked()
		stillConnected := powered && m.status.Connected && (currentMAC == "" || strings.EqualFold(currentMAC, mac))
		m.focusPausedByUs = false
		m.focusPCMMutedByUs = false
		m.focusDevPath = ""
		m.focusPlayerPath = ""
		m.focusMAC = ""
		m.focusPCMPath = ""
		m.focusPCMOrigVol = 0
		m.mu.Unlock()

		if (!pausedByUs && !pcmMutedByUs) || closed || epSnap != curEp || !powered || (currentMAC != "" && !strings.EqualFold(currentMAC, mac)) {
			return
		}
		if !isMock {
			conn, cErr := m.deviceConnectedContext(m.ctx, mac)
			acq, pcm, acqMAC := m.probeBlueALSATransportContext(m.ctx)
			if cErr == nil {
				stillConnected = conn
			} else {
				stillConnected = stillConnected || acq || pcm
			}
			if acqMAC != "" && !strings.EqualFold(acqMAC, mac) {
				stillConnected = false
			}
		}
		if !stillConnected {
			return
		}
		if !isMock || hasDBus {
			if pcmMutedByUs && pcmPath != "" {
				// Restore only if this exact BlueALSA PCM transport is still active for devPath.
				curPCMPath, _, pcmFound := m.findBlueALSAPCM(m.ctx, devPath)
				if !pcmFound || curPCMPath != pcmPath {
					m.lg.Printf("[bluetooth] Suspend release: transport %s no longer active for %s (current=%q), skipping restore", pcmPath, mac, curPCMPath)
					return
				}
				restoreVol := pcmOrigVol &^ 0x8080
				if curVol, ok := m.getBlueALSAPCMVolume(m.ctx, pcmPath); ok {
					restoreVol = curVol &^ 0x8080
				}
				if err := m.setBlueALSAPCMVolume(m.ctx, pcmPath, restoreVol); err != nil {
					m.lg.Printf("[bluetooth] Suspend release: restore BlueALSA PCM volume failed for %s: %v", pcmPath, err)
				}
			}
			if pausedByUs {
				if playerPath != "" {
					curStatus := m.avrcpPlayerStatus(m.ctx, playerPath)
					if curStatus != "paused" {
						m.lg.Printf("[bluetooth] Suspend release: player %s is %q, skipping Play", mac, curStatus)
						return
					}
				}
				if err := m.avrcpSendCommand(m.ctx, devPath, playerPath, "Play"); err != nil {
					m.lg.Printf("[bluetooth] Suspend release: AVRCP Play failed for %s: %v", mac, err)
				}
			}
		}
	})
}

// Suspend temporarily holds Bluetooth A2DP audio focus during voice or alarm playback
// and releases it safely afterwards. On single-card shared-mixer devices it uses
// BlueZ AVRCP pause/resume rather than lowering global speaker Master volume or
// disconnecting the phone. When an independent A2DP mixer exists (sharedHardwareAudio=false),
// it ducks and restores that independent mixer cleanly.
func (m *Manager) Suspend() func() {
	m.volumeMu.Lock()
	defer m.volumeMu.Unlock()

	m.mu.Lock()
	if m.closed || m.audio == nil {
		m.mu.Unlock()
		return func() {}
	}
	mock := m.mockMode
	sharedAudio := m.sharedHardwareAudio
	streaming := m.status.Powered && m.status.Connected &&
		(m.status.PCMActive || m.status.TransportAcquired || m.status.PlaybackState == "streaming")
	m.mu.Unlock()

	if !mock {
		acq, pcm, acqMAC := m.probeBlueALSATransportContext(m.ctx)
		streaming = acq || pcm
		if streaming && acqMAC != "" {
			m.mu.Lock()
			m.status.ActiveDeviceMAC = acqMAC
			m.mu.Unlock()
		}
	}
	if !streaming {
		return func() {}
	}
	if sharedAudio {
		return m.acquireSharedFocus()
	}

	m.mu.Lock()
	firstDuck := m.duckDepth == 0
	if firstDuck {
		origVol, err := m.audio.Volume()
		if err != nil || origVol < 0 {
			m.mu.Unlock()
			return func() {}
		}
		m.origVolume = origVol
		m.userChangedVol = false
	}
	m.duckDepth++
	origVol := m.origVolume
	m.mu.Unlock()

	if firstDuck {
		ducked := 15
		if origVol < 20 {
			ducked = 5
		}
		if origVol <= 15 {
			ducked = origVol
		}
		if ducked < origVol {
			_ = m.audio.SetVolume(ducked)
		}
	}

	return sync.OnceFunc(func() {
		m.volumeMu.Lock()
		defer m.volumeMu.Unlock()

		m.mu.Lock()
		if m.duckDepth > 0 {
			m.duckDepth--
		}
		if m.duckDepth > 0 || m.closed || m.audio == nil {
			m.mu.Unlock()
			return
		}
		restoreVol := m.origVolume
		if m.userChangedVol {
			restoreVol = m.userVol
			m.userChangedVol = false
		}
		stillConnected := m.status.Powered && m.status.Connected
		isMock := m.mockMode
		m.mu.Unlock()

		if !isMock {
			acq, pcm, _ := m.probeBlueALSATransportContext(m.ctx)
			stillConnected = stillConnected || acq || pcm
		}
		if stillConnected {
			_ = m.audio.SetVolume(restoreVol)
		}
	})
}

// Close останавливает внутренние таймеры и отменяет выполняемые операции BlueZ.
func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	m.invalidateFocusLocked()
	if m.cancel != nil {
		m.cancel()
	}
	if m.pairingTimer != nil {
		m.pairingTimer.Stop()
		m.pairingTimer = nil
	}
	return nil
}

// LoadKnownDevices загружает базу известных устройств из JSON файла.
func (m *Manager) LoadKnownDevices() error {
	data, err := os.ReadFile(m.persistPath)
	if err != nil {
		return err
	}

	var known map[string]any
	if err := json.Unmarshal(data, &known); err != nil {
		return fmt.Errorf("parse known devices: %w", err)
	}

	m.lg.Printf("[bluetooth] loaded known devices from %s (%d entries)", m.persistPath, len(known))
	return nil
}

// SaveKnownDevices сохраняет базу устройств в JSON файл.
func (m *Manager) SaveKnownDevices(known map[string]any) error {
	if known == nil {
		known = make(map[string]any)
	}
	data, err := json.MarshalIndent(known, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(m.persistPath), 0755); err != nil {
		return fmt.Errorf("create known devices dir: %w", err)
	}
	return os.WriteFile(m.persistPath, data, 0644)
}
