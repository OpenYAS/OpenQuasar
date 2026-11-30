# Готовые голосовые профили OpenQuasar

Профили используют штатные файлы конфигурации `openquasar-client` и `openquasar-server` без дополнительного фреймворка профилей и разделяют **Local Intent** (локальный парсер команд, не требует LLM) и **Custom AI** (LLM-шлюз).

| Профиль | Клиент | Сервер | ASR | TTS | LLM / Облако |
|---|---|---|---|---|---|
| **Local Fast** | `client-local-fast.yaml` | `server-local-fast.yaml` | Vosk Streaming (`vosk_local`, 127.0.0.1:18082) | Piper (`127.0.0.1:18083`) | Отключён (`ai.enabled: false`, `cloud.enabled: false`) |
| **Local Whisper CPU** | `client-local-whisper-cpu.yaml` | `server-local-whisper-cpu.yaml` | Whisper.cpp CPU (`127.0.0.1:18081`) | Piper (`127.0.0.1:18083`) | Отключён (`ai.enabled: false`, `cloud.enabled: false`) |
| **Local Whisper GPU** | `client-local-whisper-gpu.yaml` | `server-local-whisper-gpu.yaml` | Whisper.cpp CUDA (`127.0.0.1:18084`) | Piper (`127.0.0.1:18083`) | Отключён (`ai.enabled: false`, `cloud.enabled: false`) |
| **Original Alice** | `client-original-alice.yaml` | — | UniProxy | UniProxy | Облако Яндекса |
| **Custom AI** | `client-custom-ai.yaml` | `server-custom-ai.yaml` | OpenQuasar Server ASR | Piper (`127.0.0.1:18083`) | OpenQuasar AI Gateway (`ollama` / `openai`) |

## Переключение режима

- Для полного отключения облачного выхода на клиенте используется `voice.provider: "local"` (запрещает `speechkit`, не инициализирует `UniProxy`) в сочетании с runtime-настройкой `assistant.mode: "local_commands"` и `assistant.tts_policy: "gateway"`.
- Для LAN/non-loopback подключений задайте `server_url: "ws://<host>:8080/api/v1/ws"`, `token`, `auth.admin_key`, `auth.devices` и `allowed_devices` без placeholder-секретов.
- Актуальное состояние и доступность ASR/TTS проверяются через `GET /api/v1/speech/health`, а переключатели и 8-стадийная телеметрия отображаются во вкладке **Голос** веб-панели `/panel/`.
