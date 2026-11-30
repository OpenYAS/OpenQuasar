# PROGRESS.md — актуальный журнал проекта

Актуальный статус разработки на ветке `codex/openquasar-cleanup-optimization`.
Исторический журнал этапов 1–14 и ранних фаз вынесен в [docs/archive/PROGRESS_HISTORY.md](docs/archive/PROGRESS_HISTORY.md), итоговая сводка релиза — в [CHANGELOG.md](CHANGELOG.md).

## 2026-11-30 — финализация выпуска

Владелец подтвердил OpenQuasar `1.0.0-rc.1`, YASS `0.3.0-alpha.1`
и IPC `1.1`. Ключ Soloist заменён на станции. Проверены использование
нового ключа без совпадений в журналах станции, сохранённая
Spotify Connect сессия и подключение Local Fast.
[Перечень для отзыва](docs/security/CREDENTIAL_ROTATION.md#5-исторические-находки-перед-первым-публичным-rc).

Аппаратно проверенный ARM64-файл `bf7a49e` сохранён отдельно от
финальной пересборки с новым номером SDK. На flash оставлены
`c0b2d01` и `230d1aa`. [Постоянная установка и откат](docs/release/STATION_LITE_INSTALL_RC1.md)
содержат расчёт staging по UBIFS, [порядок публикации](docs/release/PUBLISH_RC1.md)
соотносит файлы выпуска с проверками.

## 2026-11-30 — финальная приёмка Station Lite 1

На `c0b2d01` владелец проверил Local Fast, Original Alice, Spotify Connect
и Bluetooth HONOR 20. Именованный таймер записал 3 с в первой попытке
и верные 30 с в повторной. Для запуска Local Fast на стенде нужен
установленный LAN CA bundle в `SSL_CERT_FILE`.

Радио возвращалось после голосового «стоп». Регрессия подтвердила, что
команда попадала в Spotify, пока MediaPlayer удерживался Audio Focus.
Исправление `bf7a49e` прошло целевой Clang Race Detector и физический
повтор с Radio Paradise. Клиент запущен из RAM, прежний релиз и rollback
остались на flash. [Итоговая приёмка и выпуск](docs/release/RELEASE_READINESS.md#финальная-аппаратная-приёмка-station-lite-1-30-ноября-2026).

## 2026-11-29 — Pre-release Cleanup на `codex/openquasar-cleanup-optimization`

Исходный HEAD `cd09662`. Без добавления новой крупной функциональности, без подключения к физической Station Lite 1 и без отката подтверждённых результатов этапов 14–16:

1. **Удаление мёртвого кода, дублирования и Legacy Web UI (`9f3cef2`, `7c768e6`, `5385ab1`)**:
   - Удалены неиспользуемые unexported-функции/поля/константы в `client/` и `server/`, тестовые помощники перенесены в `*_test.go`, убрана лишняя обёртка `validateVoiceURL` (проверка сохранена в `clientconf.Validate()`) и устаревшее сканирование `account_storage.dat` с вызовом deprecated no-op `SetDefaultToken`.
   - Запись `StationStore` в `client/pkg/media/radio.go` унифицирована на общие хелперы `writeJSONAtomic`/`readFileSmall` (`library.go`); удалена обёртка `IsPrivateIP` в `server/internal/ai/ssrf.go` (`pkg/netguard` покрывает проверки напрямую).
   - Окончательно удалены ссылки и CSS-селекторы Legacy Vanilla UI (`/panel/legacy/` заменён постоянным `301` редиректом на Svelte `/panel/`), пересобран и проверен embed (`svelte-check`, `vitest`, `verify:embed`).
2. **Очистка YASS SDK (`5b080da`)**:
   - В `third_party/yass/internal/drivers/{max,orion}/station.go` дублированный ввод сведён к общему `evdev.MultiInput`; удалены мёртвый тип `directCaptureOpener`, неиспользуемые поля `mock.go` / `ipc/server.go`, тривиальная обёртка `readBattery` в `mango` и 8 исторических audit-логов в `third_party/yass/docs/audit/`.
   - Все пакеты YASS перепроверены `go vet ./...`, `Clang go test -race -count=1 ./...` и ARMv7 cross-build.
3. **Организация документации, корневого каталога и упаковки (`e56d550`, `ec95e36`, `3f5d876`)**:
   - Исследовательские сводки вынесены в `research/` (`FINDINGS.md`, `OPEN_QUESTIONS.md`), ранние планы/диагностики/история `PROGRESS.md`/`TASKS.md` перенесены в `docs/archive/`, обновлены `README.md`, `docs/README.md`, `ROADMAP.md`, `docs/architecture/{DEVICE_SUPPORT,ADMIN_PANEL}.md` и `docs/release/COMPATIBILITY_MATRIX.md`, создан корневой `CHANGELOG.md`.
   - Упаковщик `tools/package` включает `addons/` и `CHANGELOG.md`, а для публичного source-архива по умолчанию исключает `research/` и `docs/{archive,audit,binaries,knowledge,original-quasar,reverse-engineering}/` (полный снимок доступен через `-include-research` / `-exclude-research=false`).
4. **Release Preparation (`41ebb29`, `3d237a4`, контрольные сборки `1.0.0-rc.1`)**:
   - Пройдены полный `go vet ./...`, полный `Clang go test -race -count=1 ./...` для OpenQuasar и YASS, `tests/e2e`, 5s fuzzing (`glagol`/`asio`/`QuasarMessage`), `fmtcheck`, `matrix_gen -check`, `verify_docs.py` (`192` файла / `489` ссылок), `CheckSecrets`, `svelte-check`, Vitest (`8/8`), `verify:embed`, Playwright (`4/4` в Edge) и `tools/integration/browser.mjs` (после фикса переключения `plugins.spotify.enabled` в Svelte UI).
   - Выполнена кросс-сборка 11 бинарников (`windows/amd64`, `linux/{amd64,arm64,armhf}`) и контрольная упаковка + офлайн (`GOPROXY=off`) сборка и полный прогон `go test -count=1 ./...` из распакованных `OpenQuasar-v1.0.0-rc.1-source.zip` (`741` файл) и `YASS-v0.3.0-dev-source.zip` (`160` файлов) с фиксацией SHA-256 в `bin/SHA256SUMS.txt`. Физическое устройство `Station Lite 1` не затрагивалось.

## 2026-11-29 — Stage 16 на `codex/openquasar-cleanup-optimization`

Исходный HEAD `f94e900`. Физическое устройство Station Lite 1 не затрагивалось,
локальные runtime-артефакты и модели (`%TEMP%\oq-stage15-venv`, `%TEMP%\oq-stage13-runtime`, `R:\OpenYa\kws_data\piper_dmitri`) оставлены вне репозитория.

1. **Автономные голосовые профили, Zero-Cloud-Egress и 8-этапная телеметрия (`SOFTWARE VERIFIED`)**:
   - В [`client/pkg/alice/voice_telemetry.go`](client/pkg/alice/voice_telemetry.go) и координаторе добавлено разделение хода на 8 этапов (`VoiceTurnMetrics`); при `voice.provider=local` в [`client/internal/app/builder.go`](client/internal/app/builder.go) гарантирован запрет облачного SpeechKit-выхода (`Coordinator.AssistantPolicy()` + `ExtraState` поля `assistant_mode`, `asr_status`, `tts_status`, `voice_last_turn_*`).
   - В [`server/internal/speech/`](server/internal/speech/health.go) и `server/internal/api/` добавлена проверка доступности бэкендов `GET /api/v1/speech/health` (`CheckHealth`) и булевы флаги потокового режима; в [`deployments/voice-profiles/`](deployments/voice-profiles/README.md) оформлены 5 пользовательских пар профилей (`Local Fast`, `Local Whisper CPU`, `Local Whisper GPU`, `Original Alice`, `Custom AI`) + тесты валидации конфигов, описано в [`docs/voice/AUTONOMOUS_VOICE.md`](docs/voice/AUTONOMOUS_VOICE.md).
2. **Расширенный русскоязычный Vosk-корпус, opt-in грамматика и живой E2E-замер (`SOFTWARE VERIFIED`)**:
   - В [`tools/local_voice/vosk_http.py`](tools/local_voice/vosk_http.py) и `bench_vosk.py` добавлена opt-in грамматика (`--grammar-file` / `VOSK_GRAMMAR`, по умолчанию выключена).
   - На 29-клиповом / 107-словном корпусе (24 синтезированных `Piper` WAV + 5 `human_golos_cmd` WAV; вне git): без грамматики WER `9.35%` (`10/107`, `feed_med=499.8ms`, `final_med=31.7ms`, `peak_mib=236.21`, `cpu=18.391s`); с 17-фразной грамматикой WER `27.10%` (`29/107`, `feed_med=38.3ms`, `final_med=5.9ms`, `peak_mib=212.39`, `cpu=2.312s`).
   - Проведён живой 10-клиповый E2E `TestLocalVoiceBenchmarkManifest` с 8-этапной телеметрией (`post_speech_total_ms=395.65` ms без грамматики / `341.19` ms с грамматикой), зафиксировано в [`docs/voice/WINDOWS_LOCAL_VOICE.md`](docs/voice/WINDOWS_LOCAL_VOICE.md).
3. **Multiroom `OQPM v2` AES-256-GCM, виртуальные часы и групповое управление (`EXPERIMENTAL / SOFTWARE VERIFIED`)**:
   - В [`client/pkg/multiroom/pcm_transport.go`](client/pkg/multiroom/pcm_transport.go) добавлено опциональное шифрование полезной нагрузки **`OQPM v2` AES-256-GCM** (`PCMAuthConfig.EncryptPayload`, `SetPayloadEncryptionEnabled`, ключ `HMAC-SHA256("openquasar-multiroom-pcm-aead-v2:" + session_id)`, 96-битный nonce из 4-байтного random prefix + 8-байтного `seq`, 52-байтный заголовок в AAD, отклонение `OQPM v1` downgrade); в [`client/pkg/multiroom/lifecycle_test.go`](client/pkg/multiroom/lifecycle_test.go) подтверждены tamper-rejection, джиттер/потери/дрейф виртуальных часов и полный жизненный цикл сессии.
   - В [`pkg/wire/wire.go`](pkg/wire/wire.go), [`client/pkg/native/native.go`](client/pkg/native/native.go), [`client/internal/app/`](client/internal/app/multiroom_ctrl.go) и [`server/internal/api/multiroom_groups.go`](server/internal/api/multiroom_groups.go) реализованы opt-in `CapMultiroom = "device.multiroom"` (порт закрыт по умолчанию при `dev.d.Multiroom == nil`), `CmdMultiroom{Configure,Status,Stop}` и маршруты `/api/v1/groups/{id}/multiroom{,/play,/pause,/stop}` с честным `ErrCommandUnsupported` (`HTTP 422`) для `spotify`/`bluetooth_capture`. Физическая проверка на двух устройствах остаётся `NOT VERIFIED (HW)`.
4. **Аппаратное расширение и YASS (`SOFTWARE VERIFIED / NOT VERIFIED (HW)`)**:
   - Добавлен драйвер **Station 2 (`station-2` / `yandexmidi`)** (`third_party/yass/internal/drivers/station2`: `LayoutMics4Ref2Raw7Ch`, `/dev/fb0` 89×1 XRGB8888, `/dev/input/event0` `led_panel`, приоритет DT `compatible` `yandex,station-midi`), уточнена read-only батарея `mango` (`HealthPercent`/`soh`, `CycleCount`/`cycle`, `IsPD`/`is_pd`, `PDProtocol`/`pd_protocol`), оформлены паспорта [`docs/hardware/`](docs/hardware/README.md) с честным статусом `UNSUPPORTED` для `Station 1` и `Duo Max` и границами Android HAL для `Station Max`.
5. **Home Assistant и Svelte Web UI (`/panel/`, `SOFTWARE VERIFIED`)**:
   - Расширены backend-агрегации и интеграционные сущности Home Assistant (`sensor.py`, `binary_sensor.py`, `media_player.py`) и интерфейс Svelte `/panel/` (`web/src/`): отображение голосовых профилей, 8-этапной телеметрии и группового управления multiroom, пересобран embed UI и пройдены `svelte-check`, `vitest` (`8/8`) и `verify:embed`.

## 2026-11-29 — Stage 15 на `codex/openquasar-cleanup-optimization`

Исходный HEAD `c78955e`. Физическое устройство Station Lite 1 не затрагивалось,
старые rollback-релизы не удалялись.

- **Реальный Vosk Streaming ASR + Full-Duplex + Оптимизации, SOFTWARE VERIFIED (`Clang -race` / 30-clip matrix).**
  - Исправлен срыв full-duplex потокового ASR в `server/internal/api/api.go` (`http.NewResponseController(w).EnableFullDuplex()`), ограничена параллельность и закрытие keep-alive при ошибках в `tools/local_voice/vosk_http.py`, убран сырой текст пользователя из дефолтного `partial`-лога в `client/pkg/alice/coordinator.go`, исправлена локальная команда `«сделай потише»` в `client/pkg/alice/local_commands.go` и добавлен неблокирующий прогрев `asr.Warmup` (`25 с`, `shutdownCtx`) на старте `server/cmd/openquasar-server/main.go`.
  - Выполнен реальный сквозной прогон с `vosk==0.3.45` (`vosk-model-small-ru-0.22`, SHA-256 `961d5ff98a17f4aa6de69864d0aa71fa5bac682301d2b5d17a3f24c5c99a46d4`, Peak RAM `235.2 МиБ`) и `Piper 1.8.0` (`253.2 МиБ`): живой прогон `Invoke-LocalVoice.ps1` `5/5` (`3.809 с`, `1..4` partial), а также матрица на 30 клипах против `whisper.cpp v1.8.3` CPU и CUDA ([таблица замеров](docs/voice/WINDOWS_LOCAL_VOICE.md#stage-15--реальный-vosk-streaming-full-duplex-фикс-и-матрица-на-30-клипах)).
- **Multiroom Stage 15 (`5 мс` sub-MTU `OQPM v1`, HMAC ClockSync, `OutputDelay`, `MediaPlayer` bridge), EXPERIMENTAL / SOFTWARE VERIFIED (`Clang -race`).**
  - Кадры `5 мс` (`1044 B <= 1232 B`), `AuthHMAC` для `sync_ping`/`sync_pong`, guard переполнения `seq`, калибруемый `OutputDelay` (`0` по умолчанию), opt-in `AttachMediaPlayer`, тест `TestExperimentalMediaBridge_SinglePlayerToTwoSoftwareSlaves`. Аппаратная приёмка на реальном ALSA/DMA: `NOT VERIFIED (HW)` ([архитектурная заметка](docs/architecture/MULTIROOM_PROTOTYPE.md#5-изменения-stage-15-sub-mtu-кадры-аутентификация-синхронизации-часов-mediaplayer-bridge-и-калибровка-задержки)).
- **BatteryStats Telemetry Plumbing + YASS & `mango` RE Verification, SOFTWARE VERIFIED (`Clang -race`).**
  - `BatteryStats` проброшен через `client/hardware/system.go` и `client/pkg/native/native.go` в `pkg/wire.DeviceState`, Home Assistant и Web UI; в `third_party/yass` исправлен data race закрытия writer в `alsa.go` (`playDirect`) и подтверждено сохранение `DirectPlaybackPath=""` ([подробности HAL/RE](docs/hardware/NATIVE_ALSA_AND_ANDROID.md#уточнения-stage-15-по-mango-directplaybackpath-и-телеметрии-батареи)).
- **Svelte Web UI Telemetry & Stage 15 Station Lite 1 Bundle, SOFTWARE VERIFIED (`svelte-check`, `vitest`, `embed`, `go test -race`).**
  - Реальная телеметрия `RuntimeTelemetry` ASR/TTS, живые метрики провайдеров и `multiroom` в `web/src/` и embed; автономный пакет развёртывания Station Lite 1 (`bin/stage15-station-lite-1/` + `SHA256SUMS.txt`).
