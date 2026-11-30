# Руководство по разработке Go-плагинов для OpenQuasar

Плагины на языке Go встраиваются непосредственно в OpenQuasar Client и имеют наивысший приоритет, нулевые накладные расходы и доступ ко всем внутренним событиям, звуковым потокам и сессиям голосового ассистента.

---

## 1. Контракт плагина (`plugin.Plugin`)

Каждый плагин обязан реализовывать интерфейс `Plugin` из пакета `openquasar/sdk/plugin`:

```go
type Plugin interface {
    ID() string
    Name() string
    Version() string
    Init(ctx context.Context, env Environment) error
    Start(ctx context.Context) error
    Stop() error
}
```

### Жизненный цикл плагина:
1. **`Register(p)`**: Регистрация экземпляра плагина в менеджере до старта сети.
2. **`Init(ctx, env)`**: Передача плагину контекста окружения `Environment`. Плагин регистрирует свои команды, подписывается на директивы и события. Здесь **нельзя** запускать долгие блокирующие операции.
3. **`Start(ctx)`**: Запуск фоновых горутин, таймеров и сетевых воркеров плагина. Контекст `ctx` отменяется при выключении клиента.
4. **`Stop()`**: Корректная остановка фоновой работы, закрытие сокетов и сброс состояния аппаратуры.

---

## 2. Окружение плагина (`Environment`)

Объект `Environment` открывает доступ ко всем уровням Станции:

### 2.1. Аппаратный уровень (HAL)
- **Управление звуком:**
  ```go
  env.Audio().SetVolume(65)
  env.Audio().PlayChime(ctx, "activation")
  env.Audio().PlayStream(ctx, pcmBytes, "audio/x-pcm;rate=48000;channels=2")
  ```
- **Управление светодиодами:**
  ```go
  env.LED().SetRGB(100, 50, 255)               // Прямой цвет RGB
  env.LED().SetState("listening")              // Семантическое состояние
  env.LED().PlayPattern("alice_listening")     // Запуск .led файла анимации
  ```
- **Экран часов:**
  ```go
  env.Display().SetText("12:45")
  ```
- **Системная информация:**
  ```go
  info := env.System().Info()   // модель, платформа, ID
  stats, _ := env.System().Stats() // uptime, loadavg, память
  ```

---

## 3. Регистрация кастомных команд Wire v1

Плагин может объявлять свои команды, которые сервер OpenQuasar и CLI смогут вызывать по сети:

```go
env.RegisterCommand("custom.equalizer", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
    var p struct {
        Bass   int `json:"bass"`
        Treble int `json:"treble"`
    }
    if err := json.Unmarshal(params, &p); err != nil {
        return nil, err
    }
    // Настраиваем аппаратный эквалайзер...
    return json.Marshal(map[string]any{"status": "ok", "bass": p.Bass})
})
```
*Зарегистрированные команды автоматически объявляются в карте `capabilities` устройства при подключении к серверу.*

---

## 4. Перехват директив Алисы и Wake-Word

Плагин может перехватывать ответы и голосовые директивы Яндекса до их выполнения:

```go
// Перехват команды выключения звука
env.OnDirective("sound_mute", func(d plugin.Directive) {
    env.Logger().Printf("Алиса попыталась выключить звук, логируем или модифицируем действие")
})

// Подписка на срабатывание ключевого слова
env.OnWakeWord(func(keyword string, confidence float32) {
    env.Logger().Printf("Услышано слово %q с уверенностью %.2f!", keyword, confidence)
})
```

---

## 5. Шина событий (Event Bus)

Плагины могут обмениваться сообщениями друг с другом или отправлять телеметрию на сервер:

```go
// Отправка кастомного события
env.EmitEvent("sensor.temperature", map[string]float64{"celsius": 24.5})

// Подписка на события
unsub := env.SubscribeEvents(func(eventType string, data any) {
    if eventType == "input.button" {
        // обработка нажатия
    }
})
defer unsub()
```
