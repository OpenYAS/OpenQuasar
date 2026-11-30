// Package aigateway is the opt-in text transport for OpenQuasar Server AI.
package aigateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const maxJSON = 1 << 20

var (
	ErrDisabled        = errors.New("AI Gateway unavailable or disabled")
	ErrInvalidResponse = errors.New("invalid AI Gateway response")
	ErrTruncatedStream = errors.New("AI Gateway stream ended before its terminal event")
	ErrStreamLimit     = errors.New("AI Gateway stream exceeded its size limit")
	ErrStreamFailed    = errors.New("AI Gateway stream failed")
)

type HTTPError struct {
	Status int
	Code   string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("AI Gateway returned HTTP %d", e.Status)
}

type Config struct {
	BaseURL    string
	DeviceID   string
	Token      string
	Timeout    time.Duration
	HTTPClient *http.Client
}

type Client struct {
	base     *url.URL
	deviceID string
	token    string
	timeout  time.Duration
	http     *http.Client
}

func New(cfg Config) (*Client, error) {
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" {
		return nil, errors.New("invalid AI Gateway URL")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback()) {
		return nil, errors.New("AI Gateway requires HTTPS or a loopback IP over HTTP")
	}
	if strings.TrimSpace(cfg.DeviceID) == "" || strings.TrimSpace(cfg.Token) == "" {
		return nil, errors.New("AI Gateway requires Device ID and Device Token")
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 45 * time.Second
	}
	httpClient := http.Client{}
	if cfg.HTTPClient != nil {
		httpClient = *cfg.HTTPClient
	}
	// No credential forwarding or implicit request replay through redirects.
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	u.Path = strings.TrimRight(u.Path, "/")
	return &Client{base: u, deviceID: cfg.DeviceID, token: cfg.Token, timeout: cfg.Timeout, http: &httpClient}, nil
}

type Capabilities struct {
	AI struct {
		Enabled        bool   `json:"enabled"`
		Chat           bool   `json:"chat"`
		Streaming      bool   `json:"streaming"`
		Profiles       bool   `json:"profiles"`
		Sessions       bool   `json:"sessions"`
		DefaultProfile string `json:"default_profile"`
	} `json:"ai"`
	TTS struct {
		ServerConfigured bool   `json:"server_configured"`
		Model            string `json:"model,omitempty"`
		Voice            string `json:"voice,omitempty"`
		DefaultProfile   string `json:"default_profile,omitempty"`
	} `json:"tts"`
	ASR struct {
		ServerConfigured bool   `json:"server_configured"`
		Backend          string `json:"backend,omitempty"`
		Model            string `json:"model,omitempty"`
		Language         string `json:"language,omitempty"`
		DefaultProfile   string `json:"default_profile,omitempty"`
	} `json:"asr"`
}

type Profile struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Streaming bool   `json:"streaming"`
	IsDefault bool   `json:"is_default"`
}

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type Request struct {
	ProfileID string    `json:"profile_id,omitempty"`
	SessionID string    `json:"session_id,omitempty"`
	Messages  []Message `json:"messages"`
}

type Completion struct {
	Content      string `json:"content"`
	Model        string `json:"model"`
	FinishReason string `json:"finish_reason"`
}

type Session struct {
	ID        string `json:"id"`
	ProfileID string `json:"profile_id"`
}

func NewSessionID() string { return "oq-" + strings.ToLower(rand.Text()) }

func (c *Client) Discover(ctx context.Context) (Capabilities, error) {
	var caps Capabilities
	err := c.json(ctx, http.MethodGet, "/capabilities", nil, &caps, false)
	return caps, err
}

func (c *Client) CheckAvailable(ctx context.Context) (Capabilities, error) {
	caps, err := c.Discover(ctx)
	if err == nil && (!caps.AI.Enabled || !caps.AI.Chat) {
		err = ErrDisabled
	}
	return caps, err
}

func (c *Client) Profiles(ctx context.Context) ([]Profile, error) {
	var out struct {
		Profiles []Profile `json:"profiles"`
	}
	err := c.json(ctx, http.MethodGet, "/ai/profiles", nil, &out, true)
	return out.Profiles, err
}

func (c *Client) Profile(ctx context.Context, id string) (Profile, error) {
	var out Profile
	path, err := pathWithID("/ai/profiles/", id)
	if err != nil {
		return out, err
	}
	err = c.json(ctx, http.MethodGet, path, nil, &out, true)
	return out, err
}

func (c *Client) Chat(ctx context.Context, input Request) (Completion, error) {
	var out struct {
		Response *Completion `json:"response"`
	}
	err := c.json(ctx, http.MethodPost, "/ai/chat", input, &out, true)
	if err != nil {
		return Completion{}, err
	}
	if out.Response == nil {
		return Completion{}, ErrInvalidResponse
	}
	return *out.Response, nil
}

func (c *Client) Sessions(ctx context.Context) ([]Session, error) {
	var out struct {
		Sessions []Session `json:"sessions"`
	}
	err := c.json(ctx, http.MethodGet, "/ai/sessions", nil, &out, true)
	return out.Sessions, err
}

func (c *Client) DeleteSession(ctx context.Context, id string) error {
	path, err := pathWithID("/ai/sessions/", id)
	if err != nil {
		return err
	}
	return c.json(ctx, http.MethodDelete, path, nil, nil, true)
}

func pathWithID(prefix, id string) (string, error) {
	if len(id) == 0 || len(id) > 128 || id == "." || id == ".." || url.PathEscape(id) != id || strings.ContainsAny(id, "/\\?#%") {
		return "", errors.New("invalid AI Gateway ID")
	}
	return prefix + id, nil
}

func (c *Client) json(ctx context.Context, method, path string, data, out any, auth bool) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	response, err := c.request(ctx, method, path, data, "application/json", auth)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if out == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxJSON+1))
	if err != nil {
		return err
	}
	if len(raw) > maxJSON || json.Unmarshal(raw, out) != nil {
		return ErrInvalidResponse
	}
	return nil
}

func (c *Client) request(ctx context.Context, method, path string, data any, accept string, auth bool) (*http.Response, error) {
	endpoint := *c.base
	endpoint.Path += "/api/v1" + path
	var body io.Reader
	if data != nil {
		raw, err := json.Marshal(data)
		if err != nil {
			return nil, err
		}
		if len(raw) > maxJSON {
			return nil, errors.New("AI Gateway request too large")
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth {
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("X-Device-ID", c.deviceID)
	}
	response, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		return response, nil
	}
	defer response.Body.Close()
	var failure struct {
		Code string `json:"code"`
	}
	_ = json.NewDecoder(io.LimitReader(response.Body, 8192)).Decode(&failure)
	if response.StatusCode == http.StatusServiceUnavailable && failure.Code == "AI_GATEWAY_DISABLED" {
		return nil, ErrDisabled
	}
	return nil, &HTTPError{Status: response.StatusCode, Code: failure.Code}
}
