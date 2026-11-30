package cloud

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type ProxyMode string

const (
	ModeUpstream ProxyMode = "upstream"
	ModeLocal    ProxyMode = "local"
	ModeHybrid   ProxyMode = "hybrid"
)

type Proxy struct {
	client   OriginalYandex
	fallback FallbackProvider
	mode     ProxyMode
	logger   *log.Logger
}

func NewProxy(client OriginalYandex, mode ProxyMode, lg *log.Logger) *Proxy {
	if mode == "" {
		mode = ModeHybrid
	}
	if lg == nil {
		lg = log.Default()
	}
	return &Proxy{client: client, mode: mode, logger: lg}
}

// SetDefaultToken is retained for source compatibility only. A proxy must never
// lend an owner's credentials to an unauthenticated downstream caller.
// Deprecated: callers must supply their own Authorization header.
func (p *Proxy) SetDefaultToken(string) {}
func proxyJSON(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}
func proxyError(w http.ResponseWriter, code int, msg string) {
	proxyJSON(w, code, map[string]string{"status": "error", "error": msg})
}
func callerToken(r *http.Request) (string, error) {
	if len(r.Header.Values("Authorization")) != 1 {
		return "", errors.New("OAuth authorization required")
	}
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "OAuth ") {
		return "", errors.New("OAuth authorization required")
	}
	tok := strings.TrimPrefix(h, "OAuth ")
	if tok == "" || tok != strings.TrimSpace(tok) || strings.ContainsAny(tok, "\r\n\t ") || len(tok) > 16*1024 {
		return "", errors.New("invalid OAuth authorization")
	}
	return tok, nil
}
func decodeProxy(w http.ResponseWriter, r *http.Request, limit int64, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	d := json.NewDecoder(r.Body)
	if err := d.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return errors.New("expected one JSON value")
	}
	return nil
}
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if p.mode != ModeLocal && p.mode != ModeHybrid && p.mode != ModeUpstream {
		proxyError(w, 503, "invalid proxy mode")
		return
	}
	methods := map[string]string{"/ping": "GET", "/generate_204": "GET", "/check_updates": "GET", "/get_sync_info": "GET", "/quasar_metrics/write/batch": "POST", "/glagol/check_token": "POST", "/glagol/v2.0/check_token": "POST", "/update_device_state": "POST", "/allow_update": "POST", "/confirm_update": "POST"}
	method, ok := methods[r.URL.Path]
	if !ok {
		proxyError(w, 404, "unknown endpoint")
		return
	}
	if r.Method != method {
		w.Header().Set("Allow", method)
		proxyError(w, 405, "method not allowed")
		return
	}
	switch r.URL.Path {
	case "/ping":
		p.handlePing(w, r)
	case "/generate_204":
		p.handleGenerate204(w, r)
	case "/check_updates":
		p.handleCheckUpdates(w, r)
	case "/get_sync_info":
		p.handleGetSyncInfo(w, r)
	case "/quasar_metrics/write/batch":
		p.handleMetrics(w, r)
	case "/glagol/check_token", "/glagol/v2.0/check_token":
		p.handleCheckToken(w, r)
	case "/update_device_state":
		p.handleUpdateDeviceState(w, r)
	case "/allow_update":
		p.handleAllowUpdate(w, r)
	case "/confirm_update":
		p.handleConfirmUpdate(w, r)
	}
}
func (p *Proxy) upstream() bool { return p.mode != ModeLocal && p.client != nil }
func (p *Proxy) handlePing(w http.ResponseWriter, r *http.Request) {
	if p.upstream() {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		res, err := p.client.Ping(ctx)
		if err == nil {
			io.WriteString(w, res+"\n")
			return
		}
		if p.mode == ModeUpstream {
			proxyError(w, 502, "upstream ping failed")
			return
		}
	}
	if p.mode == ModeUpstream {
		proxyError(w, 503, "upstream unavailable")
		return
	}
	w.Header().Set("RS-Weight", "1")
	io.WriteString(w, "rs_weight=1\n")
}
func (p *Proxy) handleGenerate204(w http.ResponseWriter, r *http.Request) {
	if p.mode == ModeUpstream {
		if !p.upstream() {
			proxyError(w, 503, "upstream unavailable")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if _, err := p.client.Generate204(ctx); err != nil {
			proxyError(w, 502, "upstream connectivity failed")
			return
		}
	}
	w.Header().Set("X-Start-Time", strconv.FormatInt(time.Now().UnixMicro(), 10))
	w.WriteHeader(204)
}
func (p *Proxy) handleCheckUpdates(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req := UpdateCheckRequest{DeviceID: q.Get("device_id"), Platform: q.Get("platform"), Version: q.Get("version"), Revision: q.Get("revision"), Locale: q.Get("locale"), WifiModel: q.Get("wifi_model"), ForceAutoUpdate: q.Get("force_auto_update") == "true", Redirects: q.Get("redirects") == "true"}
	if p.upstream() {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		res, err := p.client.CheckUpdates(ctx, req)
		if err == nil {
			err = res.Validate()
		}
		if err == nil {
			proxyJSON(w, 200, res)
			return
		}
		if p.mode == ModeUpstream {
			proxyError(w, 502, "upstream update check failed")
			return
		}
	}
	if p.mode == ModeUpstream {
		proxyError(w, 503, "upstream unavailable")
		return
	}
	proxyJSON(w, 200, p.fallback.FallbackUpdateResponse())
}
func (p *Proxy) handleGetSyncInfo(w http.ResponseWriter, r *http.Request) {
	token, err := callerToken(r)
	if err != nil {
		proxyError(w, 401, err.Error())
		return
	}
	q := r.URL.Query()
	req := SyncInfoRequest{DeviceID: q.Get("device_id"), Platform: q.Get("platform"), Revision: q.Get("revision"), Version: q.Get("version"), Locale: q.Get("locale"), WifiModel: q.Get("wifi_model"), UUID: q.Get("uuid"), FetchNext: q.Get("fetch_next") == "true"}
	if p.upstream() {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		res, err := p.client.GetSyncInfo(ctx, req, token)
		if err == nil {
			err = res.Validate()
		}
		if err == nil {
			proxyJSON(w, 200, res)
			return
		}
		if p.mode == ModeUpstream {
			proxyError(w, 502, "upstream sync failed")
			return
		}
	}
	if p.mode == ModeUpstream {
		proxyError(w, 503, "upstream unavailable")
		return
	}
	proxyJSON(w, 200, p.fallback.FallbackSyncInfoResponse())
}
func (p *Proxy) handleMetrics(w http.ResponseWriter, r *http.Request) {
	b, err := ReadBounded(r.Body, 256*1024)
	if err != nil {
		proxyError(w, 413, "metrics body too large or unreadable")
		return
	}
	if p.mode == ModeLocal {
		proxyError(w, 503, "metrics persistence unavailable")
		return
	}
	if !p.upstream() {
		proxyError(w, 503, "upstream unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err = p.client.SendMetrics(ctx, b); err != nil {
		proxyError(w, 502, "upstream metrics failed")
		return
	}
	io.WriteString(w, "\nOK")
}
func (p *Proxy) handleCheckToken(w http.ResponseWriter, r *http.Request) {
	var req CheckTokenRequest
	if err := decodeProxy(w, r, 16*1024, &req); err != nil {
		proxyError(w, 400, "invalid token request")
		return
	}
	if strings.TrimSpace(req.Token) == "" || len(req.Token) > 4096 {
		proxyJSON(w, 200, p.fallback.FallbackCheckTokenResponse(req.Token))
		return
	}
	if p.upstream() {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		res, err := p.client.CheckGlagolToken(ctx, req)
		if err == nil && res != nil && (res.Status == "ok" || res.Status == "error") {
			if res.Status != "ok" || res.Error != "" {
				res.Owner = false
				res.Guest = false
			}
			proxyJSON(w, 200, res)
			return
		}
		proxyError(w, 502, "token verification unavailable")
		return
	}
	if p.mode == ModeLocal {
		proxyJSON(w, 200, p.fallback.FallbackCheckTokenResponse(req.Token))
		return
	}
	proxyError(w, 503, "token verification unavailable")
}
func (p *Proxy) handleUpdateDeviceState(w http.ResponseWriter, r *http.Request) {
	token, err := callerToken(r)
	if err != nil {
		proxyError(w, 401, err.Error())
		return
	}
	var state map[string]interface{}
	if err = decodeProxy(w, r, 64*1024, &state); err != nil || state == nil {
		proxyError(w, 400, "invalid state request")
		return
	}
	if p.mode == ModeLocal {
		proxyJSON(w, 200, map[string]string{"status": "ok"})
		return
	}
	if !p.upstream() {
		proxyError(w, 503, "state persistence unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	err = p.client.UpdateDeviceState(ctx, DeviceStateRequest{DeviceID: r.URL.Query().Get("device_id"), Platform: r.URL.Query().Get("platform"), State: state}, token)
	if err != nil {
		proxyError(w, 502, "upstream state update failed")
		return
	}
	proxyJSON(w, 200, map[string]string{"status": "ok"})
}
func (p *Proxy) handleAllowUpdate(w http.ResponseWriter, r *http.Request) {
	var req UpdateActionRequest
	if err := decodeProxy(w, r, 16*1024, &req); err != nil {
		proxyError(w, 400, "invalid update request")
		return
	}
	if !p.upstream() {
		proxyJSON(w, 503, map[string]any{"status": "error", "allow": false})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	allowed, err := p.client.AllowUpdate(ctx, req)
	if err != nil {
		proxyJSON(w, 502, map[string]any{"status": "error", "allow": false})
		return
	}
	proxyJSON(w, 200, map[string]any{"status": "ok", "allow": allowed})
}
func (p *Proxy) handleConfirmUpdate(w http.ResponseWriter, r *http.Request) {
	var req UpdateActionRequest
	if err := decodeProxy(w, r, 16*1024, &req); err != nil {
		proxyError(w, 400, "invalid update request")
		return
	}
	if !p.upstream() {
		proxyError(w, 503, "update confirmation unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := p.client.ConfirmUpdate(ctx, req); err != nil {
		proxyError(w, 502, "upstream confirmation failed")
		return
	}
	proxyJSON(w, 200, map[string]string{"status": "ok"})
}
