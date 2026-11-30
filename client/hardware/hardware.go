// Package hardware — единственная граница между OpenQuasar Client и YASS
// (Yandex Station SDK). Здесь открывается устройство и собираются адаптеры,
// потребляемые бизнес-логикой клиента (internal/app, internal/control,
// pkg/media, pkg/alarms и др.). Весь аппаратно-специфичный код (драйверы
// моделей, детекция, sysfs/evdev/ALSA) находится внутри YASS; OpenQuasar
// работает только с публичной поверхностью yass.Instance и yass/pkg/hal.
package hardware

import (
	"fmt"
	"log"

	"github.com/OpenYAS/yass"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/device"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/input"
)

// Options задает параметры открытия устройства.
type Options struct {
	// Model принудительно выбирает модель ("station-lite", "station-mini",
	// "station-midi", "station-max", "generic"); пусто — детекция YASS
	// (device-tree → sysfs → ALSA → generic). Псевдонимы вида "yandexmicro"
	// разрешаются через yass/pkg/device.Identify.
	Model string
	// Mock открывает встроенный mock-HAL YASS без реального железа.
	Mock bool
	// Logger получает диагностику драйверов YASS.
	Logger              *log.Logger
	LiteVolumeStatePath string
	LiteMuteStatePath   string
}

// Device владеет открытым через YASS аппаратным устройством и его хабом ввода.
type Device struct {
	inst *yass.Instance
	hal  hal.StationHAL
}

// Open открывает устройство через YASS. При Mock устройство подменяется
// встроенным mock-HAL, иначе используется детекция YASS (с явным Model,
// если задан).
func Open(opts Options) (*Device, error) {
	inst, err := yass.Open(yass.Options{
		Model:               resolveModel(opts.Model),
		Mock:                opts.Mock,
		Logger:              opts.Logger,
		LiteVolumeStatePath: opts.LiteVolumeStatePath,
		LiteMuteStatePath:   opts.LiteMuteStatePath,
	})
	if err != nil {
		return nil, fmt.Errorf("hardware: %w", err)
	}
	return &Device{inst: inst}, nil
}

// OpenMock открывает mock-устройство YASS (без реального железа).
func OpenMock(opts Options) (*Device, error) {
	opts.Mock = true
	return Open(opts)
}

// resolveModel приводит псевдонимы моделей (например, "yandexmicro") к
// каноническим идентификаторам YASS; неизвестные строки передаются как есть,
// чтобы детекция YASS вернула осмысленную ошибку.
func resolveModel(model string) string {
	if model == "" {
		return ""
	}
	if id := device.Identify(model); id != device.ModelUnknown {
		return id
	}
	return model
}

// HAL возвращает аппаратный фасад YASS. LED-контроллер дополнительно
// поддерживает именованные паттерны из .led-файлов оригинальной прошивки.
func (d *Device) HAL() hal.StationHAL {
	if d.hal == nil {
		d.hal = patternsHAL{StationHAL: d.inst.HAL(), led: WithFilePatterns(d.inst.HAL().LED())}
	}
	return d.hal
}

// patternsHAL — фасад YASS c LED-контроллером, умеющим поднимать .led-файлы
// из каталогов прошивки; остальные подсистемы делегируются без изменений.
type patternsHAL struct {
	hal.StationHAL
	led hal.LedController
}

func (p patternsHAL) LED() hal.LedController { return p.led }

// InputHub возвращает единый fan-out хаб аппаратного ввода YASS. Все
// потребители кнопок обязаны подписываться только через него — хаб является
// единственным читателем сырого потока событий.
func (d *Device) InputHub() *input.Hub { return d.inst.InputHub() }

// Capabilities возвращает проверенный дескриптор возможностей устройства.
func (d *Device) Capabilities() capability.Device { return d.inst.Capabilities() }

// Has сообщает, поддерживает ли устройство данную возможность YASS.
func (d *Device) Has(feature string) bool { return d.inst.Has(feature) }

// Model возвращает идентификатор модели устройства YASS
// ("station-lite", ..., "generic", "mock-station").
func (d *Device) Model() string { return d.inst.Capabilities().Model }

// Close освобождает все аппаратные ресурсы (HAL, хаб ввода, шину событий,
// драйвер станции). Идемпотентна.
func (d *Device) Close() error { return d.inst.Close() }
