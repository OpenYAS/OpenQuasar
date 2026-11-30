# OpenQuasar Compatibility Matrix

> Исторический срез. Таблица совместимости зафиксирована по результатам стенда EV-0005..0025; актуальные статусы реализации собраны в [текущей матрице](../compatibility/CURRENT_STATUS.md).

Совместимость измеряется исключительно на основе воспроизводимых тестов и фикстур с работающего оригинального устройства/стенда.

## Классификация доказательств (Evidence)
- **Observed**: снято непосредственно с работающего оригинала в стенде StationEmu/дампа, зафиксировано в фикстуре (`protocol/fixtures/compat/`) с идентификатором EV-xxxx.
- **Inferred**: выведено логически из анализа бинарников (`ANALYSIS/literal_refs.json`, RVA) и конфигураций (`quasar.cfg`, `launch.json`), подтверждено тестом на согласованность.
- **Unknown**: поведение оригинала неизвестно / не подтверждено фикстурой. Догадки запрещены, поля не изобретаются.

> **Правило подсчёта**: процент полноты совместимости рассчитывается **строго по Observed**.

---

## Уровень 1: Device-facing HTTP/RPC API (Облачные эндпоинты прошивки)

Реализация: пакет `openquasar/compatibility/cloud` (`OriginalYandex`, `Client`, `Proxy`).

| Эндпоинт / Метод | Описание | Ожидаемый ответ | Evidence | Фикстура | Тест OpenQuasar | Статус |
|---|---|---|---|---|---|---|
| `GET /generate_204` (`scbh.yandex.net`) | Проверка связности сети и синхронизация времени | HTTP 204 No Content | **Observed** (EV-0021) | `protocol/fixtures/compat/http/generate_204.json` | `TestClientGenerate204`, `TestLiveGenerate204AgainstYandex`, `TestProxyLocalAndHybridModes` | Совместимо (клиент и прокси) |
| `GET /ping` (`quasar.yandex.net`) | Проверка доступности бэкенда | HTTP 200 OK `rs_weight=1\n` | **Observed** (EV-0022) | `protocol/fixtures/compat/http/ping.txt` | `TestClientPing`, `TestLivePingAgainstYandex`, `TestProxyLocalAndHybridModes` | Совместимо (клиент и прокси) |
| `GET /check_updates` (`quasar.yandex.net`) | Запрос обновлений прошивки от `updatesd` | HTTP 200 OK `{"hasUpdate":false}` | **Observed** (EV-0023) | `protocol/fixtures/compat/http/check_updates_response.json` | `TestClientCheckUpdates`, `TestLiveCheckUpdatesAgainstYandex`, `TestProxyLocalAndHybridModes` | Совместимо (клиент и прокси) |
| `POST /quasar_metrics/write/batch` (`clck.yandex.net`) | Сброс телеметрии `clickdaemon` / `fluent-bitd` | HTTP 200 OK `\nOK` | **Observed** (EV-0024) | `protocol/fixtures/compat/http/metrics_batch_response.txt` | `TestClientSendMetrics`, `TestProxyLocalAndHybridModes` | Совместимо (клиент и прокси) |
| `GET /get_sync_info` (`quasar.yandex.net`) | Синхронизация системного конфига (`sync_endpoint.cpp`) | HTTP 200 `{"status":"ok",...}` (403/429 без авторизации) | **Observed** (EV-0025) | `protocol/fixtures/compat/http/sync_info_observed.json` | `TestClientGetSyncInfo`, `TestLiveGetSyncInfoWithAccountStorage`, `TestProxyLocalAndHybridModes` | Совместимо (клиент и прокси) |
| `POST /allow_update` / `/confirm_update` | Подтверждение этапов применения OTA | HTTP 200 JSON | **Inferred** (RVA 0x13e03ee, 0x13e056a) | — | `TestProxyLocalAndHybridModes` | В планах |
| `POST /auth/token` (authd) | Обмен токена авторизации (Passport) | JSON токен сессии | **Inferred** (quasar.cfg codeUrl, passportUrl) | — | — | В планах |
| `WSS /uniProxyUrl` (aliced) | Голосовой WebSocket Uniproxy | Protobuf / Бинарный | **Inferred** (quasar.cfg aliced.uniProxyUrl) | — | — | В планах |
| `TCP/TLS /arpc_server_url` | ARPC клиент (порт 443) | Двусторонний RPC | **Inferred** (quasar.cfg arpc_client.server_url) | — | — | В планах |

*Уровень 1: Observed 5 / Inferred 4 / Unknown 0 (Полнота: 55.6%)*

---

## Уровень 2: Локальный Glagol API (WSS на порту 1961 и mDNS)

Реализация: пакет `openquasar/compatibility/glagol` (`Client`, `Server`, `Advertiser`, `Backend`).

| Компонент / Операция | Описание | Evidence | Фикстура | Тест OpenQuasar | Статус |
|---|---|---|---|---|---|
| mDNS объявление `_yandexio._tcp` | Анонс сервиса в локальной сети (порт 1961, TXT записи) | **Observed** (quasar.cfg, mdns.go) | `protocol/fixtures/compat/README.md` | `TestMDNSServiceInfoAndPacket` | Совместимо (сервер) |
| WSS TLS Handshake (порт 1961) | Подключение по TLS с self-signed сертификатом | **Observed** (EV-0016) | `protocol/fixtures/compat/README.md` | `TestUntrustedTLSRejected`, `TestWrongTLSHostnameRejected` | Совместимо (клиент) |
| Аутентификация Glagol (токен) | Отклонение невалидного токена кодом `4000: Invalid token` | **Observed** (EV-0016) | `protocol/fixtures/compat/glagol/rejection_4000.json` | `TestRejectedTokenNeverConnected`, `TestGlagolServerTokenRejection`, `TestLiveGlagolConnection` | Совместимо (клиент и сервер) |
| Команда `softwareVersion` | Запрос версии ПО прошивки через Glagol (read-only) | **Observed** (EV-0019) | `protocol/fixtures/compat/glagol/software_version_cmd.json` | `TestGlagolServerLifecycleAndCommands`, `TestClientReadOnlyOperations` | Совместимо (клиент и сервер) |
| Команда `setVolume` | Установка громкости (0.0 .. 1.0) | **Observed** (EV-0019) | `protocol/fixtures/compat/glagol/set_volume_cmd.json` | `TestGlagolServerLifecycleAndCommands` | Совместимо (сервер) |
| Команда `play` / `pause` / `stop` | Управление воспроизведением | **Observed** (EV-0019) | `protocol/fixtures/compat/glagol/state_broadcast.json` | `TestGlagolServerLifecycleAndCommands` | Совместимо (сервер) |
| Рассылка состояния (State Broadcast) | Уведомление клиентов об изменении состояния | **Observed** (EV-0019) | `protocol/fixtures/compat/glagol/state_broadcast.json` | `TestGlagolServerStateBroadcast` | Совместимо (сервер) |
| GlagoldState.Connection | Protobuf состояние (поле 1, enum 0..3) | **Inferred** (EV-0017) | — | `pkg/wire` | Частично |

*Уровень 2: Observed 7 / Inferred 1 / Unknown 0 (Полнота: 87.5%)*

---

## Уровень 3: Локальный IPC между процессами Quasar (ASIO 9875..9922)

Реализация: пакет `openquasar/compatibility/ipc/asio` (`Tokenizer`, `Frame`, `Client`, `Server`, `QuasarMessage`).

| Сервис / Порт | Назначение / Framing | Evidence | Фикстура | Тест OpenQuasar | Статус |
|---|---|---|---|---|---|
| Framing кодек (порт 9899 glagold) | 4-байтный LE заголовок длины (`0xa99dee` limit 10MiB) | **Observed** (EV-0005, EV-0017) | `protocol/fixtures/compat/ipc/glagold_frame.json` | `TestRoundTrip`, `TestTwoFramesOneBuffer`, `TestLimitMatchesOriginal`, `TestFramingGoldenVectorsWithRustClient`, `FuzzAsioFraming`, `TestServerRejectsOversized` | Совместимо (клиент и сервер) |
| QuasarMessage Envelope | Поля 1, 182, 236, 237, 252 (IP nested), 253 (state_code) + Unknown Fields | **Observed** (EV-0006, EV-0017) | `protocol/fixtures/compat/ipc/glagold_frame.json` | `TestQuasarMessageRoundTrip`, `TestObservedGlagoldFrameDecode`, `FuzzQuasarMessageUnmarshal` | Совместимо |
| Поэтапная замена сервиса (`telemetry`) | Независимый сервис openquasar-telemetry под супервизором quasar_launcher2 | **Observed** (EV-0026) | `protocol/fixtures/compat/http/metrics_batch_response.txt` | Живой запуск в StationEmu (PID 14753, respawns=1) | Совместимо |
| Поле 185 (DiscoveryRequest) | Ручной запрос байтов `\xca\x0b\x02\x42\x00` | Unknown | — | `TestQuasarDiagQueryDisabled` | Не поддерживается (clean-room) |
| aliced (порт 9875) | ASIO IPC к голосовому демону | **Inferred** (quasar.cfg Aliced.Port 9875) | — | — | Inferred |
| wifid (порт 9877) | ASIO IPC к сетевому демону | **Inferred** (quasar.cfg Wifid.Port 9877) | — | — | Inferred |
| authd (порт 9878) | ASIO IPC к демону аутентификации | **Inferred** (quasar.cfg Authd.Port 9878) | — | — | Inferred |
| audioclient (порт 9906) | ASIO IPC к аудиоплееру | **Inferred** (quasar.cfg AudioClient.Port 9906) | — | — | Inferred |
| iohub (порты 9903, 9910) | ASIO IPC к демону ввода-вывода / кнопок | **Observed** (EV-0015) | — | `TestServerClientCommunication` | Частично |

*Уровень 3: Observed 4 / Inferred 4 / Unknown 1 (Полнота: 44.4%)*

---

## Сводная статистика покрытия

| Уровень | Всего элементов | Observed | Inferred | Unknown | Полнота (Observed %) |
|---|---|---|---|---|---|
| 1. Device-facing HTTP/RPC | 9 | 5 | 4 | 0 | 55.6% |
| 2. Локальный Glagol API | 8 | 7 | 1 | 0 | 87.5% |
| 3. Локальный IPC Quasar | 9 | 4 | 4 | 1 | 44.4% |
| **ИТОГО** | **26** | **16** | **9** | **1** | **61.5%** |
