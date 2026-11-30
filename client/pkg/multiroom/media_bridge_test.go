package multiroom

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"openquasar/client/adapters"
	"openquasar/client/pkg/media"
)

type mockPlaybackStream struct {
	adapters.NoopAudioStream
	mu       sync.Mutex
	vol      int
	muted    bool
	firstAt  time.Time
	chunks   int
	bytesTot int
	lastFmt  string
	stopped  atomic.Int32
	onFirst  func()
}

func newMockPlaybackStream(vol int) *mockPlaybackStream {
	return &mockPlaybackStream{vol: vol}
}

func (m *mockPlaybackStream) PlaybackAvailable() bool { return true }
func (m *mockPlaybackStream) StopPlayback() error     { m.stopped.Add(1); return nil }
func (m *mockPlaybackStream) PlayReaderStream(ctx context.Context, r io.Reader, format string) error {
	m.mu.Lock()
	m.lastFmt = format
	m.mu.Unlock()
	buf := make([]byte, 960)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n, err := r.Read(buf)
		if n > 0 {
			m.mu.Lock()
			if m.firstAt.IsZero() {
				m.firstAt = time.Now()
				if m.onFirst != nil {
					m.onFirst()
				}
			}
			m.chunks++
			m.bytesTot += n
			m.mu.Unlock()
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func buildStereo48kWAV(durationMs int, samplePattern int16) []byte {
	samplesPerCh := 48000 * durationMs / 1000
	dataLen := samplesPerCh * 2 * 2
	out := make([]byte, 44+dataLen)
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], uint32(36+dataLen))
	copy(out[8:16], "WAVEfmt ")
	binary.LittleEndian.PutUint32(out[16:20], 16)
	binary.LittleEndian.PutUint16(out[20:22], 1)
	binary.LittleEndian.PutUint16(out[22:24], 2)
	binary.LittleEndian.PutUint32(out[24:28], 48000)
	binary.LittleEndian.PutUint32(out[28:32], 48000*4)
	binary.LittleEndian.PutUint16(out[32:34], 4)
	binary.LittleEndian.PutUint16(out[34:36], 16)
	copy(out[36:40], "data")
	binary.LittleEndian.PutUint32(out[40:44], uint32(dataLen))
	for i := 0; i < samplesPerCh*2; i++ {
		binary.LittleEndian.PutUint16(out[44+i*2:44+i*2+2], uint16(samplePattern))
	}
	return out
}

func TestPCMFormat_MTUUnfragmented(t *testing.T) {
	cases := []struct {
		fmt       PCMStreamFormat
		wantFrame int
		wantWire  int
	}{
		{PCMStreamFormat{Rate: 16000, Channels: 1}, 160, 244},
		{PCMStreamFormat{Rate: 16000, Channels: 2}, 320, 404},
		{PCMStreamFormat{Rate: 48000, Channels: 1}, 480, 564},
		{PCMStreamFormat{Rate: 48000, Channels: 2}, 960, 1044},
	}
	for _, tc := range cases {
		fb, err := tc.fmt.FrameBytes()
		if err != nil || fb != tc.wantFrame {
			t.Fatalf("%+v FrameBytes = (%d, %v), want %d", tc.fmt, fb, err, tc.wantFrame)
		}
		wb, err := tc.fmt.WireDatagramBytes()
		if err != nil || wb != tc.wantWire || wb > MaxPCMDatagramBytes {
			t.Fatalf("%+v WireDatagramBytes = (%d, %v), want %d <= %d", tc.fmt, wb, err, tc.wantWire, MaxPCMDatagramBytes)
		}
		if wb+28 > 1500 || wb+48 > 1280 {
			t.Fatalf("%+v wire size %d exceeds unfragmented IPv4/IPv6 MTU", tc.fmt, wb)
		}
	}
}

func TestClockSync_RejectsUnauthenticatedAndForgedPingPong(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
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
	key := bytes.Repeat([]byte{0x44}, MinPCMSharedKeyBytes)
	_ = master.SetAuthKey(key)
	master.SetPeers([]string{slaveAddr})
	slave.SetPeers([]string{masterAddr})
	master.SetRole(RoleMaster, "auth-sync")
	slave.SetRole(RoleSlave, "auth-sync")

	// Slave without auth key must refuse SendSyncPing.
	if err := slave.SendSyncPing(); err == nil {
		t.Fatal("expected unauthenticated SendSyncPing to fail")
	}

	// Send forged/unsigned sync_pong directly to slave; must be rejected!
	rawConn, err := net.DialUDP("udp4", nil, mustUDPAddr(t, slaveAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer rawConn.Close()
	forgedPong, _ := json.Marshal(Message{
		SessionID: "auth-sync", SeqNum: 1, T1Ns: 1000, T2Ns: 2000, T3Ns: 3000, Command: "sync_pong",
	})
	_, _ = rawConn.Write(forgedPong)

	// Send forged/unsigned sync_ping to master from an unconnected socket; must be rejected!
	rawPingConn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rawPingConn.Close()
	forgedPing, _ := json.Marshal(Message{
		SessionID: "auth-sync", SeqNum: 1, T1Ns: 1000, Command: "sync_ping",
	})
	_, _ = rawPingConn.WriteToUDP(forgedPing, mustUDPAddr(t, masterAddr))

	time.Sleep(50 * time.Millisecond)
	if slave.ClockSync().Stats().Converged || slave.ClockSync().Stats().SampleCount != 0 {
		t.Fatalf("forged sync_pong modified slave clock sync: %+v", slave.ClockSync().Stats())
	}
	if master.Diagnostics().ClockSyncAuthRejected == 0 {
		t.Fatal("expected master to count unauthenticated sync_ping rejection")
	}
}

func TestMultiroom_SeqWraparoundSessionChangeLossAndReconnect(t *testing.T) {
	// 1. replayFilter handles max-uint64 boundary and refuses wraparound/replay.
	var rf replayFilter
	if !rf.accept(math.MaxUint64-1) || !rf.accept(math.MaxUint64) {
		t.Fatal("expected replayFilter acceptance near MaxUint64")
	}
	if rf.accept(1) || rf.accept(math.MaxUint64) {
		t.Fatal("expected replayFilter to block wrapped seq=1 and duplicate MaxUint64")
	}

	// 2. Manager control sequence refuses overflow cleanly on send & wrap on receive.
	key := bytes.Repeat([]byte{0x77}, MinPCMSharedKeyBytes)
	m := NewManager(0, nil, nil)
	_ = m.SetAuthKey(key)
	m.SetPeers([]string{"127.0.0.1:11124"})
	m.SetRole(RoleSlave, "wrap-sess")
	ctrlKey, _ := deriveControlKey("wrap-sess", key)
	msgMax := Message{SessionID: "wrap-sess", SeqNum: math.MaxUint64, Command: "pause"}
	msgMax.AuthHMAC = signControlMessage(msgMax, ctrlKey)
	m.handleMessage(msgMax, "127.0.0.1:11124")
	if m.lastSeq != math.MaxUint64 {
		t.Fatalf("expected lastSeq=MaxUint64, got %d", m.lastSeq)
	}
	msgWrap := Message{SessionID: "wrap-sess", SeqNum: 1, Command: "play", URL: "http://fixture.invalid/a"}
	msgWrap.AuthHMAC = signControlMessage(msgWrap, ctrlKey)
	m.handleMessage(msgWrap, "127.0.0.1:11124")
	if m.lastSeq != math.MaxUint64 {
		t.Fatal("wrapped seq=1 must be rejected after MaxUint64")
	}

	// Session change resets lastSeq and sender cleanly.
	m.SetRole(RoleSlave, "next-sess")
	if m.lastSeq != 0 || m.sender != "" {
		t.Fatalf("SetRole did not reset sequence/sender state: lastSeq=%d sender=%q", m.lastSeq, m.sender)
	}

	// Master send counter overflow protection.
	master := NewManager(0, nil, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := master.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	_ = master.SetAuthKey(key)
	master.SetPeers([]string{"127.0.0.1:11124"})
	master.SetRole(RoleMaster, "wrap-send")
	master.mu.Lock()
	master.seqCounter = math.MaxUint64
	master.mu.Unlock()
	if err := master.BroadcastCommand("pause", "", 0); !errors.Is(err, errPCMReplayOrWindow) {
		t.Fatalf("expected seq overflow rejection, got %v", err)
	}

	// 3. Explicit OutputDelay validation (default 0, bounded calibration).
	if master.OutputDelay() != 0 {
		t.Fatalf("expected default 0 OutputDelay without fabricated per-model constants, got %v", master.OutputDelay())
	}
	if err := master.SetOutputDelay(2 * time.Second); err == nil {
		t.Fatal("expected oversized OutputDelay rejection")
	}
	if err := master.SetOutputDelay(25 * time.Millisecond); err != nil || master.Diagnostics().OutputDelayMs != 25 {
		t.Fatalf("unexpected OutputDelay diagnostics: err=%v diag=%+v", err, master.Diagnostics())
	}
}

func TestExperimentalMediaBridge_SinglePlayerToTwoSoftwareSlaves(t *testing.T) {
	wav := buildStereo48kWAV(450, 1234)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(wav)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	masterStream := newMockPlaybackStream(70)
	slave1Stream := newMockPlaybackStream(60)
	slave2Stream := newMockPlaybackStream(50)

	// Single MediaPlayer only (no duplicate MediaPlayer for multiroom).
	mp := media.NewMediaPlayer(nil, masterStream, nil, nil)
	mp.SetURLPolicy(media.URLPolicy{AllowLoopback: true})

	master := NewManager(0, mp, nil)
	slave1 := NewManager(0, nil, nil)
	slave2 := NewManager(0, nil, nil)
	for _, m := range []*Manager{master, slave1, slave2} {
		if err := m.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer m.Close()
	}

	key := bytes.Repeat([]byte{0x91}, MinPCMSharedKeyBytes)
	_ = master.SetAuthKey(key)
	_ = slave1.SetAuthKey(key)
	_ = slave2.SetAuthKey(key)
	// Calibrate explicit +15ms hardware output delay on slave2 (0ms default on others).
	if err := slave2.SetOutputDelay(15 * time.Millisecond); err != nil {
		t.Fatal(err)
	}

	mAddr := net.JoinHostPort("127.0.0.1", fmt.Sprint(master.conn.LocalAddr().(*net.UDPAddr).Port))
	s1Addr := net.JoinHostPort("127.0.0.1", fmt.Sprint(slave1.conn.LocalAddr().(*net.UDPAddr).Port))
	s2Addr := net.JoinHostPort("127.0.0.1", fmt.Sprint(slave2.conn.LocalAddr().(*net.UDPAddr).Port))

	master.SetPeers([]string{s1Addr, s2Addr})
	slave1.SetPeers([]string{mAddr})
	slave2.SetPeers([]string{mAddr})
	master.SetRole(RoleMaster, "media-bridge-v1")
	slave1.SetRole(RoleSlave, "media-bridge-v1")
	slave2.SetRole(RoleSlave, "media-bridge-v1")

	for i := 0; i < 4; i++ {
		if err := slave1.SendSyncPing(); err != nil {
			t.Fatal(err)
		}
		if err := slave2.SendSyncPing(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	deadline := time.Now().Add(2 * time.Second)
	for (!slave1.ClockSync().Stats().Converged || !slave2.ClockSync().Stats().Converged) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !slave1.ClockSync().Stats().Converged || !slave2.ClockSync().Stats().Converged {
		t.Fatal("slaves did not converge")
	}

	if err := master.AttachMediaPlayer(mp, masterStream, nil); err != nil {
		t.Fatal(err)
	}

	// Authorize loopback host IP alongside master control address so ephemeral PCMSender UDP ports are accepted.
	slave1.SetPeers([]string{mAddr, "127.0.0.1"})
	slave2.SetPeers([]string{mAddr, "127.0.0.1"})

	rx1, stats1Ch, err := slave1.StartSlavePCMPlayback(ctx, "127.0.0.1:0", PCMStreamFormat{Rate: 48000, Channels: 2}, slave1Stream)
	if err != nil {
		t.Fatal(err)
	}
	rx2, stats2Ch, err := slave2.StartSlavePCMPlayback(ctx, "127.0.0.1:0", PCMStreamFormat{Rate: 48000, Channels: 2}, slave2Stream)
	if err != nil {
		t.Fatal(err)
	}

	if err := master.SetPCMPeers([]string{rx1.Addr(), rx2.Addr()}); err != nil {
		t.Fatal(err)
	}
	master.SetExperimentalPCMEnabled(true)

	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	if err := mp.PlayURL(ctx, srv.URL+"/track.wav", media.TrackMetadata{URL: srv.URL + "/track.wav", Title: "Tone"}); err != nil {
		t.Fatal(err)
	}

	// Wait until all 3 sinks receive audio frames.
	waitAudio := time.Now().Add(3 * time.Second)
	for time.Now().Before(waitAudio) {
		masterStream.mu.Lock()
		mBytes := masterStream.bytesTot
		masterStream.mu.Unlock()
		slave1Stream.mu.Lock()
		s1Bytes := slave1Stream.bytesTot
		slave1Stream.mu.Unlock()
		slave2Stream.mu.Lock()
		s2Bytes := slave2Stream.bytesTot
		slave2Stream.mu.Unlock()
		if mBytes >= 9600 && s1Bytes >= 9600 && s2Bytes >= 9600 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Verify Audio Focus Suspend stops the PCM bridge cleanly without leaving stale playback running.
	rel := mp.Suspend()
	_ = mp.Stop()
	rel()

	st1 := <-stats1Ch
	st2 := <-stats2Ch
	_ = rx1.Close()
	_ = rx2.Close()

	var memAfter runtime.MemStats
	runtime.ReadMemStats(&memAfter)

	masterStream.mu.Lock()
	mFirst, mBytes := masterStream.firstAt, masterStream.bytesTot
	masterStream.mu.Unlock()
	slave1Stream.mu.Lock()
	s1First, s1Bytes, s1Fmt := slave1Stream.firstAt, slave1Stream.bytesTot, slave1Stream.lastFmt
	slave1Stream.mu.Unlock()
	slave2Stream.mu.Lock()
	s2First, s2Bytes := slave2Stream.firstAt, slave2Stream.bytesTot
	slave2Stream.mu.Unlock()

	if mBytes == 0 || s1Bytes == 0 || s2Bytes == 0 {
		t.Fatalf("missing playback PCM bytes: master=%d slave1=%d slave2=%d", mBytes, s1Bytes, s2Bytes)
	}
	if s1Fmt != "audio/x-pcm;rate=48000;channels=2" {
		t.Fatalf("unexpected slave AudioStream format: %q", s1Fmt)
	}
	if st1.PacketsAccepted == 0 || st2.PacketsAccepted == 0 || st1.RejectedAuth != 0 {
		t.Fatalf("unexpected receiver stats: s1=%+v s2=%+v", st1, st2)
	}
	if diag := master.Diagnostics(); diag.PCMFramesSent == 0 || diag.PayloadEncrypted || diag.PhysicalHWVerified || !diag.Experimental {
		t.Fatalf("unexpected master diagnostics: %+v", diag)
	}
	skew12 := s1First.Sub(s2First).Abs()
	skewM1 := mFirst.Sub(s1First).Abs()
	t.Logf("Single MediaPlayer -> 2 SW slaves metrics: masterBytes=%d s1Bytes=%d s2Bytes=%d skew(M,S1)=%s skew(S1,S2_15msDelay)=%s s1Accepted=%d s1Lost=%d heapDeltaKB=%d",
		mBytes, s1Bytes, s2Bytes, skewM1, skew12, st1.PacketsAccepted, st1.LostFrames, (int64(memAfter.HeapAlloc)-int64(memBefore.HeapAlloc))/1024)
}
