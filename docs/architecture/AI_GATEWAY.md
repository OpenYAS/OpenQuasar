# AI Gateway в OpenQuasar Server

AI Gateway — часть OpenQuasar Server. Он выбирает настроенного провайдера и профили ассистентов, ведёт сеансы и записывает трассы запросов. Режим Custom AI требует работающего сервера и настроенного провайдера. Локальные кнопки, таймеры и медиа клиента могут работать без OpenQuasar Server. Облачные функции требуют подключения к выбранному сервису.

Архитектура пакетов в `server/internal/`:
```
server/internal/
├── ai/                     # Ядро AI Gateway
│   ├── types.go            # Типы, структуры сообщений, интерфейс Provider
│   ├── ssrf.go             # Защита от SSRF (SafeHTTPClient, фильтрация приватных сетей)
│   ├── openai.go           # Адаптер OpenAI-compatible Chat Completions API
│   ├── ollama.go           # Адаптер локального/сетевого Ollama с проверкой наличия моделей
│   ├── profile.go          # Профили ассистентов (Assistant Profiles & Routing)
│   ├── session.go          # Изолированные диалоговые сессии (FIFO, TTL, Device-isolation)
│   ├── tracer.go           # Наблюдаемость и Request Tracing (латентность, приватность)
│   └── gateway.go          # Центральный координатор Gateway (Chat, StreamChat, Lifecycle)
├── plugin/                 # Фундамент расширений (Skills, Plugins, MCP)
│   ├── manifest.go         # Спецификация Manifest, разрешения (Deny by default), лимиты
│   └── manager.go          # Жизненный цикл плагинов (Draft -> Validated -> Review -> Approved)
├── api/                    # REST и Streaming API
│   ├── api.go              # Базовый HTTP роутер, авторизация, метрики
│   ├── ai_handlers.go      # Маршруты AI (/api/v1/capabilities, /api/v1/ai/*)
│   └── web_handler.go      # Встроенная Web Panel (/panel/)
└── config/                 # Глубокая типизированная конфигурация (Config.AI)
```

---

## 2. Интерфейс провайдера ИИ (`ai.Provider`)

Все поставщики инференса реализуют единый типизированный интерфейс:

```go
type Provider interface {
    ID() string
    Type() string
    Name() string
    Capabilities() ProviderCapabilities
    Health(ctx context.Context) error
    Chat(ctx context.Context, req *ChatRequest) (*ChatResponse, error)
    StreamChat(ctx context.Context, req *ChatRequest) (<-chan StreamChunk, error)
    ListModels(ctx context.Context) ([]ModelInfo, error)
}
```

### Поддерживаемые провайдеры (Implemented):
1. **OpenAI-compatible Provider (`ai.NewOpenAIProvider`)**:
   - Работает с официальным OpenAI API (`https://api.openai.com/v1`), DeepSeek, Groq, OpenRouter, vLLM, LM Studio, LocalAI.
   - Поддерживает произвольный `base_url`.
   - Авторизация Bearer API Key.
   - Синхронные запросы (`/chat/completions`).
   - Потоковая генерация через Server-Sent Events (SSE).
   - Динамическое обнаружение моделей через `/models`.
   - Семафор ограничения параллельных запросов (`max_concurrent`).
   - Строгая классификация ошибок (401 -> `ErrUnauthorized`, 429 -> `ErrRateLimited`, 404 -> `ErrModelNotFound`, 500+ -> `ErrUpstream`).
2. **Ollama Provider (`ai.NewOllamaProvider`)**:
   - Подключение к локальному или домашнему серверу Ollama (`http://127.0.0.1:11434`).
   - Использование совместимого эндпоинта `/v1/chat/completions` для генерации и стриминга.
   - **Защита от непреднамеренного скачивания:** проверка наличия модели через `/api/tags` перед отправкой запроса. Если модель не скачана локально, возвращается `ErrModelUnavailable` без зависания сервера.
   - Проверка здоровья через `/api/version`.

---

## 3. Assistant Profiles (Маршрутизация ассистентов)

Вдохновлённая DuoWave концепция разделения моделей под разные сценарии использования:

Каждый профиль (`ai.Profile`) содержит:
- `ID`: уникальный ключ (например `fast`, `reasoning`, `local`, `character_alice`).
- `Name`: человекочитаемое имя.
- `ProviderID`: привязанный настроенный провайдер.
- `ModelID`: конкретный идентификатор модели у провайдера.
- `SystemPrompt`: системные инструкции персонажа или роли.
- `Temperature`, `MaxTokens`: параметры генерации.
- `Streaming`: флаг потокового вывода.
- `ContextRetention`: лимит запоминаемых реплик диалога (0 = без памяти).
- `RoutingMode`: `custom_ai`, `original_alice`, `hybrid`.
- `Voice`: настройки голоса синтеза речи (`Speaker`, `Speed`, `Emotion`, `Pitch`).
- `Limits`: квоты запросов в минуту и токенов.
- `IsDefault`: профиль по умолчанию при отсутствии явного указания.

---

## 4. Сессии и управление контекстом

- **Изоляция:** Сессии привязаны к конкретному `DeviceID` колонки. Устройство `device-B` физически не может прочитать или удалить сессию устройства `device-A`.
- **Ограничение истории:** Хранилище сессий использует кольцевое FIFO-усечение до `ContextRetention` сообщений. Контекст не растёт бесконечно.
- **Очистка (TTL):** Сессии, неактивные дольше `default_ttl_sec` (по умолчанию 30 минут), автоматически очищаются фоновым процессом.
- **Приватность:** Сессии хранятся **только в оперативной памяти**. Содержимое бесед по умолчанию не записывается на диск и в SQLite.

---

## 5. Безопасность и защита от SSRF

AI Gateway взаимодействует с внешними API и локальными серверами, поэтому реализован комплекс мер защиты:

1. **SSRF Protection (`ai.SafeHTTPClient`):**
   - Перед каждым сетевым вызовом выполняется DNS-резолвинг всех IP-адресов целевого хоста.
   - Автоматически блокируются приватные и служебные диапазоны (`127.0.0.0/8`, `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `169.254.0.0/16`, `100.64.0.0/10`, `::1`, `fc00::/7`, `fe80::/10`).
   - Для локального Ollama приватные адреса разрешаются **только при явном включении `allow_private_ips: true`** в конфигурации конкретного провайдера и проверке по белому списку разрешённых хостов (`allowed_hosts`).
   - Защита от SSRF через HTTP-редиректы: каждый шаг перенаправления повторно валидируется.
2. **Защита секретов:**
   - Поддерживается синтаксис `${OPENAI_API_KEY}` в конфигурации YAML.
   - Функция `MaskSecret` маскирует API-ключи (`sk-...abcd`).
   - Секреты и токены **никогда не возвращаются в REST API** и не пишутся в открытые логи.
3. **Разграничение прав:**
   - Административные операции (создание профилей, просмотр трейсов, управление плагинами) требуют Bearer Admin Key.
   - Клиентские операции (`POST /api/v1/ai/chat`, `POST /api/v1/ai/chat/stream`, чтение профилей и управление своими сессиями) разрешены как по Admin Key, так и по проверенному **Device Token** колонки.

---

## 6. Наблюдаемость и Request Tracing

Каждый запрос к модели сопровождается диагностическим трейсом `ai.RequestTrace`:
- `RequestID`: уникальный идентификатор запроса.
- `DeviceID`, `SessionID`, `ProfileID`: привязка к сессии и колонке.
- `ProviderID`, `ModelID`: задействованный инференс.
- `PrivacyRoute`: прозрачный уровень приватности (`local`, `home_server`, `external_cloud`, `original_yandex_cloud`).
- `FirstTokenLatencyMs`: время до первого полученного токена (TTFT).
- `TotalDurationMs`: полная длительность генерации.
- `Usage`: статистика токенов (Prompt, Completion, Total).
- `Status`: `ok`, `error`, `cancelled`.

Диагностические трейсы хранятся в кольцевом буфере в памяти (по умолчанию 500 записей) и доступны в панели управления `/panel/` через вкладку **Request Inspector**.

---

## 7. Capability Discovery Contract

Эндпоинт `GET /api/v1/capabilities` открыт без авторизации, позволяя Станции при старте или восстановлении связи узнать о доступных возможностях сервера:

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

Если AI Gateway выключен (`ai.enabled: false`), поля `ai.chat`, `ai.streaming` возвращают `false`.

---

## 8. Статус реализации (Implemented vs Planned)

| Компонент | Статус | Примечание |
|---|---|---|
| **AI Provider Abstraction** | CONFIRMED | `ai.Provider`, `Capabilities`, `Health`, `Chat`, `StreamChat` |
| **OpenAI-compatible Adapter** | CONFIRMED | Протестирован на mock-стенде, стриминг SSE, отмена, ошибки |
| **Ollama Adapter** | CONFIRMED | Проверка моделей через `/api/tags`, предотвращение auto-pull |
| **Assistant Profiles** | CONFIRMED | CRUD, System Prompts, Voice Profiles, маршрутизация |
| **Session Context & Retention** | CONFIRMED | FIFO-ограничение, Device isolation, TTL очистка |
| **SSRF Protection** | CONFIRMED | `SafeHTTPClient`, DNS IP checks, white-lists, redirect checks |
| **Request Tracing & Metrics** | CONFIRMED | Ring buffer, TTFT, Total duration, Privacy routes |
| **Server-Sent Events (SSE)** | CONFIRMED | Реальный стриминг чанков `event: chunk`, `event: done` |
| **Capability Discovery** | CONFIRMED | `GET /api/v1/capabilities` |
| **Web Panel UI** | CONFIRMED | Встроенный дашборд `/panel/` (Dashboard, Providers, Profiles, Inspector, Plugins) |
| **Plugin Manifests & Perms** | CONFIRMED | `plugin.Manifest`, Deny by Default, валидация |
| **Plugin Sandbox Execution** | PLANNED (P3/P4) | Исполнение стороннего кода отключено до Wasm/gVisor песочницы |
| **Server TTS** | PARTIALLY VERIFIED | Опциональный OpenAI-compatible транспорт и возврат PCM16 WAV проверены с mock upstream |
| **Server ASR** | PARTIALLY VERIFIED | OpenAI-compatible распознавание через настроенный endpoint, лимиты и авторизация проверены с mock upstream |
| **MCP Tool Calling Execution**| PLANNED (P4) | Контракты разрешений и профилей готовы, вызовы инструментов запланированы |

## Сборка Server и Client в интеграционной ветке

Client Settings использует отдельные REST и Wire-команды. Запросы настроек не проходят через AI Gateway, не появляются в AI Traces и не меняют конфигурацию AI. При `ai.enabled=false` управление устройством и settings bridge остаются доступными. При `ai.enabled=true` Web Chat использует существующий SSE.

Миграция SQLite добавляет `ai_profiles` и сохраняет существующие devices, device_state, commands и events. Сначала проверьте объединённый бинарник на копии базы. Сделайте согласованный backup штатной SQLite-командой `.backup` в новый файл и выполните `PRAGMA quick_check` на резервной и тестовой копиях. Сравните ключевые таблицы до и после открытия, затем повторно откройте тестовую базу, проверьте сохранение профиля и историю устройства. Для будущего перехода сохраните резервную копию и предыдущий бинарник. Любое восстановление рабочей SQLite выполняйте только при остановленном писателе.

[AI Gateway client contract](AI_CLIENT_INTEGRATION.md)

[Клиентский адаптер, контракт TTS и дневная приёмка](AI_CLIENT_INTEGRATION.md).
