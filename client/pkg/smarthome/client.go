package smarthome

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Client routes natural-language smart-home phrases from a speaker over HTTPS/HTTP
// to the authorized OpenQuasar Server SmartHome endpoint (/api/v1/smarthome/voice)
// using existing DeviceID + Token authentication. Zero shell calls or local tokens.
type Client struct {
	mu       sync.RWMutex
	baseURL  string
	deviceID string
	token    string
	http     *http.Client
}

func ServerHTTPBaseURL(wsOrHTTPURL string) string {
	u, err := url.Parse(strings.TrimSpace(wsOrHTTPURL))
	if err != nil || u.Host == "" {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "ws":
		u.Scheme = "http"
	case "wss":
		u.Scheme = "https"
	case "http", "https":
	default:
		return ""
	}
	u.Path = ""
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/")
}

func NewClient(serverURL, deviceID, token string) *Client {
	return &Client{
		baseURL:  ServerHTTPBaseURL(serverURL),
		deviceID: strings.TrimSpace(deviceID),
		token:    strings.TrimSpace(token),
		http:     &http.Client{Timeout: 5 * time.Second},
	}
}

func (c *Client) SetHTTPClient(cl *http.Client) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cl != nil {
		c.http = cl
	}
}

// looksLikeSmartHomePhrase prevents unnecessary network requests for non-smarthome queries.
func looksLikeSmartHomePhrase(norm string) bool {
	hasVerb := false
	for _, p := range []string{"включи ", "выключи ", "отключи ", "открой ", "закрой ", "активируй ", "запусти ", "установи температуру ", "поставь температуру "} {
		if strings.HasPrefix(norm, p) {
			hasVerb = true
			break
		}
	}
	if !hasVerb {
		return false
	}
	for _, noun := range []string{
		"свет", "ламп", "люстр", "бра", "ночник", "подсветк",
		"розетк", "вентилятор", "кондиционер", "термостат", "обогревател",
		"температур", "штор", "сценари", "замок", "охран", "сигнализац", "ворот",
	} {
		if strings.Contains(norm, noun) {
			return true
		}
	}
	return false
}

// HandleVoiceQuery implements alice.VoiceSkillHandler.
func (c *Client) HandleVoiceQuery(ctx context.Context, text string) (string, bool, error) {
	norm := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(text, "ё", "е")))
	if !looksLikeSmartHomePhrase(norm) {
		return "", false, nil
	}
	c.mu.RLock()
	base, devID, tok, cl := c.baseURL, c.deviceID, c.token, c.http
	c.mu.RUnlock()
	if base == "" || devID == "" || tok == "" {
		return "", false, nil
	}
	body, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return "", false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/smarthome/voice", bytes.NewReader(body))
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Device-ID", devID)
	req.Header.Set("Authorization", "Bearer "+tok)

	resp, err := cl.Do(req)
	if err != nil {
		return "", false, err
	}
	defer resp.Body.Close()

	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 32*1024))
	if readErr != nil {
		return "", false, readErr
	}
	if resp.StatusCode == http.StatusForbidden {
		var errPayload struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errPayload) == nil && errPayload.Error != "" {
			return errPayload.Error, true, nil
		}
		return "Команда умного дома запрещена политикой безопасности", true, nil
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return "Достигнут лимит запросов к умному дому. Попробуйте позже.", true, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", false, errors.New("smart home request failed")
	}
	var out struct {
		Handled bool   `json:"handled"`
		Reply   string `json:"reply"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", false, err
	}
	if !out.Handled {
		return "", false, nil
	}
	return out.Reply, true, nil
}
