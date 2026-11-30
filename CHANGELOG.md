# Changelog

Все заметные изменения OpenQuasar и встроенного снимка YASS в актуальной ветке выпуска фиксируются в этом файле. Исторический пошаговый журнал ранних этапов вынесен в [docs/archive/PROGRESS_HISTORY.md](docs/archive/PROGRESS_HISTORY.md).

## [1.0.0-rc.1] — 2026-11-30

### OpenQuasar
- Лицензия проекта — AGPL-3.0-or-later. В веб-панели доступна ссылка на соответствующие исходники установленной сборки.
- **Station Lite 1**: исправлена голосовая остановка радио при активном Audio Focus. [Аппаратная приёмка](docs/release/RELEASE_READINESS.md).
- **Веб-панель управления (`/panel/`)**: удалён устаревший vanilla UI; единый Svelte 5 SPA встроен в сервер (`server/internal/api/web/next/`) с постоянным `301`-редиректом с `/panel/legacy/*` на `/panel/`.
- **Автономный голосовой контур (`voice.provider=local`)**:
  - Опубликованы 5 пользовательских пар профилей (`deployments/voice-profiles/`: `Local Fast`, `Local Whisper CPU`, `Local Whisper GPU`, `Original Alice`, `Custom AI`), проверка состояния `GET /api/v1/speech/health`, 8-этапная телеметрия (`VoiceTurnMetrics`) и запрет cloud-egress (`SpeechKit`) при локальном режиме.
  - Проведены программные прогоны с `vosk==0.3.45` (`vosk-model-small-ru-0.22`), `whisper.cpp v1.8.3` и `Piper 1.8.0` без использования облака (см. [docs/voice/AUTONOMOUS_VOICE.md](docs/voice/AUTONOMOUS_VOICE.md), [docs/voice/WINDOWS_LOCAL_VOICE.md](docs/voice/WINDOWS_LOCAL_VOICE.md)).
- **Аудио, медиа и интеграции**:
  - Уточнено аппаратное подавление звука (`Master` software-volume fallback на `Station Lite 1` из-за дефекта `'SPK mute'` в стоковом ядре `4.9.68`), нормализована синхронизация Bluetooth A2DP (`SoftVolume=false`, `PCM1` `0x8080`), добавлены `BatteryStats`, медиатека/аудиокниги и интеграция Home Assistant (MQTT Discovery + REST + SSE).
  - Реализован экспериментальный сетевой PCM Multiroom (`OQPM v1` HMAC-SHA256 + opt-in AES-256-GCM `OQPM v2`, sub-MTU кадры 5 мс, виртуальные часы и opt-in `device.multiroom`, `NOT VERIFIED (HW)`).
- **Предрелизная очистка кода и репозитория**:
  - Удалены мёртвый Go/JS-код, дублирующие обёртки хранения радиостанций и устаревшая дублирующая матрица устройств; исследовательские заметки вынесены в `research/`, исторические этапы — в `docs/archive/`.

## [1.0.0-pre-rc.20261122] — 2026-11-22 (PRE-RC)

- Предрелизная стабилизация клиент–серверного взаимодействия, Wire Protocol v1, Soloist runtime helpers, скриптов развёртывания/отката с контролем SHA-256 и упаковки исходных архивов (`tools/package`). Исторические заметки: [docs/archive/RELEASE_NOTES_20261122.md](docs/archive/RELEASE_NOTES_20261122.md).
