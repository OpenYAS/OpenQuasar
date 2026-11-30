package cloud

import (
	"context"
	"encoding/json"
	"time"
)

// Default URLs for external Yandex Cloud services
const (
	DefaultBackendURL = "https://quasar.yandex.net"
	DefaultScbhURL    = "http://scbh.yandex.net"
	DefaultMetricsURL = "https://clck.yandex.net"
)

// CloudConfig задаёт параметры подключения к внешнему облаку Яндекса.
type CloudConfig struct {
	BackendURL         string        `json:"backend_url"`
	ScbhURL            string        `json:"scbh_url"`
	MetricsURL         string        `json:"metrics_url"`
	DeviceID           string        `json:"device_id,omitempty"`
	Timeout            time.Duration `json:"timeout"`
	InsecureSkipVerify bool          `json:"insecure_skip_verify"`
}

func DefaultConfig() CloudConfig {
	return CloudConfig{
		BackendURL: DefaultBackendURL,
		ScbhURL:    DefaultScbhURL,
		MetricsURL: DefaultMetricsURL,
		Timeout:    5 * time.Second,
	}
}

// UpdateCheckRequest содержит параметры запроса проверки обновлений от updatesd.
type UpdateCheckRequest struct {
	DeviceID        string `json:"device_id"`
	Platform        string `json:"platform"`
	Version         string `json:"version"`
	Revision        string `json:"revision"`
	Locale          string `json:"locale"`
	WifiModel       string `json:"wifi_model"`
	ForceAutoUpdate bool   `json:"force_auto_update"`
	Redirects       bool   `json:"redirects"`
}

// UpdateCheckResponse представляет ответ облака на проверку OTA-обновлений.
type UpdateCheckResponse struct {
	HasUpdate   bool            `json:"hasUpdate"`
	Version     string          `json:"version,omitempty"`
	DownloadURL string          `json:"downloadUrl,omitempty"`
	Critical    int             `json:"critical,omitempty"`
	RawJSON     json.RawMessage `json:"-"`
}

// SyncInfoRequest содержит параметры запроса get_sync_info от sync_endpoint.
type SyncInfoRequest struct {
	DeviceID  string `json:"device_id"`
	Platform  string `json:"platform"`
	Revision  string `json:"revision"`
	Version   string `json:"version"`
	Locale    string `json:"locale"`
	WifiModel string `json:"wifi_model"`
	UUID      string `json:"uuid"`
	FetchNext bool   `json:"fetch_next"`
}

// SyncInfoResponse представляет системный конфигурационный ответ облака.
type SyncInfoResponse struct {
	Status       string          `json:"status"`
	Config       json.RawMessage `json:"config,omitempty"`
	Group        json.RawMessage `json:"group,omitempty"`
	Subscription json.RawMessage `json:"subscription,omitempty"`
	RawJSON      json.RawMessage `json:"-"`
}

// CheckTokenRequest передает conversationToken для валидации в облаке.
type CheckTokenRequest struct {
	Token    string `json:"token"`
	DeviceID string `json:"device_id"`
}

// CheckTokenResponse результат проверки токена Glagol сервером Яндекса.
type CheckTokenResponse struct {
	Status string          `json:"status"`
	Owner  bool            `json:"owner"`
	Guest  bool            `json:"guest"`
	Error  string          `json:"error,omitempty"`
	Raw    json.RawMessage `json:"-"`
}

// DeviceStateRequest содержит снимок состояния устройства для отправки в облако.
type DeviceStateRequest struct {
	DeviceID string                 `json:"device_id"`
	Platform string                 `json:"platform"`
	State    map[string]interface{} `json:"state"`
}

// UpdateActionRequest содержит данные для подтверждения OTA обновления.
type UpdateActionRequest struct {
	DeviceID string `json:"device_id"`
	Version  string `json:"version"`
	Status   string `json:"status,omitempty"`
}

// OriginalYandex определяет контракт взаимодействия с оригинальным облаком Яндекса.
type OriginalYandex interface {
	// Ping проверяет доступность облачного бэкенда (quasar.yandex.net/ping).
	Ping(ctx context.Context) (string, error)

	// Generate204 проверяет связность и замеряет задержку сети (scbh.yandex.net/generate_204).
	Generate204(ctx context.Context) (time.Duration, error)

	// CheckUpdates запрашивает наличие OTA обновлений для прошивки (quasar.yandex.net/check_updates).
	CheckUpdates(ctx context.Context, req UpdateCheckRequest) (*UpdateCheckResponse, error)

	// SendMetrics отправляет пакет телеметрии/метрик (clck.yandex.net/quasar_metrics/write/batch).
	SendMetrics(ctx context.Context, batch []byte) error

	// GetSyncInfo выполняет синхронизацию настроек устройства (quasar.yandex.net/get_sync_info).
	GetSyncInfo(ctx context.Context, req SyncInfoRequest, authToken string) (*SyncInfoResponse, error)

	// CheckGlagolToken валидирует токен локального подключения через облако (quasar.yandex.net/glagol/v2.0/check_token).
	CheckGlagolToken(ctx context.Context, req CheckTokenRequest) (*CheckTokenResponse, error)

	// UpdateDeviceState отправляет актуальное состояние устройства в облако (quasar.yandex.net/update_device_state).
	UpdateDeviceState(ctx context.Context, req DeviceStateRequest, authToken string) error

	// AllowUpdate запрашивает разрешение на установку OTA обновления (quasar.yandex.net/allow_update).
	AllowUpdate(ctx context.Context, req UpdateActionRequest) (bool, error)

	// ConfirmUpdate подтверждает успешную установку обновления (quasar.yandex.net/confirm_update).
	ConfirmUpdate(ctx context.Context, req UpdateActionRequest) error
}
