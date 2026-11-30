package multiroom

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"openquasar/client/pkg/media"
)

func convergedVirtualClock(offsetNs int64) *ClockSyncEstimator {
	c := NewClockSyncEstimator()
	for i := int64(1); i <= 4; i++ {
		t1 := i * 1_000_000_000
		c.RecordSample(t1, t1+offsetNs+500_000, t1+offsetNs+500_000, t1+1_000_000)
	}
	return c
}

func TestAES256GCMEncryption_RoundTripAndTamperRejection(t *testing.T) {
	format := PCMStreamFormat{Rate: 48000, Channels: 2}
	fb, err := format.FrameBytes()
	if err != nil {
		t.Fatal(err)
	}

	// Distinct secret PCM sample pattern that must never appear plaintext on wire.
	secretPattern := bytes.Repeat([]byte{0x5A, 0xA5, 0x3C, 0xC3}, fb/4)
	if len(secretPattern) != fb {
		t.Fatalf("pattern len=%d want %d", len(secretPattern), fb)
	}

	key := bytes.Repeat([]byte{0x42}, 32)
	clk := convergedVirtualClock(0)
	var mu sync.Mutex
	var received [][]byte

	rxCtx, rxCancel := context.WithCancel(t.Context())
	defer rxCancel()
	rx, err := NewPCMReceiver(PCMReceiverConfig{
		Auth: PCMAuthConfig{
			SessionID:      "enc-sess-1",
			SharedKey:      key,
			EncryptPayload: true,
		},
		ExpectedFormat: format,
		OutputDelay:    0,
		Clock:          clk,
		Output: func(b []byte) error {
			mu.Lock()
			received = append(received, append([]byte(nil), b...))
			mu.Unlock()
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer rx.Close()

	doneCh := make(chan PCMReceiverStats, 1)
	go func() {
		st, _ := rx.Run(rxCtx)
		doneCh <- st
	}()

	// Bind local forwarder UDP socket to inspect raw wire datagrams and inject attacks.
	proxy, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	rxAddr, err := net.ResolveUDPAddr("udp4", rx.Addr())
	if err != nil {
		t.Fatal(err)
	}

	startNs := time.Now().Add(40 * time.Millisecond).UnixNano()
	sender, err := NewPCMSender(PCMSenderConfig{
		Auth: PCMAuthConfig{
			SessionID:      "enc-sess-1",
			SharedKey:      key,
			EncryptPayload: true,
		},
		Format:      format,
		StreamID:    99,
		StartNs:     startNs,
		TotalFrames: 3,
		Peers:       []string{proxy.LocalAddr().String()},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sender.Close()

	// Send 3 identical secret-pattern frames.
	rawFrames := make([][]byte, 0, 3)
	for seq := uint64(1); seq <= 3; seq++ {
		if err := sender.SendFrame(seq, secretPattern); err != nil {
			t.Fatal(err)
		}
		pktBuf := make([]byte, MaxPCMDatagramBytes+64)
		_ = proxy.SetReadDeadline(time.Now().Add(time.Second))
		n, _, err := proxy.ReadFromUDP(pktBuf)
		if err != nil {
			t.Fatal(err)
		}
		raw := append([]byte(nil), pktBuf[:n]...)
		if n != pcmWireHeaderBytes+pcmWireNonceBytes+fb+pcmWireGCMTagBytes || n > MaxPCMDatagramBytes {
			t.Fatalf("unexpected encrypted datagram length %d", n)
		}
		if raw[4] != pcmWireEncryptedVersion {
			t.Fatalf("expected OQPM version %d, got %d", pcmWireEncryptedVersion, raw[4])
		}
		if bytes.Contains(raw, secretPattern[:32]) {
			t.Fatal("plaintext PCM bytes leaked in encrypted wire datagram")
		}
		rawFrames = append(rawFrames, raw)
	}
	if bytes.Equal(rawFrames[0], rawFrames[1]) {
		t.Fatal("encrypted frames must use distinct per-frame nonces and ciphertexts")
	}

	// Inject attacks before forwarding the valid frames:
	// 1. Tampered ciphertext bit
	badCipher := append([]byte(nil), rawFrames[0]...)
	badCipher[pcmWireHeaderBytes+pcmWireNonceBytes+5] ^= 0xFF
	_, _ = proxy.WriteToUDP(badCipher, rxAddr)

	// 2. Tampered header AAD (StreamID byte)
	badAAD := append([]byte(nil), rawFrames[0]...)
	badAAD[17] ^= 0x01
	_, _ = proxy.WriteToUDP(badAAD, rxAddr)

	// 3. Unencrypted v1 downgrade attempt
	v1Key, _ := derivePCMKey("enc-sess-1", key)
	v1Pkt, err := encodeSignedPCMDatagram(pcmPacket{
		StreamID: 99, Sequence: 1, StartNs: startNs, TotalFrames: 3, AtNs: startNs, Format: format, Samples: secretPattern,
	}, v1Key)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = proxy.WriteToUDP(v1Pkt, rxAddr)

	// 4. Wrong session key
	wrongAEAD, _ := derivePCMAEAD("wrong-session", key)
	wrongPkt, err := encodeEncryptedPCMDatagram(pcmPacket{
		StreamID: 99, Sequence: 1, StartNs: startNs, TotalFrames: 3, AtNs: startNs, Format: format, Samples: secretPattern,
	}, wrongAEAD, [4]byte{1, 2, 3, 4})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = proxy.WriteToUDP(wrongPkt, rxAddr)

	// Forward all 3 valid encrypted frames + replay of frame 1.
	for _, rf := range rawFrames {
		_, _ = proxy.WriteToUDP(rf, rxAddr)
	}
	_, _ = proxy.WriteToUDP(rawFrames[0], rxAddr) // replay seq=1

	stats := <-doneCh
	if stats.PacketsAccepted != 3 || stats.PlayedFrames != 3 || stats.LostFrames != 0 {
		t.Fatalf("unexpected encrypted playback stats: %+v", stats)
	}
	if stats.RejectedAuth != 4 || stats.RejectedReplay != 1 {
		t.Fatalf("expected 4 auth rejections (cipher/AAD/v1-downgrade/wrong-session) and 1 replay rejection, got %+v", stats)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(received) != 3 {
		t.Fatalf("expected 3 decrypted frames, got %d", len(received))
	}
	for i, got := range received {
		if !bytes.Equal(got, secretPattern) {
			t.Fatalf("decrypted frame %d mismatch", i)
		}
	}
}

func TestVirtualClock_DriftOffsetStepJitterAndBurstLoss(t *testing.T) {
	const (
		rate     = 16000
		channels = 1
		periodNs = int64(pcmFramePeriod)
	)
	frameBytes := (rate / 200) * channels * 2

	t.Run("clock_drift_and_bounded_offset_with_burst_loss", func(t *testing.T) {
		clk := convergedVirtualClock(0)
		var vNow atomic.Int64
		startNs := int64(10_000_000_000)
		vNow.Store(startNs - periodNs)

		incoming := make(chan pcmFrame, 32)
		sampleFor := func(seq uint64) []byte {
			b := make([]byte, frameBytes)
			binary.LittleEndian.PutUint64(b, seq)
			return b
		}
		// Enqueue out-of-order jitter spike [1, 4, 2, 3] then drop 5..7 (burst loss), then 8..10.
		for _, seq := range []uint64{1, 4, 2, 3, 8, 9, 10} {
			incoming <- pcmFrame{
				streamID: 7,
				sequence: seq,
				atNs:     startNs + int64(seq-1)*periodNs,
				samples:  sampleFor(seq),
			}
		}
		close(incoming)

		var played [][]byte
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		var mu sync.Mutex
		go func() {
			for step := int64(0); step <= 10; step++ {
				time.Sleep(3 * time.Millisecond)
				// Apply small monotonic drift (+40us/frame) on clock estimator before stepping virtual clock.
				driftOffset := step * 40_000
				base := (step + 1) * 1_000_000_000
				clk.RecordSample(base, base+driftOffset+500_000, base+driftOffset+500_000, base+1_000_000)
				vNow.Store(startNs + step*periodNs)
			}
		}()

		stats, err := schedulePCM(ctx, pcmStream{
			id: 7, startNs: startNs, rate: rate, channels: channels, frames: 10,
		}, incoming, clk, func() int64 { return vNow.Load() }, func(b []byte) error {
			mu.Lock()
			played = append(played, append([]byte(nil), b...))
			mu.Unlock()
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if stats.frames != 10 || stats.lost != 3 {
			t.Fatalf("expected 10 frames with 3 burst-lost silence fills, got %+v", stats)
		}
		mu.Lock()
		defer mu.Unlock()
		silence := make([]byte, frameBytes)
		for idx, got := range played {
			seq := uint64(idx + 1)
			if seq >= 5 && seq <= 7 {
				if !bytes.Equal(got, silence) {
					t.Fatalf("burst-lost seq=%d was not zeroed silence", seq)
				}
			} else if !bytes.Equal(got, sampleFor(seq)) {
				t.Fatalf("jitter-reordered seq=%d played wrong payload", seq)
			}
		}
	})

	t.Run("large_offset_step_triggers_discontinuity", func(t *testing.T) {
		clk := NewClockSyncEstimator()
		startNs := int64(20_000_000_000)
		incoming := make(chan pcmFrame, 4)
		for i := int64(1); i <= 4; i++ {
			t1 := i * 1_000_000_000
			step := int64(DefaultMaxResyncJumpMs+25) * 1_000_000
			clk.RecordSample(t1, t1+step+500_000, t1+step+500_000, t1+1_000_000)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		_, err := schedulePCM(ctx, pcmStream{
			id: 8, startNs: startNs, rate: rate, channels: channels, frames: 5,
		}, incoming, clk, func() int64 { return startNs }, func([]byte) error { return nil })
		if !errors.Is(err, errPCMDiscontinuity) {
			t.Fatalf("expected errPCMDiscontinuity on sudden large clock jump, got %v", err)
		}
	})
}

func TestMultiroomLifecycle_PauseResumeStopMasterSwitchSlaveReconnect(t *testing.T) {
	wav := buildStereo48kWAV(450, 1234)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(wav)
	}))
	defer srv.Close()

	lg := log.New(io.Discard, "", 0)
	masterStream := newMockPlaybackStream(70)
	slaveStream := newMockPlaybackStream(60)
	mp := media.NewMediaPlayer(nil, masterStream, nil, lg)
	mp.SetURLPolicy(media.URLPolicy{AllowLoopback: true})
	defer mp.Stop()

	master := NewManager(0, mp, lg)
	slave := NewManager(0, nil, lg)
	defer master.Close()
	defer slave.Close()

	key := bytes.Repeat([]byte{0x9C}, 32)
	if err := master.SetAuthKey(key); err != nil {
		t.Fatal(err)
	}
	if err := slave.SetAuthKey(key); err != nil {
		t.Fatal(err)
	}
	master.SetPayloadEncryptionEnabled(true)
	slave.SetPayloadEncryptionEnabled(true)
	master.SetExperimentalPCMEnabled(true)

	if err := master.AttachMediaPlayer(mp, masterStream, nil); err != nil {
		t.Fatal(err)
	}

	// Converge slave clock against virtual offset before encrypted stream starts.
	for i := int64(1); i <= 4; i++ {
		t1 := i * 1_000_000_000
		slave.ClockSync().RecordSample(t1, t1+500_000, t1+500_000, t1+1_000_000)
	}
	if !slave.ClockSync().Stats().Converged {
		t.Fatal("expected slave clock converged")
	}

	diag := master.Diagnostics()
	if !diag.PayloadEncrypted || !diag.Experimental || diag.PhysicalHWVerified || !diag.ExperimentalPCM {
		t.Fatalf("unexpected initial master diagnostics: %+v", diag)
	}

	// Round 1: Slave connects -> MediaPlayer Plays -> Pause -> Stop.
	// Round 2: Master switch (new session ID) + Slave reconnects and plays resumed stream.
	format := PCMStreamFormat{Rate: 48000, Channels: 2}
	for round := 1; round <= 2; round++ {
		sessionID := "lifecycle-sess-1"
		if round == 2 {
			sessionID = "lifecycle-sess-2"
		}
		slave.SetRole(RoleSlave, sessionID)
		slave.SetPeers([]string{"127.0.0.1"})
		for i := int64(1); i <= 4; i++ {
			t1 := i * 1_000_000_000
			slave.ClockSync().RecordSample(t1, t1+500_000, t1+500_000, t1+1_000_000)
		}
		if !slave.ClockSync().Stats().Converged {
			t.Fatalf("round %d: expected slave clock converged", round)
		}

		slaveStream.mu.Lock()
		prevBytes := slaveStream.bytesTot
		slaveStream.mu.Unlock()

		rxCtx, rxCancel := context.WithCancel(t.Context())
		rx, doneCh, err := slave.StartSlavePCMPlayback(rxCtx, "127.0.0.1:0", format, slaveStream)
		if err != nil {
			rxCancel()
			t.Fatal(err)
		}

		master.SetRole(RoleMaster, sessionID)
		if err := master.SetPCMPeers([]string{rx.Addr()}); err != nil {
			rxCancel()
			t.Fatal(err)
		}

		if err := mp.PlayURL(t.Context(), srv.URL+"/track.wav", media.TrackMetadata{Title: "Sync Test"}); err != nil {
			rxCancel()
			t.Fatal(err)
		}

		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			slaveStream.mu.Lock()
			got := slaveStream.bytesTot - prevBytes
			slaveStream.mu.Unlock()
			if got > 0 {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}

		if round == 1 {
			_ = mp.Pause()
			_ = mp.Stop()
		} else {
			_ = mp.Stop()
		}
		rxCancel()
		<-doneCh

		slaveStream.mu.Lock()
		got := slaveStream.bytesTot - prevBytes
		slaveStream.mu.Unlock()
		if got == 0 {
			t.Fatalf("round %d: expected encrypted PCM bytes received on slave", round)
		}
	}

	// Final Stop cleans up state.
	master.SetExperimentalPCMEnabled(false)
	master.SetRole(RoleStandalone, "")
	slave.SetRole(RoleStandalone, "")
	if st := master.Diagnostics(); st.Role != RoleStandalone || st.ExperimentalPCM || !st.PayloadEncrypted {
		t.Fatalf("unexpected stopped master diagnostics: %+v", st)
	}
}
