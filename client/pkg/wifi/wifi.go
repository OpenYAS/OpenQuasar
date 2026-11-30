// Package wifi реализует чистовую подсистему управления Wi-Fi (wifid, wpa_supplicant)
// и проверку связности / Captive Portal для OpenQuasar.
package wifi

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Network описывает Wi-Fi сеть из результатов сканирования.
type Network struct {
	BSSID       string `json:"bssid"`
	Frequency   int    `json:"frequency"`
	SignalLevel int    `json:"signal_level"`
	Flags       string `json:"flags"`
	SSID        string `json:"ssid"`
}

// Status описывает текущее состояние подключения Wi-Fi.
type Status struct {
	SSID          string `json:"ssid"`
	BSSID         string `json:"bssid"`
	IP            string `json:"ip"`
	State         string `json:"state"` // "COMPLETED", "DISCONNECTED", "SCANNING"
	CaptivePortal bool   `json:"captive_portal"`
}

// Manager управляет сетевым интерфейсом через wpa_cli и проверяет интернет-связность.
type Manager struct {
	iface      string
	scbhURL    string
	lg         *log.Logger
	httpClient *http.Client
	mu         sync.RWMutex
	status     Status
	mockMode   bool
	mockNets   []Network
}

func NewManager(iface string, scbhURL string, lg *log.Logger) *Manager {
	if iface == "" {
		iface = "wlan0"
	}
	if scbhURL == "" {
		scbhURL = "http://scbh.yandex.net/generate_204"
	}
	if lg == nil {
		lg = log.Default()
	}

	m := &Manager{
		iface:   iface,
		scbhURL: scbhURL,
		lg:      lg,
		httpClient: &http.Client{
			Timeout: 4 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse // Не следуем редиректам, чтобы отловить Captive Portal
			},
		},
	}

	return m
}

// GetStatus возвращает текущий статус интерфейса Wi-Fi.
func (m *Manager) GetStatus() (Status, error) {
	m.mu.RLock()
	if m.mockMode {
		st := m.status
		m.mu.RUnlock()
		return st, nil
	}
	m.mu.RUnlock()

	out, err := exec.Command("wpa_cli", "-i", m.iface, "status").Output()
	if err != nil {
		return Status{}, fmt.Errorf("wpa_cli status: %w", err)
	}

	var st Status
	lines := strings.Split(string(out), "\n")
	for _, l := range lines {
		parts := strings.SplitN(strings.TrimSpace(l), "=", 2)
		if len(parts) != 2 {
			continue
		}
		k, v := parts[0], parts[1]
		switch k {
		case "ssid":
			st.SSID = v
		case "bssid":
			st.BSSID = v
		case "ip_address":
			st.IP = v
		case "wpa_state":
			st.State = v
		}
	}

	if st.State == "" {
		return Status{}, fmt.Errorf("wpa_cli status: missing wpa_state")
	}
	m.mu.Lock()
	m.status.SSID = st.SSID
	m.status.BSSID = st.BSSID
	m.status.IP = st.IP
	m.status.State = st.State
	st.CaptivePortal = m.status.CaptivePortal
	m.mu.Unlock()

	return st, nil
}

// Scan запускает сканирование и возвращает список доступных сетей.
func (m *Manager) Scan(ctx context.Context) ([]Network, error) {
	m.mu.RLock()
	if m.mockMode {
		nets := m.mockNets
		m.mu.RUnlock()
		return nets, nil
	}
	m.mu.RUnlock()

	if err := exec.CommandContext(ctx, "wpa_cli", "-i", m.iface, "scan").Run(); err != nil {
		return nil, fmt.Errorf("wpa_cli scan: %w", err)
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(time.Second):
	}

	out, err := exec.CommandContext(ctx, "wpa_cli", "-i", m.iface, "scan_results").Output()
	if err != nil {
		return nil, fmt.Errorf("wpa_cli scan_results: %w", err)
	}

	var res []Network
	lines := strings.Split(string(out), "\n")
	for i, l := range lines {
		if i == 0 || strings.TrimSpace(l) == "" { // Пропускаем заголовок
			continue
		}
		fields := strings.Split(l, "\t")
		if len(fields) >= 5 {
			freq, _ := strconv.Atoi(fields[1])
			sig, _ := strconv.Atoi(fields[2])
			res = append(res, Network{
				BSSID:       fields[0],
				Frequency:   freq,
				SignalLevel: sig,
				Flags:       fields[3],
				SSID:        fields[4],
			})
		}
	}
	return res, nil
}

// CheckCaptivePortal опрашивает точку генерации 204.
// Если сервер вернул HTTP 204 — портала нет, интернет открыт.
// Если сервер вернул редирект (302/301) или 200 — обнаружен Captive Portal.
func (m *Manager) CheckCaptivePortal(ctx context.Context) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.scbhURL, nil)
	if err != nil {
		return false, err
	}

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	isPortal := resp.StatusCode != http.StatusNoContent

	m.mu.Lock()
	m.status.CaptivePortal = isPortal
	m.mu.Unlock()

	if isPortal {
		m.lg.Printf("[wifi] captive portal detected (HTTP %d from %s)", resp.StatusCode, m.scbhURL)
	}

	return isPortal, nil
}
