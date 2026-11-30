# Events — события сервера

## Шина

`server/internal/bus`: publish → INSERT в БД (seq = AUTOINCREMENT) → кольцевая
история (1000) → fan-out подписчикам (буфер 256; переполнение → отписка с
close 1013 «resync required»).

## Типы событий

| Тип | Когда | data |
|---|---|---|
| server.started | запуск сервера | version, listen, protocol |
| server.stopped | graceful shutdown | — |
| device.online | успешный hello + attach | карточка устройства |
| device.offline | разрыв/замещение сессии | reason + карточка |
| state.updated | device.state (full/incremental) | state + карточка |
| command.sent | команда доставлена в сессию | request_id, command |
| command.completed | результат ok | request_id, result |
| command.failed | результат error / таймаут | request_id, error, code |
| device.discovered | зарезервировано (mDNS в ROADMAP) | — |

Формат строки события (REST /api/v1/events, observer):

```json
{ "seq": 42, "time": "2026-10-24T12:00:00Z", "type": "state.updated",
  "device_id": "test-speaker-001", "data": { … } }
```

## Чтение

- REST: `GET /api/v1/events?since=SEQ&limit=N` — из БД (все события,
  сохранённые сервером; лимит 10000).
- Observer WS: snapshot → события реального времени.
- Пользовательские события устройств (`device.event`) проходят в шину
  как data с полями event_type/event_data (мост в v1.x — см. roadmap).

## Пример последовательности (e2e)

`server.started → device.online → state.updated(35) → command.sent →
command.completed(50) → state.updated(50) → device.offline → device.online →
state.updated(50)` — проверяется `tests/e2e/e2e_test.go`.
