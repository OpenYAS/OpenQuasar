// Package bus — внутри-серверный pub/sub событий с историей.
package bus

import (
	"sync"
	"time"

	"openquasar/server/internal/storage"
)

// Event — событие, публикуемое шиной. Seq присваивается при записи в БД.
type Event struct {
	Seq      int64     `json:"sequence"`
	Time     time.Time `json:"time"`
	Type     string    `json:"type"`
	DeviceID string    `json:"device_id,omitempty"`
	Data     any       `json:"data,omitempty"`
}

// Bus — шина событий: персистентная история + fan-out подписчикам.
// Медленный подписчик (переполненный буфер) отписывается с сигналом Resync.
type Bus struct {
	mu      sync.Mutex
	subs    map[chan Event]struct{}
	history []Event
	histCap int
	store   *storage.Store
}

func New(store *storage.Store, historyCap int) *Bus {
	if historyCap < 16 {
		historyCap = 16
	}
	return &Bus{subs: map[chan Event]struct{}{}, histCap: historyCap, store: store}
}

// Publish записывает событие в БД (seq), обновляет историю и рассылает
// подписчикам. Возвращает присвоенный seq.
func (b *Bus) Publish(typ, deviceID string, data any) (int64, error) {
	now := time.Now().UTC()
	seq, err := b.store.InsertEvent(now, typ, deviceID, data)
	if err != nil {
		return 0, err
	}
	ev := Event{Seq: seq, Time: now, Type: typ, DeviceID: deviceID, Data: data}
	b.mu.Lock()
	b.history = append(b.history, ev)
	if len(b.history) > b.histCap {
		b.history = b.history[len(b.history)-b.histCap:]
	}
	for ch := range b.subs {
		select {
		case ch <- ev:
		default:
			// Переполнение: закрываем канал; слушатель обязан переподключиться
			// и перечитать историю (snapshot) — сигнал "resync required".
			close(ch)
			delete(b.subs, ch)
		}
	}
	b.mu.Unlock()
	return seq, nil
}

// Subscribe возвращает канал событий и функцию отписки. Если канал будет
// закрыт шиной из-за переполнения, слушатель видит ok=false при чтении и
// обязан переподключиться.
func (b *Bus) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 256)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		if _, ok := b.subs[ch]; ok {
			delete(b.subs, ch)
			close(ch)
		}
		b.mu.Unlock()
	}
}

// LatestSeq возвращает последний присвоенный sequence в шине (или 0, если событий нет).
func (b *Bus) LatestSeq() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.history) == 0 {
		return 0
	}
	return b.history[len(b.history)-1].Seq
}

// History возвращает событие с seq > since (из памяти; БД — через storage).
func (b *Bus) History(since int64) []Event {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Event
	for _, e := range b.history {
		if e.Seq > since {
			out = append(out, e)
		}
	}
	return out
}
