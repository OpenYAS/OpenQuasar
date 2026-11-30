package glagol

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"openquasar/compatibility/quasarcfg"
)

const (
	MDNSServiceType = "_yandexio._tcp"
	MDNSMulticastIP = "224.0.0.251"
	MDNSPort        = 5353
)

// MDNSServiceInfo хранит метаданные для анонса колонки в mDNS.
type MDNSServiceInfo struct {
	DeviceID string `json:"device_id"`
	Platform string `json:"platform"`
	Model    string `json:"model"`
	Version  string `json:"version"`
	Port     int    `json:"port"`
}

func DefaultMDNSInfo(deviceID, version string) MDNSServiceInfo {
	if version == "" {
		version = quasarcfg.FallbackFirmwareVersion
	}
	return MDNSServiceInfo{
		DeviceID: deviceID,
		Platform: "yandexmicro",
		Model:    "station-lite",
		Version:  version,
		Port:     1961,
	}
}

// TXTEntries возвращает срез ключ=значение для mDNS TXT-записи.
func (s MDNSServiceInfo) TXTEntries() []string {
	return []string{
		"deviceId=" + s.DeviceID,
		"platform=" + s.Platform,
		"model=" + s.Model,
		"version=" + s.Version,
	}
}

// Advertiser транслирует периодические mDNS-анонсы в локальную сеть.
type Advertiser struct {
	info   MDNSServiceInfo
	mu     sync.Mutex
	cancel context.CancelFunc
}

func NewAdvertiser(info MDNSServiceInfo) *Advertiser {
	if info.Port <= 0 {
		info.Port = 1961
	}
	return &Advertiser{info: info}
}

// Start запускает периодическую рассылку mDNS-анонсов.
func (a *Advertiser) Start(ctx context.Context) error {
	addr, err := net.ResolveUDPAddr("udp4", fmt.Sprintf("%s:%d", MDNSMulticastIP, MDNSPort))
	if err != nil {
		return fmt.Errorf("resolve mDNS multicast: %w", err)
	}

	conn, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return fmt.Errorf("listen mDNS udp: %w", err)
	}

	subCtx, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	a.cancel = cancel
	a.mu.Unlock()

	go func() {
		defer conn.Close()
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()

		packet := a.buildAnnouncementPacket()
		// Начальный анонс
		conn.WriteTo(packet, addr)

		for {
			select {
			case <-subCtx.Done():
				return
			case <-ticker.C:
				conn.WriteTo(packet, addr)
			}
		}
	}()

	return nil
}

func (a *Advertiser) Stop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancel != nil {
		a.cancel()
		a.cancel = nil
	}
}

// buildAnnouncementPacket формирует DNS-пакет с PTR, SRV и TXT записями.
func (a *Advertiser) buildAnnouncementPacket() []byte {
	// Базовый DNS header: ID=0, Flags=0x8400 (Standard response, Authoritative)
	buf := make([]byte, 12)
	buf[2] = 0x84
	buf[3] = 0x00
	buf[7] = 0x02 // 2 Answer RRs (PTR + TXT)

	// RR 1: PTR _yandexio._tcp.local -> <deviceID>._yandexio._tcp.local
	serviceName := MDNSServiceType + ".local"
	instanceName := a.info.DeviceID + "." + serviceName

	buf = appendDNSName(buf, serviceName)
	buf = appendUint16(buf, 12)  // Type PTR
	buf = appendUint16(buf, 1)   // Class IN
	buf = appendUint32(buf, 120) // TTL 120s

	targetName := appendDNSName(nil, instanceName)
	buf = appendUint16(buf, uint16(len(targetName)))
	buf = append(buf, targetName...)

	// RR 2: TXT record
	buf = appendDNSName(buf, instanceName)
	buf = appendUint16(buf, 16)  // Type TXT
	buf = appendUint16(buf, 1)   // Class IN
	buf = appendUint32(buf, 120) // TTL 120s

	var txtData []byte
	for _, entry := range a.info.TXTEntries() {
		if len(entry) > 255 {
			entry = entry[:255]
		}
		txtData = append(txtData, byte(len(entry)))
		txtData = append(txtData, entry...)
	}
	buf = appendUint16(buf, uint16(len(txtData)))
	buf = append(buf, txtData...)

	return buf
}

func appendDNSName(buf []byte, name string) []byte {
	parts := strings.Split(name, ".")
	for _, p := range parts {
		if len(p) == 0 {
			continue
		}
		buf = append(buf, byte(len(p)))
		buf = append(buf, p...)
	}
	buf = append(buf, 0)
	return buf
}

func appendUint16(buf []byte, v uint16) []byte {
	return append(buf, byte(v>>8), byte(v))
}

func appendUint32(buf []byte, v uint32) []byte {
	return append(buf, byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
}
