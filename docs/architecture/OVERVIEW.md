# Architecture Overview

> Исторический срез. Результаты и команды относятся к описанному окружению. [Актуальные сведения](CURRENT_ARCHITECTURE.md).

Этот документ описывает **двe архитектуры** и строго их разделяет:

1. **Оригинальный Yandex Quasar** — что восстановлено реверс-инжинирингом
   (уровни достоверности и адреса — в `docs/EVIDENCE_INDEX.md`).
2. **OpenQuasar** — собственная реализация проекта (server + client).

Полная RE-документация оригинала: `docs/original-quasar/*.md`.

## 1. Оригинальный Yandex Quasar (по состоянию RE)

```
┌────────────────────────────── Устройство (AXG, ARM32) ──────────────────────────────┐
│                                                                                     │
│  init ──> onboot.sh/run.sh ──> launch.json                                          │
│                                    │                                                │
│                                    v                                                │
│                        maind --platformd --mediad --updatesd                        │
│                                  --telemetry --fluent-bitd                          │
│                        (один ELF; 6 имён-копий; диспетчер по basename) [EV-0002/3]  │
│                                                                                     │
│  ┌────────────────────── capability IPC (asio, protobuf) [EV-0005/6/8] ──────────┐  │
│  │  AsioServer / AsioConnector / MixedConnector (TCP + ILocalServer)            │  │
│  │  кадр: [uint32_le len][payload]; лимит 10 МиБ                                 │  │
│  │  endpoints (конфиг): aliced 9875, authd 9878, wifid 9877, updatesd 9889,      │  │
│  │  glagold 9899, mediad 9900, audioclient 9906, iohub 9903/9910, volmgr 9922    │  │
│  └───────────────────────────────────────────────────────────────────────────────┘  │
│                                                                                     │
│  GlagolWSServer: externalPort 1961 [EV-0007] ── внешние клиенты (JSON,              │
│  conversationToken, backend validator)                                             │
│                                                                                     │
│  quasar_client (basename) ── raw-message клиент 0x12a8340                          │
│  maind --cli ── SDK/keyboard клиент 0x8febfc (s/t/c, p/l/n/o, q, m, x) [EV-0009]    │
│                                                                                     │
│  ALSA/TDM/PDM аудио, spotter-модели, LED (led_util), keymaster proxy                │
└─────────────────────────────────────────────────────────────────────────────────────┘
                                        │
                                        v (TLS, авторизованные сессии; форматы
                                          облачных API в основном UNKNOWN)
                          Облачная платформа Яндекса (Vins/UniProxy/…)
```

Ключевые подтверждённые факты: см. [research/FINDINGS.md](../../research/FINDINGS.md) (F-001..F-012).

## 2. OpenQuasar (наша платформа)

```
┌──────────────────────── Admin/CLI/Dashboard ────────────────────────┐
│  openquasar-cli (REST)        examples/device-monitor (observer WS) │
└──────────────┬──────────────────────────┬───────────────────────────┘
               │ REST (Bearer admin_key)  │ WS observer
┌──────────────v──────────────────────────v───────────────────────────┐
│                     openquasar-server (Go)                          │
│  ┌─────────┐ ┌──────────┐ ┌─────────┐ ┌────────┐ ┌───────────────┐  │
│  │ api     │ │ registry │ │ command │ │ bus    │ │ storage       │  │
│  │ REST+WS │ │ devices, │ │ router  │ │ events │ │ SQLite (WAL)  │  │
│  │ auth    │ │ sessions │ │ +dedup  │ │ +hist  │ │ devices/state │  │
│  │ metrics │ │ tokens   │ │ timeouts│ │ pub/sub│ │ events/commands│ │
│  └─────────┘ └──────────┘ └─────────┘ └────────┘ └───────────────┘  │
└──────────────▲──────────────────────────────────────────────────────┘
               │ WS /api/v1/ws — OpenQuasar Wire Protocol v1 (JSON)
┌──────────────┴──────────────────────────────────────────────────────┐
│                     openquasar-client (Go)                          │
│  session: hello/welcome, heartbeat, команды, реконнект (backoff)    │
│  ┌────────────────────┐  ┌───────────────────────────────────────┐  │
│  │ mock (программный) │  │ native (адаптеры: audio/led/input/    │  │
│  │ volume/playback/   │  │ deviceinfo/sysstate; read-only старт) │  │
│  │ events/chaos       │  └───────────────────────────────────────┘  │
│  └────────────────────┘                                             │
└─────────────────────────────────────────────────────────────────────┘

compatibility/ (изолированно): asio framing (CONFIRMED), glagol outbound
(EXPERIMENTAL) — к основной шине не подключены.
```

## 3. Принципиальные различия

| Аспект | Оригинальный Quasar | OpenQuasar |
|--------|---------------------|------------|
| Транспорт IPC | ASIO TCP/Unix, protobuf, 4-байтовый LE-фрейминг [EV-0005] | WebSocket, JSON-кадры |
| Сериализация | Protobuf (QuasarMessage и ~сотни типов) [EV-0006] | JSON (wire v1) |
| Аутентификация устройств | внутренние сессии + Glagol conversationToken + backend [EV-0007] | токен устройства в hello; admin_key для REST |
| Направление подключения устройств | в основном локальные сервисы; облако инициирует доставку | устройства подключаются к серверу сами |
| Восстановление соединения | per-connector, не полностью восстановлено | экспоненциальный backoff с джиттером, полная ресинхронизация состояния |

Совместимость со штатной прошивкой **не заявляется** до закрытия OQ-001/002
(см. `docs/compatibility/STATUS_MATRIX.md`).
