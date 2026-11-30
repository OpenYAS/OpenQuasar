# Контракт Client ↔ Server

| Категория | Ответственность |
| --- | --- |
| `client-only` | YASS, Spotter/VAD, оригинальная Алиса, локальные таймеры и медиа, доверенные Client Plugins, локальный SDK. |
| `server-optional` | Wire-регистрация, команды, состояние и события для управления станцией. |
| `server-required` | Явно настроенные серверные провайдеры и будущие AI-профили и Hybrid Plugins. |

`pkg/wire.Envelope` содержит `server_capabilities` в `server.welcome`. `Session.ServerCapabilities` возвращает копию снимка текущей сессии и очищает его при разрыве. Старый Server не меняется. `native.Device.Capabilities` публикует аппаратные признаки и активные имена команд плагинов. Дополнительные команды настроек объявляются только у Wire-обработчика daemon.

На основной ветке `server/internal/api` содержит контракт ASR, который отвечает `501 ASR_BACKEND_NOT_CONFIGURED`. `client/pkg/asr.ServerProvider` и доступный адаптер SpeechKit используются по конфигурации. Рабочий внешний TTS для Custom AI **NOT VERIFIED**. Ветка `feature/ai-gateway` с панелью и AI не объединялась и на рабочем Server не развёртывалась.

Следующий AI-адаптер принимает текст распознавания по явному профилю, уважает отмену и возвращает поток текста на ограниченный клиентский TTS. Режим Original Alice сохраняет собственную связь с UniProxy. Ответ модели не даёт полномочий на shell, аппаратуру или чтение секретов.

## Client Settings v1

Клиент объявляет `settings.v1.get` через карту capabilities в `device.hello`. Команда принимает отсутствующий или пустой payload и возвращает один [Snapshot](../../pkg/settingsapi/contract.go) в `device.command_result.result`. Он содержит `version: 1`, непрозрачную строку `revision`, массивы `settings` и `plugins`. Каждая запись плагина содержит ID, имя, версию релиза и API, статус, этап отказа и доступные команды. Настройки связаны с плагином по `plugin_id`. Для настроек ядра поле отсутствует. Значения обычных записей передаются как `value` (желаемое) и `effective` (действующее). Секретные записи не содержат значения, effective, default и варианты и имеют `write_only=true`. Через Wire у них всегда `writable=false`.

`settings.v1.apply` объявляется только при явном `settings_wire_write: true` или `-settings-wire-write`, доступном локальном хранилище и соединении `wss://` с проверкой сертификата либо `ws://` с буквальным loopback IP. В production следует использовать WSS. Клиент требует актуальную ревизию и применяет ровно один параметр в транзакции с локальной записью.

```json
{"type":"device.command","request_id":"unique-request","command":"settings.v1.apply","payload":{"id":"audio.volume_step","value":3,"if_revision":"<revision из get>"}}
```

Результат содержит `version`, `id`, текущую `revision`, `pending_restart` и `changed`. Ошибки идут в `device.command_result.error_code`: `invalid_payload`, `forbidden`, `settings_invalid_request`, `settings_invalid_value`, `settings_unknown_setting`, `settings_read_only`, `settings_revision_conflict`, `settings_apply_failed`, `settings_persist_failed`, `settings_rollback_failed`. При конфликте нужно перечитать snapshot и показать изменения пользователю. При неопределённом исходе после таймаута Server также перечитывает snapshot. Новое действие требует нового request ID. Повтор того же ID может вернуть прежний результат из Wire dedup.

Ревизия общая для локального SDK и Wire и меняется после успешной записи. Она сохраняется при reconnect того же процесса и меняется при старте нового процесса. Значение ревизии сравнивается под тем же mutex, что и запись. Настройки восстанавливаются из локального файла до подключения Wire. Wire не отправляет snapshot автоматически и не хранит его в `device.state`. Новый Server должен запрашивать состояние явно. Новый тип сообщения и изменение протокола v1 не потребовались.

### Server REST

`GET /api/v1/devices/{id}/settings` запрашивает свежий Wire Snapshot. `PUT /api/v1/devices/{id}/settings` принимает `id`, `value` и обязательную `if_revision`. Оба маршрута требуют ключ администратора. Offline даёт HTTP 409. Отсутствие discovery capability даёт 422. Запись запрещённого или секретного поля и запись без capability либо доверенного транспорта дают 403. Некорректное значение даёт 400. Конфликт ревизий даёт 409 с `settings_revision_conflict`; ошибка или таймаут клиента не возвращают HTTP 200.

Server проверяет capability и фактическое TLS/loopback-соединение Wire, независимо от заголовков прокси. При PUT он перепроверяет schema и writable в актуальном снимке. Получение снимка и отправка изменения привязаны к одному поколению сессии. Client окончательно проверяет значение, ревизию и собственную политику записи.

Пространство `settings.*` закрыто для общего Command API. Выделенный путь Router исключает settings payload/result и ошибки из Command History, Events и обычного dedup-кэша. Запоздалые ответы на внутренние Settings ID отбрасываются, а ошибки внешнего Client отображаются через стабильные коды и фиксированные сообщения. Значения секретов сохраняются только локальным write-only SDK.
