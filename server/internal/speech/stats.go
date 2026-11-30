package speech

import (
	"sync"
	"time"
)

// RuntimeTelemetry holds actual observed latency and execution counts for
// speech services. Zero fields indicate no requests have been recorded yet.
type RuntimeTelemetry struct {
	Requests     uint64   `json:"requests"`
	Errors       uint64   `json:"errors"`
	LastLatency  *float64 `json:"last_latency_ms,omitempty"`
	AvgLatency   *float64 `json:"avg_latency_ms,omitempty"`
	LastMode     string   `json:"last_mode,omitempty"`
	LastPartials *uint64  `json:"last_stream_partials,omitempty"`
	WarmedUp     *bool    `json:"warmed_up,omitempty"`
	WarmupMs     *float64 `json:"warmup_latency_ms,omitempty"`
	WarmupError  string   `json:"warmup_error,omitempty"`
	UpdatedAt    string   `json:"updated_at,omitempty"`
}

type callTracker struct {
	mu           sync.Mutex
	requests     uint64
	errors       uint64
	totalNs      int64
	lastLatency  *float64
	lastMode     string
	lastPartials *uint64
	warmedUp     *bool
	warmupMs     *float64
	warmupError  string
	updatedAt    string
}

func (t *callTracker) recordCall(dur time.Duration, err error, mode string, partials *uint64) {
	ms := float64(dur.Microseconds()) / 1000.0
	now := time.Now().UTC().Format(time.RFC3339)

	t.mu.Lock()
	defer t.mu.Unlock()
	t.requests++
	if err != nil {
		t.errors++
	}
	t.totalNs += dur.Nanoseconds()
	t.lastLatency = &ms
	if mode != "" {
		t.lastMode = mode
	}
	if partials != nil {
		v := *partials
		t.lastPartials = &v
	} else {
		t.lastPartials = nil
	}
	t.updatedAt = now
}

func (t *callTracker) recordWarmup(dur time.Duration, err error) {
	ms := float64(dur.Microseconds()) / 1000.0
	t.mu.Lock()
	defer t.mu.Unlock()
	ok := err == nil
	t.warmedUp = &ok
	t.warmupMs = &ms
	if err != nil {
		t.warmupError = err.Error()
	} else {
		t.warmupError = ""
	}
}

func (t *callTracker) snapshot() (RuntimeTelemetry, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.requests == 0 && t.warmedUp == nil {
		return RuntimeTelemetry{}, false
	}
	out := RuntimeTelemetry{
		Requests:    t.requests,
		Errors:      t.errors,
		LastMode:    t.lastMode,
		WarmupError: t.warmupError,
		UpdatedAt:   t.updatedAt,
	}
	if t.lastLatency != nil {
		v := *t.lastLatency
		out.LastLatency = &v
	}
	if t.requests > 0 {
		avg := (float64(t.totalNs) / float64(t.requests)) / float64(time.Millisecond)
		out.AvgLatency = &avg
	}
	if t.lastPartials != nil {
		v := *t.lastPartials
		out.LastPartials = &v
	}
	if t.warmedUp != nil {
		v := *t.warmedUp
		out.WarmedUp = &v
	}
	if t.warmupMs != nil {
		v := *t.warmupMs
		out.WarmupMs = &v
	}
	return out, true
}
