package alice

import (
	"fmt"
	"log"
	"net"
	"sync"
	"time"

	"openquasar/client/pkg/paths"
	"openquasar/compatibility/ipc/asio"
)

// IPCServer обслуживает локальный порт 9875 (aliced IPC).
// Сторонние локальные демоны (например, Alice Voice Kicker) подключаются к 127.0.0.1:9875
// и слушают текстовые и бинарные события распознавания речи.
type IPCServer struct {
	addr     string
	lg       *log.Logger
	listener net.Listener
	clients  map[net.Conn]struct{}
	mu       sync.Mutex
	closed   bool
}

func NewIPCServer(addr string, lg *log.Logger) *IPCServer {
	if addr == "" {
		addr = fmt.Sprintf("127.0.0.1:%d", paths.AlicedIPCPort)
	}
	if lg == nil {
		lg = log.Default()
	}
	return &IPCServer{
		addr:    addr,
		lg:      lg,
		clients: make(map[net.Conn]struct{}),
	}
}

func (s *IPCServer) Start() error {
	l, err := net.Listen("tcp", s.addr)
	if err != nil {
		return fmt.Errorf("aliced ipc listen %s: %w", s.addr, err)
	}
	s.mu.Lock()
	if s.closed || s.listener != nil {
		s.mu.Unlock()
		_ = l.Close()
		return fmt.Errorf("aliced ipc already started or closed")
	}
	s.listener = l
	s.mu.Unlock()
	s.lg.Printf("[aliced-ipc] listening on %s for local Quasar IPC clients", s.addr)

	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				s.mu.Lock()
				closed := s.closed
				s.mu.Unlock()
				if closed {
					return
				}
				// Transient-ошибка (напр. ECONNABORTED) не должна убивать
				// accept-цикл навсегда: пауза и продолжение.
				s.lg.Printf("[aliced-ipc] accept error: %v, retrying in 500ms", err)
				time.Sleep(500 * time.Millisecond)
				continue
			}
			s.mu.Lock()
			if s.closed {
				s.mu.Unlock()
				_ = conn.Close()
				return
			}
			s.clients[conn] = struct{}{}
			s.mu.Unlock()
			s.lg.Printf("[aliced-ipc] client connected: %s", conn.RemoteAddr())

			go s.handleClient(conn)
		}
	}()
	return nil
}

func (s *IPCServer) handleClient(conn net.Conn) {
	defer func() {
		s.mu.Lock()
		delete(s.clients, conn)
		s.mu.Unlock()
		_ = conn.Close()
		s.lg.Printf("[aliced-ipc] client disconnected: %s", conn.RemoteAddr())
	}()

	buf := make([]byte, 1024)
	for {
		_, err := conn.Read(buf)
		if err != nil {
			return
		}
	}
}

// BroadcastText рассылает распознанный текст всем подключенным клиентам.
// Сообщение кодируется как ASIO фрейм (с LE префиксом длины) с завершающим \n,
// что позволяет читать его как нативным ASIO-клиентам, так и простым nc/sh пайплайнам (Alice Kicker).
func (s *IPCServer) BroadcastText(text string) {
	if text == "" {
		return
	}
	payload := []byte(text + "\n")
	frame, err := asio.EncodeFrame(payload)
	if err != nil {
		return
	}

	s.mu.Lock()
	clients := make([]net.Conn, 0, len(s.clients))
	for conn := range s.clients {
		clients = append(clients, conn)
	}
	s.mu.Unlock()

	// Каждый клиент пишется в своей горутине с дедлайном: один залипший
	// получатель больше не задерживает доставку остальным.
	for _, conn := range clients {
		go func(conn net.Conn) {
			_ = conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
			remaining := frame
			var err error
			for len(remaining) > 0 {
				var n int
				n, err = conn.Write(remaining)
				if n > 0 {
					remaining = remaining[n:]
				}
				if err != nil || n == 0 {
					break
				}
			}
			if err != nil || len(remaining) != 0 {
				s.mu.Lock()
				delete(s.clients, conn)
				s.mu.Unlock()
				_ = conn.Close()
			}
		}(conn)
	}
}

func (s *IPCServer) Close() error {
	s.mu.Lock()
	s.closed = true
	l := s.listener
	clients := s.clients
	s.clients = make(map[net.Conn]struct{})
	s.mu.Unlock()
	for conn := range clients {
		_ = conn.Close()
	}

	if l != nil {
		return l.Close()
	}
	return nil
}
