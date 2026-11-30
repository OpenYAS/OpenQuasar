package asio

import (
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// Client — TCP-клиент с поддержкой фрейминга ASIO IPC.
type Client struct {
	conn      net.Conn
	mu        sync.Mutex
	tokenizer Tokenizer
	timeout   time.Duration
}

// Dial устанавливает TCP-соединение с ASIO IPC сервисом.
func Dial(addr string, timeout time.Duration) (*Client, error) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return nil, fmt.Errorf("asio dial %s: %w", addr, err)
	}
	return &Client{
		conn:    conn,
		timeout: timeout,
	}, nil
}

// Send отправляет один полезный кадр с 4-байтным LE префиксом длины.
func (c *Client) Send(payload []byte) error {
	frame, err := EncodeFrame(payload)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.conn.SetWriteDeadline(time.Now().Add(c.timeout))
	_, err = c.conn.Write(frame)
	return err
}

// Recv принимает один полный кадр.
func (c *Client) Recv() ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	buf := make([]byte, 8192)
	for {
		// Проверяем, есть ли уже декодированные кадры в буфере токенизатора
		frames, err := c.tokenizer.Feed(nil)
		if err != nil {
			return nil, err
		}
		if len(frames) > 0 {
			return frames[0].Payload, nil
		}

		c.conn.SetReadDeadline(time.Now().Add(c.timeout))
		n, err := c.conn.Read(buf)
		if err != nil {
			return nil, err
		}
		frames, err = c.tokenizer.Feed(buf[:n])
		if err != nil {
			return nil, err
		}
		if len(frames) > 0 {
			return frames[0].Payload, nil
		}
	}
}

// Call выполняет запрос и ожидает ответный кадр.
func (c *Client) Call(payload []byte) ([]byte, error) {
	if err := c.Send(payload); err != nil {
		return nil, err
	}
	return c.Recv()
}

// Close закрывает сокет.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil {
		return c.conn.Close()
	}
	return nil
}

// Server — TCP-сервер, обслуживающий запросы по протоколу ASIO IPC.
type Server struct {
	listener net.Listener
	mu       sync.Mutex
	closed   bool
	done     chan struct{}
}

// Listen создаёт слушатель на указанном адресе.
func Listen(addr string) (*Server, error) {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("asio listen %s: %w", addr, err)
	}
	return &Server{
		listener: l,
		done:     make(chan struct{}),
	}, nil
}

// Addr возвращает адрес слушателя.
func (s *Server) Addr() net.Addr {
	return s.listener.Addr()
}

// HandlerFunc обрабатывает входящий кадр и возвращает ответ (если есть).
type HandlerFunc func(req []byte) ([]byte, error)

// Serve запускает цикл приёма соединений.
func (s *Server) Serve(handler HandlerFunc) error {
	defer close(s.done)
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed {
				return nil
			}
			return err
		}
		go s.handleConn(conn, handler)
	}
}

func (s *Server) handleConn(conn net.Conn, handler HandlerFunc) {
	defer conn.Close()
	var tk Tokenizer
	buf := make([]byte, 16384)

	for {
		conn.SetReadDeadline(time.Now().Add(60 * time.Second))
		n, err := conn.Read(buf)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return
			}
			return
		}

		frames, err := tk.Feed(buf[:n])
		if err != nil {
			// Превышение лимита длины (> 10 МиБ) — немедленный разрыв соединения (EOF)
			return
		}

		for _, f := range frames {
			respPayload, err := handler(f.Payload)
			if err != nil {
				return
			}
			if respPayload != nil {
				frameBytes, err := EncodeFrame(respPayload)
				if err != nil {
					return
				}
				conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
				if _, err := conn.Write(frameBytes); err != nil {
					return
				}
			}
		}
	}
}

// Close останавливает сервер.
func (s *Server) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return s.listener.Close()
}
