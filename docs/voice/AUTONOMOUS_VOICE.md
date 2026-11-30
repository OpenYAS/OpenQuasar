# Автономный голосовой режим (без облака Яндекса и проприетарных моделей)

Инструкция описывает настройку уже реализованного в OpenQuasar конвейера `Spotter / кнопка -> OpenQuasar Server ASR -> OpenQuasar Server AI Gateway -> OpenQuasar Server TTS` (или локальный `earcon`) без нового голосового фреймворка и без проприетарных моделей Яндекса.

> Статус на Station Lite 1: локальные команды, `Spotter`, 6ch AEC (`multi_capture`), `audio/capture` и воспроизведение подтверждены на физическом устройстве; живой сквозной цикл с внешним OpenAI-совместимым ASR/TTS сервером подтверждён программно (`TestCoordinatorVoicePipelineWithRealServer`, `TestApp_OpenQuasarServerTTSAndSnoozeSetting`) и остаётся **NOT VERIFIED** до настройки пользователем собственного endpoint.

---

## 1. Подбор открытых компонентов (без проприетарных моделей)

Сервер OpenQuasar интегрируется со стандартным OpenAI HTTP API (`POST /audio/transcriptions`, `POST /audio/speech`, Ollama / OpenAI chat):

| Этап | Что использует OpenQuasar | Подходящие открытые/локальные компоненты |
|---|---|---|
| **Активация (Wake Word)** | Встроенный pure-Go `spotter` / пользовательские слова `wakeword` / кнопка Action | 1) Пользовательские слова через `wakeword` Web UI (`wakeword.enabled: true`, запись образцов владельцем).<br>2) Встроенный фонетический/DSP споттер (без загрузки vendor-весов: задайте пустой `spotter.model_path: ""` или путь к собственной открытой модели).<br>3) Активация по кнопке (`Play/Pause` / `Action`) при `spotter.enabled: false`. |
| **ASR (речь -> текст)** | `POST /api/v1/asr/recognize` (multipart WAV 16 kHz mono -> OpenAI `/audio/transcriptions`) | Локальный OpenAI-совместимый Whisper-сервер (`faster-whisper-server` / `whisper.cpp` HTTP server, модель `Systran/faster-whisper-small` / `medium` / `whisper-1`) или любой доверенный OpenAI-compatible ASR endpoint. |
| **LLM (понимание / ответ)** | `ai.providers` (`ollama` или `openai`) | Локальный `Ollama` (например `qwen2.5:7b` / `llama3.1:8b`) или любой совместимый API (`vLLM`, `LM Studio`, `OpenAI`). |
| **TTS (текст -> речь)** | `POST /api/v1/tts/synthesize` (OpenAI `/audio/speech` с `response_format: "wav"`) | Локальный Piper OpenAI bridge (`openedai-speech` / `wyoming-piper` + OpenAI HTTP proxy с открытым голосом `ru_RU-dmitri-medium` / `ru_RU-irina-medium`), `kokoro-fastapi` или совместимый OpenAI TTS endpoint.<br>Для полностью безречевого отклика на клиенте доступен `voice.tts_provider: "earcon"` или `"none"`. |

Для нативного HTTP-сервера whisper.cpp задайте `asr.backend: whisper_cpp` и
`asr.base_url: "http://127.0.0.1:8080"` с фактическим портом этого сервера.
OpenQuasar добавляет `/inference` и передаёт WAV 16 кГц mono через multipart.
Русский язык требует мультиязычной модели whisper.cpp. Поле `asr.model` в
этом режиме описывает backend, а модель загружает сам whisper.cpp.

В [инструкции для Windows](WINDOWS_LOCAL_VOICE.md) есть готовый стенд
whisper.cpp и Piper, контрольные суммы и результаты сквозного прогона.

---

## 2. Конфигурация `openquasar-server` (`server.yaml`)

Ключевые параметры заданы в [`server/internal/config/config.go`](../../server/internal/config/config.go), [`server/internal/speech/asr.go`](../../server/internal/speech/asr.go), [`server/internal/speech/tts.go`](../../server/internal/speech/tts.go) и [`server/internal/speech/http_client.go`](../../server/internal/speech/http_client.go).

### Обязательные ограничения безопасности (`newUpstreamClient`)

1. Внешний `base_url` требует **`https://`**. Простой **`http://` разрешён только для loopback IP** (`127.0.0.1` / `::1`) при явном **`allow_loopback: true`**.
2. Для хостов в частной LAN-сети требуется **`https://`** (например через локальный reverse-proxy TLS), **`allow_private_ips: true`** и явный список **`allowed_hosts`**.
3. `api_key_env` обязателен, если не используется `allow_loopback: true` на loopback IP или явная связка `allow_private_ips: true` + непустой `allowed_hosts`. Если `api_key_env` указан, переменная окружения не может быть пустой.
4. Для ASR и TTS обязательны непустые списки **`allowed_profiles`** и **`allowed_devices`**.
5. Авторизация клиента выполняется по уже выданным `device_id` + `token` (`auth.devices` + заголовок `X-Device-ID` / `Authorization: Bearer <token>`); отдельные секреты для ASR/TTS на колонке не хранятся.

### Пример `server.yaml` (полностью локальный стек на хосте с `127.0.0.1`)

```yaml
listen: "0.0.0.0:8080"
database_path: "openquasar.db"

auth:
  admin_key: "<long-random-admin-key>"
  open_registration: false
  devices:
    station-lite: "<device-token>"

ai:
  enabled: true
  default_profile: "local_ru"
  providers:
    local_ollama:
      type: "ollama"
      name: "Local Ollama"
      base_url: "http://127.0.0.1:11434"
      default_model: "qwen2.5:7b"
      timeout_sec: 60
      allow_private_ips: true
      allowed_hosts: ["127.0.0.1"]
      max_concurrent: 2
  profiles:
    local_ru:
      name: "Локальный голосовой ассистент"
      provider: "local_ollama"
      model: "qwen2.5:7b"
      system_prompt: "Ты краткий голосовой ассистент OpenQuasar. Отвечай ясно, без markdown, в разговорной форме."
      temperature: 0.6
      max_tokens: 300
      streaming: true
      context_retention: 10
      routing_mode: "custom_ai"
      is_default: true
  security:
    allow_local_inference: true
    allowed_local_hosts: ["127.0.0.1", "localhost"]
    rate_limit_per_minute: 60

asr:
  enabled: true
  base_url: "http://127.0.0.1:8000/v1" # faster-whisper-server (OpenAI /audio/transcriptions)
  model: "Systran/faster-whisper-small"
  language: "ru"                        # код ISO-639-1 [a-z]{2}
  allow_loopback: true                  # разрешает http:// только для loopback IP
  allowed_profiles: ["local_ru"]
  allowed_devices: ["station-lite"]
  default_profile: "local_ru"
  timeout_sec: 15                       # 1..120
  max_duration_sec: 10                  # 1..16 (16 kHz mono S16_LE WAV)
  max_concurrent: 2                     # 1..8

tts:
  enabled: true
  base_url: "http://127.0.0.1:8001/v1" # Piper OpenAI bridge (OpenAI /audio/speech -> WAV)
  model: "tts-1"
  voice: "ru_RU-dmitri-medium"
  speed: 1.0                            # 0.25..4.0
  allow_loopback: true
  allowed_profiles: ["local_ru"]
  allowed_devices: ["station-lite"]
  timeout_sec: 30                       # 1..120
  max_concurrent: 2                     # 1..8
```

---

## 3. Конфигурация `openquasar-client` (`client.yaml` и `client.settings.json`)

Ключевые поля описаны в [`client/pkg/clientconf/config.go`](../../client/pkg/clientconf/config.go), [`client/internal/app/builder.go`](../../client/internal/app/builder.go) и [`client/internal/app/settings.go`](../../client/internal/app/settings.go):

### `client.yaml`

```yaml
mode: "native"
server_url: "ws://10.10.10.100:8080/api/v1/ws"
device_id: "station-lite"
token: "<device-token>"

cloud:
  enabled: false
  mode: "local"

voice:
  enabled: true
  provider: "openquasar"               # отключает UniProxy/облачную Алису
  asr_provider: "openquasar-server"
  asr_url: "http://10.10.10.100:8080/api/v1/asr/recognize"
  asr_profile: "local_ru"
  ai_url: "http://10.10.10.100:8080"   # обязателен при tts_provider=openquasar-server
  tts_provider: "openquasar-server"    # либо "earcon" / "none"
  # plugin_phrases:                    # опционально: точные локальные фразы -> команды плагинов
  #   "включи радио": "media.play_station"

spotter:
  enabled: true
  keyword: "alisa"
  sensitivity: "medium"
  model_path: ""                       # не использовать проприетарный путь vendor при полностью открытом стеке

wakeword:
  enabled: true
  ui_addr: "127.0.0.1:8780"
  store_dir: "/data/openquasar/wakeword"

smart_home:
  provider: "none"
```

### Runtime-настройки (`client.settings.json` или вкладка Web UI `#/voice`)

```json
{
  "audio.maximum_volume": 100,
  "assistant.mode": "custom_ai",
  "assistant.profile_id": "local_ru",
  "assistant.session_policy": "continuous",
  "assistant.timeout_seconds": 30,
  "voice.vad_silence_ms": 1200
}
```

- `assistant.mode: "custom_ai"` направляет распознанный текст (или текстовый запрос) в OpenQuasar AI Gateway и локальный парсер команд (`таймеры`, `громкость`, `радио`, `mute`), а при ответе синтезирует речь через `/api/v1/tts/synthesize`.
- `assistant.mode: "local_commands"` позволяет обрабатывать встроенные русские интенты вообще без обращения к LLM (`ai.enabled: false`).
- Для проверки без платных API используйте локальные Ollama + `faster-whisper-server` + Piper OpenAI HTTP bridge; публичные облачные ключи (`OPENAI_API_KEY`, `OPENQUASAR_ASR_API_KEY`, `OPENQUASAR_TTS_API_KEY`) подключаются только через переменные окружения по явному решению владельца.

---

## 4. Готовые профили (`deployments/voice-profiles/`) и проверка доступности

Готовые пары конфигов лежат в [`deployments/voice-profiles/`](../../deployments/voice-profiles/README.md):

1. **Local Fast** (`client-local-fast.yaml` + `server-local-fast.yaml`) — Vosk Streaming ASR + Piper TTS (`voice.provider: "local"`, `cloud.enabled: false`, `ai.enabled: false`).
2. **Local Whisper CPU** (`client-local-whisper-cpu.yaml` + `server-local-whisper-cpu.yaml`) — `whisper.cpp` CPU + Piper TTS.
3. **Local Whisper GPU** (`client-local-whisper-gpu.yaml` + `server-local-whisper-gpu.yaml`) — `whisper.cpp` CUDA + Piper TTS.
4. **Original Alice** (`client-original-alice.yaml`) — оригинальный облачный контур Яндекса (`UniProxy`).
5. **Custom AI** (`client-custom-ai.yaml` + `server-custom-ai.yaml`) — пользовательский AI Gateway (Ollama / OpenAI-compatible) поверх локального или серверного ASR/TTS.

Доступность ASR/TTS проверяется через `GET /api/v1/speech/health` (только для администратора или разрешённого устройства по доверенному транспорту). Обезличенная 8-стадийная телеметрия последнего хода (`voice_last_turn_*` — длительность речи и этапы после `last_speech_frame` без хранения текстов фраз) публикуется в `device_state.state.extra` и вкладке **Голос** веб-панели `/panel/`.
