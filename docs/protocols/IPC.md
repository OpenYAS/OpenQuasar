# IPC — межпроцессное взаимодействие оригинального Quasar

Уровни достоверности и адреса — `docs/EVIDENCE_INDEX.md`. Подробный разбор:
`docs/original-quasar/02_IPC_AND_PROTOBUF.md`.

## Слои

1. **Transport** — ASIO поверх TCP и/или Unix domain sockets. Подтверждено:
   ветви подключения AsioConnector к localhost (`0xa9d754`, `0xa9d794` — порт
   через `0xa7e818` из JSON-конфигурации); MixedConnector держит отдельную
   локальную ветвь (`ILocalServer`) и сетевую. «Каждый capability — отдельный
   TCP-сервис» — НЕВЕРНО; выбор транспорта зависит от фабрики и endpoint.
2. **Framing** — `FRAMING.md` (CONFIRMED, EV-0005).
3. **Serialization** — protobuf; см. `SERIALIZATION.md` (частично CONFIRMED).

## Конфигурированные endpoint'ы [EV-0008 — как конфигурация]

`common.ipc.netImpl = asio`; список net-сервисов из `quasar.cfg`:

| Сервис | Порт | Сервис | Порт |
|---|---|---|---|
| aliced | 9875 | mediad | 9900 |
| authd | 9878 | iohub_services | 9903 |
| wifid | 9877 | audioclient | 9906 |
| updatesd | 9889 | iohub_clients | 9910 |
| glagold | 9899 | volume_manager | 9922 |

Также: networkd, syncd, firstrund, network_stats (без отдельного порта в
поставленной конфигурации). Список портов НЕ является результатом сканирования
устройства; активные listeners не проверялись (OQ-003).

Unix-сокет `/dev/keymaster_svc` относится к отдельному keymaster proxy
(basename-режим) и не переносится автоматически на capability IPC.

## Маршрутизация ответов (ConnectorChannel) [EV-0013]

`0xa9f108`: сообщение с presence request_id → поиск callback в таблице
correlation `0xa9e4ec` → совпавший callback удаляется из таблицы ДО вызова;
при отсутствии совпадения сообщение уходит общему обработчику. Во время
callback mutex таблицы отпущен, внешний mutex канала удерживается.
Псевдокод: `PSEUDOCODE/READABLE/09_incoming_message_routing.pseudo.cpp`.

## Request/response и pub/sub

- sendRequest/sendRequestSync в MixedConnector подтверждены по строкам логов
  (исходники 419/210/528/556/616) [EV-0013].
- Таблица типов сообщений, handshake, heartbeat, подписки — UNKNOWN (OQ-001).
- Diag-путь подтверждён целиком: запрос `--glagol-connections` сериализуется
  в поле **185** QuasarMessage (helper `0x798354`), ответ читается из поля
  **184** (LogMessage, `0x9b5804`), парсится JSON, печатается [EV-0006].

## Glagol (внешний WS) — отдельный интерфейс

`04_GLAGOL_AND_AUTH.md`, EV-0007. externalPort 1961 ≠ glagold 9899.
JSON, conversationToken, backend validator, close 4000. Полный envelope —
OQ-004. Реализация: `compatibility/glagol` (EXPERIMENTAL).

## OpenQuasar (для сравнения)

WebSocket `/api/v1/ws`, JSON, роли device/observer, корреляция через
`request_id` — `protocol/specification/PROTOCOL.md`. Это собственный
протокол, НЕ совместимый с ASIO.
