package spotify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// Client реализует управление плеером Spotify Soloist через WebSocket API.
type Client struct {
	wsURL     string
	lg        *log.Logger
	conn      *websocket.Conn
	mu        sync.RWMutex
	sendMu    sync.Mutex
	closed    bool
	state     PlaybackState
	stateCbs  []func(PlaybackState)
	volumeCbs []func(int)
	cancelRun context.CancelFunc
}

// NewClient создает экземпляр клиента Soloist WebSocket API.
func NewClient(wsAddr string, lg *log.Logger) *Client {
	if lg == nil {
		lg = log.Default()
	}
	if !strings.HasPrefix(wsAddr, "ws://") && !strings.HasPrefix(wsAddr, "wss://") {
		wsAddr = "ws://" + wsAddr
	}
	return &Client{
		wsURL: wsAddr,
		lg:    lg,
		state: PlaybackState{Status: "idle", Volume: 50},
	}
}

// Connect устанавливает постоянное WebSocket соединение с Soloist и запускает цикл чтения событий.
func (c *Client) Connect(ctx context.Context) error {
	u, err := url.Parse(c.wsURL)
	if err != nil {
		return fmt.Errorf("spotify: invalid ws url %q: %w", c.wsURL, err)
	}

	dialer := websocket.Dialer{
		HandshakeTimeout: 5 * time.Second,
	}

	conn, _, err := dialer.DialContext(ctx, u.String(), nil)
	if err != nil {
		return fmt.Errorf("spotify: connect to %s failed: %w", u.String(), err)
	}

	conn.SetReadLimit(256 << 10)
	runCtx, cancel := context.WithCancel(context.Background())
	c.mu.Lock()
	if c.conn != nil {
		_ = c.conn.Close()
	}
	c.conn = conn
	c.closed = false
	c.state = PlaybackState{IsConnected: true, Status: "idle", Volume: 50}

	c.cancelRun = cancel
	c.mu.Unlock()

	go c.readLoop(runCtx, conn)

	// Запрашиваем исходное состояние плеера и привязки аккаунта
	_ = c.SendCommand(context.Background(), CommandRequest{Type: "command", Command: "get_state"})
	_ = c.SendCommand(context.Background(), CommandRequest{Type: "command", Command: "get_auth_state"})

	return nil
}

// Close закрывает соединение с Soloist.
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	if c.cancelRun != nil {
		c.cancelRun()
	}
	conn := c.conn
	c.conn = nil
	c.state = PlaybackState{Status: "idle", Volume: 50}
	c.mu.Unlock()

	if conn != nil {
		return conn.Close()
	}
	return nil
}

// IsConnected возвращает статус соединения.
func (c *Client) IsConnected() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.conn != nil && !c.closed
}

// State возвращает актуальный снимок состояния воспроизведения.
func (c *Client) State() PlaybackState {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.state
}

// OnStateChange регистрирует обработчик изменений состояния плеера.
func (c *Client) OnStateChange(cb func(PlaybackState)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stateCbs = append(c.stateCbs, cb)
}

// OnVolumeChange регистрирует обработчик явных событий volume_changed
// (напр. ползунок громкости в приложении Spotify). Вызывается только на
// реальные изменения громкости, а не на снапшоты состояния.
func (c *Client) OnVolumeChange(cb func(int)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.volumeCbs = append(c.volumeCbs, cb)
}

// SendCommand отправляет команду в Soloist.
func (c *Client) SendCommand(ctx context.Context, cmd CommandRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd.Type = "command"

	c.mu.RLock()
	conn := c.conn
	closed := c.closed
	c.mu.RUnlock()

	if closed || conn == nil {
		return errors.New("spotify: client is not connected")
	}

	data, err := json.Marshal(cmd)
	if err != nil {
		return fmt.Errorf("spotify marshal command: %w", err)
	}

	c.sendMu.Lock()
	defer c.sendMu.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}
	deadline := time.Now().Add(3 * time.Second)
	if limit, ok := ctx.Deadline(); ok && limit.Before(deadline) {
		deadline = limit
	}
	_ = conn.SetWriteDeadline(deadline)
	if err := conn.WriteMessage(websocket.TextMessage, data); err != nil {
		return fmt.Errorf("spotify send command: %w", err)
	}

	return nil
}

// Play возобновляет воспроизведение или начинает проигрывание по URI.
func (c *Client) Play(ctx context.Context, uri string) error {
	req := CommandRequest{Command: "play"}
	if uri != "" {
		req.URI = uri
	}
	return c.SendCommand(ctx, req)
}

// Pause ставит воспроизведение на паузу.
func (c *Client) Pause(ctx context.Context) error {
	return c.SendCommand(ctx, CommandRequest{Command: "pause"})
}

// Next переключает на следующий трек в очереди.
func (c *Client) Next(ctx context.Context) error {
	return c.SendCommand(ctx, CommandRequest{Command: "skip_next"})
}

// Prev переключает на предыдущий трек в очереди.
func (c *Client) Prev(ctx context.Context) error {
	return c.SendCommand(ctx, CommandRequest{Command: "skip_prev"})
}

// SetVolume устанавливает громкость в процентах (0..100).
func (c *Client) SetVolume(ctx context.Context, vol int) error {
	if vol < 0 {
		vol = 0
	}
	if vol > 100 {
		vol = 100
	}
	return c.SendCommand(ctx, CommandRequest{Command: "set_volume", Volume: &vol})
}

// Seek перематывает трек на указанную позицию в миллисекундах.
func (c *Client) Seek(ctx context.Context, posMs int64) error {
	return c.SendCommand(ctx, CommandRequest{Command: "seek", PositionMs: &posMs})
}

// readLoop читает входящие события от Soloist.
func (c *Client) readLoop(ctx context.Context, conn *websocket.Conn) {
	defer func() {
		c.mu.Lock()
		if c.conn == conn {
			c.conn = nil
			c.state = PlaybackState{Status: "idle", Volume: 50}
		}
		c.mu.Unlock()
		_ = conn.Close()
	}()

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		_, payload, err := conn.ReadMessage()
		if err != nil {
			c.mu.RLock()
			closed := c.closed
			c.mu.RUnlock()
			if !closed {
				c.lg.Printf("[spotify] connection error: %v", err)
			}
			return
		}

		var ev Event
		if err := json.Unmarshal(payload, &ev); err != nil {
			continue
		}

		c.handleEvent(conn, ev)
	}
}

// handleEvent обрабатывает входящее событие от Soloist и обновляет состояние.
func (c *Client) handleEvent(conn *websocket.Conn, ev Event) {
	c.mu.Lock()
	if c.conn != conn || c.closed {
		c.mu.Unlock()
		return
	}
	changed := false

	if ev.LoggedIn != nil && *ev.LoggedIn != c.state.LoggedIn {
		c.state.LoggedIn = *ev.LoggedIn
		changed = true
	}

	if ev.Status != "" && ev.Status != c.state.Status {
		c.state.Status = ev.Status
		changed = true
	}

	if ev.Volume != nil && *ev.Volume != c.state.Volume {
		c.state.Volume = *ev.Volume
		changed = true
	}

	if ev.IsActive != nil && *ev.IsActive != c.state.IsActive {
		c.state.IsActive = *ev.IsActive
		changed = true
	}

	if ev.Item != nil {
		item := ev.Item
		if item.URI != "" && item.URI != c.state.TrackURI {
			c.state.TrackURI = item.URI
			changed = true
		}
		if item.Decorations.Identity.Name != "" && item.Decorations.Identity.Name != c.state.Title {
			c.state.Title = item.Decorations.Identity.Name
			changed = true
		}
		if len(item.Decorations.Creators) > 0 {
			artist := item.Decorations.Creators[0].Name
			if artist != "" && artist != c.state.Artist {
				c.state.Artist = artist
				changed = true
			}
		}
		if item.Decorations.Parent.Entity.Name != "" {
			c.state.Album = item.Decorations.Parent.Entity.Name
		}
		if item.Decorations.Playback.DurationMs > 0 {
			c.state.DurationMs = item.Decorations.Playback.DurationMs
		}
	}

	if ev.Position != nil {
		c.state.PositionMs = ev.Position.PositionMs
	}

	st := c.state
	cbs := make([]func(PlaybackState), len(c.stateCbs))
	copy(cbs, c.stateCbs)
	volCbs := make([]func(int), len(c.volumeCbs))
	copy(volCbs, c.volumeCbs)
	c.mu.Unlock()

	if ev.Type == "error" && ev.Message != "" {
		c.lg.Printf("[spotify] device error: %s", ev.Message)
	}

	if changed {
		for _, cb := range cbs {
			cb(st)
		}
	}

	// Явное событие громкости — единственный триггер для синхронизации с ALSA
	if ev.Type == "volume_changed" && ev.Volume != nil {
		for _, cb := range volCbs {
			cb(*ev.Volume)
		}
	}
}
