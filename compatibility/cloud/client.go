package cloud

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"openquasar/compatibility/quasarcfg"
)

type Client struct {
	cfg        CloudConfig
	httpClient *http.Client
}

func NewClient(cfg CloudConfig) *Client {
	if cfg.BackendURL == "" {
		cfg.BackendURL = DefaultBackendURL
	}
	if cfg.ScbhURL == "" {
		cfg.ScbhURL = DefaultScbhURL
	}
	if cfg.MetricsURL == "" {
		cfg.MetricsURL = DefaultMetricsURL
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 5 * time.Second
	}
	rootCAs := quasarcfg.DefaultRootCAs()
	return &Client{cfg: cfg, httpClient: &http.Client{
		Timeout: cfg.Timeout, CheckRedirect: CheckSameOriginRedirect,
		Transport: &http.Transport{
			DialContext:         (&net.Dialer{Timeout: cfg.Timeout, KeepAlive: 30 * time.Second}).DialContext,
			TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: rootCAs, InsecureSkipVerify: cfg.InsecureSkipVerify},
			TLSHandshakeTimeout: cfg.Timeout, ResponseHeaderTimeout: cfg.Timeout,
			IdleConnTimeout: 60 * time.Second, MaxIdleConnsPerHost: 4,
		},
	}}
}

func endpoint(base, path string, q url.Values) string {
	u := strings.TrimRight(base, "/") + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return u
}
func (c *Client) request(ctx context.Context, method, u string, body []byte, secure bool) (*http.Request, error) {
	if secure {
		if err := ValidateServiceURL(u); err != nil {
			return nil, err
		}
	}
	r, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err == nil {
		if body != nil {
			r.Header.Set("Content-Type", "application/json")
		}
		if c.cfg.DeviceID != "" {
			r.Header.Set("X-Ya-Terminal-Id", c.cfg.DeviceID)
		}
	}
	return r, err
}
func (c *Client) jsonResponse(req *http.Request, limit int64, dst any) ([]byte, error) {
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cloud HTTP status %d", resp.StatusCode)
	}
	raw, err := ReadBounded(resp.Body, limit)
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(raw, dst); err != nil {
		return nil, fmt.Errorf("invalid cloud JSON: %w", err)
	}
	return raw, nil
}
func (c *Client) Ping(ctx context.Context) (string, error) {
	r, err := c.request(ctx, http.MethodGet, endpoint(c.cfg.BackendURL, "/ping", nil), nil, true)
	if err != nil {
		return "", err
	}
	resp, err := c.httpClient.Do(r)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("ping HTTP status %d", resp.StatusCode)
	}
	b, err := ReadBounded(resp.Body, 1024)
	return strings.TrimSpace(string(b)), err
}
func (c *Client) Generate204(ctx context.Context) (time.Duration, error) {
	r, err := c.request(ctx, http.MethodGet, endpoint(c.cfg.ScbhURL, "/generate_204", nil), nil, false)
	if err != nil {
		return 0, err
	}
	start := time.Now()
	resp, err := c.httpClient.Do(r)
	latency := time.Since(start)
	if err != nil {
		return latency, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return latency, fmt.Errorf("connectivity HTTP status %d", resp.StatusCode)
	}
	return latency, nil
}
func syncQuery(id, platform, version, revision, locale, wifi string) url.Values {
	if platform == "" {
		platform = "yandexmicro"
	}
	if locale == "" {
		locale = "ru_RU"
	}
	q := url.Values{"platform": {platform}, "locale": {locale}}
	for k, v := range map[string]string{"device_id": id, "version": version, "revision": revision, "wifi_model": wifi} {
		if v != "" {
			q.Set(k, v)
		}
	}
	return q
}
func (c *Client) CheckUpdates(ctx context.Context, in UpdateCheckRequest) (*UpdateCheckResponse, error) {
	q := syncQuery(in.DeviceID, in.Platform, in.Version, in.Revision, in.Locale, in.WifiModel)
	if in.ForceAutoUpdate {
		q.Set("force_auto_update", "true")
	}
	if in.Redirects {
		q.Set("redirects", "true")
	}
	r, err := c.request(ctx, http.MethodGet, endpoint(c.cfg.BackendURL, "/check_updates", q), nil, true)
	if err != nil {
		return nil, err
	}
	r.Header.Set("X-YaQuasarClientFeature-SpeakerDriver", "true")
	var wire struct {
		HasUpdate   *bool           `json:"hasUpdate"`
		Version     string          `json:"version"`
		DownloadURL string          `json:"downloadUrl"`
		Critical    any             `json:"critical"`
		Status      string          `json:"status"`
		Error       json.RawMessage `json:"error"`
	}
	raw, err := c.jsonResponse(r, 64*1024, &wire)
	if err != nil {
		return nil, err
	}
	if wire.HasUpdate == nil || (wire.Status != "" && wire.Status != "ok") || hasError(wire.Error) {
		return nil, errors.New("invalid update response")
	}
	crit := 0
	switch v := wire.Critical.(type) {
	case bool:
		if v {
			crit = 1
		}
	case float64:
		crit = int(v)
	}
	res := &UpdateCheckResponse{HasUpdate: *wire.HasUpdate, Version: wire.Version, DownloadURL: wire.DownloadURL, Critical: crit, RawJSON: raw}
	if err = res.Validate(); err != nil {
		return nil, err
	}
	return res, nil
}
func (c *Client) SendMetrics(ctx context.Context, batch []byte) error {
	r, err := c.request(ctx, http.MethodPost, endpoint(c.cfg.MetricsURL, "/quasar_metrics/write/batch", nil), batch, true)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("metrics HTTP status %d", resp.StatusCode)
	}
	return nil
}
func (c *Client) GetSyncInfo(ctx context.Context, in SyncInfoRequest, token string) (*SyncInfoResponse, error) {
	q := syncQuery(in.DeviceID, in.Platform, in.Version, in.Revision, in.Locale, in.WifiModel)
	if in.UUID != "" {
		q.Set("uuid", in.UUID)
	}
	if in.FetchNext {
		q.Set("fetch_next", "true")
	}
	r, err := c.request(ctx, http.MethodGet, endpoint(c.cfg.BackendURL, "/get_sync_info", q), nil, true)
	if err != nil {
		return nil, err
	}
	if err = setOAuth(r, token); err != nil {
		return nil, err
	}
	r.Header.Set("X-Quasar-Alice-App-Id", "aliced")
	r.Header.Set("X-YaQuasarClientFeature-SpeakerDriver", "true")
	var res SyncInfoResponse
	raw, err := c.jsonResponse(r, 128*1024, &res)
	if err != nil {
		return nil, err
	}
	res.RawJSON = raw
	if err = res.Validate(); err != nil {
		return nil, err
	}
	return &res, nil
}
func (c *Client) CheckGlagolToken(ctx context.Context, in CheckTokenRequest) (*CheckTokenResponse, error) {
	if strings.TrimSpace(in.Token) == "" || len(in.Token) > 4096 {
		return nil, errors.New("missing or oversized conversation token")
	}
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	r, err := c.request(ctx, http.MethodPost, endpoint(c.cfg.BackendURL, "/glagol/v2.0/check_token", nil), b, true)
	if err != nil {
		return nil, err
	}
	var res CheckTokenResponse
	raw, err := c.jsonResponse(r, 16*1024, &res)
	if err != nil {
		return nil, err
	}
	if res.Status != "ok" && res.Status != "error" {
		return nil, errors.New("invalid token verification response")
	}
	if res.Status != "ok" || res.Error != "" {
		res.Owner = false
		res.Guest = false
	}
	res.Raw = raw
	return &res, nil
}
func (c *Client) UpdateDeviceState(ctx context.Context, in DeviceStateRequest, token string) error {
	if in.DeviceID == "" || in.State == nil {
		return errors.New("missing device ID or state")
	}
	q := url.Values{"device_id": {in.DeviceID}}
	if in.Platform != "" {
		q.Set("platform", in.Platform)
	}
	b, err := json.Marshal(in.State)
	if err != nil {
		return err
	}
	r, err := c.request(ctx, http.MethodPost, endpoint(c.cfg.BackendURL, "/update_device_state", q), b, true)
	if err != nil {
		return err
	}
	if err = setOAuth(r, token); err != nil {
		return err
	}
	return c.ack(r, true)
}
func (c *Client) ack(r *http.Request, accept202 bool) error {
	resp, err := c.httpClient.Do(r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent && !(accept202 && resp.StatusCode == http.StatusAccepted) {
		return fmt.Errorf("cloud acknowledgement HTTP status %d", resp.StatusCode)
	}
	return validateAck(resp)
}
func (c *Client) AllowUpdate(ctx context.Context, in UpdateActionRequest) (bool, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return false, err
	}
	r, err := c.request(ctx, http.MethodPost, endpoint(c.cfg.BackendURL, "/allow_update", nil), b, true)
	if err != nil {
		return false, err
	}
	r.Header.Set("X-YaQuasarClientFeature-SpeakerDriver", "true")
	var res struct {
		Status string          `json:"status"`
		Allow  *bool           `json:"allow"`
		Error  json.RawMessage `json:"error"`
	}
	_, err = c.jsonResponse(r, 16*1024, &res)
	if err != nil {
		return false, err
	}
	if res.Status != "ok" || res.Allow == nil || hasError(res.Error) {
		return false, errors.New("missing explicit update authorization")
	}
	return *res.Allow, nil
}
func (c *Client) ConfirmUpdate(ctx context.Context, in UpdateActionRequest) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	r, err := c.request(ctx, http.MethodPost, endpoint(c.cfg.BackendURL, "/confirm_update", nil), b, true)
	if err != nil {
		return err
	}
	return c.ack(r, false)
}

// FallbackProvider contains non-authoritative local fixtures, never credentials
// or positive authorization decisions.
type FallbackProvider struct{}

func (FallbackProvider) FallbackUpdateResponse() UpdateCheckResponse {
	return UpdateCheckResponse{HasUpdate: false}
}
func (FallbackProvider) FallbackSyncInfoResponse() SyncInfoResponse {
	return SyncInfoResponse{Status: "ok", Config: json.RawMessage(fmt.Sprintf(`{"system_config":{"common":{"softwareVersion":%q},"device_config":{"audio_file_player":{"enabled":true},"glagol":{"enabled":true,"port":1961},"aliced":{"enabled":true}},"account_config":{"passport_uid":"0"}}`, quasarcfg.FallbackFirmwareVersion))}
}
func (FallbackProvider) FallbackCheckTokenResponse(string) CheckTokenResponse {
	return CheckTokenResponse{Status: "error", Error: "token verification unavailable"}
}

var _ OriginalYandex = (*Client)(nil)
