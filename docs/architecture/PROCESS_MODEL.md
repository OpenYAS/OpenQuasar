# Process Model — модель процессов

## 1. Оригинальный Quasar [EV-0002, EV-0003, EV-0012]

Поставка: 210 файлов, 14 ELF. Шесть крупных бинарников — побайтные копии
одного ELF (`b920dc8e…`): `quasar_client`, `maind`, `led_util`,
`metrics_collector`, `tcp_alsa_writer`, `keymaster_proxy_app`. Поведение
определяется:

1. **basename исполняемого файла** — main `0x677c34` строит таблицу из пяти
   обработчиков, диспетчер `0x12a99ea` выделяет basename после последнего `/`
   и при совпадении вызывает callback и завершает процесс;
2. **аргументами запуска** — общий dispatcher `0x00795f1c` регистрирует 13
   инструментальных ключей; группы daemon/media передаются отдельно.

`launch.json` запускает один процесс maind с набором daemon-флагов:
`--platformd --mediad --updatesd --telemetry --fluent-bitd`. Отдельные
basename-режимы (`led_util`, `metrics_collector`, `tcp_alsa_writer`,
`keymaster_proxy_app`) — утилиты того же ELF.

`quasar_launcher2` (`441fe4ca…`) — отдельный ELF (317 944 байта), launcher.

Полная карта: `docs/original-quasar/01_SYSTEM_AND_STARTUP.md`.

## 2. OpenQuasar

Один серверный процесс + N клиентских процессов (по одному на устройство).

### openquasar-server

| Компонент | Пакет | Потоки/goroutines |
|-----------|-------|-------------------|
| HTTP/WS listener | `server/internal/api` | net/http; по goroutine на соединение |
| Device session | `server/internal/session` | read-loop + writeLoop + ping на сессию |
| Registry | `server/internal/registry` | мьютекс; без фоновых горутин |
| Command router | `server/internal/commands` | ожидание в контексте вызывающего |
| Event bus | `server/internal/bus` | fan-out в горутинах подписчиков |
| Storage | `server/internal/storage` | database/sql, MaxOpenConns=1, WAL |
| Graceful shutdown | `server/cmd/openquasar-server` | signal-контекст → http.Shutdown → checkpoint |

### openquasar-client

| Компонент | Пакет | Потоки/goroutines |
|-----------|-------|-------------------|
| Session | `client/pkg/session` | Run (connect-loop) + heartbeat-loop |
| Device handler | `client/pkg/mock`, `client/pkg/native` | chaos/event-loop (mock), input-pump (native) |
| Adapters | `client/adapters` | без фоновых потоков по умолчанию |

Ограничения (конфиг): `max_ws_sessions` (256), `max_devices` (1024),
`max_body_bytes` (16 КиБ), `max_dedup_entries` (16384), event history (1000).
