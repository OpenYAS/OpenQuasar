// Package glagol — исходящий (outbound) клиент локального Glagol WebSocket
// интерфейса Яндекс Станции.
//
// Статус: EXPERIMENTAL. Основано на статически подтверждённых фактах о
// GlagolWSServer (externalPort 1961, onMessage 0xff41c8 парсит JSON и
// извлекает conversationToken, processToken 0xff4bb8, close 4000 — EV-0007)
// и общественно наблюдаемом JSON-формате. Полный envelope не восстановлен
// (OQ-004); гарантий совместимости нет. Тестировался только против
// локального mock-сервера (см. glagol_test.go).
//
// Ограничения безопасности: клиент не извлекает и не подделывает токены;
// разговорный токен передаёт вызывающий (обычно из переменной окружения).
package glagol

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

var ErrOffline = errors.New("glagol: device is not connected")

// Command — команда в формате, наблюдаемом в Glagol JSON.
type Command struct {
	Command string   `json:"command"`
	Volume  *float64 `json:"volume,omitempty"` // 0..1
}

// State — состояние из ответов (частично типизировано; неизвестные поля игнорируются).
type State struct {
	Volume *float64 `json:"volume"`
	Player *struct {
		Playing *bool `json:"playing"`
	} `json:"playerState"`
}

type reply struct {
	ID              string `json:"id"`
	RequestID       string `json:"requestId"`
	Status          string `json:"status"`
	SoftwareVersion string `json:"softwareVersion,omitempty"`
	State           *State `json:"state"`
}

func (r *reply) matchID() string {
	if r.RequestID != "" {
		return r.RequestID
	}
	return r.ID
}

// Device — адрес и параметры подключения.
type Device struct {
	Host       string // IP станции (только приватные/loopback — проверяет вызывающий)
	Port       int    // обычно 1961 (glagold.externalPort, EV-0007)
	ServerName string // ожидаемое имя для TLS; пусто — не проверять нельзя: проверяется Host
	Token      string // прямой conversationToken (приоритет над TokenEnv)
	TokenEnv   string // имя переменной окружения с conversationToken
}

// Client — одно соединение к одной станции.
type Client struct {
	Device  Device
	TLS     *tls.Config
	OnState func(s State)

	mu      sync.Mutex
	conn    *websocket.Conn
	pending map[string]chan reply
	write   sync.Mutex
}

func TLSConfig(caFile string) (*tls.Config, error) {
	c := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		b, err := os.ReadFile(caFile)
		if err != nil {
			return nil, err
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(b) {
			return nil, errors.New("glagol: invalid CA bundle")
		}
		c.RootCAs = pool
	}
	return c, nil
}

func New(d Device, t *tls.Config) *Client {
	return &Client{Device: d, TLS: t, pending: map[string]chan reply{}}
}

func (c *Client) Close() {
	c.mu.Lock()
	w := c.conn
	c.mu.Unlock()
	if w != nil {
		w.Close()
	}
}

func (c *Client) token() string {
	if c.Device.Token != "" {
		return c.Device.Token
	}
	if c.Device.TokenEnv != "" {
		return os.Getenv(c.Device.TokenEnv)
	}
	return ""
}

func (c *Client) request(ctx context.Context, cmd Command) (reply, error) {
	token := c.token()
	if token == "" {
		return reply{}, errors.New("glagol: conversationToken is empty (set Token or TokenEnv)")
	}
	id := fmt.Sprintf("oq-%d-%06d", time.Now().UnixMilli(), time.Now().Nanosecond()%1e6)
	ch := make(chan reply, 1)
	c.mu.Lock()
	w := c.conn
	if w == nil {
		c.mu.Unlock()
		return reply{}, ErrOffline
	}
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() { c.mu.Lock(); delete(c.pending, id); c.mu.Unlock() }()

	msg := struct {
		Token   string  `json:"conversationToken"`
		ID      string  `json:"id"`
		Sent    int64   `json:"sentTime"`
		Payload Command `json:"payload"`
	}{token, id, time.Now().UnixMilli(), cmd}
	c.write.Lock()
	w.SetWriteDeadline(time.Now().Add(5 * time.Second))
	err := w.WriteJSON(msg)
	c.write.Unlock()
	if err != nil {
		return reply{}, errors.New("glagol: write failed")
	}
	select {
	case r, ok := <-ch:
		if !ok {
			return reply{}, ErrOffline
		}
		statusUpper := strings.ToUpper(r.Status)
		if statusUpper != "SUCCESS" && statusUpper != "OK" {
			return reply{}, fmt.Errorf("glagol: status %q", r.Status)
		}
		return r, nil
	case <-ctx.Done():
		return reply{}, ctx.Err()
	}
}

// Command отправляет команду и ждёт подтверждения.
func (c *Client) Command(ctx context.Context, cmd Command) error {
	_, err := c.request(ctx, cmd)
	return err
}

// SoftwareVersion запрашивает версию прошивки устройства (read-only операция).
func (c *Client) SoftwareVersion(ctx context.Context) (string, error) {
	r, err := c.request(ctx, Command{Command: "softwareVersion"})
	if err != nil {
		return "", err
	}
	if r.SoftwareVersion != "" {
		return r.SoftwareVersion, nil
	}
	return "unknown", nil
}

// Ping проверяет доступность Glagol и возвращает текущее состояние (read-only операция).
func (c *Client) Ping(ctx context.Context) (*State, error) {
	r, err := c.request(ctx, Command{Command: "ping"})
	if err != nil {
		return nil, err
	}
	return r.State, nil
}

// Capabilities опрашивает возможности устройства без изменения его состояния.
func (c *Client) Capabilities(ctx context.Context) (map[string]bool, error) {
	ver, err := c.SoftwareVersion(ctx)
	if err != nil {
		return nil, err
	}
	caps := map[string]bool{
		"glagol.software_version": ver != "",
		"glagol.ping":             true,
		"glagol.set_volume":       true,
		"glagol.state_broadcast":  true,
		"glagol.media_control":    true,
	}
	return caps, nil
}

func (c *Client) session(ctx context.Context, connected func(bool, string)) error {
	t := c.TLS.Clone()
	if c.Device.ServerName != "" {
		t.ServerName = c.Device.ServerName
	}
	dial := websocket.Dialer{TLSClientConfig: t, HandshakeTimeout: 5 * time.Second, Proxy: nil}
	u := url.URL{Scheme: "wss", Host: net.JoinHostPort(c.Device.Host, strconv.Itoa(c.Device.Port)), Path: "/"}
	w, resp, err := dial.DialContext(ctx, u.String(), nil)
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	if err != nil {
		return errors.New("glagol: TLS/connect failed; check trust, hostname and endpoint")
	}
	w.SetReadLimit(64 << 10)
	w.SetReadDeadline(time.Now().Add(75 * time.Second))
	w.SetPongHandler(func(string) error { return w.SetReadDeadline(time.Now().Add(75 * time.Second)) })
	c.mu.Lock()
	c.conn = w
	c.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer func() {
			c.mu.Lock()
			c.conn = nil
			for id, ch := range c.pending {
				close(ch)
				delete(c.pending, id)
			}
			c.mu.Unlock()
			close(done)
		}()
		for {
			var r reply
			if err := w.ReadJSON(&r); err != nil {
				return
			}
			b, _ := json.Marshal(r)
			_ = b
			w.SetReadDeadline(time.Now().Add(75 * time.Second))
			if r.State != nil && c.OnState != nil {
				st := *r.State
				if st.Volume != nil && (*st.Volume < 0 || *st.Volume > 1) {
					st.Volume = nil
				}
				c.OnState(st)
			}
			c.mu.Lock()
			if ch := c.pending[r.matchID()]; ch != nil {
				select {
				case ch <- r:
				default:
				}
			}
			c.mu.Unlock()
		}
	}()
	defer func() {
		w.Close()
		<-done
	}()

	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := c.request(probe, Command{Command: "softwareVersion"}); err != nil {
		return errors.New("glagol: authentication/probe not acknowledged")
	}
	connected(true, "")

	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
			return ErrOffline
		case <-tick.C:
			if err := w.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)); err != nil {
				return ErrOffline
			}
		}
	}
}

// Run поддерживает соединение с bounded-backoff реконнектом.
func (c *Client) Run(ctx context.Context, connected func(bool, string)) {
	delay := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		started := time.Now()
		err := c.session(ctx, connected)
		if ctx.Err() != nil {
			return
		}
		reason := ""
		if err != nil {
			reason = err.Error()
		}
		connected(false, reason)
		if time.Since(started) > time.Minute {
			delay = time.Second
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if delay < 30*time.Second {
			delay *= 2
			if delay > 30*time.Second {
				delay = 30 * time.Second
			}
		}
	}
}
