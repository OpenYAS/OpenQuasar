// Package asiod реализует мультиплексор локальных портов ASIO IPC оригинального Quasar
// (9875 aliced, 9877 wifid, 9878 authd, 9889 updatesd, 9900 mediad).
package asiod

import (
	"context"
	"fmt"
	"log"
	"net"
	"sync"
	"time"

	"openquasar/client/pkg/media"
	"openquasar/client/pkg/wifi"
	"openquasar/compatibility/ipc/asio"
)

// PortsConfig задает порты для каждого из локальных демонов.
type PortsConfig struct {
	Aliced   int `json:"aliced"`   // 9875
	Wifid    int `json:"wifid"`    // 9877
	Authd    int `json:"authd"`    // 9878
	Updatesd int `json:"updatesd"` // 9889
	Mediad   int `json:"mediad"`   // 9900
}

func DefaultPortsConfig() PortsConfig {
	return PortsConfig{
		Aliced:   9875,
		Wifid:    9877,
		Authd:    9878,
		Updatesd: 9889,
		Mediad:   9900,
	}
}

// Multiplexer запускает легковесные TCP-слушатели ASIO IPC на портах quasar.cfg.
type Multiplexer struct {
	cfg       PortsConfig
	wifiMgr   *wifi.Manager
	mediaMgr  *media.MediaPlayer
	token     string
	firmware  string
	lg        *log.Logger
	mu        sync.Mutex
	listeners map[string]net.Listener
	closed    bool
}

func NewMultiplexer(
	cfg PortsConfig,
	wifiMgr *wifi.Manager,
	mediaMgr *media.MediaPlayer,
	token string,
	firmware string,
	lg *log.Logger,
) *Multiplexer {
	if lg == nil {
		lg = log.Default()
	}
	return &Multiplexer{
		cfg:       cfg,
		wifiMgr:   wifiMgr,
		mediaMgr:  mediaMgr,
		token:     token,
		firmware:  firmware,
		lg:        lg,
		listeners: make(map[string]net.Listener),
	}
}

// Start запускает слушатели для всех настроенных портов на 127.0.0.1.
func (m *Multiplexer) Start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || len(m.listeners) != 0 {
		return fmt.Errorf("asiod already started or closed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	services := []struct {
		name string
		port int
	}{{"wifid", m.cfg.Wifid}, {"authd", m.cfg.Authd}, {"updatesd", m.cfg.Updatesd}, {"mediad", m.cfg.Mediad}}
	for _, svc := range services {
		if svc.port <= 0 {
			continue
		}
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", svc.port))
		if err != nil {
			for _, old := range m.listeners {
				old.Close()
			}
			m.listeners = make(map[string]net.Listener)
			return fmt.Errorf("asiod bind %s: %w", svc.name, err)
		}
		m.listeners[svc.name] = l
	}
	for name, l := range m.listeners {
		go m.serveService(ctx, name, l)
	}

	go func() {
		<-ctx.Done()
		m.Close()
	}()

	return nil
}

func (m *Multiplexer) serveService(ctx context.Context, service string, l net.Listener) {
	for {
		conn, err := l.Accept()
		if err != nil {
			m.mu.Lock()
			closed := m.closed
			m.mu.Unlock()
			if closed {
				return
			}
			return
		}

		go m.handleConn(service, conn)
	}
}

func (m *Multiplexer) handleConn(service string, conn net.Conn) {
	defer conn.Close()

	var tk asio.Tokenizer
	buf := make([]byte, 4096)

	for {
		_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
		n, err := conn.Read(buf)
		if err != nil {
			return
		}

		frames, err := tk.Feed(buf[:n])
		if err != nil {
			return
		}

		for _, f := range frames {
			respPayload := m.dispatchServiceRequest(service, f.Payload)
			if len(respPayload) > 0 {
				respFrame, err := asio.EncodeFrame(respPayload)
				if err == nil {
					_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
					_, _ = conn.Write(respFrame)
				}
			}
		}
	}
}

func (m *Multiplexer) dispatchServiceRequest(service string, reqPayload []byte) []byte {
	qMsg, _ := asio.Unmarshal(reqPayload)
	resp := asio.NewQuasarMessage()

	switch service {
	case "wifid":
		if m.wifiMgr != nil {
			st, err := m.wifiMgr.GetStatus()
			if err == nil && st.State == "COMPLETED" {
				resp.IPAddress = st.IP
				resp.StateCode = 1
			}
		}
	case "authd":
		resp.StateCode = 1 // Authorized
	case "updatesd":
		resp.StateCode = 0 // Up to date (has_update = false)
	case "mediad":
		if m.mediaMgr != nil {
			state, _ := m.mediaMgr.GetState()
			if state == media.StatePlaying {
				resp.StateCode = 2
			} else {
				resp.StateCode = 1
			}
		}
	}

	if qMsg != nil && qMsg.MessageType != 0 {
		resp.MessageType = qMsg.MessageType + 1
	}

	out, _ := resp.Marshal()
	return out
}

func (m *Multiplexer) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	for _, l := range m.listeners {
		_ = l.Close()
	}
	m.listeners = make(map[string]net.Listener)
	return nil
}
