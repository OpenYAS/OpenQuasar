package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"openquasar/client/hardware"
	"openquasar/sdk/plugin"
)

// SmartButtonPlugin демонстрирует создание встраиваемого плагина с реакцией на кнопки.
type SmartButtonPlugin struct {
	env plugin.Environment
}

func (p *SmartButtonPlugin) ID() string      { return "smart_button" }
func (p *SmartButtonPlugin) Name() string    { return "Smart Button Handler" }
func (p *SmartButtonPlugin) Version() string { return "1.0.0" }

func (p *SmartButtonPlugin) Init(ctx context.Context, env plugin.Environment) error {
	p.env = env

	// Регистрируем кастомную команду, которую можно вызвать по сети
	env.RegisterCommand("smart.toggle_light", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		env.Logger().Println("[smart-plugin] Remote toggle_light command received!")
		// Мигаем подтверждающим цветом
		_ = env.LED().SetRGB(0, 255, 128)
		return json.Marshal(map[string]string{"status": "light_toggled"})
	})

	return nil
}

func (p *SmartButtonPlugin) Start(ctx context.Context) error {
	// Подписываемся на события физических кнопок через HAL
	events := p.env.Input().Events()

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-events:
				if !ok {
					return
				}
				if ev.Pressed {
					p.env.Logger().Printf("[smart-plugin] Button pressed: %s", ev.Button)
					switch ev.Button {
					case "play_pause", "action":
						// Зелёная вспышка при нажатии
						_ = p.env.LED().SetRGB(0, 255, 0)
						_ = p.env.Audio().PlayChime(ctx, "activation")
					}
				}
			}
		}
	}()

	return nil
}

func (p *SmartButtonPlugin) Stop() error {
	return nil
}

func main() {
	realHW := flag.Bool("real", false, "открыть реальное устройство через детекцию YASS (по умолчанию mock)")
	model := flag.String("model", "", "явная модель станции (station-lite, station-mini, ...)")
	flag.Parse()

	fmt.Println("=== OpenQuasar SDK Example: Smart Button Plugin ===")

	dev, err := hardware.Open(hardware.Options{Model: *model, Mock: !*realHW})
	if err != nil {
		fmt.Printf("Ошибка открытия устройства: %v\n", err)
		os.Exit(1)
	}
	defer dev.Close()

	h := dev.HAL()

	mgr := plugin.NewManager(h, nil)
	btnPlugin := &SmartButtonPlugin{}

	_ = mgr.Register(btnPlugin)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	if err := mgr.Init(ctx); err != nil {
		fmt.Printf("Init error: %v\n", err)
		return
	}
	if err := mgr.Start(ctx); err != nil {
		fmt.Printf("Start error: %v\n", err)
		return
	}
	defer mgr.Stop()

	fmt.Println("[*] Плагин запущен и слушает нажатия кнопок. Нажмите Ctrl+C для выхода.")
	<-ctx.Done()
}
