package multiroom

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"testing"
	"time"
)

func TestClockSyncEstimator_NTPOffsetAndOutlierSuppression(t *testing.T) {
	est := NewClockSyncEstimator()
	// Suppose master clock is +50ms ahead of local clock (+50_000_000 ns).
	const trueOffset = int64(50_000_000)

	// 3 clean samples with 4ms RTT.
	for i := int64(0); i < 3; i++ {
		t1 := int64(1_000_000_000) + i*100_000_000
		t2 := t1 + 2_000_000 + trueOffset
		t3 := t2 + 500_000
		t4 := t1 + 4_500_000
		sample, ok := est.RecordSample(t1, t2, t3, t4)
		if !ok {
			t.Fatalf("sample %d rejected", i)
		}
		if sample.RTTNs != 4_000_000 {
			t.Fatalf("unexpected RTT %d", sample.RTTNs)
		}
	}
	// Inject 1 noisy Wi-Fi asymmetric spike (huge RTT = 100ms, bogus offset).
	est.RecordSample(2_000_000_000, 2_095_000_000+trueOffset, 2_095_500_000+trueOffset, 2_100_500_000)

	stats := est.Stats()
	if !stats.Converged || stats.SampleCount != 4 {
		t.Fatalf("expected converged after 4 samples: %+v", stats)
	}
	if stats.EstimatedOffsetNs < trueOffset-1_000_000 || stats.EstimatedOffsetNs > trueOffset+1_000_000 {
		t.Fatalf("expected outlier-resistant offset near %d, got %d", trueOffset, stats.EstimatedOffsetNs)
	}
}

func TestJitterBuffer_ReorderingPlayoutAndDriftCorrection(t *testing.T) {
	jb := NewJitterBuffer(4, 100) // 100ms playout delay

	// Out-of-order push: seq 2 then seq 1.
	if !jb.Push(BufferedPacket{Seq: 2, PlayAtNs: 1_000_000_000, PositionMs: 1000}) {
		t.Fatal("push seq 2 failed")
	}
	if !jb.Push(BufferedPacket{Seq: 1, PlayAtNs: 900_000_000, PositionMs: 900}) {
		t.Fatal("push seq 1 failed")
	}
	// Duplicate rejected.
	if jb.Push(BufferedPacket{Seq: 1, PlayAtNs: 900_000_000, PositionMs: 900}) {
		t.Fatal("expected duplicate seq 1 rejected")
	}

	// At masterNow = 950ms + 0ms (< 900+100=1000ms), nothing ready yet.
	if ready := jb.PopReady(950_000_000); len(ready) != 0 {
		t.Fatalf("expected 0 packets before playout delay, got %d", len(ready))
	}
	// At masterNow = 1020ms, seq 1 is due (900+100=1000 <= 1020) while seq 2 (1000+100=1100) waits.
	ready := jb.PopReady(1_020_000_000)
	if len(ready) != 1 || ready[0].Seq != 1 {
		t.Fatalf("expected ordered seq 1, got %+v", ready)
	}
	// Late duplicate seq 1 after pop must be dropped and counted.
	if jb.Push(BufferedPacket{Seq: 1, PlayAtNs: 900_000_000}) {
		t.Fatal("expected stale seq 1 rejected")
	}
	if jb.Stats().LateDrops != 1 || jb.Stats().ReorderedCount != 1 {
		t.Fatalf("unexpected jitter stats: %+v", jb.Stats())
	}

	if act, _ := ComputeDriftCorrection(1000, 1010, 20, 250); act != ActionInSync {
		t.Fatalf("expected ActionInSync inside deadband, got %s", act)
	}
	if act, delta := ComputeDriftCorrection(1000, 1060, 20, 250); act != ActionHold || delta != 60 {
		t.Fatalf("expected ActionHold (+60ms), got %s %d", act, delta)
	}
	if act, delta := ComputeDriftCorrection(1000, 940, 20, 250); act != ActionDrop || delta != -60 {
		t.Fatalf("expected ActionDrop (-60ms), got %s %d", act, delta)
	}
	if act, _ := ComputeDriftCorrection(1000, 1400, 20, 250); act != ActionResync {
		t.Fatalf("expected ActionResync (>250ms drift), got %s", act)
	}
}

func TestMultiroomManager_UDPClockSyncPingPong(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	master := NewManager(0, nil, nil)
	slave := NewManager(0, nil, nil)
	if err := master.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	if err := slave.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer slave.Close()

	masterAddr := net.JoinHostPort("127.0.0.1", fmt.Sprint(master.conn.LocalAddr().(*net.UDPAddr).Port))
	slaveAddr := net.JoinHostPort("127.0.0.1", fmt.Sprint(slave.conn.LocalAddr().(*net.UDPAddr).Port))
	master.SetPeers([]string{slaveAddr})
	slave.SetPeers([]string{masterAddr})
	syncKey := bytes.Repeat([]byte{0x5C}, MinPCMSharedKeyBytes)
	if err := master.SetAuthKey(syncKey); err != nil {
		t.Fatal(err)
	}
	if err := slave.SetAuthKey(syncKey); err != nil {
		t.Fatal(err)
	}
	master.SetRole(RoleMaster, "sync_cluster")
	slave.SetRole(RoleSlave, "sync_cluster")

	for i := 0; i < 4; i++ {
		if err := slave.SendSyncPing(); err != nil {
			t.Fatalf("SendSyncPing %d: %v", i, err)
		}
		time.Sleep(15 * time.Millisecond)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		diag := slave.Diagnostics()
		if diag.ClockSync.SampleCount >= 3 && diag.ClockSync.Converged {
			if !diag.Experimental || diag.PhysicalHWVerified {
				t.Fatalf("expected honest prototype flags on diagnostics: %+v", diag)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for UDP clock sync convergence: %+v", slave.Diagnostics())
}
