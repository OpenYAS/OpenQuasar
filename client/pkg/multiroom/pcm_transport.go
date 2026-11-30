package multiroom

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

const (
	pcmWireMagic            = "OQPM"
	pcmWireVersion          = uint8(1)
	pcmWireEncryptedVersion = uint8(2)
	pcmWireHeaderBytes      = 52
	pcmWireMACBytes         = sha256.Size
	pcmWireNonceBytes       = 12
	pcmWireGCMTagBytes      = 16
	// MaxPCMDatagramBytes fits inside an unfragmented IPv6 minimum-MTU (1280 B) UDP
	// datagram (1280 - 40 IPv6 - 8 UDP = 1232 B) as well as 1500 B Ethernet IPv4 MTU.
	// v1 authenticates via HMAC-SHA256; opt-in v2 wraps PCM payloads in AES-256-GCM
	// with header AAD and a 96-bit unique sender salt + sequence nonce.
	MaxPCMDatagramBytes   = 1232
	MinPCMSharedKeyBytes  = 16
	maxPCMStreamFrames    = uint64(1 << 24)
	pcmTransportCloseWait = 2 * time.Second
)

var (
	errInvalidPCMAuth    = errors.New("multiroom PCM: invalid session or shared key")
	errInvalidPCMFrame   = errors.New("multiroom PCM: invalid frame or format")
	errPCMAuthMismatch   = errors.New("multiroom PCM: frame authentication failed")
	errPCMReplayOrWindow = errors.New("multiroom PCM: replayed or out-of-window sequence")
)

// PCMStreamFormat describes negotiated interleaved S16_LE PCM framing (5 ms per packet).
type PCMStreamFormat struct {
	Rate     int `json:"rate"`     // 16000 or 48000 Hz
	Channels int `json:"channels"` // 1 (mono) or 2 (stereo)
}

// FrameBytes returns the exact byte length of one 5 ms S16_LE frame.
func (f PCMStreamFormat) FrameBytes() (int, error) {
	if (f.Rate != 16000 && f.Rate != 48000) || (f.Channels != 1 && f.Channels != 2) {
		return 0, fmt.Errorf("%w: unsupported format rate=%d channels=%d", errInvalidPCMFrame, f.Rate, f.Channels)
	}
	return (f.Rate / 200) * f.Channels * 2, nil
}

// WireDatagramBytes returns the exact UDP payload length (header + PCM frame + HMAC-SHA256)
// and verifies it stays below MaxPCMDatagramBytes (1232 B) to avoid IP fragmentation.
func (f PCMStreamFormat) WireDatagramBytes() (int, error) {
	fb, err := f.FrameBytes()
	if err != nil {
		return 0, err
	}
	total := pcmWireHeaderBytes + fb + pcmWireMACBytes
	if total > MaxPCMDatagramBytes {
		return 0, fmt.Errorf("%w: wire datagram %d exceeds MTU limit %d", errInvalidPCMFrame, total, MaxPCMDatagramBytes)
	}
	return total, nil
}

// PCMAuthConfig binds an experimental multiroom PCM session to a secret PSK
// and optional UDP source peer allowlist.
type PCMAuthConfig struct {
	SessionID      string
	SharedKey      []byte
	AllowedPeers   []string
	EncryptPayload bool
}

func derivePCMScopedKey(label, sessionID string, sharedKey []byte) ([]byte, error) {
	if sessionID == "" || len(sharedKey) < MinPCMSharedKeyBytes {
		return nil, fmt.Errorf("%w: require non-empty session_id and >= %d byte shared key", errInvalidPCMAuth, MinPCMSharedKeyBytes)
	}
	mac := hmac.New(sha256.New, sharedKey)
	_, _ = mac.Write([]byte(label))
	_, _ = mac.Write([]byte(sessionID))
	return mac.Sum(nil), nil
}

func derivePCMKey(sessionID string, sharedKey []byte) ([]byte, error) {
	return derivePCMScopedKey("openquasar-multiroom-pcm-v1:", sessionID, sharedKey)
}

func derivePCMAEAD(sessionID string, sharedKey []byte) (cipher.AEAD, error) {
	encKey, err := derivePCMScopedKey("openquasar-multiroom-pcm-aead-v2:", sessionID, sharedKey)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(encKey)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

type pcmPacket struct {
	StreamID    uint64
	Sequence    uint64
	StartNs     int64
	TotalFrames uint64
	AtNs        int64
	Format      PCMStreamFormat
	Samples     []byte
}

func validateOutboundPCMPacket(pkt pcmPacket, frameBytes int) error {
	if pkt.StreamID == 0 || pkt.Sequence == 0 ||
		pkt.TotalFrames > maxPCMStreamFrames || (pkt.TotalFrames > 0 && pkt.Sequence > pkt.TotalFrames) ||
		pkt.StartNs < 0 ||
		(pkt.TotalFrames > 0 && pkt.StartNs > math.MaxInt64-int64(pkt.TotalFrames)*int64(pcmFramePeriod)) ||
		len(pkt.Samples) != frameBytes {
		return errInvalidPCMFrame
	}
	stream := pcmStream{startNs: pkt.StartNs}
	expectedAt, ok := stream.presentationTime(pkt.Sequence)
	if !ok || pkt.AtNs != expectedAt {
		return errInvalidPCMFrame
	}
	return nil
}

func writePCMHeader(dst []byte, pkt pcmPacket, version uint8, frameBytes int) {
	copy(dst[0:4], pcmWireMagic)
	dst[4] = version
	dst[5] = byte(pkt.Format.Channels)
	binary.BigEndian.PutUint32(dst[6:10], uint32(pkt.Format.Rate))
	binary.BigEndian.PutUint64(dst[10:18], pkt.StreamID)
	binary.BigEndian.PutUint64(dst[18:26], pkt.Sequence)
	binary.BigEndian.PutUint64(dst[26:34], uint64(pkt.StartNs))
	binary.BigEndian.PutUint64(dst[34:42], pkt.TotalFrames)
	binary.BigEndian.PutUint64(dst[42:50], uint64(pkt.AtNs))
	binary.BigEndian.PutUint16(dst[50:52], uint16(frameBytes))
}

func encodeSignedPCMDatagram(pkt pcmPacket, derivedKey []byte) ([]byte, error) {
	frameBytes, err := pkt.Format.FrameBytes()
	if err != nil {
		return nil, err
	}
	if err := validateOutboundPCMPacket(pkt, frameBytes); err != nil {
		return nil, err
	}
	totalLen := pcmWireHeaderBytes + frameBytes + pcmWireMACBytes
	if totalLen > MaxPCMDatagramBytes {
		return nil, fmt.Errorf("%w: datagram size %d exceeds limit", errInvalidPCMFrame, totalLen)
	}

	buf := make([]byte, totalLen)
	writePCMHeader(buf[:pcmWireHeaderBytes], pkt, pcmWireVersion, frameBytes)
	copy(buf[pcmWireHeaderBytes:pcmWireHeaderBytes+frameBytes], pkt.Samples)

	mac := hmac.New(sha256.New, derivedKey)
	_, _ = mac.Write(buf[:pcmWireHeaderBytes+frameBytes])
	copy(buf[pcmWireHeaderBytes+frameBytes:], mac.Sum(nil))
	return buf, nil
}

func encodeEncryptedPCMDatagram(pkt pcmPacket, aead cipher.AEAD, noncePrefix [4]byte) ([]byte, error) {
	frameBytes, err := pkt.Format.FrameBytes()
	if err != nil {
		return nil, err
	}
	if err := validateOutboundPCMPacket(pkt, frameBytes); err != nil {
		return nil, err
	}
	totalLen := pcmWireHeaderBytes + pcmWireNonceBytes + frameBytes + pcmWireGCMTagBytes
	if totalLen > MaxPCMDatagramBytes {
		return nil, fmt.Errorf("%w: encrypted datagram size %d exceeds limit", errInvalidPCMFrame, totalLen)
	}

	buf := make([]byte, pcmWireHeaderBytes+pcmWireNonceBytes, totalLen)
	writePCMHeader(buf[:pcmWireHeaderBytes], pkt, pcmWireEncryptedVersion, frameBytes)
	nonce := buf[pcmWireHeaderBytes : pcmWireHeaderBytes+pcmWireNonceBytes]
	copy(nonce[:4], noncePrefix[:])
	binary.BigEndian.PutUint64(nonce[4:12], pkt.Sequence)
	return aead.Seal(buf, nonce, pkt.Samples, buf[:pcmWireHeaderBytes]), nil
}

func decodePCMDatagramHeader(raw []byte, expectedVersion uint8, expectedFormat PCMStreamFormat) (int, error) {
	expectedBytes, err := expectedFormat.FrameBytes()
	if err != nil {
		return 0, err
	}
	if len(raw) < pcmWireHeaderBytes || len(raw) > MaxPCMDatagramBytes {
		return 0, errInvalidPCMFrame
	}
	if string(raw[0:4]) != pcmWireMagic {
		return 0, errInvalidPCMFrame
	}
	if raw[4] != expectedVersion {
		if raw[4] == pcmWireVersion || raw[4] == pcmWireEncryptedVersion {
			return 0, errPCMAuthMismatch
		}
		return 0, errInvalidPCMFrame
	}
	channels := int(raw[5])
	rate := int(binary.BigEndian.Uint32(raw[6:10]))
	payloadLen := int(binary.BigEndian.Uint16(raw[50:52]))
	if rate != expectedFormat.Rate || channels != expectedFormat.Channels || payloadLen != expectedBytes {
		return 0, fmt.Errorf("%w: unexpected format rate=%d ch=%d len=%d", errInvalidPCMFrame, rate, channels, payloadLen)
	}
	return payloadLen, nil
}

func parseVerifiedPCMPacket(raw, samples []byte, expectedFormat PCMStreamFormat) (pcmPacket, error) {
	pkt := pcmPacket{
		StreamID:    binary.BigEndian.Uint64(raw[10:18]),
		Sequence:    binary.BigEndian.Uint64(raw[18:26]),
		StartNs:     int64(binary.BigEndian.Uint64(raw[26:34])),
		TotalFrames: binary.BigEndian.Uint64(raw[34:42]),
		AtNs:        int64(binary.BigEndian.Uint64(raw[42:50])),
		Format:      expectedFormat,
		Samples:     samples,
	}
	stream := pcmStream{
		id:       pkt.StreamID,
		startNs:  pkt.StartNs,
		rate:     pkt.Format.Rate,
		channels: pkt.Format.Channels,
		frames:   pkt.TotalFrames,
	}
	expectedAt, validAt := stream.presentationTime(pkt.Sequence)
	if pkt.StreamID == 0 || pkt.Sequence == 0 ||
		pkt.TotalFrames > maxPCMStreamFrames || (pkt.TotalFrames > 0 && pkt.Sequence > pkt.TotalFrames) ||
		pkt.StartNs < 0 ||
		(pkt.TotalFrames > 0 && pkt.StartNs > math.MaxInt64-int64(pkt.TotalFrames)*int64(pcmFramePeriod)) ||
		!validAt || pkt.AtNs != expectedAt {
		return pcmPacket{}, errInvalidPCMFrame
	}
	return pkt, nil
}

func decodeSignedPCMDatagram(raw []byte, expectedFormat PCMStreamFormat, derivedKey []byte) (pcmPacket, error) {
	payloadLen, err := decodePCMDatagramHeader(raw, pcmWireVersion, expectedFormat)
	if err != nil {
		return pcmPacket{}, err
	}
	if len(raw) != pcmWireHeaderBytes+payloadLen+pcmWireMACBytes {
		return pcmPacket{}, errInvalidPCMFrame
	}

	mac := hmac.New(sha256.New, derivedKey)
	_, _ = mac.Write(raw[:pcmWireHeaderBytes+payloadLen])
	expectedMAC := mac.Sum(nil)
	if !hmac.Equal(raw[pcmWireHeaderBytes+payloadLen:], expectedMAC) {
		return pcmPacket{}, errPCMAuthMismatch
	}
	samples := append([]byte(nil), raw[pcmWireHeaderBytes:pcmWireHeaderBytes+payloadLen]...)
	return parseVerifiedPCMPacket(raw, samples, expectedFormat)
}

func decodeEncryptedPCMDatagram(raw []byte, expectedFormat PCMStreamFormat, aead cipher.AEAD) (pcmPacket, error) {
	payloadLen, err := decodePCMDatagramHeader(raw, pcmWireEncryptedVersion, expectedFormat)
	if err != nil {
		return pcmPacket{}, err
	}
	if len(raw) != pcmWireHeaderBytes+pcmWireNonceBytes+payloadLen+aead.Overhead() {
		return pcmPacket{}, errInvalidPCMFrame
	}
	nonce := raw[pcmWireHeaderBytes : pcmWireHeaderBytes+pcmWireNonceBytes]
	ciphertext := raw[pcmWireHeaderBytes+pcmWireNonceBytes:]
	plain, err := aead.Open(nil, nonce, ciphertext, raw[:pcmWireHeaderBytes])
	if err != nil {
		return pcmPacket{}, errPCMAuthMismatch
	}
	pkt, err := parseVerifiedPCMPacket(raw, plain, expectedFormat)
	if err != nil {
		return pcmPacket{}, err
	}
	if binary.BigEndian.Uint64(nonce[4:12]) != pkt.Sequence {
		return pcmPacket{}, errPCMAuthMismatch
	}
	return pkt, nil
}

// PCMSenderConfig configures an authenticated UDP master PCM broadcaster.
type PCMSenderConfig struct {
	ListenAddr  string
	Auth        PCMAuthConfig
	Format      PCMStreamFormat
	StreamID    uint64
	StartNs     int64
	TotalFrames uint64
	Peers       []string
}

// PCMSender transmits signed 20 ms OQPM datagrams to resolved UDP peers.
type PCMSender struct {
	conn        *net.UDPConn
	key         []byte
	aead        cipher.AEAD
	noncePrefix [4]byte
	format      PCMStreamFormat
	frameBytes  int
	stream      pcmStream
	peers       []*net.UDPAddr
	mu          sync.Mutex
	closed      bool
	highestSent uint64
}

// NewPCMSender binds a local UDP socket and prepares authenticated (and optionally
// AES-256-GCM encrypted) PCM frame transmission.
func NewPCMSender(cfg PCMSenderConfig) (*PCMSender, error) {
	key, err := derivePCMKey(cfg.Auth.SessionID, cfg.Auth.SharedKey)
	if err != nil {
		return nil, err
	}
	var aead cipher.AEAD
	var noncePrefix [4]byte
	if cfg.Auth.EncryptPayload {
		aead, err = derivePCMAEAD(cfg.Auth.SessionID, cfg.Auth.SharedKey)
		if err != nil {
			return nil, err
		}
		if _, err := rand.Read(noncePrefix[:]); err != nil {
			return nil, fmt.Errorf("multiroom PCM nonce salt: %w", err)
		}
	}
	frameBytes, err := cfg.Format.FrameBytes()
	if err != nil {
		return nil, err
	}
	if cfg.StreamID == 0 || cfg.TotalFrames > maxPCMStreamFrames ||
		cfg.StartNs < 0 ||
		(cfg.TotalFrames > 0 && cfg.StartNs > math.MaxInt64-int64(cfg.TotalFrames)*int64(pcmFramePeriod)) {
		return nil, errInvalidPCMFrame
	}
	resolved, err := resolveUDPPeers(cfg.Peers)
	if err != nil {
		return nil, err
	}
	listenAddr := cfg.ListenAddr
	if listenAddr == "" {
		listenAddr = "127.0.0.1:0"
	}
	lAddr, err := net.ResolveUDPAddr("udp4", listenAddr)
	if err != nil {
		return nil, err
	}
	conn, err := net.ListenUDP("udp4", lAddr)
	if err != nil {
		return nil, fmt.Errorf("multiroom PCM sender listen: %w", err)
	}
	return &PCMSender{
		conn:        conn,
		key:         key,
		aead:        aead,
		noncePrefix: noncePrefix,
		format:      cfg.Format,
		frameBytes:  frameBytes,
		stream: pcmStream{
			id:       cfg.StreamID,
			startNs:  cfg.StartNs,
			rate:     cfg.Format.Rate,
			channels: cfg.Format.Channels,
			frames:   cfg.TotalFrames,
		},
		peers: resolved,
	}, nil
}

func resolveUDPPeers(peers []string) ([]*net.UDPAddr, error) {
	resolved := make([]*net.UDPAddr, 0, len(peers))
	for _, p := range peers {
		rAddr, err := net.ResolveUDPAddr("udp4", p)
		if err != nil || rAddr.Port == 0 {
			return nil, fmt.Errorf("multiroom PCM invalid peer %q: %w", p, err)
		}
		resolved = append(resolved, rAddr)
	}
	return resolved, nil
}

// SetPeers replaces the target UDP peer list for subsequent SendFrame calls.
func (s *PCMSender) SetPeers(peers []string) error {
	resolved, err := resolveUDPPeers(peers)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.peers = resolved
	s.mu.Unlock()
	return nil
}

func (s *PCMSender) Addr() string {
	return s.conn.LocalAddr().String()
}

// SendFrame signs and broadcasts one 5 ms S16_LE PCM frame for sequence seq.
func (s *PCMSender) SendFrame(seq uint64, samples []byte) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("multiroom PCM sender closed")
	}
	if seq == 0 || s.highestSent == math.MaxUint64 || seq <= s.highestSent {
		s.mu.Unlock()
		return fmt.Errorf("%w: non-monotonic or wrapped sequence %d (highest=%d)", errPCMReplayOrWindow, seq, s.highestSent)
	}
	peers := slices.Clone(s.peers)
	if len(peers) == 0 {
		s.mu.Unlock()
		return errors.New("multiroom PCM sender requires at least one peer")
	}
	atNs, ok := s.stream.presentationTime(seq)
	if !ok {
		s.mu.Unlock()
		return errInvalidPCMFrame
	}
	pkt := pcmPacket{
		StreamID:    s.stream.id,
		Sequence:    seq,
		StartNs:     s.stream.startNs,
		TotalFrames: s.stream.frames,
		AtNs:        atNs,
		Format:      s.format,
		Samples:     samples,
	}
	var datagram []byte
	var err error
	if s.aead != nil {
		datagram, err = encodeEncryptedPCMDatagram(pkt, s.aead, s.noncePrefix)
	} else {
		datagram, err = encodeSignedPCMDatagram(pkt, s.key)
	}
	if err != nil {
		s.mu.Unlock()
		return err
	}
	s.highestSent = seq
	conn := s.conn
	s.mu.Unlock()

	var errs []error
	for _, peer := range peers {
		if _, err := conn.WriteToUDP(datagram, peer); err != nil {
			errs = append(errs, fmt.Errorf("send frame %d to %s: %w", seq, peer.String(), err))
		}
	}
	return errors.Join(errs...)
}

// StreamID returns the immutable OQPM stream identifier of this sender.
func (s *PCMSender) StreamID() uint64 { return s.stream.id }

// StartNs returns the master-clock start timestamp for sequence 1.
func (s *PCMSender) StartNs() int64 { return s.stream.startNs }

// FrameBytes returns the fixed 5 ms byte length per PCM frame.
func (s *PCMSender) FrameBytes() int { return s.frameBytes }

func (s *PCMSender) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	return s.conn.Close()
}

// PCMReceiverConfig configures an authenticated UDP slave PCM playout receiver.
type PCMReceiverConfig struct {
	ListenAddr       string
	Auth             PCMAuthConfig
	ExpectedFormat   PCMStreamFormat
	ExpectedStreamID uint64
	OutputDelay      time.Duration
	Clock            *ClockSyncEstimator
	Now              func() int64
	Output           func([]byte) error
}

// PCMReceiverStats summarizes authenticated UDP PCM transport counters and playout stats.
type PCMReceiverStats struct {
	ActiveStreamID  uint64 `json:"active_stream_id"`
	PacketsReceived uint64 `json:"packets_received"`
	PacketsAccepted uint64 `json:"packets_accepted"`
	RejectedAuth    uint64 `json:"rejected_auth"`
	RejectedPeer    uint64 `json:"rejected_peer"`
	RejectedFormat  uint64 `json:"rejected_format"`
	RejectedReplay  uint64 `json:"rejected_replay"`
	DroppedOverflow uint64 `json:"dropped_overflow"`
	PlayedFrames    uint64 `json:"played_frames"`
	LostFrames      uint64 `json:"lost_frames"`
}

// PCMReceiver receives signed OQPM datagrams over UDP, verifies peer/MAC/format/sequence
// invariants, and drives schedulePCM with local clock offset synchronization.
type PCMReceiver struct {
	conn           *net.UDPConn
	key            []byte
	aead           cipher.AEAD
	encryptPayload bool
	cfg            PCMReceiverConfig
	peers          []string
	closeMu        sync.Mutex
	closed         bool
	counters       pcmReceiverCounters
}

type pcmReceiverCounters struct {
	streamID        atomic.Uint64
	packetsReceived atomic.Uint64
	packetsAccepted atomic.Uint64
	rejectedAuth    atomic.Uint64
	rejectedPeer    atomic.Uint64
	rejectedFormat  atomic.Uint64
	rejectedReplay  atomic.Uint64
	droppedOverflow atomic.Uint64
	playedFrames    atomic.Uint64
	lostFrames      atomic.Uint64
}

// NewPCMReceiver binds a UDP socket ready to receive signed multiroom PCM frames.
func NewPCMReceiver(cfg PCMReceiverConfig) (*PCMReceiver, error) {
	key, err := derivePCMKey(cfg.Auth.SessionID, cfg.Auth.SharedKey)
	if err != nil {
		return nil, err
	}
	var aead cipher.AEAD
	if cfg.Auth.EncryptPayload {
		aead, err = derivePCMAEAD(cfg.Auth.SessionID, cfg.Auth.SharedKey)
		if err != nil {
			return nil, err
		}
	}
	if _, err := cfg.ExpectedFormat.FrameBytes(); err != nil {
		return nil, err
	}
	if cfg.Clock == nil || cfg.Output == nil {
		return nil, errors.New("multiroom PCM receiver requires ClockSyncEstimator and Output callback")
	}
	if cfg.OutputDelay < minOutputDelay || cfg.OutputDelay > maxOutputDelay {
		return nil, fmt.Errorf("%w: output delay %v out of bounds [%v..%v]", errInvalidPCMFrame, cfg.OutputDelay, minOutputDelay, maxOutputDelay)
	}
	listenAddr := cfg.ListenAddr
	if listenAddr == "" {
		listenAddr = "127.0.0.1:0"
	}
	lAddr, err := net.ResolveUDPAddr("udp4", listenAddr)
	if err != nil {
		return nil, err
	}
	conn, err := net.ListenUDP("udp4", lAddr)
	if err != nil {
		return nil, fmt.Errorf("multiroom PCM receiver listen: %w", err)
	}
	return &PCMReceiver{
		conn:           conn,
		key:            key,
		aead:           aead,
		encryptPayload: cfg.Auth.EncryptPayload,
		cfg:            cfg,
		peers:          slices.Clone(cfg.Auth.AllowedPeers),
	}, nil
}

func (r *PCMReceiver) Addr() string {
	return r.conn.LocalAddr().String()
}

func (r *PCMReceiver) Stats() PCMReceiverStats {
	return PCMReceiverStats{
		ActiveStreamID:  r.counters.streamID.Load(),
		PacketsReceived: r.counters.packetsReceived.Load(),
		PacketsAccepted: r.counters.packetsAccepted.Load(),
		RejectedAuth:    r.counters.rejectedAuth.Load(),
		RejectedPeer:    r.counters.rejectedPeer.Load(),
		RejectedFormat:  r.counters.rejectedFormat.Load(),
		RejectedReplay:  r.counters.rejectedReplay.Load(),
		DroppedOverflow: r.counters.droppedOverflow.Load(),
		PlayedFrames:    r.counters.playedFrames.Load(),
		LostFrames:      r.counters.lostFrames.Load(),
	}
}

func (r *PCMReceiver) Close() error {
	r.closeMu.Lock()
	defer r.closeMu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	return r.conn.Close()
}

func (r *PCMReceiver) peerAllowed(from string) bool {
	if len(r.peers) == 0 {
		return true
	}
	if slices.Contains(r.peers, from) {
		return true
	}
	host, _, err := net.SplitHostPort(from)
	if err != nil {
		return false
	}
	return slices.Contains(r.peers, host)
}

type replayFilter struct {
	highest uint64
	window  uint64
}

func (f *replayFilter) accept(seq uint64) bool {
	if seq == 0 {
		return false
	}
	if f.highest == 0 {
		f.highest = seq
		f.window = 1
		return true
	}
	if seq > f.highest {
		shift := seq - f.highest
		if shift >= 64 {
			f.window = 1
		} else {
			f.window = (f.window << shift) | 1
		}
		f.highest = seq
		return true
	}
	diff := f.highest - seq
	if diff >= 64 || (f.window&(uint64(1)<<diff)) != 0 {
		return false
	}
	f.window |= uint64(1) << diff
	return true
}

// Run receives authenticated UDP OQPM frames until stream completion, discontinuity,
// or ctx cancellation.
func (r *PCMReceiver) Run(ctx context.Context) (PCMReceiverStats, error) {
	if !r.cfg.Clock.Stats().Converged {
		_ = r.Close()
		return r.Stats(), errors.New("multiroom PCM receiver requires converged clock sync")
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		<-runCtx.Done()
		_ = r.Close()
	}()

	type playoutOutcome struct {
		stats pcmPlayoutStats
		err   error
	}
	playoutDone := make(chan playoutOutcome, 1)
	incoming := make(chan pcmFrame, defaultJitterCapacity)
	var streamStarted bool
	var activeStream pcmStream
	var replay replayFilter

	buf := make([]byte, MaxPCMDatagramBytes+1)
	for {
		n, remote, err := r.conn.ReadFromUDP(buf)
		if err != nil {
			if runCtx.Err() != nil {
				break
			}
			r.closeMu.Lock()
			closed := r.closed
			r.closeMu.Unlock()
			if closed || errors.Is(err, io.EOF) {
				break
			}
			cancel()
			if streamStarted {
				close(incoming)
				out := <-playoutDone
				r.counters.playedFrames.Store(out.stats.frames)
				r.counters.lostFrames.Store(out.stats.lost)
			}
			return r.Stats(), err
		}

		r.counters.packetsReceived.Add(1)
		if !r.peerAllowed(remote.String()) {
			r.counters.rejectedPeer.Add(1)
			continue
		}

		var pkt pcmPacket
		if r.encryptPayload {
			pkt, err = decodeEncryptedPCMDatagram(buf[:n], r.cfg.ExpectedFormat, r.aead)
		} else {
			pkt, err = decodeSignedPCMDatagram(buf[:n], r.cfg.ExpectedFormat, r.key)
		}
		if err != nil {
			if errors.Is(err, errPCMAuthMismatch) {
				r.counters.rejectedAuth.Add(1)
			} else {
				r.counters.rejectedFormat.Add(1)
			}
			continue
		}

		if r.cfg.ExpectedStreamID != 0 && pkt.StreamID != r.cfg.ExpectedStreamID {
			r.counters.rejectedFormat.Add(1)
			continue
		}
		if !streamStarted {
			activeStream = pcmStream{
				id:            pkt.StreamID,
				startNs:       pkt.StartNs,
				rate:          pkt.Format.Rate,
				channels:      pkt.Format.Channels,
				frames:        pkt.TotalFrames,
				outputDelayNs: int64(r.cfg.OutputDelay),
			}
			streamStarted = true
			r.counters.streamID.Store(activeStream.id)
			go func() {
				stats, err := schedulePCM(runCtx, activeStream, incoming, r.cfg.Clock, r.cfg.Now, r.cfg.Output)
				playoutDone <- playoutOutcome{stats: stats, err: err}
				cancel()
			}()
		} else if pkt.StreamID != activeStream.id || pkt.StartNs != activeStream.startNs || pkt.TotalFrames != activeStream.frames {
			r.counters.rejectedFormat.Add(1)
			continue
		}

		if !replay.accept(pkt.Sequence) {
			r.counters.rejectedReplay.Add(1)
			continue
		}

		r.counters.packetsAccepted.Add(1)
		frame := pcmFrame{
			streamID: pkt.StreamID,
			sequence: pkt.Sequence,
			atNs:     pkt.AtNs,
			samples:  pkt.Samples,
		}
		select {
		case incoming <- frame:
		case <-runCtx.Done():
		default:
			r.counters.droppedOverflow.Add(1)
		}
	}

	if streamStarted {
		close(incoming)
		select {
		case out := <-playoutDone:
			r.counters.playedFrames.Store(out.stats.frames)
			r.counters.lostFrames.Store(out.stats.lost)
			return r.Stats(), out.err
		case <-time.After(pcmTransportCloseWait):
			return r.Stats(), context.DeadlineExceeded
		}
	}
	return r.Stats(), runCtx.Err()
}

// ClockSync returns the manager's NTP-style clock offset estimator.
func (m *Manager) ClockSync() *ClockSyncEstimator {
	return m.clockSync
}

// StartSlavePCM launches an authenticated UDP PCM receiver bound to this manager's
// session ID, converged ClockSyncEstimator, calibrated OutputDelay, and configured peer list.
func (m *Manager) StartSlavePCM(ctx context.Context, listenAddr string, sharedKey []byte, format PCMStreamFormat, output func([]byte) error) (*PCMReceiver, <-chan PCMReceiverStats, error) {
	m.mu.RLock()
	role := m.role
	sessionID := m.sessionID
	peers := slices.Clone(m.peers)
	m.mu.RUnlock()
	if role != RoleSlave || sessionID == "" {
		return nil, nil, errors.New("multiroom manager must be in slave role with active session")
	}
	rxCtx, cancel := context.WithCancel(ctx)
	rx, err := NewPCMReceiver(PCMReceiverConfig{
		ListenAddr: listenAddr,
		Auth: PCMAuthConfig{
			SessionID:      sessionID,
			SharedKey:      sharedKey,
			AllowedPeers:   peers,
			EncryptPayload: m.payloadEncrypted.Load(),
		},
		ExpectedFormat: format,
		OutputDelay:    m.OutputDelay(),
		Clock:          m.clockSync,
		Output:         output,
	})
	if err != nil {
		cancel()
		return nil, nil, err
	}
	m.registerSlaveCancel(cancel)
	done := make(chan PCMReceiverStats, 1)
	go func() {
		stats, _ := rx.Run(rxCtx)
		cancel()
		m.unregisterSlaveCancel(cancel)
		m.recordLastRxStats(stats)
		done <- stats
	}()
	return rx, done, nil
}
