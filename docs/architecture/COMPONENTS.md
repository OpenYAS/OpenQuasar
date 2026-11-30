# Components — каталог компонентов

> Исторический срез. Результаты и команды относятся к описанному окружению. [Актуальные сведения](CURRENT_ARCHITECTURE.md).

## 1. Компоненты оригинального Quasar (по данным RE)

Подробности: `docs/original-quasar/02_IPC_AND_PROTOBUF.md` (Asio, protobuf),
`03_NATIVE_CLIENT_AND_SDK.md` (SDK/keyboard), `04_GLAGOL_AND_AUTH.md` (Glagol).

| Компонент | Что подтверждено | Доказательство | Открытые вопросы |
|-----------|------------------|----------------|------------------|
| `quasar_launcher2` | отдельный ELF 317 944 байта (`441fe4ca…`) | инвентаризация | внутренности не анализировались |
| `maind` (+5 копий) | диспетчер basename/аргументов; daemon-режимы | EV-0002/0003 | — |
| Platformd / Mediad / Updatesd / Telemetry | аргументные режимы maind (launch.json) | EV-0012 | изоляция потоков не исследовалась |
| AsioConnector | ветви localhost `0xa9d754`/`0xa9d794`, порт из JSON-конфига `0xa7e818` | EV-0005, IPC_PROTOCOL.md | handshake прикладного уровня |
| AsioServer::ServerChannel | handleIncomingPayload `0xa94594`, parser-объект в `server+0x38` | IPC_PROTOCOL.md | конкретный parser (vtable не разрешён) — OQ-001 |
| AsioChannel::onReadData | использует tokenizer `0xa99dee` | EV-0005 | — |
| MixedConnector | sendRequest/sync + connect/disconnect/message handlers по строкам логов 419/210/528/556/616 | EV-0013 | таймауты/политики реконнекта |
| ConnectorChannel | routing по request_id, таблица `0xa9e4ec` | EV-0013 | — |
| QuasarMessage | wire-поля 1/182/236/237/252/253; парсер `0x9b804e`; сериализатор `0x9b81de` | EV-0006 | полная схема — OQ-002 |
| GlagolWSServer | externalPort 1961; onMessage `0xff41c8`; processToken `0xff4bb8` | EV-0007 | полный JSON envelope — OQ-004 |
| quasar_client (basename) | raw-message клиент `0x12a8340`, base64 payload через protobuf parser | EV-0003 | envelope |
| maind --cli / SDK | клавиатурный клиент `0x8febfc`, клавиши s/t/c,p/l/n/o,q,m,x; Remoting поле 210 | EV-0009/0010 | полный SDK lifecycle — OQ-005 |
| DeviceStateCapability | класс/прокси локализованы | отчёт 2026-10-22 | wire-формат state-get/subscription |
| DirectiveSequencer / EndpointStorage / FastCommandRequester | упоминаются в экспортах | внешние схемы | локализация кода |
| AudioFilePlayerCapability | прокси `0xa4b980`, sendOrEnqueueMethod | отчёт | wire envelope |
| led_util | basename-режим `0x12a9dbc`; `.led` parser `0xf01c08` | EV-0011 | полная грамматика — OQ-007 |

## 2. Компоненты OpenQuasar (наша реализация)

### Сервер

| Компонент | Путь | Ответственность |
|-----------|------|-----------------|
| api | `server/internal/api` | REST (`/api/v1/*`), WS-шлюз (`/api/v1/ws`), Bearer-аутентификация администратора, security-заголовки, метрики запросов |
| session | `server/internal/session` | серверная сторона WS-сессии устройства: handshake, read/write/ping циклы, диспетчер сообщений |
| registry | `server/internal/registry` | устройства (metadata, capabilities, состояние), токены (sha256, constant-time), online-сессии, замещение сессий |
| commands | `server/internal/commands` | маршрутизация команд: таймауты, идемпотентность request_id (LRU), аудит в БД, FailPending при разрыве |
| bus | `server/internal/bus` | pub/sub событий + кольцевая история; персистентность через storage |
| storage | `server/internal/storage` | SQLite (modernc, pure-Go): devices/device_state/events/commands |
| metrics | `server/internal/metrics` | exposition-формат Prometheus (counters/gauges/summary) |
| config | `server/internal/config` | YAML, дефолты, валидация, LAN-правило |
| teststack | `server/pkg/teststack` | стенд полного стека для e2e/примеров |
| openquasar-cli | `server/cmd/openquasar-cli` | CLI администратора (REST-клиент) |

### Клиент

| Компонент | Путь | Ответственность |
|-----------|------|-----------------|
| session | `client/pkg/session` | подключение, hello/welcome, heartbeat, диспетчер команд, backoff-реконнект, graceful goodbye |
| device | `client/pkg/device` | контракт Handler/Link/CommandError |
| clientconf | `client/pkg/clientconf` | YAML-конфигурация |
| mock | `client/pkg/mock` | программное устройство: volume/playback/track, chaos-обрывы, периодические события |
| native | `client/pkg/native` | устройство на адаптерах хоста |
| adapters | `client/adapters` | интерфейсы Audio/LED/Input/DeviceInfo/SystemState; HostInfo (read-only, кроссплатформенный), ProcState (/proc, linux); Noop-заглушки |

### Совместимость

| Компонент | Путь | Статус |
|-----------|------|--------|
| asio framing | `compatibility/ipc/asio` | CONFIRMED (фрейминг, EV-0005); payload UNKNOWN |
| glagol outbound | `compatibility/glagol` | EXPERIMENTAL (против mock-сервера; реальная станция не проверялась) |
