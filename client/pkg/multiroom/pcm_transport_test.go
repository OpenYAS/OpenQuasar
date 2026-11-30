package multiroom

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func convergePairOverUDP(t *testing.T, master, slave *Manager, sessionID string, key []byte) (masterAddr, slaveAddr string) {
	t.Helper()
	masterAddr = net.JoinHostPort("127.0.0.1", fmt.Sprint(master.conn.LocalAddr().(*net.UDPAddr).Port))
	slaveAddr = net.JoinHostPort("127.0.0.1", fmt.Sprint(slave.conn.LocalAddr().(*net.UDPAddr).Port))
	if err := master.SetAuthKey(key); err != nil {
		t.Fatal(err)
	}
	if err := slave.SetAuthKey(key); err != nil {
		t.Fatal(err)
	}
	master.SetPeers([]string{slaveAddr})
	slave.SetPeers([]string{masterAddr})
	master.SetRole(RoleMaster, sessionID)
	slave.SetRole(RoleSlave, sessionID)

	for i := 0; i < 4; i++ {
		if err := slave.SendSyncPing(); err != nil {
			t.Fatalf("SendSyncPing %d: %v", i, err)
		}
		time.Sleep(15 * time.Millisecond)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !slave.ClockSync().Stats().Converged && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !slave.ClockSync().Stats().Converged {
		t.Fatalf("clock sync did not converge: %+v", slave.ClockSync().Stats())
	}
	return masterAddr, slaveAddr
}

func TestAuthenticatedPCMTransport_NetworkPlayoutAndLossConcealment(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()

	master := NewManager(0, nil, nil)
	slaveA := NewManager(0, nil, nil)
	slaveB := NewManager(0, nil, nil)
	for _, m := range []*Manager{master, slaveA, slaveB} {
		if err := m.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.Close() })
	}

	const sessionID = "multiroom-pcm-net-v1"
	key := bytes.Repeat([]byte{0xA5}, MinPCMSharedKeyBytes)
	convergePairOverUDP(t, master, slaveA, sessionID, key)
	convergePairOverUDP(t, master, slaveB, sessionID, key)
	format := PCMStreamFormat{Rate: 16000, Channels: 1}
	senderStartNs := time.Now().Add(180 * time.Millisecond).UnixNano()
	const streamID = uint64(42)
	const totalFrames = uint64(3)

	// Bind sender before launching receivers so peer allowlists contain its exact UDP port without races.
	sender, err := NewPCMSender(PCMSenderConfig{
		ListenAddr:  "127.0.0.1:0",
		Auth:        PCMAuthConfig{SessionID: sessionID, SharedKey: key},
		Format:      format,
		StreamID:    streamID,
		StartNs:     senderStartNs,
		TotalFrames: totalFrames,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sender.Close()

	slaveA.SetPeers([]string{sender.Addr()})
	slaveB.SetPeers([]string{sender.Addr()})

	type playoutRecord struct {
		mu      sync.Mutex
		frames  [][]byte
		firstAt time.Time
	}
	recA, recB := &playoutRecord{}, &playoutRecord{}
	record := func(dst *playoutRecord) func([]byte) error {
		return func(pcm []byte) error {
			dst.mu.Lock()
			if dst.firstAt.IsZero() {
				dst.firstAt = time.Now()
			}
			dst.frames = append(dst.frames, append([]byte(nil), pcm...))
			dst.mu.Unlock()
			return nil
		}
	}

	rxA, doneA, err := slaveA.StartSlavePCM(ctx, "127.0.0.1:0", key, format, record(recA))
	if err != nil {
		t.Fatal(err)
	}
	rxB, doneB, err := slaveB.StartSlavePCM(ctx, "127.0.0.1:0", key, format, record(recB))
	if err != nil {
		t.Fatal(err)
	}

	// Deliver frame 1 to both receivers, simulate packet loss of frame 2 for rxB, and deliver frame 3 to both.
	if err := sender.SetPeers([]string{rxA.Addr(), rxB.Addr()}); err != nil {
		t.Fatal(err)
	}
	if err := sender.SendFrame(1, bytes.Repeat([]byte{1}, 160)); err != nil {
		t.Fatal(err)
	}
	if err := sender.SetPeers([]string{rxA.Addr()}); err != nil {
		t.Fatal(err)
	}
	if err := sender.SendFrame(2, bytes.Repeat([]byte{2}, 160)); err != nil {
		t.Fatal(err)
	}
	if err := sender.SetPeers([]string{rxA.Addr(), rxB.Addr()}); err != nil {
		t.Fatal(err)
	}
	if err := sender.SendFrame(3, bytes.Repeat([]byte{3}, 160)); err != nil {
		t.Fatal(err)
	}

	// Inject a forged frame from a different UDP socket targeting rxA -> must be rejected cleanly.
	forgerConn, err := net.DialUDP("udp4", nil, mustUDPAddr(t, rxA.Addr()))
	if err != nil {
		t.Fatal(err)
	}
	defer forgerConn.Close()
	forgedKey, _ := derivePCMKey(sessionID, bytes.Repeat([]byte{0x5A}, MinPCMSharedKeyBytes))
	forgedDatagram, _ := encodeSignedPCMDatagram(pcmPacket{
		StreamID: streamID, Sequence: 2, StartNs: senderStartNs, TotalFrames: totalFrames,
		AtNs: senderStartNs + int64(pcmFramePeriod), Format: format, Samples: bytes.Repeat([]byte{0xFE}, 160),
	}, forgedKey)
	_, _ = forgerConn.Write(forgedDatagram)

	statsA := <-doneA
	statsB := <-doneB
	if statsA.PlayedFrames != 3 || statsB.PlayedFrames != 3 || statsA.LostFrames != 0 || statsB.LostFrames != 1 {
		t.Fatalf("unexpected playout stats: A=%+v B=%+v", statsA, statsB)
	}
	if statsA.RejectedPeer == 0 {
		t.Fatalf("expected peer rejection for injected packet from untrusted socket: %+v", statsA)
	}

	for idx, wantB := range []byte{1, 0, 3} {
		if recA.frames[idx][0] != byte(idx+1) || recB.frames[idx][0] != wantB {
			t.Fatalf("frame %d marker mismatch: A=%d B=%d wantB=%d", idx, recA.frames[idx][0], recB.frames[idx][0], wantB)
		}
	}
	skew := recA.firstAt.Sub(recB.firstAt).Abs()
	t.Logf("loopback network UDP multiroom first-frame skew: %s", skew)
	if skew > 35*time.Millisecond {
		t.Fatalf("expected network loopback playout skew <= 35ms, got %s", skew)
	}
}

func TestAuthenticatedPCMTransport_RejectsTamperWrongFormatAndReplay(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	key := bytes.Repeat([]byte{0x11}, MinPCMSharedKeyBytes)
	badKey := bytes.Repeat([]byte{0x22}, MinPCMSharedKeyBytes)
	const sessionID = "tamper-test"
	format := PCMStreamFormat{Rate: 16000, Channels: 1}
	clock := experimentalClock(0)

	var gotFrames atomic.Int32
	rx, err := NewPCMReceiver(PCMReceiverConfig{
		ListenAddr:     "127.0.0.1:0",
		Auth:           PCMAuthConfig{SessionID: sessionID, SharedKey: key},
		ExpectedFormat: format,
		Clock:          clock,
		Output: func([]byte) error {
			gotFrames.Add(1)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan PCMReceiverStats, 1)
	go func() {
		st, _ := rx.Run(ctx)
		done <- st
	}()

	conn, err := net.DialUDP("udp4", nil, mustUDPAddr(t, rx.Addr()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	derivedGood, _ := derivePCMKey(sessionID, key)
	derivedBad, _ := derivePCMKey(sessionID, badKey)
	startNs := time.Now().Add(150 * time.Millisecond).UnixNano()

	// 1. Bad MAC rejected.
	badMAC, _ := encodeSignedPCMDatagram(pcmPacket{
		StreamID: 9, Sequence: 1, StartNs: startNs, TotalFrames: 2, AtNs: startNs, Format: format, Samples: make([]byte, 160),
	}, derivedBad)
	_, _ = conn.Write(badMAC)

	// 2. Wrong format (stereo when mono expected) rejected.
	wrongFmt, _ := encodeSignedPCMDatagram(pcmPacket{
		StreamID: 9, Sequence: 1, StartNs: startNs, TotalFrames: 2, AtNs: startNs,
		Format: PCMStreamFormat{Rate: 16000, Channels: 2}, Samples: make([]byte, 320),
	}, derivedGood)
	_, _ = conn.Write(wrongFmt)

	// 3. Valid frames 1 and 2 + duplicate sequence 2 blocked by replay window check.
	f1, _ := encodeSignedPCMDatagram(pcmPacket{
		StreamID: 9, Sequence: 1, StartNs: startNs, TotalFrames: 2, AtNs: startNs, Format: format, Samples: bytes.Repeat([]byte{7}, 160),
	}, derivedGood)
	f2, _ := encodeSignedPCMDatagram(pcmPacket{
		StreamID: 9, Sequence: 2, StartNs: startNs, TotalFrames: 2,
		AtNs: startNs + int64(pcmFramePeriod), Format: format, Samples: bytes.Repeat([]byte{8}, 160),
	}, derivedGood)
	_, _ = conn.Write(f1)
	_, _ = conn.Write(f2)
	_, _ = conn.Write(f2) // duplicate

	stats := <-done
	if stats.RejectedAuth != 1 || stats.RejectedFormat != 1 || stats.RejectedReplay != 1 || stats.PacketsAccepted != 2 || stats.PlayedFrames != 2 {
		t.Fatalf("unexpected tamper/replay diagnostics: %+v", stats)
	}
}

func TestAuthenticatedPCMTransport_KeyValidation(t *testing.T) {
	if _, err := derivePCMKey("sess", []byte("short")); !errors.Is(err, errInvalidPCMAuth) {
		t.Fatalf("expected short PSK rejection, got %v", err)
	}
	if _, err := (PCMStreamFormat{Rate: 44100, Channels: 2}).FrameBytes(); !errors.Is(err, errInvalidPCMFrame) {
		t.Fatalf("expected unsupported sample rate rejection, got %v", err)
	}
}

func mustUDPAddr(t *testing.T, addr string) *net.UDPAddr {
	t.Helper()
	u, err := net.ResolveUDPAddr("udp4", addr)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
