package multiroom

import (
	"sort"
	"sync"
)

const (
	defaultJitterCapacity  = 128
	DefaultPlayoutDelayMs  = 150
	DefaultDriftDeadbandMs = 20
	DefaultMaxResyncJumpMs = 250
)

type SyncAction string

const (
	ActionInSync SyncAction = "in_sync"
	ActionHold   SyncAction = "hold_ahead"  // slave is ahead of master; hold/pad output
	ActionDrop   SyncAction = "drop_behind" // slave is behind slightly; trim small delta
	ActionResync SyncAction = "hard_resync" // drift exceeds MaxResyncJumpMs; seek/reset
)

type BufferedPacket struct {
	Seq        uint64 `json:"seq"`
	PlayAtNs   int64  `json:"play_at_ns"`
	PositionMs int64  `json:"position_ms"`
	PayloadLen int    `json:"payload_len"`
}

type JitterBufferStats struct {
	Depth          int    `json:"depth"`
	Capacity       int    `json:"capacity"`
	LastPoppedSeq  uint64 `json:"last_popped_seq"`
	EnqueuedTotal  uint64 `json:"enqueued_total"`
	DeliveredTotal uint64 `json:"delivered_total"`
	LateDrops      uint64 `json:"late_drops"`
	ReorderedCount uint64 `json:"reordered_count"`
	OverflowDrops  uint64 `json:"overflow_drops"`
}

// JitterBuffer orders multiroom synchronization frames by sequence number and
// holds packets until estimated master clock reaches PlayAtNs + playoutDelay.
type JitterBuffer struct {
	mu             sync.Mutex
	capacity       int
	playoutDelayNs int64
	lastPoppedSeq  uint64
	maxSeenSeq     uint64
	packets        []BufferedPacket
	stats          JitterBufferStats
}

func NewJitterBuffer(capacity int, playoutDelayMs int64) *JitterBuffer {
	if capacity <= 0 {
		capacity = defaultJitterCapacity
	}
	if playoutDelayMs < 0 {
		playoutDelayMs = 0
	}
	return &JitterBuffer{
		capacity:       capacity,
		playoutDelayNs: playoutDelayMs * 1e6,
		stats:          JitterBufferStats{Capacity: capacity},
	}
}

func (jb *JitterBuffer) Push(pkt BufferedPacket) bool {
	if pkt.Seq == 0 {
		return false
	}
	jb.mu.Lock()
	defer jb.mu.Unlock()

	if pkt.Seq <= jb.lastPoppedSeq {
		jb.stats.LateDrops++
		return false
	}
	for _, existing := range jb.packets {
		if existing.Seq == pkt.Seq {
			return false
		}
	}
	if pkt.Seq < jb.maxSeenSeq {
		jb.stats.ReorderedCount++
	} else {
		jb.maxSeenSeq = pkt.Seq
	}

	if len(jb.packets) >= jb.capacity {
		jb.packets = append(jb.packets[1:], pkt)
		jb.stats.OverflowDrops++
	} else {
		jb.packets = append(jb.packets, pkt)
	}
	sort.Slice(jb.packets, func(i, j int) bool {
		return jb.packets[i].Seq < jb.packets[j].Seq
	})
	jb.stats.EnqueuedTotal++
	jb.stats.Depth = len(jb.packets)
	return true
}

// PopReady releases ordered packets whose scheduled PlayAtNs + playoutDelayNs
// is <= masterNowNs, dropping superseded stale frames if too late.
func (jb *JitterBuffer) PopReady(masterNowNs int64) []BufferedPacket {
	jb.mu.Lock()
	defer jb.mu.Unlock()
	var ready []BufferedPacket
	for len(jb.packets) > 0 {
		head := jb.packets[0]
		dueNs := head.PlayAtNs + jb.playoutDelayNs
		if dueNs > masterNowNs {
			break
		}
		jb.packets = jb.packets[1:]
		jb.lastPoppedSeq = head.Seq
		jb.stats.LastPoppedSeq = head.Seq
		jb.stats.DeliveredTotal++
		ready = append(ready, head)
	}
	jb.stats.Depth = len(jb.packets)
	return ready
}

func (jb *JitterBuffer) Stats() JitterBufferStats {
	jb.mu.Lock()
	defer jb.mu.Unlock()
	return jb.stats
}

func (jb *JitterBuffer) Reset() {
	jb.mu.Lock()
	defer jb.mu.Unlock()
	jb.packets = nil
	jb.lastPoppedSeq = 0
	jb.maxSeenSeq = 0
	jb.stats = JitterBufferStats{Capacity: jb.capacity}
}

// ComputeDriftCorrection determines whether a slave playback position is ahead
// (needs silence hold), behind (needs frame drop), or drifted too far (hard resync).
func ComputeDriftCorrection(targetPosMs, actualPosMs, deadbandMs, maxJumpMs int64) (SyncAction, int64) {
	if deadbandMs <= 0 {
		deadbandMs = DefaultDriftDeadbandMs
	}
	if maxJumpMs <= deadbandMs {
		maxJumpMs = DefaultMaxResyncJumpMs
	}
	delta := actualPosMs - targetPosMs // positive => slave ahead of master
	absDelta := delta
	if absDelta < 0 {
		absDelta = -absDelta
	}
	if absDelta <= deadbandMs {
		return ActionInSync, delta
	}
	if absDelta > maxJumpMs {
		return ActionResync, delta
	}
	if delta > 0 {
		return ActionHold, delta
	}
	return ActionDrop, delta
}
