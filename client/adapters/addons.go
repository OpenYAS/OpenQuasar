package adapters

import "context"

// Действия плеера, распознаваемые из голосовых фраз пользователя.
// Дополнения (напр. Spotify) возвращают их из RouteUserQuery, ядро не знает
// о конкретном дополнении и просто исполняет действие.
const (
	AddonActionNext     = "next"
	AddonActionPrevious = "previous"
	AddonActionPause    = "pause"
	AddonActionResume   = "resume"
	AddonActionStop     = "stop"
	AddonActionRestart  = "restart"
)

// AddonState — нейтральный снимок состояния дополнения плеера для ядра
// (CLI, индикация, Glagol). Конкретные дополнения конвертируют свои
// внутренние структуры в этот формат.
type AddonState struct {
	Connected bool   `json:"connected"`
	LoggedIn  bool   `json:"logged_in"` // аккаунт привязан к дополнению (напр. Spotify)
	Active    bool   `json:"active"`    // активно ли воспроизведение на этой колонке в Spotify Connect
	Status    string `json:"status"`    // "idle" | "playing" | "paused" | "buffering"
	Volume    int    `json:"volume"`    // 0..100
	Title     string `json:"title,omitempty"`
	Artist    string `json:"artist,omitempty"`
	Album     string `json:"album,omitempty"`
	URI       string `json:"uri,omitempty"`
	DurationS int64  `json:"duration_sec,omitempty"`
}

// PlaybackAddon — контракт опционального дополнения музыкального плеера
// (Spotify Connect и т.п.). Ядро OpenQuasar (alice, control, clientcli)
// зависит только от этого интерфейса: дополнение регистрируется при старте,
// и без него клиент работает как раньше.
type PlaybackAddon interface {
	// ID — уникальный идентификатор дополнения (напр. "spotify").
	ID() string

	// Suspend реализует Voice Ducking: приглушает/приостанавливает воспроизведение
	// на время реплики ассистента. Возвращаемая функция-релиз восстанавливает
	// исходное состояние; безопасна для повторного вызова.
	Suspend() func()

	// Управление воспроизведением (PlaybackControl / TrackControl)
	Playing() (bool, error)
	Play() error
	Pause() error
	Stop() error
	Next() error
	Prev() error
	Seek(ctx context.Context, posMs int64) error
	SetVolume(vol int) error

	// State возвращает снимок состояния для отображения.
	State() AddonState

	// RouteUserQuery анализирует фразу пользователя и решает, относится ли она
	// к дополнению. Возвращает:
	//   action      — действие плеера (одна из AddonAction* констант, "" если фраза не команда);
	//   searchQuery — поисковый запрос трека ("включи Queen в спотифай" → "queen"), "" если не музыка;
	//   explicit    — true, если пользователь явно назвал дополнение ("в спотифай").
	RouteUserQuery(query string) (action, searchQuery string, explicit bool)

	// PlayQuery ищет трек по текстовому запросу и запускает его в дополнении.
	PlayQuery(ctx context.Context, query string) error
}
