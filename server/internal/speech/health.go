package speech

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// HealthStatus reports runtime configuration and upstream reachability for an ASR or TTS service.
type HealthStatus struct {
	Configured        bool   `json:"configured"`
	Available         bool   `json:"available"`
	Status            string `json:"status"` // "not_configured" | "configured" | "available" | "unavailable"
	Backend           string `json:"backend,omitempty"`
	Model             string `json:"model,omitempty"`
	Voice             string `json:"voice,omitempty"`
	Language          string `json:"language,omitempty"`
	Streaming         bool   `json:"streaming,omitempty"`
	StreamingPartials bool   `json:"streaming_partials,omitempty"`
	Detail            string `json:"detail,omitempty"`
	CheckedAt         string `json:"checked_at,omitempty"`
}

type healthChecker interface {
	checkHealth(context.Context) error
}

var errHealthEndpointRejected = errors.New("health endpoint returned non-2xx")

func probeHealthURL(ctx context.Context, client *http.Client, target, bearerKey string) (int, error) {
	probeCtx, cancel := withProbeTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	if bearerKey != "" {
		req.Header.Set("Authorization", "Bearer "+bearerKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp.StatusCode, nil
	}
	return resp.StatusCode, errHealthEndpointRejected
}

func probeHealthPaths(ctx context.Context, client *http.Client, bearerKey string, targets ...string) error {
	var lastErr error
	for _, target := range targets {
		if strings.TrimSpace(target) == "" {
			continue
		}
		code, err := probeHealthURL(ctx, client, target, bearerKey)
		if err == nil {
			return nil
		}
		lastErr = err
		// Retry secondary probe path (e.g. OpenAI /models after /health returns 404).
		if code == http.StatusNotFound || code == http.StatusMethodNotAllowed {
			continue
		}
		return err
	}
	if lastErr == nil {
		return errors.New("no health endpoint configured")
	}
	return lastErr
}

func withProbeTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= d {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, d)
}

func checkProviderHealth(ctx context.Context, checker any, base HealthStatus) HealthStatus {
	base.Configured = true
	base.CheckedAt = time.Now().UTC().Format(time.RFC3339)
	hc, ok := checker.(healthChecker)
	if !ok {
		base.Status = "configured"
		return base
	}
	if err := hc.checkHealth(ctx); err != nil {
		base.Available = false
		base.Status = "unavailable"
		base.Detail = "upstream health check failed"
		return base
	}
	base.Available = true
	base.Status = "available"
	return base
}
