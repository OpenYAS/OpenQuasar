# Capability Catalog — каталог возможностей

## 1. Оригинальный Quasar: подтверждённые capability-классы

Уровень подтверждения различен; «wire» = формат сообщений.

| Capability | Локализация | Wire-формат | Статус |
|---|---|---|---|
| PlaybackControlCapability | object id в Remoting; метод 13, enum 1/2/6/7 | частично (поля EV-0010) | CONFIRMED (вызов) / STRONGLY INFERRED (семантика enum) |
| AudioFilePlayerCapability | прокси `0xa4b980`, sendOrEnqueueMethod | UNKNOWN | CONFIRMED (существование) |
| DeviceStateCapability | класс/прокси | UNKNOWN | CONFIRMED (существование) |
| ActivationSpotterCapability | класс | UNKNOWN | CONFIRMED (существование) |
| CommandSpotterCapability | класс | UNKNOWN | CONFIRMED (существование) |
| DirectiveSequencer | класс | UNKNOWN | CONFIRMED (существование) |
| EndpointStorage | класс | UNKNOWN | CONFIRMED (существование) |
| FastCommandRequester | класс | UNKNOWN | CONFIRMED (существование) |
| ConfigCapability Events/Subscriptions | поля 236/237 QuasarMessage | wire-тип подтверждён; схема UNKNOWN | CONFIRMED (тип) |
| GlagolClusterSign | поле 182 | wire-тип подтверждён | CONFIRMED (тип) |

События/команды/состояния каждой capability: после восстановления прикладного
События/команды/состояния каждой capability: после восстановления прикладного
envelope (OQ-001) — см. [research/OPEN_QUESTIONS.md](../../research/OPEN_QUESTIONS.md).

## 2. OpenQuasar: capabilities wire v1

| Capability | Команды | События устройства | Состояние |
|---|---|---|---|
| `audio.volume` | volume.set | — (state) | volume 0..100, muted |
| `audio.playback` | playback.play/pause/stop/next/prev | — (state) | playing, track{title,artist,index} |
| `device.state` | device.getState | device.event (произвольные) | полный state + extra |
| `device.diagnostics` | ping | device.event | host-информация |
| `led.rgb` | (зарезервировано; команда не входит в эталон v1) | — | — |

Объявление: `device.hello.device.capabilities: map[string]bool`.
Сервер: `false` → 422 для известного соответствия; отсутствие ключа →
маршрутизация как есть.

## 3. Таблица реализации

| Capability | Mock | Native | Сервер |
|---|---|---|---|
| audio.volume | ✔ (память) | AudioAdapter (по умолчанию недоступен) | маршрутизация+dedup |
| audio.playback | ✔ (треки) | AudioAdapter | маршрутизация+dedup |
| device.state | ✔ | ✔ (HostInfo+ProcState) | хранение+история+events |
| device.diagnostics | ✔ (pong) | ✔ (pong+host) | маршрутизация |
| led.rgb | — | LEDAdapter (по умолчанию недоступен) | маршрутиция passthrough |
