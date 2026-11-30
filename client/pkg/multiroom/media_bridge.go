package multiroom

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"sync"
	"time"

	"openquasar/client/adapters"
	"openquasar/client/pkg/media"
)

func (m *Manager) registerMasterCancel(c context.CancelFunc) {
	m.mu.Lock()
	m.masterCancels = append(m.masterCancels, c)
	m.mu.Unlock()
}

func (m *Manager) unregisterMasterCancel(target context.CancelFunc) {
	// Canceled functions are pruned lazily on SetRole/Close or cleared when idle.
	_ = target
}

func (m *Manager) registerSlaveCancel(c context.CancelFunc) {
	m.mu.Lock()
	m.slaveCancels = append(m.slaveCancels, c)
	m.mu.Unlock()
}

func (m *Manager) unregisterSlaveCancel(target context.CancelFunc) {
	_ = target
}

func (m *Manager) recordLastRxStats(stats PCMReceiverStats) {
	m.mu.Lock()
	c := stats
	m.lastRxStats = &c
	m.mu.Unlock()
}

// SetExperimentalPCMEnabled enables or disables the opt-in MediaPlayer->PCM->UDP bridge.
// Turning it off cancels any active Master PCM broadcast without creating a second player.
func (m *Manager) SetExperimentalPCMEnabled(enabled bool) {
	prev := m.experimentalPCM.Swap(enabled)
	if prev && !enabled {
		m.mu.Lock()
		cancels := slices.Clone(m.masterCancels)
		m.masterCancels = nil
		m.mu.Unlock()
		for _, c := range cancels {
			c()
		}
	}
}

// SetPCMPeers configures the target slave UDP endpoints (host:port) for OQPM audio frames.
func (m *Manager) SetPCMPeers(peers []string) error {
	if _, err := resolveUDPPeers(peers); err != nil {
		return err
	}
	m.mu.Lock()
	m.pcmPeers = append([]string(nil), peers...)
	empty := len(m.pcmPeers) == 0 && len(m.peers) == 0
	var cancels []context.CancelFunc
	if empty {
		cancels = append(cancels, m.masterCancels...)
	}
	m.mu.Unlock()
	for _, c := range cancels {
		c()
	}
	return nil
}

// AttachMediaPlayer hooks into the single MediaPlayer's SetPlayPCM sink cleanly.
// When standalone or disabled, audio passes straight through basePlayPCM with zero overhead.
func (m *Manager) AttachMediaPlayer(mp *media.MediaPlayer, stream adapters.AudioStreamAdapter, basePlayPCM func(context.Context, io.Reader, int) error) error {
	if mp == nil {
		return errors.New("multiroom bridge requires MediaPlayer")
	}
	if basePlayPCM == nil && stream == nil {
		return errors.New("multiroom bridge requires local playback sink or AudioStreamAdapter")
	}
	if basePlayPCM == nil {
		basePlayPCM = func(ctx context.Context, src io.Reader, rate int) error {
			return stream.PlayReaderStream(ctx, src, fmt.Sprintf("audio/x-pcm;rate=%d;channels=2", rate))
		}
	}
	m.mu.Lock()
	if stream != nil {
		m.streamAdapter = stream
	}
	m.pcmBridgeAttached = true
	m.mu.Unlock()

	mp.SetPlayPCM(func(ctx context.Context, src io.Reader, rate int) error {
		return m.playPCMWithBridge(ctx, src, rate, basePlayPCM)
	})
	return nil
}

type masterBridgeSnapshot struct {
	sessionID      string
	key            []byte
	pcmPeers       []string
	encryptPayload bool
}

func (m *Manager) snapshotMasterBridge() (masterBridgeSnapshot, bool) {
	if !m.experimentalPCM.Load() {
		return masterBridgeSnapshot{}, false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed || m.role != RoleMaster || m.sessionID == "" ||
		len(m.authKey) < MinPCMSharedKeyBytes || len(m.pcmPeers) == 0 {
		return masterBridgeSnapshot{}, false
	}
	return masterBridgeSnapshot{
		sessionID:      m.sessionID,
		key:            slices.Clone(m.authKey),
		pcmPeers:       slices.Clone(m.pcmPeers),
		encryptPayload: m.payloadEncrypted.Load(),
	}, true
}

func (m *Manager) playPCMWithBridge(ctx context.Context, src io.Reader, rate int, basePlayPCM func(context.Context, io.Reader, int) error) error {
	snap, active := m.snapshotMasterBridge()
	if !active {
		return basePlayPCM(ctx, src, rate)
	}
	if rate != 16000 && rate != 48000 {
		return fmt.Errorf("%w: unsupported MediaPlayer PCM rate %d", errInvalidPCMFrame, rate)
	}

	sessionCtx, sessionCancel := context.WithCancel(ctx)
	m.registerMasterCancel(sessionCancel)
	defer func() {
		sessionCancel()
		m.unregisterMasterCancel(sessionCancel)
	}()

	format := PCMStreamFormat{Rate: rate, Channels: 2}
	startNs := time.Now().Add(DefaultPlayoutDelayMs * time.Millisecond).UnixNano()
	streamID := m.streamSeq.Add(1)
	if streamID == 0 {
		streamID = m.streamSeq.Add(1)
	}
	m.activeStreamID.Store(streamID)
	defer m.activeStreamID.CompareAndSwap(streamID, 0)

	sender, err := NewPCMSender(PCMSenderConfig{
		ListenAddr:  "127.0.0.1:0",
		Auth:        PCMAuthConfig{SessionID: snap.sessionID, SharedKey: snap.key, EncryptPayload: snap.encryptPayload},
		Format:      format,
		StreamID:    streamID,
		StartNs:     startNs,
		TotalFrames: 0, // continuous stream
		Peers:       snap.pcmPeers,
	})
	if err != nil {
		return err
	}
	defer sender.Close()

	// Local playback aligns via the same schedulePCM core with zero clock skew
	// plus this device's calibrated OutputDelay (0 unless explicitly calibrated).
	localClock := NewClockSyncEstimator()
	for i := int64(1); i <= 3; i++ {
		t1 := i * int64(time.Second)
		localClock.RecordSample(t1, t1+int64(time.Millisecond), t1+int64(time.Millisecond), t1+2*int64(time.Millisecond))
	}
	localFrames := make(chan pcmFrame, defaultJitterCapacity)
	prLocal, pwLocal := io.Pipe()

	var wg sync.WaitGroup
	wg.Add(2)
	localSinkErr := make(chan error, 1)
	go func() {
		defer wg.Done()
		localSinkErr <- basePlayPCM(sessionCtx, prLocal, rate)
		sessionCancel()
	}()
	go func() {
		defer wg.Done()
		defer pwLocal.Close()
		_, _ = schedulePCM(sessionCtx, pcmStream{
			id:            streamID,
			startNs:       startNs,
			rate:          format.Rate,
			channels:      format.Channels,
			frames:        0,
			outputDelayNs: m.outputDelayNs.Load(),
		}, localFrames, localClock, nil, func(data []byte) error {
			_, wErr := pwLocal.Write(data)
			return wErr
		})
	}()

	frameBytes := sender.FrameBytes()
	buf := make([]byte, frameBytes)
	var seq uint64
	var pumpErr error
	pacingTimer := time.NewTimer(time.Hour)
	pacingTimer.Stop()
	defer pacingTimer.Stop()

	for {
		if err := sessionCtx.Err(); err != nil {
			break
		}
		n, rErr := io.ReadFull(src, buf)
		if n > 0 {
			if n < frameBytes {
				// Pad final partial frame with zeroed PCM silence to keep fixed 5 ms framing.
				clear(buf[n:])
			}
			if seq == math.MaxUint64 {
				pumpErr = errPCMReplayOrWindow
				break
			}
			seq++
			// Pace reads slightly ahead of presentation time (by half the playout delay)
			// so long tracks stream smoothly without overflowing UDP socket or jitter buffers.
			if seq > defaultJitterCapacity/4 {
				sendAtNs := startNs + int64(seq-1)*int64(pcmFramePeriod) - int64(DefaultPlayoutDelayMs*time.Millisecond/2)
				if wait := time.Duration(sendAtNs - time.Now().UnixNano()); wait > 0 {
					pacingTimer.Reset(wait)
					select {
					case <-sessionCtx.Done():
						rErr = sessionCtx.Err()
					case <-pacingTimer.C:
					}
					if sessionCtx.Err() != nil {
						break
					}
				}
			}
			if err := sender.SendFrame(seq, buf); err != nil {
				m.lg.Printf("[multiroom-pcm] broadcast seq=%d err=%v", seq, err)
			} else {
				m.pcmFramesSent.Add(1)
				m.pcmBytesSent.Add(uint64(frameBytes))
			}
			atNs, ok := (pcmStream{startNs: startNs}).presentationTime(seq)
			if ok {
				select {
				case localFrames <- pcmFrame{
					streamID: streamID,
					sequence: seq,
					atNs:     atNs,
					samples:  append([]byte(nil), buf...),
				}:
				default:
				}
			}
		}
		if rErr != nil {
			if !errors.Is(rErr, io.EOF) && !errors.Is(rErr, io.ErrUnexpectedEOF) && sessionCtx.Err() == nil {
				pumpErr = rErr
			}
			break
		}
	}

	close(localFrames)
	wg.Wait()
	_ = m.BroadcastCommand("stop", "", 0)
	sinkErr := <-localSinkErr
	if pumpErr != nil {
		return pumpErr
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return sinkErr
}

// StartSlavePCMPlayback launches an authenticated UDP PCM receiver that feeds YASS
// AudioStreamAdapter playback on a slave device using the cluster clock and calibrated OutputDelay.
func (m *Manager) StartSlavePCMPlayback(ctx context.Context, listenAddr string, format PCMStreamFormat, stream adapters.AudioStreamAdapter) (*PCMReceiver, <-chan PCMReceiverStats, error) {
	m.mu.RLock()
	key := slices.Clone(m.authKey)
	if stream == nil {
		stream = m.streamAdapter
	}
	m.mu.RUnlock()
	if stream == nil {
		return nil, nil, errors.New("multiroom slave PCM playback requires AudioStreamAdapter")
	}

	pr, pw := io.Pipe()
	rxCtx, cancel := context.WithCancel(ctx)
	playDone := make(chan error, 1)
	go func() {
		defer pr.Close()
		mimeFmt := fmt.Sprintf("audio/x-pcm;rate=%d;channels=%d", format.Rate, format.Channels)
		err := stream.PlayReaderStream(rxCtx, pr, mimeFmt)
		cancel()
		playDone <- err
	}()

	rx, statsCh, err := m.StartSlavePCM(rxCtx, listenAddr, key, format, func(pcm []byte) error {
		_, wErr := pw.Write(pcm)
		return wErr
	})
	if err != nil {
		cancel()
		_ = pw.Close()
		<-playDone
		return nil, nil, err
	}

	wrappedStats := make(chan PCMReceiverStats, 1)
	go func() {
		stats := <-statsCh
		_ = pw.Close()
		<-playDone
		wrappedStats <- stats
	}()
	return rx, wrappedStats, nil
}
