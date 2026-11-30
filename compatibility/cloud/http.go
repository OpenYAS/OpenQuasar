package cloud

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"openquasar/compatibility/quasarcfg"
)

// CheckSameOriginRedirect prevents credential/body replay to another origin or
// a less secure transport. It is also used by the Music HTTP client.
func CheckSameOriginRedirect(req *http.Request, via []*http.Request) error {
	if len(via) == 0 || len(via) >= 10 {
		return errors.New("redirect limit exceeded")
	}
	first := via[0].URL
	if req.URL.User != nil || !strings.EqualFold(req.URL.Scheme, first.Scheme) ||
		!strings.EqualFold(req.URL.Host, first.Host) {
		return errors.New("cross-origin or transport-changing redirect refused")
	}
	return nil
}

// ValidateServiceURL requires TLS except for explicitly selected literal
// loopback/localhost fixtures. It never performs DNS resolution.
func ValidateServiceURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return errors.New("invalid service URL")
	}
	if u.Scheme == "https" {
		return nil
	}
	if u.Scheme == "http" && IsLoopbackHost(u.Hostname()) {
		return nil
	}
	return errors.New("service URL requires HTTPS (HTTP is allowed only on loopback)")
}

func IsLoopbackHost(host string) bool {
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())
}

func ReadBounded(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errors.New("response exceeds size limit")
	}
	return b, nil
}

func setOAuth(req *http.Request, token string) error {
	token = quasarcfg.CleanOAuthToken(token)
	if token == "" || strings.ContainsAny(token, "\r\n\t ") || len(token) > 16*1024 {
		return errors.New("missing or invalid OAuth token")
	}
	if err := ValidateServiceURL(req.URL.String()); err != nil {
		return err
	}
	req.Header.Set("Authorization", "OAuth "+token)
	return nil
}

func validateAck(resp *http.Response) error {
	b, err := ReadBounded(resp.Body, 16*1024)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(b))) == 0 && (resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusAccepted) {
		return nil
	}
	var ack struct {
		Status string          `json:"status"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(b, &ack); err != nil || ack.Status != "ok" || hasError(ack.Error) {
		return errors.New("cloud did not acknowledge operation")
	}
	return nil
}

func hasError(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null" && s != `""`
}

// Validate rejects semantic failures before a response reaches callbacks/cache.
func (r *SyncInfoResponse) Validate() error {
	if r == nil || r.Status != "ok" {
		return errors.New("sync response is not successful")
	}
	for name, raw := range map[string]json.RawMessage{"config": r.Config, "group": r.Group, "subscription": r.Subscription} {
		if len(raw) > 0 && (!json.Valid(raw) || strings.TrimSpace(string(raw))[0] != '{') {
			return fmt.Errorf("invalid sync %s object", name)
		}
	}
	if len(r.RawJSON) > 0 {
		var raw struct {
			SyncInfoResponse
			Error json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(r.RawJSON, &raw); err != nil || hasError(raw.Error) {
			return errors.New("invalid raw sync response")
		}
		if err := raw.SyncInfoResponse.Validate(); err != nil {
			return err
		}
	}
	return nil
}

func (r *UpdateCheckResponse) Validate() error {
	if r == nil {
		return errors.New("missing update response")
	}
	if r.HasUpdate {
		if strings.TrimSpace(r.Version) == "" || r.DownloadURL == "" {
			return errors.New("update response is missing version or download URL")
		}
		if err := ValidateServiceURL(r.DownloadURL); err != nil {
			return err
		}
	}
	return nil
}
