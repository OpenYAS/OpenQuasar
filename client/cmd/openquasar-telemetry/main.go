// Package main — независимый совместимый сервис телеметрии OpenQuasar
// для замены штатного процесса maind --telemetry в стенде StationEmu.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

type TelemetryBatch struct {
	Timestamp int64            `json:"timestamp"`
	Events    []TelemetryEvent `json:"events"`
}

type TelemetryEvent struct {
	Timestamp int64             `json:"timestamp"`
	Name      string            `json:"name"`
	Payload   map[string]string `json:"payload"`
}

func main() {
	telemetryFlag := flag.Bool("telemetry", false, "запуск в режиме демона телеметрии")
	endpoint := flag.String("endpoint", "http://127.0.0.1:8081/quasar_metrics/write/batch", "URL для сброса батчей метрик")
	intervalSec := flag.Int("interval", 30, "интервал сбора и отправки телеметрии в секундах")
	flag.Parse()

	log.Printf("[openquasar-telemetry] starting telemetry service (flag=%v, interval=%ds)", *telemetryFlag, *intervalSec)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ticker := time.NewTicker(time.Duration(*intervalSec) * time.Second)
	defer ticker.Stop()

	// Начальный сброс при старте
	collectAndFlush(*endpoint)

	for {
		select {
		case <-ctx.Done():
			log.Printf("[openquasar-telemetry] stopping service gracefully (SIGTERM)")
			return
		case <-ticker.C:
			collectAndFlush(*endpoint)
		}
	}
}

func collectAndFlush(endpoint string) {
	stats := make(map[string]string)
	stats["service"] = "openquasar-telemetry"

	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		stats["loadavg"] = strings.TrimSpace(string(b))
	}
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		stats["uptime"] = strings.TrimSpace(string(b))
	}
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "MemAvailable:") || strings.HasPrefix(line, "MemFree:") {
				parts := strings.Fields(line)
				if len(parts) >= 2 {
					key := strings.ToLower(strings.TrimSuffix(parts[0], ":"))
					stats[key] = parts[1]
				}
			}
		}
	}

	batch := TelemetryBatch{
		Timestamp: time.Now().UnixMilli(),
		Events: []TelemetryEvent{
			{
				Timestamp: time.Now().UnixMilli(),
				Name:      "system_heartbeat",
				Payload:   stats,
			},
		},
	}

	payloadBytes, err := json.Marshal(batch)
	if err != nil {
		log.Printf("[openquasar-telemetry] json marshal error: %v", err)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payloadBytes))
	if err != nil {
		log.Printf("[openquasar-telemetry] create request error: %v", err)
		return
	}
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("[openquasar-telemetry] flush to %s error: %v", endpoint, err)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
		log.Printf("[openquasar-telemetry] flushed %d bytes to %s: HTTP %d", len(payloadBytes), endpoint, resp.StatusCode)
	} else {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		log.Printf("[openquasar-telemetry] flush to %s unexpected status %d: %s", endpoint, resp.StatusCode, strings.TrimSpace(string(body)))
	}
}
