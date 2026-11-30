# Server Architecture — архитектура OpenQuasar Server

## Размещение и сборка

- Бинарник: `server/cmd/openquasar-server` → `bin/openquasar-server`
- Платформы: windows/amd64, linux/amd64, linux/arm64 (`make cross`)
- Зависимости: pure-Go (gorilla/websocket, modernc sqlite, yaml) — без cgo

## Компоненты

```
                 ┌────────────────────────────────────────────┐
 REST (Bearer) ──►  api (REST+WS, security headers, metrics) │
 observer WS ────►                                            │
 device WS ──────►  session ──► registry ◄── commands (router)│
                 │                │              │            │
                 │                ▼              ▼            │
                 │             bus (events)   storage(SQLite)│
                 └────────────────────────────────────────────┘
```

- **api** (`internal/api`): mux REST `/api/v1/*`, `/api/v1/ws` (роли:
  device/observer по первому сообщению), Bearer admin, security-заголовки,
  counters/gauges запросов. statusWriter пробрасывает Hijacker для WS.
- **session** (`internal/session`): серверная сторона устройства; handshake
  hello→welcome→state.request; read/write/ping циклы; замещение сессий.
- **registry** (`internal/registry`): реестр устройств + токены (sha256,
  constant-time compare) + online-сессии; события device.online/offline.
- **commands** (`internal/commands`): Submit с таймаутом, идемпотентность
  (LRU по device_id+request_id), аудит, FailPending при разрыве.
- **bus** (`internal/bus`): pub/sub + кольцевая история; персистентные seq.
- **storage** (`internal/storage`): SQLite WAL; таблицы devices,
  device_state, events, commands (UNIQUE device_id+request_id).
- **metrics** (`internal/metrics`): Prometheus text: uptime,
  devices_registered/online (gauge), sessions/auth_failures/commands/events
  (counters), http_request_seconds (summary).

## Конфигурация

YAML (`server/config/config.example.yaml`); дефолты в `internal/config`.
Правило LAN: не-loopback `listen` требует явный `admin_key` и
(устройства в конфиге или open_registration). Пустой admin_key на loopback →
эфемерный ключ (печатается в лог, предупреждение).

## Наблюдаемые свойства

- Graceful shutdown: SIGINT/SIGTERM → http.Shutdown(grace) → закрытие сессий
  → wal_checkpoint(TRUNCATE).
- Single-writer SQLite (MaxOpenConns=1) + WAL: конкурентные читатели не
  блокируют запись.
- Ограничения: max_ws_sessions, max_devices, max_body_bytes, event_history,
  max_dedup_entries.

Сообщения: `PROTOCOLS.md`; регистрация: `DEVICE_REGISTRATION.md`;
команды: `COMMAND_ROUTING.md`; события: `EVENTS.md`; доступ: `AUTHENTICATION.md`;
границы применимости: `COMPATIBILITY.md`.
