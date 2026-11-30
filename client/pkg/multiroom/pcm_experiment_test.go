package multiroom

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"
)

func experimentalClock(offset time.Duration) *ClockSyncEstimator {
	clock := NewClockSyncEstimator()
	for i := int64(1); i <= 3; i++ {
		t1 := i * int64(time.Second)
		t2 := t1 + int64(offset+2*time.Millisecond)
		clock.RecordSample(t1, t2, t2, t1+int64(4*time.Millisecond))
	}
	return clock
}

func TestExperimentalPCMTwoReceivers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	stream := pcmStream{id: 14, startNs: time.Now().Add(180 * time.Millisecond).UnixNano(), rate: 16000, channels: 1, frames: 3}
	type sample struct {
		at     time.Time
		marker byte
	}
	type playout struct {
		stats   pcmPlayoutStats
		samples []sample
		err     error
	}
	receiver := func(skew time.Duration, inbox <-chan pcmFrame) <-chan playout {
		done := make(chan playout, 1)
		go func() {
			var output playout
			output.stats, output.err = schedulePCM(ctx, stream, inbox, experimentalClock(-skew),
				func() int64 { return time.Now().Add(skew).UnixNano() }, func(data []byte) error {
					output.samples = append(output.samples, sample{time.Now(), data[0]})
					return nil
				})
			done <- output
		}()
		return done
	}
	first, second := make(chan pcmFrame, 4), make(chan pcmFrame, 4)
	a, b := receiver(35*time.Millisecond, first), receiver(-70*time.Millisecond, second)
	frame := func(seq uint64) pcmFrame {
		atNs, _ := stream.presentationTime(seq)
		return pcmFrame{stream.id, seq, atNs, bytes.Repeat([]byte{byte(seq)}, 160)}
	}
	for seq := uint64(1); seq <= 3; seq++ {
		first <- frame(seq)
	}
	invalid := frame(2)
	invalid.streamID++
	second <- invalid
	second <- frame(3) // reorder and lose frame 2 on the second path
	timer := time.NewTimer(35 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
		second <- frame(1)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	close(first)
	close(second)
	ra, rb := <-a, <-b
	if ra.err != nil || rb.err != nil || ra.stats.frames != 3 || rb.stats.frames != 3 ||
		ra.stats.lost != 0 || rb.stats.lost != 1 {
		t.Fatalf("unexpected playout: %+v %+v", ra, rb)
	}
	for i, expected := range []byte{1, 0, 3} {
		if ra.samples[i].marker != byte(i+1) || rb.samples[i].marker != expected {
			t.Fatalf("sample %d: got %d and %d", i, ra.samples[i].marker, rb.samples[i].marker)
		}
	}
	skew := ra.samples[0].at.Sub(rb.samples[0].at).Abs()
	t.Logf("first PCM sink skew: %s", skew)
	if skew > 35*time.Millisecond {
		t.Fatalf("expected software playout skew <= 35ms, got %s", skew)
	}
}

func TestExperimentalPCMDiscontinuityAndRestart(t *testing.T) {
	now := time.Now().UnixNano()
	s := pcmStream{id: 14, startNs: now - int64(time.Second), rate: 16000, channels: 1, frames: 1}
	clock := experimentalClock(0)
	sink := func([]byte) error { return nil }
	if _, err := schedulePCM(t.Context(), s, nil, clock, func() int64 { return now }, sink); !errors.Is(err, errPCMDiscontinuity) {
		t.Fatalf("expected discontinuity, got %v", err)
	}
	s.id++
	s.startNs = now + int64(20*time.Millisecond)
	inbox := make(chan pcmFrame, 2)
	inbox <- pcmFrame{s.id - 1, 1, s.startNs, make([]byte, 160)}
	inbox <- pcmFrame{s.id, 1, s.startNs, make([]byte, 160)}
	close(inbox)
	stats, err := schedulePCM(t.Context(), s, inbox, clock, nil, sink)
	if err != nil || stats.frames != 1 || stats.lost != 0 {
		t.Fatalf("fresh stream did not recover after resync: %+v %v", stats, err)
	}
}
