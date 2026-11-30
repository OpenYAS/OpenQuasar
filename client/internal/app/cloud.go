package app

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"openquasar/client/pkg/clientconf"
	"openquasar/compatibility/cloud"
)

// NewCloudProvider создает провайдер взаимодействия с облаком Яндекса.
func NewCloudProvider(cfg *clientconf.Config) cloud.OriginalYandex {
	if cfg.Cloud.Mode == "local" {
		return localCloud{}
	}
	return cloud.NewClient(cloud.CloudConfig{
		BackendURL: cfg.Cloud.BackendURL,
		ScbhURL:    cfg.Cloud.ScbhURL,
		MetricsURL: cfg.Cloud.MetricsURL,
		DeviceID:   cfg.DeviceID,
	})
}

// localCloud — оффлайн-провайдер для локальных тестов без обращения к сети.
type localCloud struct{}

func (localCloud) Ping(ctx context.Context) (string, error)               { return "local-fixture", ctx.Err() }
func (localCloud) Generate204(ctx context.Context) (time.Duration, error) { return 0, ctx.Err() }
func (localCloud) CheckUpdates(ctx context.Context, _ cloud.UpdateCheckRequest) (*cloud.UpdateCheckResponse, error) {
	return &cloud.UpdateCheckResponse{HasUpdate: false}, ctx.Err()
}
func (localCloud) SendMetrics(ctx context.Context, _ []byte) error { return ctx.Err() }
func (localCloud) GetSyncInfo(ctx context.Context, _ cloud.SyncInfoRequest, _ string) (*cloud.SyncInfoResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resp := cloud.SyncInfoResponse{Status: "ok", Config: json.RawMessage(`{}`)}
	raw, err := json.Marshal(resp)
	resp.RawJSON = raw
	return &resp, err
}
func (localCloud) CheckGlagolToken(ctx context.Context, _ cloud.CheckTokenRequest) (*cloud.CheckTokenResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &cloud.CheckTokenResponse{Status: "error", Error: "offline provider cannot authenticate tokens"}, nil
}
func (localCloud) UpdateDeviceState(context.Context, cloud.DeviceStateRequest, string) error {
	return errors.New("device state upload is unavailable in local fixture mode")
}
func (localCloud) AllowUpdate(ctx context.Context, _ cloud.UpdateActionRequest) (bool, error) {
	return false, ctx.Err()
}
func (localCloud) ConfirmUpdate(context.Context, cloud.UpdateActionRequest) error {
	return errors.New("OTA confirmation is unavailable in local fixture mode")
}

var _ cloud.OriginalYandex = localCloud{}
