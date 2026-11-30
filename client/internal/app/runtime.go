package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"openquasar/client/pkg/wakeword"

	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/input"

	"openquasar/client/adapters"
	"openquasar/client/hardware"
	"openquasar/client/internal/control"
	"openquasar/client/internal/settings"
	"openquasar/client/pkg/alarms"
	"openquasar/client/pkg/alice"
	"openquasar/client/pkg/asiod"
	"openquasar/client/pkg/bluetooth"
	"openquasar/client/pkg/clientcli"
	"openquasar/client/pkg/cloudsync"
	"openquasar/client/pkg/device"
	"openquasar/client/pkg/media"
	"openquasar/client/pkg/multiroom"
	"openquasar/client/pkg/spotify"
	"openquasar/client/pkg/spotter"
	"openquasar/client/pkg/wifi"
	"openquasar/compatibility/cloud"
	"openquasar/compatibility/glagol"
	"openquasar/compatibility/uniproxy"
	"openquasar/sdk/ipc"
	"openquasar/sdk/plugin"
)

// Runtime является единственным владельцем жизненного цикла клиентских подсистем,
// аппаратных ресурсов, фоновых задач и слушателей.
type Runtime struct {
	opts Options
	lg   *log.Logger

	// Аппаратные ресурсы (владелец — YASS через client/hardware)
	Device        *hardware.Device
	InputHub      *input.Hub
	HAL           hal.StationHAL
	AudioAdapter  adapters.AudioAdapter
	StreamAdapter adapters.AudioStreamAdapter
	LEDAdapter    adapters.LEDAdapter

	// Сервисы управления и воспроизведения
	TimerMgr     *alarms.TimerManager
	MediaPlayer  *media.MediaPlayer
	BluetoothMgr *bluetooth.Manager
	WiFiMgr      *wifi.Manager
	MultiroomMgr *multiroom.Manager
	ASIOMux      *asiod.Multiplexer

	// Плагины и локальный шлюз SDK
	PluginMgr  *plugin.Manager
	settings   *settings.Service
	SDKGateway *ipc.Gateway

	// Устройство и облако
	Handler     device.Handler
	CloudClient cloud.OriginalYandex
	CloudMgr    *cloudsync.Manager

	// Голосовой ассистент и споттер
	AliceCoord     *alice.Coordinator
	UniProxyClient *uniproxy.Client
	SpotterEngine  *spotter.Engine

	// Spotify Soloist (дополнение, опционально)
	SpotifyMgr    *spotify.Manager
	PlaybackAddon adapters.PlaybackAddon

	// Свои слова активации (дополнение, опционально)
	WakewordSvc *wakeword.Service

	// Локальный контроль и внешние API
	ButtonCtrl *control.ButtonController
	GlagolSrv  *glagol.Server
	MDNSAdv    *glagol.Advertiser
	CLI        *clientcli.CLI

	mu     sync.Mutex
	closed bool
	cancel context.CancelFunc
}

// Close останавливает все сервисы и освобождает ресурсы.
// Таймаут обязателен: без него зависший Stop блокировал бы завершение
// навсегда (step() наследует контекст вызывающего).
func (r *Runtime) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return r.Shutdown(ctx)
}

// Shutdown корректно останавливает все фоновые подсистемы в обратном порядке
// зависимости, агрегируя ошибки. Каждый шаг — с таймаутом, чтобы зависший
// Stop не блокировал завершение процесса навсегда.
func (r *Runtime) Shutdown(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	if r.cancel != nil {
		r.cancel()
	}

	var errs []error
	step := func(name string, stop func() error) {
		done := make(chan error, 1)
		go func() { done <- stop() }()
		select {
		case err := <-done:
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", name, err))
			}
		case <-ctx.Done():
			errs = append(errs, fmt.Errorf("%s: shutdown timeout: %w", name, ctx.Err()))
		}
	}

	// 1. Остановка локального обработчика кнопок
	if r.ButtonCtrl != nil {
		step("buttons", r.ButtonCtrl.Stop)
	}

	// 1.1. Нейросетевой споттер: освобождает захват микрофона
	if r.SpotterEngine != nil {
		r.SpotterEngine.Stop()
	}

	// 1.2. Облачная синхронизация: останавливает воркеров OTA/metrics
	if r.CloudMgr != nil {
		r.CloudMgr.Stop()
	}

	// 1.3. Свои слова активации: web-панель
	if r.WakewordSvc != nil {
		step("wakeword", r.WakewordSvc.Stop)
	}

	// 2. Остановка mDNS анонсирования и Glagol API
	if r.MDNSAdv != nil {
		r.MDNSAdv.Stop()
	}
	if r.GlagolSrv != nil {
		step("glagol", r.GlagolSrv.Close)
	}

	// 3. Остановка шлюза SDK и плагинов
	if r.SDKGateway != nil {
		step("sdk-gateway", r.SDKGateway.Close)
	}
	if r.PluginMgr != nil {
		step("plugins", r.PluginMgr.Stop)
	}

	// 4. Остановка голосового ассистента и UniProxy
	if r.AliceCoord != nil {
		step("alice", r.AliceCoord.Close)
	}
	if r.UniProxyClient != nil {
		step("uniproxy", r.UniProxyClient.Close)
	}

	// 5. Остановка ASIO и Multiroom
	if r.ASIOMux != nil {
		step("asio", r.ASIOMux.Close)
	}
	if r.MultiroomMgr != nil {
		step("multiroom", r.MultiroomMgr.Close)
	}

	// 6. Остановка медиаплеера и таймеров
	if r.MediaPlayer != nil {
		step("media", r.MediaPlayer.Stop)
	}
	if r.TimerMgr != nil {
		r.TimerMgr.Close()
	}

	// 7. Освобождение аппаратного устройства: YASS закрывает HAL, хаб ввода,
	// шину событий и драйвер станции.
	if r.Device != nil {
		step("device", r.Device.Close)
	}

	return errors.Join(errs...)
}

type mediaControls struct{ player *media.MediaPlayer }

func (m mediaControls) Play() error  { return m.player.Resume() }
func (m mediaControls) Pause() error { return m.player.Pause() }
func (m mediaControls) Stop() error  { return m.player.Stop() }
func (m mediaControls) Playing() (bool, error) {
	state, _ := m.player.GetState()
	return state == media.StatePlaying, nil
}

func (m mediaControls) Next() error { return m.player.Next() }
func (m mediaControls) Prev() error { return m.player.Prev() }

var _ adapters.PlaybackControl = mediaControls{}
var _ adapters.TrackControl = mediaControls{}

type glagolBroadcastingHandler struct {
	device.Handler
	srv *glagol.Server
}

func (g *glagolBroadcastingHandler) HandleCommand(ctx context.Context, cmd string, p json.RawMessage) (json.RawMessage, bool, *device.CommandError) {
	res, ch, err := g.Handler.HandleCommand(ctx, cmd, p)
	if ch && g.srv != nil {
		g.srv.BroadcastState()
	}
	return res, ch, err
}
