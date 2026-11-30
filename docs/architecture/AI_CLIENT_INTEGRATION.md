# Контракт интеграции OpenQuasar Client с AI Gateway

Клиент обращается к AI Gateway, когда выбран серверный голосовой профиль. Original Alice использует UniProxy, а локальный профиль использует настроенные ASR и TTS. Отдельные настройки и границы режимов описаны в [голосовых профилях](../../deployments/voice-profiles/README.md).

## 2. Обнаружение возможностей (Capability Discovery)

При подключении к серверу клиент опрашивает открытый эндпоинт (без авторизации):

```http
GET /api/v1/capabilities HTTP/1.1
Host: <server_ip>:8080
```

### Пример ответа сервера:
```json
{
  "server_version": "1.0.0",
  "wire_protocol": "openquasar.v1",
  "wire_version": 1,
  "ai": {
    "enabled": true,
    "chat": true,
    "streaming": true,
    "models": true,
    "profiles": true,
    "sessions": true,
    "tracing": true,
    "default_profile": "fast"
  },
  "plugins": {
    "enabled": true,
    "sandbox": "isolated_disabled"
  },
  "asr": {
    "server_configured": false,
    "status": "not_configured"
  },
  "tts": {
    "server_configured": false,
    "status": "not_configured"
  }
}
```

### Логика клиента:
- Если `ai.enabled == true` и `ai.chat == true` — AI Gateway доступен.
- Если сервер недоступен (network error / timeout) или `ai.enabled == false` — клиент работает в автономном режиме без попыток вызова `/api/v1/ai/*`.

---

## 3. Авторизация запросов устройства

Все вызовы клиента к AI Gateway авторизуются связкой **Device Token** и заголовка **`X-Device-ID`**:

```http
Authorization: Bearer <device_token_from_registry>
X-Device-ID: <device_id>
```

Где `device_token_from_registry` — токен, выданный при регистрации колонки или заданный в `auth.devices`.

---

## 4. Синхронный запрос (`POST /api/v1/ai/chat`)

Используется для простых запросов или когда клиент буферизует полный ответ перед синтезом речи (TTS).

### Запрос:
```http
POST /api/v1/ai/chat HTTP/1.1
Host: <server_ip>:8080
Authorization: Bearer <device_token>
X-Device-ID: station-lite-01
Content-Type: application/json

{
  "profile_id": "fast",
  "session_id": "sess_optional_id",
  "messages": [
    {
      "role": "user",
      "content": "Сколько лететь до Юпитера?"
    }
  ]
}
```

### Ответ (200 OK):
```json
{
  "response": {
    "id": "chatcmpl-xyz",
    "model": "gpt-4o-mini",
    "content": "Полет до Юпитера занимает от пяти до восьми лет в зависимости от траектории.",
    "finish_reason": "stop",
    "usage": {
      "prompt_tokens": 18,
      "completion_tokens": 22,
      "total_tokens": 40
    }
  },
  "trace": {
    "request_id": "req_abc123",
    "privacy_route": "external_cloud",
    "duration_ms": 420,
    "model": "gpt-4o-mini",
    "provider": "openai_cloud"
  }
}
```

---

## 5. Потоковый запрос через SSE (`POST /api/v1/ai/chat/stream`)

Рекомендуемый метод для интерактивного голосового диалога: Станция может начинать синтез первого предложения (TTS) сразу после получения первых токенов, минимизируя воспринимаемую пользователем паузу.

### Запрос:
```http
POST /api/v1/ai/chat/stream HTTP/1.1
Host: <server_ip>:8080
Authorization: Bearer <device_token>
X-Device-ID: station-lite-01
Content-Type: application/json
Accept: text/event-stream

{
  "profile_id": "fast",
  "session_id": "sess_optional_id",
  "messages": [
    {
      "role": "user",
      "content": "Расскажи короткую шутку"
    }
  ]
}
```

### Формат потока SSE:
```http
HTTP/1.1 200 OK
Content-Type: text/event-stream
Cache-Control: no-cache, no-transform
Connection: keep-alive
X-Accel-Buffering: no

event: chunk
data: {"delta":"Почему "}

event: chunk
data: {"delta":"программисты "}

event: chunk
data: {"delta":"любят тёмную "}

event: chunk
data: {"delta":"тему? "}

event: chunk
data: {"delta":"Потому что свет притягивает баги!"}

event: done
data: {"done":true,"finish_reason":"stop","usage":{"prompt_tokens":12,"completion_tokens":15,"total_tokens":27},"request_id":"req_8a7f21b"}
```

### Событие ошибки в потоке:
Если во время генерации произошёл сбой апстрима:
```http
event: error
data: {"error":"upstream provider rate limit exceeded"}
```

### Отмена потока:
Если пользователь нажал аппаратную кнопку «Mute», перебил ассистента или сработал Spotter («Алиса, стоп!») — клиент просто **закрывает HTTP-соединение** (или отменяет `context.Context` в Go). Сервер немедленно прерывает обращение к LLM и освобождает слот семафора.

---

## 6. Управление диалоговыми сессиями

1. **Многошаговый контекст:**
   - Если клиент передаёт `session_id`, сервер сохраняет историю сообщений в оперативной памяти и учитывает контекст беседы на следующих репликах.
   - Если `session_id` пустой, сервер создаёт новую сессию и возвращает её в трейсе.
2. **Очистка контекста:**
   - Сброс темы диалога («Алиса, забудь контекст» / «Начнём заново»):
     ```http
     DELETE /api/v1/ai/sessions/{session_id} HTTP/1.1
     Authorization: Bearer <device_token>
     X-Device-ID: station-lite-01
     ```

---

## 7. Ошибки и будущая политика голосового маршрута

Текстовый адаптер возвращает ошибку вызывающему коду. Таблица описывает варианты поведения будущего голосового интерфейса. Передача уже полученного текста другому провайдеру должна быть отдельно разрешена пользователем.

| HTTP-код | Код ошибки | Значение | Действие клиента |
|---|---|---|---|
| **401** | `UNAUTHORIZED` | Неверный токен устройства | Повторить регистрацию / сообщить в лог |
| **404** | `PROFILE_NOT_FOUND` | Профиль ассистента не найден | Использовать `default_profile` или откат на Алису |
| **404** | `SESSION_NOT_FOUND` | Сессия недоступна устройству | Выбрать новый ID или создать новую сессию |
| **429** | `RATE_LIMITED` | Превышен лимит запросов | Сказать короткое «Сервер занят, попробуйте чуть позже» |
| **503** | `AI_GATEWAY_DISABLED` | ИИ на сервере выключен | Бесшовный откат на штатную Алису / локальный ассистент |
| **502 / 504** | `UPSTREAM_ERROR` | Ошибка OpenAI/Ollama | Откат на штатную Алису |

---

## 8. Assistant Router

Укажи `voice.ai_url` в локальном YAML. Credentials берутся из уже настроенной регистрации OpenQuasar. Выбор маршрута выполняется через Client Settings. `assistant.mode` принимает `original_alice` (по умолчанию), `custom_ai`, `hybrid` и `local_commands`. Capability discovery проверяет доступность выбранного маршрута. Hybrid дополнительно обслуживает явно адресованный Spotify поисковый запрос через активное дополнение.

Coordinator распознаёт точные формы команд остановки, громкости, транспорта, времени и ограниченного таймера. Явно назначенные администратором фразы в `voice.plugin_phrases` вызывают одну команду Plugin Manager с пустыми аргументами. Ключи используют строчные нормализованные фразы. Неизвестные фразы в Local Commands возвращают ошибку.

`assistant.profile_id` выбирает профиль, пустая строка использует дефолт. `assistant.timeout_seconds` применяет общий бюджет. `assistant.session_policy` по умолчанию создаёт отдельный контекст для запроса. `continuous` использует один ID до изменения политики или перезапуска. `assistant.fallback_policy` по умолчанию равен `none`. `original_alice` явно разрешает отправку исходного текста в UniProxy после ошибки AI, пока запрос активен. Микрофонный Mute отменяет активный запрос и закрывает голосовой вход. Текстовый вход доступен независимо от Mute.

Голосовой ввод для Custom AI, Hybrid и Local Commands требует явно выбранного отдельного `voice.asr_provider: openquasar-server`. Укажи полный `voice.asr_url` и при необходимости `voice.asr_profile`. С выключенным отдельным ASR wake-word не запускает голосовую сессию UniProxy. Существующее соединение Original Alice может оставаться открытым для других функций.

`assistant.tts_policy` по умолчанию равно `none`. Значение `gateway` подключает голосовой ответ Custom AI или Hybrid. Требуется streaming-профиль и доступ к TTS Server с тем же профилем. Coordinator передаёт результат ASR через SSE, делит ответ на фразы и поочерёдно запрашивает PCM16 WAV. Один фрагмент удерживается на этапе синтеза и воспроизведения. Следующий SSE-фрагмент ожидает завершения текущего callback. На выходе действуют ограничения 12 000 байт текста, 400 рун на фразу и 32 фразы. Разделитель учитывает начальные буквы, распространённые сокращения, десятичные числа, URL и fenced code. Проверенный PCM передаётся существующему Audio Controller с частотой и числом каналов из WAV. Управление паузой и возобновлением музыки остаётся у Coordinator.

Mute и событие повторной активации отменяют активный запрос и передают отмену ASR, SSE, TTS и аудиовыходу по общему контексту. После начала потокового голосового запроса fallback на Alice отключён, поскольку ответ может быть частично озвучен. Предпочтение fallback применяется к синхронному текстовому маршруту и ошибкам выбора профиля до генерации.

## Server ASR

Включается в `asr` локальной конфигурации Server. `GET /api/v1/asr/capabilities` показывает наличие настроенного транспорта для устройства. Это состояние конфигурации. Сетевой и модельный статус подтверждает успешное распознавание тестового запроса.

`POST /api/v1/asr/recognize` принимает Device Token, `X-Device-ID`, `Content-Type: application/octet-stream`, `X-ASR-Format: pcm;s16le;rate=16000;channels=1` и опциональный `X-ASR-Profile`. Требуется TLS или loopback. Пустой профиль использует `default_profile` Server. Сервер проверяет allowlist, размер и длительность, упаковывает PCM в WAV и отправляет на настроенный OpenAI-compatible `/audio/transcriptions`. Короткие запросы хранятся в ограниченных буферах. Ошибки upstream возвращаются без его тела. Выключенный ASR сохраняет контракт HTTP 501. Локальный Whisper-compatible endpoint на loopback поддерживается при явном разрешении. [Контракт OpenAI Transcription](https://developers.openai.com/api/reference/resources/audio/subresources/transcriptions/methods/create/).

На хосте проверен путь от синтетического PCM до тестового Audio Controller через настоящий Coordinator, Go Server и три mock upstream. Реальное распознавание, слышимый ответ и акустический Barge-in Station Lite требуют отдельной приёмки.

## Текстовый адаптер Client

Пакет `client/pkg/aigateway` выполняет discovery, чтение публичных метаданных профиля, синхронный чат, SSE и операции с сессией. Gateway возвращает устройству только ID и имя профиля, флаги streaming и default. Полный профиль доступен администратору. AI endpoints устройства используют Device Token и `X-Device-ID` поверх HTTPS или loopback HTTP. Redirect запрещён, запросы чата не повторяются автоматически.

Подкоманда `ai-text` направляет текст из stdin в выбранный AI Gateway. Она читает Device ID и регистрационный токен из явно указанного Client YAML. Например, на изолированном стенде:

```powershell
'Тестовый запрос' | openquasar-client ai-text -config ./fixture-client.yaml -endpoint http://127.0.0.1:18080 -profile fixture
```

Обычный daemon по умолчанию сохраняет исходный голосовой маршрут. Текстовый адаптер проверен с настоящим Go Server и mock upstream. При отмене контекста поток закрывается, следующая реплика может использовать новое соединение. При пустом `-session` шлюз создаёт отдельную сессию по своей политике хранения.

## Опциональный синтез в WAV

`GET /api/v1/tts/capabilities` подтверждает доступность транспорта для текущего токена. Публичный `tts.server_configured` сообщает о наличии конфигурации. Для `POST /api/v1/tts/synthesize` нужен Device Token с разрешённым ID устройства либо токен администратора по HTTPS или loopback. JSON содержит `profile_id` из списка разрешённых профилей и `text` длиной до 3000 символов и 12000 байт UTF-8. Адрес провайдера, модель, голос и секрет задаёт оператор Server в конфигурации `tts`. Настройка выключена по умолчанию. Успешный ответ содержит `audio/wav` с проверенным PCM16 до 4 MiB и фактическими значениями частоты и числа каналов.

Флаг `-wav-out ./fixture-response.wav` отправляет полный ответ AI разрешённому TTS-провайдеру и сохраняет его в новый файл. Динамик и микрофон при этом не используются. Локальная проверка прошла с синтетическим PCM16 и mock upstream. Для голосового режима Coordinator вызывает тот же TTS endpoint для каждой фразы.

## Дневная приёмка

1. Снять актуальные PID, пути и SHA-256 работающих Server и Client. Согласовать окно выкладки и записать способ возврата предыдущих бинарников.
2. Сделать штатный SQLite `.backup`, проверить `PRAGMA quick_check` на резервной и тестовой копиях. Запустить новый Server на отдельном порте с тестовой копией. Проверить миграцию, список устройств, команды, события и повторное открытие базы. Переключать рабочий Server только после этой приёмки.
3. С отдельными тестовыми учётными данными проверить Client Settings, запись через Wire, сохранение, reconnect и отклонение устаревшей ревизии. Проверить `ai-text` и `-wav-out` коротким заранее согласованным текстом. Секрет провайдера передавать через переменную окружения тестового Server.
4. По разрешению владельца временно запустить ARM64 Client, ограничить Master 15%, проверить состояние Mute, Standalone и Managed. Для аудио начать с известного локального WAV. Вернуть исходный Client и конфигурацию после прогона.
5. Испытать голосовой Custom AI. Проверить остановку HTTP, синтеза и воспроизведения при Barge-in и аппаратном Mute на синтетическом вводе.
6. Проверить Spotify при наличии согласованного экземпляра Soloist и авторизации владельца.
