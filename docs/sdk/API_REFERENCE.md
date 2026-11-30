# Справочник API (API Reference) — OpenQuasar Station SDK

---

## 1. Аппаратный слой: `yass/pkg/hal` (YASS)

Аппаратные контракты предоставляет внешний SDK **YASS** (модуль `yass`,
см. `replace` в `go.mod` и `client/hardware` — граница адаптации в OpenQuasar).
Драйверы моделей, детекция железа и доступ к sysfs/evdev/ALSA находятся внутри
YASS и напрямую не импортируются. Ниже — действующая поверхность `hal.StationHAL`.

### Интерфейс `StationHAL`
Корневой объект доступа ко всем подсистемам конкретной аппаратной платформы:
- `ID() string` — идентификатор платформы (`"station-lite"`, `"station-mini"`, `"station-midi"`, `"station-max"`, `"generic"`).
- `Platform() string` — заводской идентификатор ядра (`"yandexmicro"`, `"cucumber"`, etc.).
- `Name() string` — человекочитаемое наименование модели.
- `Audio() AudioController` — контроллер звука.
- `LED() LedController` — контроллер светодиодов и анимаций.
- `Input() InputController` — контроллер кнопок и переключателей.
- `Display() DisplayController` — контроллер LED-экранов и матриц часов.
- `System() SystemController` — паспортные данные и метрики ОС.
- `Close() error` — безопасное закрытие и освобождение аппаратных ресурсов.

### Интерфейс `AudioController`
- `Volume() (int, error)` — текущая громкость звука (0..100%).
- `SetVolume(vol int) error` — установка громкости звука (0..100%).
- `IsMuted() (bool, error)` — проверка аппаратного/программного отключения звука.
- `SetMuted(muted bool) error` — управление отключением звука.
- `PlayStream(ctx context.Context, pcmData []byte, format string) error` — воспроизведение сырого аудиопотока через ALSA.
- `StopPlayback() error` — немедленная остановка активного воспроизведения.
- `PlayChime(ctx context.Context, name string) error` — воспроизведение системного сигнала (`"activation"`, `"cancel"`, `"error"`).
- `StartCapture(ctx context.Context, sampleRate, channels int) (io.ReadCloser, error)` — захват звука с микрофонного массива.

### Интерфейс `LedController`
- `SetRGB(r, g, b uint8) error` — прямое включение цвета RGB на всех светодиодах.
- `SetState(state string) error` — семантическое состояние (`"listening"`, `"thinking"`, `"speaking"`, `"muted"`, `"volume"`, `"error"`, `"off"`).
- `PlayPattern(name string) error` — запуск именованной анимации из каталога `.led`.
- `PlayPatternData(ctx context.Context, data string) error` — воспроизведение текста анимации `.led` в фоновом режиме.
- `Stop() error` — выключение подсветки и остановка анимации.

### Интерфейс `InputController`
- `Events() <-chan InputEvent` — канал потока событий нажатия кнопок.
- `IsMicMuted() bool` — физическое положение тумблера отключения микрофона.

### Интерфейс `DisplayController`
- `SetText(text string) error` — вывод текстовой строки или времени на LED-экран.
- `Clear() error` — очистка экрана.
- `IsAvailable() bool` — проверка физического наличия экрана на устройстве.

---

## 2. Пакет `sdk/plugin`

### Интерфейс `Plugin`
- `ID() string` — уникальный строковый ключ плагина.
- `Name() string` — отображаемое название.
- `Version() string` — версия плагина.
- `Init(ctx context.Context, env Environment) error` — первичная инициализация и регистрация перехватчиков.
- `Start(ctx context.Context) error` — запуск фоновых задач.
- `Stop() error` — завершение работы.

### Интерфейс `Environment`
- `HAL() hal.StationHAL` — доступ к аппаратным контроллерам.
- `RegisterCommand(name string, handler CommandHandler)` — регистрация команды Wire v1.
- `OnDirective(name string, handler DirectiveHandler)` — перехват голосовых директив Vins.
- `OnWakeWord(handler WakeWordHandler)` — перехват срабатывания ключевого слова.
- `EmitEvent(eventType string, data any) error` — отправка события в шину.
- `SubscribeEvents(handler EventHandler) (unsub func())` — подписка на события шины.
- `Logger() *log.Logger` — структурированный логгер плагина.

---

## 3. Пакет `sdk/ipc` (REST API Gateway)

| Метод | Эндпоинт | Тело запроса | Ответ | Описание |
| :--- | :--- | :--- | :--- | :--- |
| `GET` | `/api/v1/system/info` | — | `SystemInfo` | Паспортные данные Станции |
| `GET` | `/api/v1/system/stats` | — | `SystemStats` | Нагрузка CPU, Uptime, память |
| `GET` | `/api/v1/audio/volume` | — | `{"volume":N, "muted":bool}` | Текущая громкость |
| `POST` | `/api/v1/audio/volume` | `{"volume":N, "muted":bool}` | `{"status":"ok"}` | Установка громкости |
| `POST` | `/api/v1/audio/chime` | `{"chime":"activation"}` | `{"status":"ok"}` | Воспроизведение звукового сигнала |
| `POST` | `/api/v1/led/color` | `{"r":N, "g":N, "b":N}` | `{"status":"ok"}` | Установка RGB цвета |
| `POST` | `/api/v1/led/state` | `{"state":"listening"}` | `{"status":"ok"}` | Установка состояния подсветки |
| `POST` | `/api/v1/led/pattern` | `{"name":"..."} / {"data":"..."}` | `{"status":"ok"}` | Запуск анимации `.led` |
| `POST` | `/api/v1/display/text` | `{"text":"12:00"}` | `{"status":"ok"}` | Вывод текста на часы |
| `GET` | `/api/v1/input/events` | — | SSE stream (`text/event-stream`) | Стриминг нажатий кнопок |
| `POST` | `/api/v1/command` | `{"command":"...", "params":{}}` | JSON | Вызов команды плагина |
| `GET` | `/api/v1/plugins` | — | Инвентаризация плагинов и команд | Статусы и этапы отказа |
| `GET` | `/api/v1/settings` | — | `{"settings":[...]}` | Схемы, значения и ожидаемый перезапуск |
| `PUT` | `/api/v1/settings` | `{"id":"audio.volume_step","value":3}` | `{"pending_restart":false}` | Проверка, применение и сохранение настройки |

[Поля схемы настроек и ограничения доступа](../architecture/CLIENT_CONFIGURATION.md)
