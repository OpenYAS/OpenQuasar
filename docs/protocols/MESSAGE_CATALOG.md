# Message Catalog — каталог сообщений

Разделён по интерфейсам. Статус = максимум того, что доказано для сообщения.

## 1. ASIO IPC (protobuf внутри 4-байтового LE-фрейминга)

| Сообщение | Тип | Подтверждено | Статус |
|---|---|---|---|
| QuasarMessage (envelope) | wire view полей 1,182,184,185,236,237,252,253 | парсер `0x9b804e` / сериализатор `0x9b81de` | CONFIRMED (wire-типы); семантика большинства полей UNKNOWN |
| GlagolClusterSign | вложенное поле 182 | внешние схемы + локальный wire-тип | CONFIRMED (тип) / внутренняя схема UNKNOWN |
| ConfigCapabilityEvents | вложенное поле 236 | внешние схемы + wire | CONFIRMED (тип) / схема UNKNOWN |
| ConfigCapabilitySubscriptions | вложенное поле 237 | внешние схемы + wire | CONFIRMED (тип) / схема UNKNOWN |
| LogMessage | поле 184 (diag-ответ) | constructor `0x9b5804`, literal | CONFIRMED (диагностический путь) |
| debug_connections запрос | поле 185 | helper `0x798354` | CONFIRMED (диагностический путь) |
| GlagoldState.Connection | отдельное сообщение | vtable `0x0142ae48` | CONFIRMED (field 1, enum 0..3) |
| AliceCapabilityMethod (Remoting) | вызовы capabilities | EV-0010 | STRONGLY INFERRED |
| Все прочие capability-сообщения | — | не исследованы | UNKNOWN |

## 2. Glagol WebSocket (JSON, externalPort 1961)

| Сообщение | Подтверждено | Статус |
|---|---|---|
| Входящее с `conversationToken` | onMessage `0xff41c8`, литерал `0x35ec47` | CONFIRMED (поле) |
| Ответ об ошибке аутентификации | close code 4000 | CONFIRMED |
| Полный envelope команд/состояний | — | UNKNOWN (OQ-004) |
| Наблюдаемый формат {conversationToken,id,sentTime,payload} | общественные наблюдения + наша реализация | STRONGLY INFERRED (не проверено на станции) |

## 3. Диагностический CLI (maind --cli) [EV-0009]

| Ввод | Действие | Формат |
|---|---|---|
| `s` / `t` / `c` | start/toggle/cancel conversation | Remoting, вложенный VoiceInput |
| `p` / `l` / `n` / `o` | play/pause?/next/prev (playback) | Remoting поле 210, object id PlaybackControlCapability, method 13, enum 1/2/6/7 |
| `q` | текстовый запрос (со следующей строки) | legacy VinsRequest |
| `m` | (назначение не установлено; audio reader в исследованном CLI отсутствует) | UNKNOWN |
| `x` | выход | — |

## 4. OpenQuasar Wire Protocol v1 (наш протокол — полный каталог)

Полная спецификация: `protocol/specification/PROTOCOL.md`. Реализовано в
`pkg/wire`, проверено тестами и e2e.

| Тип | Направление | Назначение |
|---|---|---|
| device.hello | C→S | регистрация/аутентификация, capabilities |
| server.welcome | S→C | session_id, heartbeat interval, версии |
| state.request | S→C | запрос полного состояния |
| device.state | C→S | состояние (full/incremental) |
| device.command | S→C | команда (request_id, command, payload) |
| device.command_result | C→S | результат (ok/error + код) |
| device.heartbeat | C→S | живость |
| device.event | C→S | произвольное событие |
| device.goodbye | C→S | корректное завершение |
| server.error | S→C | протокольная ошибка |
| observe.hello | admin→S | подписка на ленту событий |
| snapshot | S→admin | снимок устройств |
| event | S→admin | событие шины |
