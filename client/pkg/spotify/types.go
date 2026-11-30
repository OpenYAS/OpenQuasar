// Package spotify реализует интеграцию с клиентом Spotify Soloist (Spotify Connect daemon)
// через локальный WebSocket API, а также поиск треков через Spotify Web API.
package spotify

// Inbound/Outbound сообщения WebSocket API Spotify Soloist.
// Soloist протокол: все запросы имеют type="command", все ответы содержат type="...".

// CommandRequest представляет исходящую команду в Soloist WebSocket API.
type CommandRequest struct {
	Type       string `json:"type"`                  // всегда "command"
	Command    string `json:"command"`               // "play", "pause", "skip_next", "skip_prev", "seek", "set_volume", "get_state"
	URI        string `json:"uri,omitempty"`         // Spotify URI (spotify:track:..., spotify:album:...)
	Volume     *int   `json:"volume,omitempty"`      // 0..100
	PositionMs *int64 `json:"position_ms,omitempty"` // позиция в миллисекундах
}

// Event представляет входящее событие или снимок состояния от Soloist.
type Event struct {
	Type     string     `json:"type"`                // "playback_state", "track_changed", "playback_changed", "volume_changed", "auth_state", "error"
	Status   string     `json:"status,omitempty"`    // "playing", "paused", "idle", "buffering"
	Volume   *int       `json:"volume,omitempty"`    // 0..100
	Item     *TrackItem `json:"item,omitempty"`      // текущий трек
	Position *Position  `json:"position,omitempty"`  // позиция воспроизведения
	IsActive *bool      `json:"is_active,omitempty"` // активно ли устройство в Spotify Connect
	LoggedIn *bool      `json:"logged_in,omitempty"` // привязан ли аккаунт Spotify (auth_state)
	Message  string     `json:"message,omitempty"`   // сообщение об ошибке
}

// TrackItem содержит метаданные трека из Soloist.
type TrackItem struct {
	URI         string      `json:"uri"`
	EntityType  string      `json:"entity_type"`
	Decorations Decorations `json:"decorations"`
}

// Decorations содержит расширенные данные об исполнителе, альбоме и названии.
type Decorations struct {
	Identity struct {
		Name string `json:"name"`
	} `json:"identity"`
	Creators []struct {
		Name string `json:"name"`
	} `json:"creators"`
	Parent struct {
		Entity struct {
			Name string `json:"name"`
			URI  string `json:"uri"`
		} `json:"entity"`
	} `json:"parent"`
	Playback struct {
		DurationMs int64 `json:"duration_ms"`
	} `json:"playback"`
}

// Position описывает текущую позицию воспроизведения трека.
type Position struct {
	PositionMs  int64   `json:"position_ms"`
	TimestampMs int64   `json:"timestamp_ms"`
	Speed       float64 `json:"speed"`
}

// PlaybackState представляет нормализованное внутреннее состояние плеера Spotify в OpenQuasar.
type PlaybackState struct {
	Status      string `json:"status"` // "idle", "playing", "paused", "buffering"
	Volume      int    `json:"volume"` // 0..100
	TrackURI    string `json:"track_uri,omitempty"`
	Title       string `json:"title,omitempty"`
	Artist      string `json:"artist,omitempty"`
	Album       string `json:"album,omitempty"`
	DurationMs  int64  `json:"duration_ms,omitempty"`
	PositionMs  int64  `json:"position_ms,omitempty"`
	IsConnected bool   `json:"is_connected"`
	IsActive    bool   `json:"is_active"`
	LoggedIn    bool   `json:"logged_in"`
}
