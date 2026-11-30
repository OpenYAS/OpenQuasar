# OpenQuasar Wire Protocol v1

**Это собственный протокол проекта OpenQuasar.** Он НЕ является
восстановленным протоколом Yandex Quasar и не претендует на совместимость со
штатной прошивкой (см. `docs/compatibility/STATUS_MATRIX.md`).

- Версия протокола: **1**
- Транспорт: WebSocket, текстовые кадры JSON (UTF-8)
- Единый эндпоинт: `GET /api/v1/ws` (upgrade), подпротокол `openquasar.v1`
- Роли определяются первым сообщением: `device.hello` → устройство;
  `observe.hello` → наблюдатель (админ-консоль)
- Максимальный размер сообщения: 256 КиБ
- Время на первое сообщение после upgrade: `hello_timeout_sec` (10 с)

## 1. Структура сообщений

Каждое сообщение — один JSON-объект. Обязательное поле `type`; остальные поля
зависят от типа. Общие поля:

| Поле | Тип | Описание |
|------|-----|----------|
| `type` | string | тип сообщения (обязательно) |
| `request_id` | string | корреляция команда↔результат; генерирует отправитель |
| `protocol_version` | int | только в `device.hello` |

Неизвестные поля приёмник игнорирует (forward-совместимость внутри версии).

## 2. Устройство → Сервер

### 2.1 device.hello — регистрация/аутентификация

```json
{
  "type": "device.hello",
  "protocol_version": 1,
  "device": {
    "id": "test-speaker-001",
    "model": "openquasar-reference",
    "name": "Спальня",
    "platform": "linux",
    "firmware": "1.0.0",
    "capabilities": {
      "audio.playback": true,
      "audio.volume": true,
      "led.rgb": false,
      "device.state": true
    }
  },
  "auth": { "token": "device-token-1" }
}
```

Правила: `device.id` — 1..128 символов; `protocol_version` должен быть 1;
`auth.token` обязателен. Ошибка версии → `server.error{code:"protocol_unsupported"}`
+ close 4003 (клиент трактуется как fatal: реконнект бессмыслен).
Ошибка токена → `server.error{code:"unauthorized"}` + close 4001.

### 2.2 server.welcome — ответ сервера

```json
{
  "type": "server.welcome",
  "session_id": "sess-a1b2c3d4e5f60708",
  "server_version": "1.0.0",
  "heartbeat_interval_sec": 30,
  "server_capabilities": ["commands", "state_sync", "events", "heartbeat", "reconnect"]
}
```

Сразу после welcome сервер отправляет `state.request`.

### 2.3 state.request → device.state (полная синхронизация)

```json
{ "type": "state.request", "request_id": "state-sync-sess-..." }
```

```json
{
  "type": "device.state",
  "full": true,
  "state": {
    "volume": 35,
    "playing": false,
    "muted": false,
    "track": { "title": "...", "artist": "..." },
    "extra": { "mode": "mock" },
    "updated_at": "2026-10-24T12:00:00Z"
  }
}
```

`device.state` с `full:false` — инкрементальное обновление в любое время.
Все поля состояния опциональны; сервер хранит их без интерпретации
(кроме документированных: `volume` 0..100, `playing`/`muted` bool).

### 2.4 device.heartbeat

```json
{ "type": "device.heartbeat" }
```

Период — из welcome (по умолчанию 30 с). Любое сообщение устройства также
сбрасывает read-deadline сервера (timeout = 3×interval). Кроме того, сервер
шлёт WS-ping каждые interval/2.

### 2.5 device.command_result

```json
{
  "type": "device.command_result",
  "request_id": "req-002",
  "status": "ok",
  "result": { "volume": 50 }
}
```

Ошибка выполнения:

```json
{
  "type": "device.command_result",
  "request_id": "req-003",
  "status": "error",
  "error_code": "command_unsupported",
  "error": "mock device does not implement led.set"
}
```

### 2.6 device.event — произвольное событие устройства

```json
{ "type": "device.event", "event_type": "button.press", "event_data": { "key": "volume_up" } }
```

### 2.7 device.goodbye — корректное завершение

```json
{ "type": "device.goodbye" }
```

## 3. Сервер → Устройство

### 3.1 device.command

```json
{
  "type": "device.command",
  "request_id": "req-002",
  "command": "volume.set",
  "payload": { "volume": 50 }
}
```

Требования к устройству: ответить `device.command_result` с тем же
`request_id`. Если после выполнения изменилось состояние — отправить
`device.state` (full:false) сразу после результата.

### 3.2 server.error

```json
{ "type": "server.error", "code": "invalid_message", "message": "...", "request_id": "..." }
```

Коды: `unauthorized`, `forbidden`, `protocol_unsupported`, `invalid_message`,
`unknown_device`, `command_unsupported`, `command_timeout`, `device_offline`,
`invalid_payload`, `server_closing`, `internal`.

## 4. Команды эталонной реализации

| Команда | Payload | Требуемая capability | Результат |
|---------|---------|----------------------|-----------|
| `volume.set` | `{"volume": 0..100}` | `audio.volume` | `{"volume": N}` |
| `playback.play` | `{}` | `audio.playback` | `{"playing": true}` |
| `playback.pause` | `{}` | `audio.playback` | `{"playing": false}` |
| `playback.stop` | `{}` | `audio.playback` | `{"playing": false}` |
| `playback.next` | `{}` | `audio.playback` | `{"index": N}` |
| `playback.prev` | `{}` | `audio.playback` | `{"index": N}` |
| `device.getState` | `{}` | `device.state` | полный state |
| `ping` | `{}` | — | `{"pong": true}` |

Сервер отклоняет команду (HTTP 422) только если устройство явно объявило
требуемую capability как `false`. Неизвестные серверу команды маршрутизируются
как есть — устройство отвечает `command_unsupported`.

## 5. Идемпотентность команд

`request_id` уникален в рамках устройства. Повторная отправка `(device_id,
request_id)` возвращает кэшированный результат БЕЗ повторной доставки
устройству (LRU, `command.max_dedup_entries`, по умолчанию 16384).
Время жизни записи — до вытеснения из LRU. В полёте одновременно может быть
один запрос на `request_id`; дубликат в полёте → HTTP 409 `duplicate`.

## 6. Наблюдатель (observer)

Первое сообщение после upgrade:

```json
{ "type": "observe.hello", "auth": { "token": "<admin_key>" } }
```

(или `Authorization: Bearer <admin_key>` в заголовке upgrade-запроса).

Ответ: `snapshot` со списком устройств, затем поток `event`:

```json
{ "type": "event", "event_data": { "sequence": 42, "time": "...", "type": "state.updated", "device_id": "test-speaker-001", "data": {...} } }
```

Переполнение буфера наблюдателя → close 1013 «resync required» (переподключение
+ новый snapshot).

## 7. Типы событий шины

`server.started`, `server.stopped`, `device.online`, `device.offline`,
`state.updated`, `command.sent`, `command.completed`, `command.failed`,
`device.discovered` (зарезервировано), `discovery.error` (зарезервировано).

## 8. Реконнект

Клиент: экспоненциальный backoff (`min_backoff_sec` × multiplier до
`max_backoff_sec`) с джиттером ±25%; стабильное соединение (≥
`stable_after_sec`) сбрасывает backoff. После reconnect: hello → welcome →
state.request → полная синхронизация. Сервер замещает старую сессию устройства
(close `replaced` 4010), ожидающие команды старой сессии завершаются
`device_offline`.

## 9. WebSocket close-коды (пространство приложения 4xxx)

| Код | Значение |
|-----|----------|
| 4001 | unauthorized |
| 4003 | protocol_unsupported |
| 4008 | too many invalid messages |
| 4010 | session replaced |
| 1013 | observer resync required |

## 10. Версионирование

- Несовпадение `protocol_version` в hello → отказ (4003). Даунгрейда нет.
- Добавление новых полей — обратно совместимо (игнорируются).
- Новые типы сообщений — только в новой версии протокола (`protocol_version: 2`).

### Расширение Client Settings v1

Команды `settings.v1.get` и `settings.v1.apply` используют существующие конверты `device.command` и `device.command_result`. Старые участники продолжают работу по Wire v1. Поддержка обнаруживается по имени команды в `device.hello.device.capabilities`. [Схема, ревизия и правила подключения](../../docs/architecture/CLIENT_SERVER_CONTRACT.md#client-settings-v1)
