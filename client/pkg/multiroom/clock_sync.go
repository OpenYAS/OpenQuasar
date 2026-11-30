package multiroom

import (
	"math"
	"sort"
	"sync"
)

const maxClockSamples = 16

type ClockSample struct {
	OffsetNs int64 `json:"offset_ns"` // master_time - local_time
	RTTNs    int64 `json:"rtt_ns"`
}

type ClockSyncStats struct {
	EstimatedOffsetNs int64   `json:"estimated_offset_ns"`
	EstimatedOffsetMs float64 `json:"estimated_offset_ms"`
	MinRTTNs          int64   `json:"min_rtt_ns"`
	LastRTTNs         int64   `json:"last_rtt_ns"`
	SampleCount       int     `json:"sample_count"`
	Converged         bool    `json:"converged"`
}

// ClockSyncEstimator estimates local-to-master clock offset over LAN using
// symmetric 4-timestamp NTP exchange:
//
//	t1 = slave send time
//	t2 = master receive time
//	t3 = master transmit time
//	t4 = slave receive time
//	offset = ((t2 - t1) + (t3 - t4)) / 2
//	rtt    = (t4 - t1) - (t3 - t2)
type ClockSyncEstimator struct {
	mu      sync.Mutex
	samples []ClockSample
	stats   ClockSyncStats
}

func NewClockSyncEstimator() *ClockSyncEstimator {
	return &ClockSyncEstimator{}
}

func (e *ClockSyncEstimator) RecordSample(t1, t2, t3, t4 int64) (ClockSample, bool) {
	rtt := (t4 - t1) - (t3 - t2)
	if rtt < 0 || t4 < t1 || t3 < t2 {
		return ClockSample{}, false
	}
	offset := ((t2 - t1) + (t3 - t4)) / 2
	sample := ClockSample{OffsetNs: offset, RTTNs: rtt}

	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.samples) >= maxClockSamples {
		e.samples = append(e.samples[1:], sample)
	} else {
		e.samples = append(e.samples, sample)
	}
	e.recomputeLocked(sample)
	return sample, true
}

func (e *ClockSyncEstimator) recomputeLocked(latest ClockSample) {
	n := len(e.samples)
	if n == 0 {
		return
	}
	sorted := make([]ClockSample, n)
	copy(sorted, e.samples)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].RTTNs < sorted[j].RTTNs
	})
	minRTT := sorted[0].RTTNs

	// Keep lowest-RTT quartile (at least 1, up to 4 best samples) to suppress Wi-Fi queuing spikes.
	k := (n + 1) / 2
	if k > 4 {
		k = 4
	}
	offsets := make([]int64, k)
	for i := 0; i < k; i++ {
		offsets[i] = sorted[i].OffsetNs
	}
	sort.Slice(offsets, func(i, j int) bool { return offsets[i] < offsets[j] })
	est := offsets[len(offsets)/2]

	e.stats = ClockSyncStats{
		EstimatedOffsetNs: est,
		EstimatedOffsetMs: math.Round(float64(est)/1e4) / 100.0,
		MinRTTNs:          minRTT,
		LastRTTNs:         latest.RTTNs,
		SampleCount:       n,
		Converged:         n >= 3,
	}
}

func (e *ClockSyncEstimator) MasterNowNs(localNowNs int64) int64 {
	e.mu.Lock()
	offset := e.stats.EstimatedOffsetNs
	e.mu.Unlock()
	return localNowNs + offset
}

func (e *ClockSyncEstimator) Stats() ClockSyncStats {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.stats
}

func (e *ClockSyncEstimator) Reset() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.samples = nil
	e.stats = ClockSyncStats{}
}
