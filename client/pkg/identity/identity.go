// Package identity обеспечивает автоматическое обнаружение идентификаторов
// устройства, учетных данных и параметров оригинальной Яндекс Станции.
package identity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"openquasar/compatibility/quasarcfg"
)

// DeviceIdentity агрегирует обнаруженные параметры оригинального устройства.
type DeviceIdentity struct {
	DeviceID        string `json:"device_id"`
	Token           string `json:"token,omitempty"`
	MusicToken      string `json:"music_token,omitempty"`
	XToken          string `json:"x_token,omitempty"`
	UID             string `json:"uid,omitempty"`
	Platform        string `json:"platform"`
	Model           string `json:"model"`
	Version         string `json:"version"`
	Name            string `json:"name"`
	GlagolCert      string `json:"glagol_cert,omitempty"`
	GlagolKey       string `json:"glagol_key,omitempty"`
	QuasarCfgLoaded bool   `json:"quasar_cfg_loaded"`
}

// DefaultPaths содержит стандартные пути в файловой системе Яндекс Станции (Buildroot/Android).
var (
	DefaultQuasarCfgPath       = "/system/vendor/quasar/quasar.cfg"
	DefaultAccountStoragePath  = "/data/quasar/account_storage.dat"
	DefaultDeviceIDPath        = "/data/quasar/device_id"
	DefaultVersionFullPath     = "/system/vendor/quasar/version_full"
	DefaultAndroidSerialNoPath = "/sys/class/android_usb/android0/iSerial"
)

// Resolve выполняет каскадный поиск параметров устройства, конфигурации и токенов.
func Resolve(quasarCfgPath string) (*DeviceIdentity, error) {
	id := &DeviceIdentity{
		Platform: "unknown",
		Model:    "unsupported",
		Version:  quasarcfg.FallbackFirmwareVersion,
	}

	// 1. Попытка загрузки quasar.cfg
	cfgPath := quasarCfgPath
	if cfgPath == "" {
		if _, err := os.Stat(DefaultQuasarCfgPath); err == nil {
			cfgPath = DefaultQuasarCfgPath
		}
	}

	var accountStoragePath = DefaultAccountStoragePath
	if cfgPath != "" {
		if qcfg, err := quasarcfg.Load(cfgPath); err == nil {
			id.QuasarCfgLoaded = true
			if qcfg.Authd.DeviceName != "" {
				id.Name = qcfg.Authd.DeviceName
			}
			if qcfg.Common.SoftwareVersion != "" {
				id.Version = qcfg.Common.SoftwareVersion
			}
			if qcfg.Authd.AccountStorageFile != "" {
				p := qcfg.Authd.AccountStorageFile
				if !filepath.IsAbs(p) {
					p = filepath.Join("/data/quasar", p)
				}
				accountStoragePath = p
			}
		}
	}

	// 2. Чтение версии прошивки из version_full (если доступен)
	if v := readFirstLine(DefaultVersionFullPath); v != "" {
		id.Version = v
	}

	// 3. Автоопределение Device ID и Glagol сертификатов из devices.json
	devData := ParseDevicesData("/data/quasar/devices.json")
	if devData.DeviceID != "" {
		id.DeviceID = devData.DeviceID
	} else {
		id.DeviceID = ResolveDeviceID()
	}
	id.GlagolCert = devData.ServerCert
	id.GlagolKey = devData.ServerKey

	// Аппаратная идентификация DeviceTree приоритетнее метаданных devices.json.
	dtPlatform, dtModel := DetectPlatformFromDeviceTree()
	if dtPlatform != "unknown" {
		id.Platform = dtPlatform
		id.Model = dtModel
	} else if devData.Platform != "" && devData.Platform != "unknown" {
		id.Platform = devData.Platform
		id.Model = ModelForPlatform(devData.Platform)
	}

	// 4. Извлечение токенов из account_storage.dat
	if acc, err := quasarcfg.ParseAccountStorage(accountStoragePath); err == nil && acc.Present {
		id.Token = acc.CleanToken()
		id.MusicToken = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(acc.MusicToken), ">="))
		id.XToken = acc.XToken
		id.UID = acc.UID
	}

	return id, nil
}

// ResolveDeviceID находит аппаратный или сохранённый ID устройства по приоритету.
func ResolveDeviceID() string {
	// 1. /data/quasar/devices.json (оригинальный реестр станции)
	if devID := parseDevicesJSON("/data/quasar/devices.json"); devID != "" {
		return devID
	}

	// 2. /data/quasar/device_id
	if devID := readFirstLine(DefaultDeviceIDPath); devID != "" {
		return devID
	}

	// 3. /sys/class/android_usb/android0/iSerial
	if serial := readFirstLine(DefaultAndroidSerialNoPath); serial != "" {
		return serial
	}

	// 4. /etc/machine-id
	if mid := readFirstLine("/etc/machine-id"); mid != "" {
		return mid
	}

	// 5. Детерминированный хэш MAC-адреса основного сетевого интерфейса
	if macHash := generateMACHash(); macHash != "" {
		return "device-" + macHash[:16]
	}

	// 6. Fallback по hostname
	if hostname, err := os.Hostname(); err == nil && hostname != "" {
		return "device-" + hashString(hostname)[:16]
	}

	return "openquasar-device-default"
}

// ModelForPlatform сопоставляет платформу оригинальной прошивки с моделью устройства (YASS & YSE).
func ModelForPlatform(platform string) string {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "yandexmicro":
		return "station-lite"
	case "plum":
		return "station-lite-2"
	case "yandexmini":
		return "station-mini"
	case "yandexmini_2":
		return "station-mini-2"
	case "bergamot":
		return "station-mini-3"
	case "pickle":
		return "station-mini-3-pro"
	case "cucumber":
		return "station-midi"
	case "yandexmidi":
		return "station-2"
	case "yandexmax", "yandexstation_2":
		return "station-max"
	case "orion":
		return "station-3"
	case "yandexstation":
		return "station-1"
	case "chiron":
		return "station-duo-max"
	case "mango":
		return "station-street"
	default:
		return "unsupported"
	}
}

// DetectPlatformFromString анализирует строку совместимости или модели DeviceTree.
func DetectPlatformFromString(s string) (platform, model string) {
	s = strings.ToLower(s)
	if strings.Contains(s, "station-micro") || strings.Contains(s, "station micro") || strings.Contains(s, "station-lite-2") {
		if strings.Contains(s, "lite-2") {
			return "plum", "station-lite-2"
		}
		return "yandexmicro", "station-lite"
	}
	if strings.Contains(s, "station-lite") || strings.Contains(s, "station lite") {
		return "yandexmicro", "station-lite"
	}
	if strings.Contains(s, "plum") {
		return "plum", "station-lite-2"
	}
	if strings.Contains(s, "pickle") || strings.Contains(s, "mini3pro") || strings.Contains(s, "mini-3-pro") || strings.Contains(s, "mini 3 pro") {
		return "pickle", "station-mini-3-pro"
	}
	if strings.Contains(s, "bergamot") || strings.Contains(s, "station-mini-3") {
		return "bergamot", "station-mini-3"
	}
	if strings.Contains(s, "yandexmidi") || strings.Contains(s, "station-2") {
		return "yandexmidi", "station-2"
	}
	if strings.Contains(s, "cucumber") || strings.Contains(s, "station-midi") {
		return "cucumber", "station-midi"
	}
	if strings.Contains(s, "orion") || strings.Contains(s, "station-3") {
		return "orion", "station-3"
	}
	if strings.Contains(s, "yandexmini_2") || strings.Contains(s, "yandexmini2") || strings.Contains(s, "station-mini-2") || strings.Contains(s, "station-mini2") {
		return "yandexmini_2", "station-mini-2"
	}
	if strings.Contains(s, "yandexmini") || strings.Contains(s, "station-mini") {
		return "yandexmini", "station-mini"
	}
	if strings.Contains(s, "chiron") || strings.Contains(s, "duo-max") || strings.Contains(s, "duo max") {
		return "chiron", "station-duo-max"
	}
	if strings.Contains(s, "station-max") || strings.Contains(s, "yandexstation_2") || strings.Contains(s, "yandexmax") {
		return "yandexmax", "station-max"
	}
	if strings.Contains(s, "yandexstation") || strings.Contains(s, "station-1") {
		return "yandexstation", "station-1"
	}
	if strings.Contains(s, "mango") || strings.Contains(s, "street") {
		return "mango", "station-street"
	}
	return "unknown", "unsupported"
}

// DetectPlatformFromDeviceTree ищет модель устройства в системном дереве устройств Linux.
func DetectPlatformFromDeviceTree() (platform, model string) {
	dtPaths := []string{
		"/proc/device-tree/compatible",
		"/sys/firmware/devicetree/base/compatible",
		"/proc/device-tree/model",
		"/sys/firmware/devicetree/base/model",
	}
	for _, p := range dtPaths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		pform, mdl := DetectPlatformFromString(string(data))
		if pform != "unknown" {
			return pform, mdl
		}
	}
	return "unknown", "unsupported"
}

// DevicesData хранит прочитанный профиль из devices.json.
type DevicesData struct {
	DeviceID   string
	Platform   string
	ServerCert string
	ServerKey  string
}

// ParseDevicesData извлекает оригинальный Device ID, платформу, SSL-сертификат и приватный ключ Glagol.
func ParseDevicesData(path string) DevicesData {
	b, err := os.ReadFile(path)
	if err != nil {
		return DevicesData{}
	}
	var root struct {
		Devices []struct {
			ID       string `json:"id"`
			Platform string `json:"platform"`
			Glagol   struct {
				Security struct {
					ServerCertificate string `json:"server_certificate"`
					ServerPrivateKey  string `json:"server_private_key"`
				} `json:"security"`
			} `json:"glagol"`
		} `json:"devices"`
	}
	if err := json.Unmarshal(b, &root); err != nil || len(root.Devices) == 0 {
		return DevicesData{}
	}

	localID := readFirstLine(DefaultDeviceIDPath)
	dtPlatform, _ := DetectPlatformFromDeviceTree()
	if localID != "" {
		for _, d := range root.Devices {
			if d.ID == localID && (dtPlatform == "" || dtPlatform == "unknown" || d.Platform == "" || d.Platform == dtPlatform) {
				return DevicesData{
					DeviceID:   d.ID,
					Platform:   d.Platform,
					ServerCert: d.Glagol.Security.ServerCertificate,
					ServerKey:  d.Glagol.Security.ServerPrivateKey,
				}
			}
		}
		return DevicesData{}
	}
	if dtPlatform != "" && dtPlatform != "unknown" {
		for _, d := range root.Devices {
			if d.Platform == dtPlatform {
				return DevicesData{
					DeviceID:   d.ID,
					Platform:   d.Platform,
					ServerCert: d.Glagol.Security.ServerCertificate,
					ServerKey:  d.Glagol.Security.ServerPrivateKey,
				}
			}
		}
		return DevicesData{}
	}
	if len(root.Devices) == 1 {
		selected := root.Devices[0]
		return DevicesData{
			DeviceID:   selected.ID,
			Platform:   selected.Platform,
			ServerCert: selected.Glagol.Security.ServerCertificate,
			ServerKey:  selected.Glagol.Security.ServerPrivateKey,
		}
	}
	return DevicesData{}
}

func parseDevicesJSON(path string) string {
	return ParseDevicesData(path).DeviceID
}

// MaskToken маскирует токен для безопасного логирования без утечки учетных данных.
func MaskToken(token string) string {
	if token == "" {
		return "<none>"
	}
	if len(token) <= 8 {
		return "****"
	}
	return token[:4] + "****" + token[len(token)-4:]
}

func readFirstLine(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(string(b), "\n")
	if len(lines) == 0 {
		return ""
	}
	return strings.TrimSpace(lines[0])
}

func generateMACHash() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp != 0 && iface.Flags&net.FlagLoopback == 0 && len(iface.HardwareAddr) > 0 {
			return hashString(iface.HardwareAddr.String())
		}
	}
	return ""
}

func hashString(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// Helper для переопределения стандартных путей в тестах
func OverridePathsForTest(dir string) func() {
	origQuasarCfg := DefaultQuasarCfgPath
	origAccount := DefaultAccountStoragePath
	origDeviceID := DefaultDeviceIDPath
	origVersion := DefaultVersionFullPath
	origSerial := DefaultAndroidSerialNoPath

	DefaultQuasarCfgPath = filepath.Join(dir, "quasar.cfg")
	DefaultAccountStoragePath = filepath.Join(dir, "account_storage.dat")
	DefaultDeviceIDPath = filepath.Join(dir, "device_id")
	DefaultVersionFullPath = filepath.Join(dir, "version_full")
	DefaultAndroidSerialNoPath = filepath.Join(dir, "iSerial")

	return func() {
		DefaultQuasarCfgPath = origQuasarCfg
		DefaultAccountStoragePath = origAccount
		DefaultDeviceIDPath = origDeviceID
		DefaultVersionFullPath = origVersion
		DefaultAndroidSerialNoPath = origSerial
	}
}

// XTokenRefreshResponse — ответ API oauth.yandex.ru на x-token запрос.
type XTokenRefreshResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int64  `json:"expires_in"`
	Error       string `json:"error,omitempty"`
	ErrorDesc   string `json:"error_description,omitempty"`
}

// RefreshTokenWithXToken запрашивает новый OAuth-токен у Паспорта Яндекса по X-Token.
func RefreshTokenWithXToken(ctx context.Context, xToken, clientID, clientSecret, passportURL string) (*XTokenRefreshResponse, error) {
	if xToken == "" {
		return nil, errors.New("identity: x-token is required")
	}
	if passportURL == "" {
		passportURL = "https://oauth.yandex.ru/token"
	}
	data := url.Values{
		"grant_type":   {"x-token"},
		"access_token": {xToken},
	}
	if clientID != "" {
		data.Set("client_id", clientID)
	}
	if clientSecret != "" {
		data.Set("client_secret", clientSecret)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, passportURL, strings.NewReader(data.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var result XTokenRefreshResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}
	if result.Error != "" {
		return &result, fmt.Errorf("passport error: %s (%s)", result.Error, result.ErrorDesc)
	}
	return &result, nil
}
