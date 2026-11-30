# Compatibility Status Matrix

> Исторический срез. Результаты и команды относятся к описанному окружению. [Актуальные сведения](CURRENT_STATUS.md).

Статусы: **CONFIRMED** (доказано статически + воспроизводимо), **TESTED**
(проверено динамически на целевом объекте), **EXPERIMENTAL** (реализовано,
проверено только против mock), **UNSUPPORTED** (не реализовано/не
восстановлено).

## Адаптеры

| Адаптер | Интерфейс оригинала | Статус | Что подтверждено | Что требуется для повышения |
|---|---|---|---|---|
| `compatibility/ipc/asio` (кодек фрейминга) | ASIO tokenizer `0xa99dee` | **CONFIRMED + TESTED** (фрейминг) | формат кадра, лимит 10 МиБ, поведение неполных кадров — подтверждено статически (EV-0005) и динамически на живом порту 9899 эмулятора (EV-0017); ответ glagold разобран токенизатором | — |
| использование asio-кодека против реального maind | прикладной protobuf | **EXPERIMENTAL** | кадры корректно принимаются и возвращаются live glagold (порт 9899); получен ответ с тегами QuasarMessage 252 (IP) и 253 (varint 82) (EV-0017) | полная схема QuasarMessage для управления остальными сервисами |
| `compatibility/glagol` (outbound WS-клиент) | GlagolWSServer externalPort 1961, conversationToken | **CONFIRMED + TESTED** (handshake & rejection) / **EXPERIMENTAL** (полное управление) | TLS handshake, WebSocket 101, процесс валидации токена с кодом `close 4000: Invalid token` проверены на живом Glagol 1961 эмулятора (EV-0016) | получение валидного conversationToken для сквозного управления медиа |
| `compatibility/glagol` (Glagol Server — порт 1961) | GlagolWSServer (замена на колонке) | **CONFIRMED + TESTED** | Сервер поднят на порту 1961 в OpenQuasar Client вместо остановленного maind; приняты оригинальные команды Яндекса (softwareVersion, setVolume 72%, play); аппаратная громкость ALSA amixer установлена в 72% и 28%; двусторонняя синхронизация с OpenQuasar Server проверена (EV-0019) | — |
| Local IPC Adapter (подключение к aliced/glagold/… 9875..9922) | ASIO net-сервисы | **CONFIRMED** (активные сокеты) / **UNSUPPORTED** (управление) | порты aliced (9875), wifid (9877), authd (9878), audioclient (9906), iohub (9903/9910), glagold (9899) подтверждены как активные на PID 1301/1632 (EV-0015) | прикладной envelope для каждого сервиса |
| Audio Capability Adapter | AudioFilePlayer / PlaybackControl | **UNSUPPORTED** | классы локализованы; enum playback подтверждён частично | envelope + безопасный тест на устройстве |
| Device State Adapter | DeviceStateCapability | **UNSUPPORTED** | класс локализован | wire-формат state-get/subscription |
| Diagnostic Adapter | --glagol-connections путь | **CONFIRMED + TESTED** | штатный бинарник через ADB успешно возвращает `stats.websocket_is_active: true` через glagold 9899 | самостоятельная реализация без штатного maind |

## Совместимость компонентов OpenQuasar

| Пара | Статус | Доказательство |
|---|---|---|
| OpenQuasar Server ↔ OpenQuasar Client (mock) | **CONFIRMED + TESTED** | unit, e2e 13 шагов, live smoke (отдельные процессы) |
| OpenQuasar Server ↔ OpenQuasar Client (native, ARM64 на живом эмуляторе Станции Лайт) | **CONFIRMED + TESTED** | процесс /data/openquasar-client запущен внутри эмулятора, передал системное состояние (/proc) и отработал команды сервера (EV-0018) |
| OpenQuasar Client ↔ штатная колонка (maind ASIO) | **EXPERIMENTAL** (фрейминг доказан и проверен на сокете 9899) | — |
| OpenQuasar Client ↔ штатная станция (Glagol WS 1961) | **CONFIRMED + TESTED** (handshake и закрытие 4000) | проверено живым тестом против эмулятора |
| OpenQuasar Client (как замена Quasar на колонке) ↔ локальные клиенты Яндекса (Glagol 1961) | **CONFIRMED + TESTED** | запущен на эмуляторе без maind, принимает команды Glagol, регулирует ALSA звук, анонсирует mDNS _yandexio._tcp (EV-0019) |
| OpenQuasar Client ↔ облачные сервисы Яндекса (quasar.yandex.net, scbh.yandex.net, clck.yandex.net) | **CONFIRMED + TESTED** | фоновый cloudsync.Manager выполняет /generate_204 (EV-0021), /ping (EV-0022), /check_updates (EV-0023), /quasar_metrics/write/batch (EV-0024), /get_sync_info (EV-0025) с авто-обнаружением токенов из account_storage.dat и облачной проверкой токенов Glagol |
| OpenQuasar Server ↔ облачные протоколы Яндекса | **CONFIRMED + TESTED** (Proxy) | обработка /ping, /generate_204, /check_updates, /quasar_metrics, /get_sync_info в режимах upstream/local/hybrid |

## Что НЕ является совместимостью

- Прохождение mock-теста glagol-клиента ≠ работа с реальной станцией.
- Наличие порта 1961/9899 в конфигурации ≠ открытый listener на устройстве.
- Совпадение wire-тегов QuasarMessage с внешними схемами ≠ полная схема.
