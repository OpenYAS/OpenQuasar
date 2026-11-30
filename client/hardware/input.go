package hardware

import (
	"context"

	"github.com/OpenYAS/yass/pkg/input"

	"openquasar/client/adapters"
)

// InputAdapter реализует adapters.InputAdapter поверх fan-out хаба ввода YASS.
// События hal.InputEvent транслируются в бизнес-событие клиента; хаб остается
// единственным читателем сырого потока железа, медленные подписчики отключаются
// по переполнению самим YASS (input.ErrOverflow).
type InputAdapter struct {
	hub *input.Hub
}

// NewInputAdapter собирает адаптер ввода над хабом YASS.
func NewInputAdapter(hub *input.Hub) *InputAdapter {
	return &InputAdapter{hub: hub}
}

// InputAvailable сообщает о наличии источника ввода.
func (a *InputAdapter) InputAvailable() bool { return a.hub != nil }

// MicMuteState возвращает состояние аппаратного тумблера Mic Mute и признак
// того, что это состояние достоверно подтверждено железом (known=true).
func (a *InputAdapter) MicMuteState() (muted bool, known bool) {
	if a.hub == nil {
		return false, false
	}
	return a.hub.MicMuteState()
}

// Events возвращает канал событий ввода (без привязки к контексту).
func (a *InputAdapter) Events() (<-chan adapters.InputEvent, error) {
	return a.EventsContext(context.Background())
}

// EventsContext подписывается на хаб YASS и пересылает события до завершения
// контекста. Подписка освобождается автоматически.
func (a *InputAdapter) EventsContext(ctx context.Context) (<-chan adapters.InputEvent, error) {
	if a.hub == nil {
		return nil, adapters.ErrUnavailable
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sub, err := a.hub.Subscribe(ctx)
	if err != nil {
		return nil, mapErr(err)
	}
	out := make(chan adapters.InputEvent, 16)
	go func() {
		defer close(out)
		defer sub.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-sub.Events:
				if !ok {
					return
				}
				select {
				case <-ctx.Done():
					return
				case out <- adapters.InputEvent{
					Key:     ev.Button,
					Pressed: ev.Pressed,
					Time:    ev.Time.UnixNano(),
				}:
				}
			}
		}
	}()
	return out, nil
}
