// Package multiroom реализует чистовую подсистему мультирума и стереопары (multiroomd, порт 11124)
// для синхронного воспроизведения звука между несколькими Яндекс Станциями.
package multiroom

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"openquasar/client/adapters"
	"openquasar/client/pkg/media"
)

type Role string

const (
	RoleStandalone Role = "standalone"
	RoleMaster     Role = "master"
	RoleSlave      Role = "slave"
)

// Message описывает пакет синхронизации между колонками мультирум-кластера.
// AuthHMAC подписывает ClockSync и управляющие сообщения через HMAC-SHA256.
type Message struct {
	SessionID   string `json:"session_id"`
	SeqNum      uint64 `json:"seqnum"`
	TimestampNs int64  `json:"timestamp_ns"`
	T1Ns        int64  `json:"t1_ns,omitempty"`
	T2Ns        int64  `json:"t2_ns,omitempty"`
	T3Ns        int64  `json:"t3_ns,omitempty"`
	Command     string `json:"command"` // "play", "pause", "stop", "heartbeat", "sync_ping", "sync_pong"
	URL         string `json:"url,omitempty"`
	PositionMs  int64  `json:"position_ms,omitempty"`
	LatencyNs   int64  `json:"latency_ns,omitempty"`
	AuthHMAC    string `json:"hmac,omitempty"`
}

type DiagnosticsSnapshot struct {
	Role                  Role              `json:"role"`
	SessionID             string            `json:"session_id,omitempty"`
	ControlPort           int               `json:"control_port,omitempty"`
	PeerCount             int               `json:"peer_count"`
	PCMPeerCount          int               `json:"pcm_peer_count"`
	AuthConfigured        bool              `json:"auth_configured"`
	ExperimentalPCM       bool              `json:"experimental_pcm"`
	PCMBridgeAttached     bool              `json:"pcm_bridge_attached"`
	ActiveStreamID        uint64            `json:"active_stream_id,omitempty"`
	PCMFramesSent         uint64            `json:"pcm_frames_sent,omitempty"`
	PCMBytesSent          uint64            `json:"pcm_bytes_sent,omitempty"`
	ClockSyncAuthRejected uint64            `json:"clock_sync_auth_rejected,omitempty"`
	ControlAuthRejected   uint64            `json:"control_auth_rejected,omitempty"`
	OutputDelayMs         float64           `json:"output_delay_ms"`
	PayloadEncrypted      bool              `json:"payload_encrypted"`
	ClockSync             ClockSyncStats    `json:"clock_sync"`
	JitterBuffer          JitterBufferStats `json:"jitter_buffer"`
	LastReceiverStats     *PCMReceiverStats `json:"last_receiver_stats,omitempty"`
	Experimental          bool              `json:"experimental"`
	PhysicalHWVerified    bool              `json:"physical_hw_verified"`
}

// Manager управляет ролью колонки в мультируме, сетевым сокетом 11124 и синхронизацией плеера.
type Manager struct {
	port       int
	role       Role
	sessionID  string
	media      *media.MediaPlayer
	lg         *log.Logger
	mu         sync.RWMutex
	conn       *net.UDPConn
	peers      []string
	pcmPeers   []string
	authKey    []byte
	seqCounter uint64
	closed     bool
	lastSeq    uint64
	sender     string
	clockSync  *ClockSyncEstimator
	jitterBuf  *JitterBuffer

	streamAdapter         adapters.AudioStreamAdapter
	pcmBridgeAttached     bool
	experimentalPCM       atomic.Bool
	payloadEncrypted      atomic.Bool
	outputDelayNs         atomic.Int64
	streamSeq             atomic.Uint64
	activeStreamID        atomic.Uint64
	pcmFramesSent         atomic.Uint64
	pcmBytesSent          atomic.Uint64
	clockSyncAuthRejected atomic.Uint64
	controlAuthRejected   atomic.Uint64
	masterCancels         []context.CancelFunc
	slaveCancels          []context.CancelFunc
	lastRxStats           *PCMReceiverStats
}

func NewManager(port int, media *media.MediaPlayer, lg *log.Logger) *Manager {
	if lg == nil {
		lg = log.Default()
	}
	return &Manager{
		port:      port,
		role:      RoleStandalone,
		media:     media,
		lg:        lg,
		peers:     make([]string, 0),
		clockSync: NewClockSyncEstimator(),
		jitterBuf: NewJitterBuffer(defaultJitterCapacity, DefaultPlayoutDelayMs),
	}
}

func deriveControlKey(sessionID string, sharedKey []byte) ([]byte, error) {
	if sessionID == "" || len(sharedKey) < MinPCMSharedKeyBytes {
		return nil, errInvalidPCMAuth
	}
	mac := hmac.New(sha256.New, sharedKey)
	_, _ = mac.Write([]byte("openquasar-multiroom-ctrl-v1:"))
	_, _ = mac.Write([]byte(sessionID))
	return mac.Sum(nil), nil
}

func signControlMessage(msg Message, derivedKey []byte) string {
	mac := hmac.New(sha256.New, derivedKey)
	_, _ = fmt.Fprintf(mac, "%s|%d|%d|%d|%d|%d|%s|%s|%d|%d",
		msg.SessionID, msg.SeqNum, msg.TimestampNs, msg.T1Ns, msg.T2Ns, msg.T3Ns,
		msg.Command, msg.URL, msg.PositionMs, msg.LatencyNs)
	return hex.EncodeToString(mac.Sum(nil))
}

func verifyControlMessage(msg Message, derivedKey []byte) bool {
	if msg.AuthHMAC == "" {
		return false
	}
	provided, err := hex.DecodeString(msg.AuthHMAC)
	if err != nil {
		return false
	}
	expectedHex := signControlMessage(msg, derivedKey)
	expected, _ := hex.DecodeString(expectedHex)
	return hmac.Equal(provided, expected)
}

// SetAuthKey configures the PSK (>= 16 bytes) used to authenticate ClockSync and
// cluster control messages over UDP.
func (m *Manager) SetAuthKey(sharedKey []byte) error {
	if len(sharedKey) < MinPCMSharedKeyBytes {
		return fmt.Errorf("%w: require >= %d byte shared key", errInvalidPCMAuth, MinPCMSharedKeyBytes)
	}
	m.mu.Lock()
	m.authKey = append([]byte(nil), sharedKey...)
	m.mu.Unlock()
	return nil
}

// SetOutputDelay stores an explicit calibrated local hardware playout delay compensation
// without fabricating per-model hardware defaults (0 ns by default).
func (m *Manager) SetOutputDelay(d time.Duration) error {
	if d < minOutputDelay || d > maxOutputDelay {
		return fmt.Errorf("%w: output delay %v out of bounds [%v..%v]", errInvalidPCMFrame, d, minOutputDelay, maxOutputDelay)
	}
	m.outputDelayNs.Store(int64(d))
	return nil
}

// OutputDelay returns the currently configured local hardware delay compensation.
func (m *Manager) OutputDelay() time.Duration {
	return time.Duration(m.outputDelayNs.Load())
}

// Start запускает прослушивание UDP-порта 11124 для приема мультирум-широковещательных пакетов.
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conn != nil || m.closed {
		return fmt.Errorf("multiroom already started or closed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	addr := &net.UDPAddr{Port: m.port, IP: net.ParseIP("0.0.0.0")}
	conn, err := net.ListenUDP("udp4", addr)
	if err != nil {
		return fmt.Errorf("multiroom listen udp :%d: %w", m.port, err)
	}

	m.conn = conn

	m.lg.Printf("[multiroomd] listening on UDP :%d for cluster broadcasts", m.port)

	go func() {
		<-ctx.Done()
		m.Close()
	}()

	go m.readLoop(conn)
	return nil
}

func (m *Manager) readLoop(conn *net.UDPConn) {
	buf := make([]byte, 4096)
	for {
		n, remoteAddr, err := conn.ReadFrom(buf)
		if err != nil {
			m.mu.RLock()
			closed := m.closed
			m.mu.RUnlock()
			if closed {
				return
			}
			m.lg.Printf("[multiroomd] read error: %v", err)
			return
		}

		var msg Message
		if err := json.Unmarshal(buf[:n], &msg); err != nil {
			continue
		}

		m.handleMessage(msg, remoteAddr.String())
	}
}

func (m *Manager) handleMessage(msg Message, from string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	ctrlKey, hasKey := func() ([]byte, bool) {
		if len(m.authKey) < MinPCMSharedKeyBytes || m.sessionID == "" {
			return nil, false
		}
		k, err := deriveControlKey(m.sessionID, m.authKey)
		return k, err == nil
	}()

	// ClockSync (sync_ping / sync_pong) MUST always be HMAC-authenticated to prevent clock poisoning.
	if m.role == RoleMaster && msg.Command == "sync_ping" && msg.SessionID == m.sessionID && msg.SessionID != "" {
		allowed := slices.Contains(m.peers, from)
		if !hasKey || !verifyControlMessage(msg, ctrlKey) {
			m.clockSyncAuthRejected.Add(1)
			return
		}
		if allowed && m.conn != nil {
			t2 := time.Now().UnixNano()
			pong := Message{
				SessionID:   m.sessionID,
				SeqNum:      msg.SeqNum,
				TimestampNs: t2,
				T1Ns:        msg.T1Ns,
				T2Ns:        t2,
				T3Ns:        time.Now().UnixNano(),
				Command:     "sync_pong",
			}
			pong.AuthHMAC = signControlMessage(pong, ctrlKey)
			if data, err := json.Marshal(pong); err == nil {
				if rAddr, err := net.ResolveUDPAddr("udp", from); err == nil {
					_, _ = m.conn.WriteTo(data, rAddr)
				}
			}
		}
		return
	}

	// Если мы работаем как Slave и получаем команды от Master
	if m.role == RoleSlave {
		if msg.SessionID == "" || msg.SessionID != m.sessionID || msg.SeqNum == 0 {
			return
		}
		if msg.Command == "sync_pong" {
			if !hasKey || !verifyControlMessage(msg, ctrlKey) {
				m.clockSyncAuthRejected.Add(1)
				return
			}
		} else if hasKey && !verifyControlMessage(msg, ctrlKey) {
			m.controlAuthRejected.Add(1)
			return
		}
		if msg.Command != "sync_pong" && msg.SeqNum <= m.lastSeq {
			return
		}
		if !slices.Contains(m.peers, from) || (m.sender != "" && m.sender != from) {
			return
		}
		if msg.Command == "sync_pong" {
			t4 := time.Now().UnixNano()
			if m.clockSync != nil {
				m.clockSync.RecordSample(msg.T1Ns, msg.T2Ns, msg.T3Ns, t4)
			}
			return
		}
		m.sender = from
		m.lastSeq = msg.SeqNum
		if m.jitterBuf != nil {
			m.jitterBuf.Push(BufferedPacket{
				Seq:        msg.SeqNum,
				PlayAtNs:   msg.TimestampNs,
				PositionMs: msg.PositionMs,
			})
			_ = m.jitterBuf.PopReady(m.clockSync.MasterNowNs(time.Now().UnixNano()))
		}
		switch msg.Command {
		case "play":
			if msg.URL != "" && m.media != nil {
				m.lg.Printf("[multiroomd] slave received play from %s: %s", from, msg.URL)
				_ = m.media.PlayURL(context.Background(), msg.URL, media.TrackMetadata{
					URL:  msg.URL,
					Type: "multiroom_slave",
				})
			}
		case "pause":
			cancels := slices.Clone(m.slaveCancels)
			m.mu.Unlock()
			for _, c := range cancels {
				c()
			}
			if m.media != nil {
				m.lg.Printf("[multiroomd] slave received pause from %s", from)
				_ = m.media.Pause()
			}
			m.mu.Lock()
		case "stop":
			cancels := slices.Clone(m.slaveCancels)
			m.mu.Unlock()
			for _, c := range cancels {
				c()
			}
			if m.media != nil {
				m.lg.Printf("[multiroomd] slave received stop from %s", from)
				_ = m.media.Stop()
			}
			m.mu.Lock()
		}
	}
}

// BroadcastCommand отправляет команду всем пирам кластера (когда мы работаем в режиме Master).
func (m *Manager) BroadcastCommand(cmd string, url string, posMs int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.role != RoleMaster || m.sessionID == "" {
		return fmt.Errorf("multiroom is not a configured master")
	}
	if m.conn == nil || len(m.peers) == 0 {
		return fmt.Errorf("multiroom transport/peers unavailable")
	}
	if m.seqCounter == math.MaxUint64 {
		return fmt.Errorf("%w: control sequence exhausted, rotate session", errPCMReplayOrWindow)
	}

	m.seqCounter++
	msg := Message{
		SessionID:   m.sessionID,
		SeqNum:      m.seqCounter,
		TimestampNs: time.Now().UnixNano(),
		Command:     cmd,
		URL:         url,
		PositionMs:  posMs,
	}
	if len(m.authKey) >= MinPCMSharedKeyBytes {
		if ctrlKey, err := deriveControlKey(m.sessionID, m.authKey); err == nil {
			msg.AuthHMAC = signControlMessage(msg, ctrlKey)
		}
	}

	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}

	var failures []error
	for _, peer := range m.peers {
		rAddr, err := net.ResolveUDPAddr("udp", peer)
		if err == nil {
			_, err = m.conn.WriteTo(data, rAddr)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("send to %s: %w", peer, err))
		}
	}
	return errors.Join(failures...)
}

// SetPeers обновляет список известных пиров кластера (из devices.json).
func (m *Manager) SetPeers(peers []string) {
	m.mu.Lock()
	m.peers = append([]string{}, peers...)
	empty := len(m.peers) == 0 && len(m.pcmPeers) == 0
	var cancels []context.CancelFunc
	if empty {
		cancels = append(cancels, m.masterCancels...)
		cancels = append(cancels, m.slaveCancels...)
	}
	m.mu.Unlock()
	for _, c := range cancels {
		c()
	}
}

// SetRole переключает режим работы (Standalone, Master, Slave).
func (m *Manager) SetRole(role Role, sessionID string) {
	m.mu.Lock()
	m.seqCounter = 0
	m.lastSeq = 0
	m.sender = ""
	m.role = role
	m.sessionID = sessionID
	cancels := make([]context.CancelFunc, 0, len(m.masterCancels)+len(m.slaveCancels))
	cancels = append(cancels, m.masterCancels...)
	cancels = append(cancels, m.slaveCancels...)
	if m.clockSync != nil {
		m.clockSync.Reset()
	}
	if m.jitterBuf != nil {
		m.jitterBuf.Reset()
	}
	m.mu.Unlock()
	for _, c := range cancels {
		c()
	}
	m.lg.Printf("[multiroomd] role set to %s (session: %s)", role, sessionID)
}

// SendSyncPing transmits an authenticated NTP-style sync_ping from Slave to known peers.
func (m *Manager) SendSyncPing() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.role != RoleSlave || m.sessionID == "" || m.conn == nil || len(m.peers) == 0 {
		return errors.New("multiroom slave sync ping unavailable")
	}
	ctrlKey, err := deriveControlKey(m.sessionID, m.authKey)
	if err != nil {
		return fmt.Errorf("multiroom sync requires shared auth key: %w", err)
	}
	if m.seqCounter == math.MaxUint64 {
		return fmt.Errorf("%w: control sequence exhausted, rotate session", errPCMReplayOrWindow)
	}
	m.seqCounter++
	now := time.Now().UnixNano()
	msg := Message{
		SessionID:   m.sessionID,
		SeqNum:      m.seqCounter,
		TimestampNs: now,
		T1Ns:        now,
		Command:     "sync_ping",
	}
	msg.AuthHMAC = signControlMessage(msg, ctrlKey)
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	var errs []error
	for _, peer := range m.peers {
		rAddr, err := net.ResolveUDPAddr("udp", peer)
		if err == nil {
			_, err = m.conn.WriteTo(data, rAddr)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// SetPayloadEncryptionEnabled toggles opt-in AES-256-GCM payload encryption
// for subsequent multiroom PCM sender/receiver sessions.
func (m *Manager) SetPayloadEncryptionEnabled(enabled bool) {
	m.payloadEncrypted.Store(enabled)
}

// PayloadEncrypted reports whether opt-in AES-256-GCM PCM encryption is enabled.
func (m *Manager) PayloadEncrypted() bool {
	return m.payloadEncrypted.Load()
}

func (m *Manager) Diagnostics() DiagnosticsSnapshot {
	m.mu.RLock()
	role := m.role
	sess := m.sessionID
	var ctrlPort int
	if m.conn != nil {
		if ua, ok := m.conn.LocalAddr().(*net.UDPAddr); ok {
			ctrlPort = ua.Port
		}
	}
	peers := len(m.peers)
	pcmPeers := len(m.pcmPeers)
	authOK := len(m.authKey) >= MinPCMSharedKeyBytes
	bridgeAttached := m.pcmBridgeAttached
	var lastRxCopy *PCMReceiverStats
	if m.lastRxStats != nil {
		c := *m.lastRxStats
		lastRxCopy = &c
	}
	m.mu.RUnlock()
	var cs ClockSyncStats
	if m.clockSync != nil {
		cs = m.clockSync.Stats()
	}
	var jb JitterBufferStats
	if m.jitterBuf != nil {
		jb = m.jitterBuf.Stats()
	}
	return DiagnosticsSnapshot{
		Role:                  role,
		SessionID:             sess,
		ControlPort:           ctrlPort,
		PeerCount:             peers,
		PCMPeerCount:          pcmPeers,
		AuthConfigured:        authOK,
		ExperimentalPCM:       m.experimentalPCM.Load(),
		PCMBridgeAttached:     bridgeAttached,
		ActiveStreamID:        m.activeStreamID.Load(),
		PCMFramesSent:         m.pcmFramesSent.Load(),
		PCMBytesSent:          m.pcmBytesSent.Load(),
		ClockSyncAuthRejected: m.clockSyncAuthRejected.Load(),
		ControlAuthRejected:   m.controlAuthRejected.Load(),
		OutputDelayMs:         math.Round(float64(m.outputDelayNs.Load())/1e4) / 100.0,
		PayloadEncrypted:      m.payloadEncrypted.Load(),
		ClockSync:             cs,
		JitterBuffer:          jb,
		LastReceiverStats:     lastRxCopy,
		Experimental:          true,
		PhysicalHWVerified:    false,
	}
}

func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	cancels := make([]context.CancelFunc, 0, len(m.masterCancels)+len(m.slaveCancels))
	cancels = append(cancels, m.masterCancels...)
	cancels = append(cancels, m.slaveCancels...)
	conn := m.conn
	m.conn = nil
	m.mu.Unlock()
	for _, c := range cancels {
		c()
	}
	if conn != nil {
		return conn.Close()
	}
	return nil
}
