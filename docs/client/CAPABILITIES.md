# Client Capabilities — возможности устройств

## 1. Оригинальный Quasar

Механизм capability-системы: классы/прокси локализованы в ELF
(DeviceStateCapability, PlaybackControlCapability, AudioFilePlayerCapability,
ActivationSpotter/CommandSpotter, DirectiveSequencer, EndpointStorage,
FastCommandRequester); регистрация/подписка частично видны через
ConfigCapabilityEvents/Subscriptions (поля 236/237 QuasarMessage, EV-0006),
но ПОЛНЫЙ протокол регистрации и форматы — UNKNOWN (OQ-001/OQ-002).

Подтверждённые object id для Remoting-вызовов:

| Capability | Подтверждено |
|---|---|
| PlaybackControlCapability | object id строка; метод поле 13, enum 1/2/6/7 [EV-0010] |
| AudioFilePlayerCapability | прокси `0xa4b980`, очередь sendOrEnqueueMethod |
| DeviceStateCapability | класс/прокси локализованы; wire-формат UNKNOWN |

Каталог подтверждённых capability: `docs/capabilities/CATALOG.md`.

## 2. OpenQuasar

Capabilities объявляются в `device.hello` как `map[string]bool`:

```json
"capabilities": {
  "audio.playback": true,
  "audio.volume": true,
  "led.rgb": false,
  "device.state": true,
  "device.diagnostics": true
}
```

Семантика на сервере:

- `true` — команда из этой области маршрутизируется;
- `false` — серверная проверка известного соответствия отклонит команду
  (HTTP 422 command_unsupported) до доставки;
- отсутствие ключа — команда маршрутизируется (forward-совместимость);
  устройство само отвечает command_unsupported при необходимости.

Соответствие команда → capability: `protocol/specification/PROTOCOL.md` §4.

### Mock-клиент

`audio.volume`, `audio.playback`, `device.state` (управляемо конфигом
`capabilities`).

### Native-клиент

`device.state` и `device.diagnostics` объявляются всегда. `audio.volume` зависит от
`AudioAvailable()`, `audio.playback` от `PlaybackAvailable()`, `led.rgb`
проверяет `RGBAvailable()` с запасным `LEDAvailable()`. При наличии менеджера
плагинов клиент также объявляет его команды. Аппаратный профиль предоставляет
YASS. [Матрица проверок](../compatibility/CURRENT_STATUS.md)
