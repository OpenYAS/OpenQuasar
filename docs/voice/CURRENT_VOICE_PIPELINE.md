# Текущий голосовой тракт

Срез на 21 ноября 2026 года. Конфигурация находится в [clientconf.Config](../../client/pkg/clientconf/config.go), сборка провайдеров в [builder.go](../../client/internal/app/builder.go), сессия в [coordinator.go](../../client/pkg/alice/coordinator.go).

| Сценарий | Статус |
|---|---|
| Алиса TextInput и ответы на локальном WS-стенде | **CONFIRMED** программно, включая ответ AAPI на текстовый запрос. |
| UniProxy VoiceInput → ASR → ответ → TTS на физической Lite | **CONFIRMED** в прежнем прогоне с синтетической активацией и речевыми фикстурами. [Аппаратный отчёт](../audit/PRODUCTION_E2E_VALIDATION.md) |
| Естественное ключевое слово → захват → ответ | **PARTIALLY VERIFIED**. Имеются отчёт о запуске споттера на оборудовании и программные проверки, полная воспроизводимая серия естественных активаций отсутствует в текущем аудите. |
| Локальные команды и ASR через OpenQuasar Server | **CONFIRMED** в тесте приложения с тестовым HTTP-бэкендом. Рабочая конфигурация внешнего ASR требует своей проверки. |
| SpeechKit TTS | **NOT VERIFIED** на текущей физической станции. |

## Запрос и поток

- TextInput в действующем [клиенте UniProxy](../../compatibility/uniproxy/client.go) отправляется WebSocket Text как JSON `event`.
- VoiceInput отправляется WebSocket Binary с префиксом `AAPI` и protobuf `TClientMessage`. В ветке `Event` используются `Header` (поле 1) и `VoiceInput` (поле 3). `StreamControl` содержит действия `SpotterEnd` и `Close`. [Разбор полей и тесты](../audit/UNIPROXY_OUTBOUND_PROTOCOL.md)
- Микрофонный аплинк идёт по stream 1. Начало аудиокадра — 4-байтовый big-endian StreamId. Формат аплинка `audio/x-pcm;bit=16;rate=16000`, то есть PCM S16_LE 16 кГц моно.
- TTS маршрутизируется по идентификатору потока и метаданным формата. Реализация обрабатывает поддерживаемые PCM и Opus, включая Ogg, и передаёт декодированное аудио через YASS. [Сценарии и ограничения Opus](../audit/UNIPROXY_OPUS_RELIABILITY.md)
- В режиме `voice.asr_provider: openquasar-server` провайдер [ASR](../../client/pkg/asr/asr.go) отправляет PCM S16_LE 16 кГц моно на обязательный `voice.asr_url`. Для штатного маршрута укажите полный URL `POST /api/v1/asr/recognize` с адресом используемого сервера.

## Wakeword, TTS и Mute

Споттер на Go включается через `spotter.enabled` или `-spotter`. В исходниках профиля по умолчанию `alisa`, `medium` и базовый порог 0.44. Модели и параметры конфигурируются отдельно. Пользовательские слова описаны в [wakeword integration](../wakeword-integration.md). При выключенном споттере Coordinator может брать поток через прямой capture fallback.

Событие Mute отменяет активную голосовую сессию захвата и блокирует передачу PCM через споттер. Временное подавление споттера во время TTS имеет отдельный счётчик. Окончание TTS освобождает подавление, а состояние Mute сохраняется. Уровень `SPK mute` управляет динамиком независимо. Упоминание GPIO-кнопки само по себе не подтверждает физическое отключение питания микрофонов.
