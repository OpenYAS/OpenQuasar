// Package paths — единые константы портов локальных сервисов и путей
// окружения Яндекса на устройстве. Ранее эти значения дублировались
// литералами в 3+ местах каждый (см. docs/audit-2026-11-11.md, §6).
package paths

import "path/filepath"

// Порты локальных сервисов Станции/OpenQuasar.
const (
	// GlagolPort — внешний порт локального Glagol API (wss, TLS).
	GlagolPort = 1961

	// AlicedIPCPort — IPC голосового координатора (aliced);
	// сторонние локальные демоны (Alice Voice Kicker) читают события отсюда.
	AlicedIPCPort = 9875

	// SDKGatewayPort — локальный HTTP/SSE шлюз SDK.
	SDKGatewayPort = 9850

	// SoloistWSPort — WebSocket API Spotify Soloist.
	SoloistWSPort = 9090

	// MultiroomPort — экспериментальный multiroom listener.
	MultiroomPort = 11124

	// WakewordUIPort — web-панель записи слов активации.
	WakewordUIPort = 8780
)

// QuasarVendorDir — каталог vendor-данных оригинального Quasar на устройстве.
const QuasarVendorDir = "/system/vendor/quasar"

// QuasarVendorPath строит путь внутри QuasarVendorDir.
func QuasarVendorPath(elems ...string) string {
	return filepath.Join(append([]string{QuasarVendorDir}, elems...)...)
}
