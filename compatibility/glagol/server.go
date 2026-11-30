// Package glagol — сервер оригинального Glagol WebSocket API (порт 1961),
// позволяющий OpenQuasar полностью заменить штатный maind/glagold и быть
// совместимым с официальными приложениями Яндекса и интеграциями (Home Assistant).
package glagol

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"openquasar/compatibility/quasarcfg"
)

// Backend — интерфейс управления медиа и состоянием колонки для Glagol Server.
type Backend interface {
	SoftwareVersion() string
	GetVolume() (float64, error) // 0.0 .. 1.0
	SetVolume(v float64) error   // 0.0 .. 1.0
	Play() error
	Pause() error
	Stop() error
	Next() error
	Prev() error
	IsPlaying() bool
	SendText(text string) error
}

// ServerConfig — настройки сервера Glagol API.
type ServerConfig struct {
	ListenAddr     string          // по умолчанию ":1961"
	UseTLS         bool            // по умолчанию true (Glagol работает по TLS)
	PermissiveAuth bool            // true — принимать любые токены (для локальной сети и HA)
	ValidTokens    map[string]bool // список разрешённых токенов (если не Permissive)
	ServerVersion  string          // версия ПО, возвращаемая на softwareVersion
	Verifier       TokenVerifier   // внешний верификатор токенов (например, облачный)
	DeviceID       string          // ID устройства для проверки токена
	TLSCertPEM     string          // оригинальный PEM-сертификат (из devices.json)
	TLSKeyPEM      string          // оригинальный PEM приватный ключ RSA (из devices.json)
}

// Server — WebSocket-сервер протокола Glagol.
type Server struct {
	cfg     ServerConfig
	backend Backend
	log     *log.Logger

	mu     sync.Mutex
	conns  map[*websocket.Conn]*serverConn
	up     websocket.Upgrader
	srv    *http.Server
	closed bool
}

// serverConn owns all writes and authentication state of one connection.
// The server mutex is never held while waiting for a network write.
type serverConn struct {
	conn          *websocket.Conn
	mu            sync.Mutex
	authenticated bool
	closed        bool
}

func (p *serverConn) write(value any, authenticatedOnly bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || (authenticatedOnly && !p.authenticated) {
		return nil
	}
	_ = p.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	return p.conn.WriteJSON(value)
}

// InboundMessage — входящее сообщение оригинального протокола Glagol.
type InboundMessage struct {
	ConversationToken string         `json:"conversationToken"`
	ID                string         `json:"id"`
	SentTime          int64          `json:"sentTime"`
	Payload           InboundPayload `json:"payload"`
}

type InboundPayload struct {
	Command string   `json:"command"`
	Volume  *float64 `json:"volume,omitempty"` // 0.0 .. 1.0
	Text    string   `json:"text,omitempty"`
}

// OutboundReply — ответное сообщение по протоколу Glagol.
type OutboundReply struct {
	RequestID string       `json:"requestId,omitempty"`
	Status    string       `json:"status"` // SUCCESS | ERROR
	Message   string       `json:"message,omitempty"`
	State     *GlagolState `json:"state,omitempty"`
}

type GlagolState struct {
	Volume      *float64     `json:"volume,omitempty"`
	PlayerState *PlayerState `json:"playerState,omitempty"`
}

type PlayerState struct {
	Playing *bool `json:"playing,omitempty"`
}

func NewServer(cfg ServerConfig, b Backend, lg *log.Logger) *Server {
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = ":1961"
	}
	if cfg.ServerVersion == "" {
		cfg.ServerVersion = quasarcfg.FallbackFirmwareVersion
	}
	if lg == nil {
		lg = log.Default()
	}
	s := &Server{
		cfg:     cfg,
		backend: b,
		log:     lg,
		conns:   map[*websocket.Conn]*serverConn{},
		up:      websocket.Upgrader{HandshakeTimeout: 5 * time.Second},
	}
	return s
}

// ValidateListener проверяет корректность адреса слушателя и гарантирует,
// что permissive-режим авторизации строго ограничен loopback интерфейсом
// (127.0.0.1, ::1, localhost) во избежание несанкционированного доступа из локальной сети.
func ValidateListener(addr string, permissive bool) error {
	if addr == "" {
		if permissive {
			return errors.New("permissive Glagol authentication cannot be enabled without an explicit loopback address")
		}
		return nil
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid listen address: %w", err)
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 0 || p > 65535 {
		return errors.New("listen port must be 0..65535")
	}
	if permissive {
		if host == "" || host == "0.0.0.0" || host == "::" || host == "[::]" {
			return fmt.Errorf("permissive Glagol authentication is forbidden on wildcard address %q; must be loopback (127.0.0.1, ::1, localhost)", addr)
		}
		ip := net.ParseIP(host)
		if ip == nil {
			if !strings.EqualFold(host, "localhost") {
				return fmt.Errorf("permissive Glagol authentication is allowed only on loopback, got %q", host)
			}
		} else if !ip.IsLoopback() {
			return fmt.Errorf("permissive Glagol authentication is forbidden on non-loopback IP %s", ip.String())
		}
	}
	return nil
}

// Start запускает слушатель в фоновой горутине.
func (s *Server) Start() error {
	if err := ValidateListener(s.cfg.ListenAddr, s.cfg.PermissiveAuth); err != nil {
		return fmt.Errorf("glagol server security check failed: %w", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleWS)

	s.srv = &http.Server{
		Addr:              s.cfg.ListenAddr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       90 * time.Second,
	}

	var ln net.Listener
	var err error

	if s.cfg.UseTLS {
		var tlsCert tls.Certificate
		if s.cfg.TLSCertPEM != "" && s.cfg.TLSKeyPEM != "" {
			cert, err := tls.X509KeyPair([]byte(s.cfg.TLSCertPEM), []byte(s.cfg.TLSKeyPEM))
			if err == nil {
				tlsCert = cert
				s.log.Printf("[glagol] using original signed Yandex Glagol certificate from devices.json")
			} else {
				s.log.Printf("[glagol] warning: devices.json cert error: %v, falling back to self-signed", err)
			}
		}
		if len(tlsCert.Certificate) == 0 {
			cert, err := generateSelfSignedCert()
			if err != nil {
				return fmt.Errorf("glagol server: generate cert: %w", err)
			}
			tlsCert = cert
		}
		tlsConf := &tls.Config{
			Certificates: []tls.Certificate{tlsCert},
			MinVersion:   tls.VersionTLS12,
		}
		ln, err = tls.Listen("tcp", s.cfg.ListenAddr, tlsConf)
		if err != nil {
			return fmt.Errorf("glagol server: tls listen: %w", err)
		}
	} else {
		ln, err = net.Listen("tcp", s.cfg.ListenAddr)
		if err != nil {
			return fmt.Errorf("glagol server: listen: %w", err)
		}
	}

	go func() {
		s.log.Printf("[glagol] listening on %s (TLS=%v)", s.cfg.ListenAddr, s.cfg.UseTLS)
		if err := s.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.log.Printf("[glagol] server error: %v", err)
		}
	}()

	return nil
}

func (s *Server) Close() error {
	s.mu.Lock()
	s.closed = true
	for c := range s.conns {
		c.Close()
	}
	s.mu.Unlock()
	if s.srv != nil {
		return s.srv.Close()
	}
	return nil
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	respHdr := http.Header{"Server": []string{"WebSocket++/0.8.2"}}
	conn, err := s.up.Upgrade(w, r, respHdr)
	if err != nil {
		s.log.Printf("[glagol] upgrade error: %v", err)
		return
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		conn.Close()
		return
	}
	if len(s.conns) >= 128 {
		s.mu.Unlock()
		conn.Close()
		return
	}
	peer := &serverConn{conn: conn}
	s.conns[conn] = peer
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.conns, conn)
		s.mu.Unlock()
		conn.Close()
	}()

	conn.SetReadLimit(64 << 10)
	conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	})

	for {
		var in InboundMessage
		if err := conn.ReadJSON(&in); err != nil {
			return
		}
		conn.SetReadDeadline(time.Now().Add(90 * time.Second))

		// Валидация токена
		if !s.validateTokenContext(r.Context(), in.ConversationToken) {
			peer.mu.Lock()
			peer.authenticated = false
			peer.closed = true
			_ = conn.WriteControl(websocket.CloseMessage,
				websocket.FormatCloseMessage(4000, "Invalid token"), time.Now().Add(time.Second))
			peer.mu.Unlock()
			return
		}
		peer.mu.Lock()
		peer.authenticated = true
		peer.mu.Unlock()
		reply := s.dispatch(in)
		if err := peer.write(reply, false); err != nil {
			return
		}
	}
}

func (s *Server) validateTokenContext(parent context.Context, token string) bool {
	if token == "" || len(token) > 4096 {
		return false
	}
	if s.cfg.PermissiveAuth {
		// Защита в глубину: permissive-режим жестко отклоняется на не-loopback адресах
		if err := ValidateListener(s.cfg.ListenAddr, true); err != nil {
			s.log.Printf("[glagol] security violation: permissive auth rejected on non-loopback address: %v", err)
			return false
		}
		return true
	}
	// 1. Локально разрешённые токены: offline-доверие, сравнение в постоянное
	// время. Проверяются ДО облачного verifier: валидный локальный токен
	// принимается независимо от доступности облака, а облачная проверка не
	// тратит время на токен, уже известный как доверенный.
	if len(s.cfg.ValidTokens) > 0 && s.matchesValidTokens(token) {
		return true
	}
	// 2. Облачный verifier: только он решает судьбу не-локального токена.
	// Отказ verifier, таймаут или ошибка сети — DENY (fail-closed):
	// недоступность облака никогда не открывает доступ.
	if s.cfg.Verifier != nil {
		ctx, cancel := context.WithTimeout(parent, 3*time.Second)
		defer cancel()
		valid, err := s.cfg.Verifier.VerifyToken(ctx, token, s.cfg.DeviceID)
		if err == nil {
			return valid
		}
		s.log.Printf("[glagol] token verification unavailable; access denied")
		return false
	}
	return false
}

// matchesValidTokens reports whether token equals one of the configured valid
// tokens in constant time: every entry is compared via
// crypto/subtle.ConstantTimeCompare and the results are accumulated, so the
// timing does not reveal which (or whether) an entry matched. Token values
// are never logged and never appear in errors.
func (s *Server) matchesValidTokens(token string) bool {
	match := 0
	for candidate := range s.cfg.ValidTokens {
		if res := subtle.ConstantTimeCompare([]byte(candidate), []byte(token)); res == 1 {
			match = 1
		}
	}
	return match == 1
}

func (s *Server) dispatch(in InboundMessage) OutboundReply {
	reply := OutboundReply{
		RequestID: in.ID,
		Status:    "SUCCESS",
	}

	switch in.Payload.Command {
	case "softwareVersion":
		// Возвращаем версию и состояние
		reply.State = s.currentState()

	case "ping":
		reply.State = s.currentState()

	case "setVolume":
		if in.Payload.Volume == nil || *in.Payload.Volume < 0 || *in.Payload.Volume > 1 {
			reply.Status = "ERROR"
			reply.Message = "invalid volume"
		} else {
			if err := s.backend.SetVolume(*in.Payload.Volume); err != nil {
				reply.Status = "ERROR"
				reply.Message = err.Error()
			} else {
				reply.State = s.currentState()
			}
		}

	case "play":
		if err := s.backend.Play(); err != nil {
			reply.Status = "ERROR"
			reply.Message = err.Error()
		} else {
			reply.State = s.currentState()
		}

	case "pause":
		if err := s.backend.Pause(); err != nil {
			reply.Status = "ERROR"
			reply.Message = err.Error()
		} else {
			reply.State = s.currentState()
		}

	case "stop":
		if err := s.backend.Stop(); err != nil {
			reply.Status = "ERROR"
			reply.Message = err.Error()
		} else {
			reply.State = s.currentState()
		}

	case "next":
		if err := s.backend.Next(); err != nil {
			reply.Status = "ERROR"
			reply.Message = err.Error()
		} else {
			reply.State = s.currentState()
		}

	case "prev":
		if err := s.backend.Prev(); err != nil {
			reply.Status = "ERROR"
			reply.Message = err.Error()
		} else {
			reply.State = s.currentState()
		}

	case "sendText":
		if err := s.backend.SendText(in.Payload.Text); err != nil {
			reply.Status = "ERROR"
			reply.Message = err.Error()
		} else {
			reply.State = s.currentState()
		}

	default:
		s.log.Printf("[glagol] unsupported command: %s", in.Payload.Command)
		reply.Status = "ERROR"
		reply.Message = "command unsupported: " + in.Payload.Command
	}

	return reply
}

func (s *Server) currentState() *GlagolState {
	vol, err := s.backend.GetVolume()
	var volPtr *float64
	if err == nil {
		volPtr = &vol
	}
	playing := s.backend.IsPlaying()
	return &GlagolState{
		Volume: volPtr,
		PlayerState: &PlayerState{
			Playing: &playing,
		},
	}
}

// BroadcastState рассылает обновлённое состояние всем подключенным Glagol-клиентам.
func (s *Server) BroadcastState() {
	msg := map[string]any{"state": s.currentState()}
	s.mu.Lock()
	peers := make([]*serverConn, 0, len(s.conns))
	for _, peer := range s.conns {
		peers = append(peers, peer)
	}
	s.mu.Unlock()
	for _, peer := range peers {
		if err := peer.write(msg, true); err != nil {
			_ = peer.conn.Close()
		}
	}
}

// generateSelfSignedCert создаёт RSA сертификат с C=RU, CN=localhost, O=Yandex,
// полностью повторяя структуру оригинального сертификата Яндекс Станции.
func generateSelfSignedCert() (tls.Certificate, error) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return tls.Certificate{}, err
	}

	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject: pkix.Name{
			Country:      []string{"RU"},
			Organization: []string{"Yandex"},
			CommonName:   "localhost",
		},
		NotBefore:             time.Now().Add(-1 * time.Hour),
		NotAfter:              time.Now().Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
		DNSNames:              []string{"localhost"},
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, &template, &template, &priv.PublicKey, priv)
	if err != nil {
		return tls.Certificate{}, err
	}

	tlsCert := tls.Certificate{
		Certificate: [][]byte{derBytes},
		PrivateKey:  priv,
	}
	return tlsCert, nil
}
