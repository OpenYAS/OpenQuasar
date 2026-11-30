package app

import (
	"log"

	"openquasar/client/pkg/clientconf"
	"openquasar/compatibility/quasarcfg"
	"openquasar/sdk/plugin"
)

// Options содержит конфигурацию для сборки клиентского окружения (Runtime).
type Options struct {
	Config          *clientconf.Config
	QuasarConfig    *quasarcfg.QuasarConfig
	QuasarCfgPath   string
	StationOverride string
	Logger          *log.Logger
	BuildVersion    string

	// Локальный Glagol API (1961)
	GlagolAddr       string
	GlagolTLS        bool
	GlagolPermissive bool
	GlagolCertPEM    string
	GlagolKeyPEM     string

	// Локальный HTTP/SSE шлюз SDK (9850)
	SDKGatewayAddr string
	SettingsPath   string

	// Plugins contains trusted optional extensions linked into the client.
	Plugins []plugin.Plugin

	// Аппаратные протоколы и слушатели
	ASIOEnabled      bool
	MultiroomEnabled bool

	// Режим CLI: оптимизированная сборка компонентов для работы консоли
	CLIMode bool
}
