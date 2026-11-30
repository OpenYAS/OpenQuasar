# Server Protocols — интерфейсы сервера

## 1. OpenQuasar Wire Protocol v1 (наш; устройства)

Полная спецификация: `protocol/specification/PROTOCOL.md`.
Точка: `GET /api/v1/ws` (WebSocket, подпротокол `openquasar.v1`).

## 2. REST API v1

Все `/api/v1/*` требуют `Authorization: Bearer <admin_key>`, кроме открытых
`health`, `version`, `ws` (аутентификация в протоколе). Тело запросов ≤16 КиБ,
ровно один JSON-документ, неизвестные поля отклоняются.

| Метод | Путь | Описание | Коды |
|---|---|---|---|
| GET | /api/v1/health | статус + devices_online | 200 |
| GET | /api/v1/version | версии сервера/протокола | 200 |
| GET | /api/v1/devices | список устройств | 200, 401 |
| GET | /api/v1/devices/{id} | карточка устройства | 200, 404 |
| GET | /api/v1/devices/{id}/state | состояние | 200, 404 |
| GET | /api/v1/devices/{id}/capabilities | capabilities | 200, 404 |
| POST | /api/v1/devices/{id}/commands | команда (см. COMMAND_ROUTING) | 200, 401, 404, 409, 422, 504 |
| GET | /api/v1/devices/{id}/commands?limit=N | история команд | 200, 404 |
| GET | /api/v1/events?since=SEQ&limit=N | события (seq > since) | 200, 401 |
| GET | /api/v1/metrics | Prometheus text | 200, 401 |

Security-заголовки всех ответов: `X-Content-Type-Options: nosniff`,
`Cache-Control: no-store`.

## 3. Observer WS

`/api/v1/ws`, первое сообщение `observe.hello` с admin-токеном (или Bearer в
upgrade-запросе): snapshot → поток `event` → ping каждые 20с; переполнение →
close 1013 resync. Пример: `examples/device-monitor`.

## 4. Оригинальные серверные интерфейсы Яндекса — НЕ реализуются

Glagol backend, UniProxy WS, AAPI — форматы UNKNOWN/частичные; для них
существует только исследовательская документация (`docs/original-quasar/05`)
и статус UNSUPPORTED в `compatibility/STATUS_MATRIX.md`. Сервер OpenQuasar
НЕ притворяется сервером Яндекса и не принимает их подключения.
