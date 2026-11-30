# Матрица проверок (`1.0.0-rc.1`)

## Публичный снимок

Проверены компиляция OpenQuasar и YASS, соответствие подмодуля релизному тегу и сборка под Linux arm64 из распакованных исходных архивов. Изменения активации без встроенной OQMW проверены на программных моделях и тестовых голосовых провайдерах. Аппаратные результаты ниже относятся к своим сборкам.

## Программные и аппаратные проверки ранних сборок

Среда — Windows `amd64`, Go локального тулчейна (`GOTOOLCHAIN=local`), Clang (для `-race` при `CGO_ENABLED=1`), Node.js `v24.21.0`, Microsoft Edge (через `OQ_CHROMIUM`), `GOPROXY=off`. Локальные артефакты сборки и контрольные суммы сохранены в `bin/SHA256SUMS.txt` (вне git).

| Категория | Сценарий | Статус | Свидетельство |
|---|---|---|---|
| UNIT / RACE (OpenQuasar) | `go vet ./...`, полный `Clang go test -race -count=1 ./...` | PASS | Все пакеты OpenQuasar `0` гонок (`client/pkg/alice`, `server/internal/api`, `tests/soak`, `tools/package` и др.) |
| E2E | `go test -race -count=1 -v ./tests/e2e` | PASS | `TestFullScenarioE2E`, `TestCommandFailsWhenDeviceOffline`, `TestProtocolVersionMismatch` |
| FUZZ | Короткий fuzzing 5s (`-fuzztime=5s`) | PASS | `FuzzGlagolMessageDecode`, `FuzzAsioFraming`, `FuzzQuasarMessageUnmarshal` |
| YASS (standalone) | `gofmt -l .`, `go vet ./...`, `Clang go test -race -count=1 ./...`, cross-build `linux/{arm,arm64,amd64}` | PASS | Все пакеты `third_party/yass` (`0` гонок, `hil-test`, `ipc`, все драйверы) |
| FRONTEND / EMBED / BROWSER | `svelte-check`, `vitest`, `verify:embed`, Playwright (`test:browser`), `tools/integration/browser.mjs` | PASS | `svelte-check` 0 errors/warnings; Vitest `8/8`; Playwright `4/4`; `browser.mjs` (Svelte `/panel/` + `301` `/panel/legacy/` + Wire/SDK + SQLite) |
| SECURITY / DOCS / MATRIX | `tools/fmtcheck`, `matrix_gen -check`, `tools/verify_docs.py`, `CheckSecrets` | PASS | `192` Markdown-файла, `489` локальных ссылок, `docs/compat/matrix.md` `61.5%`, `CheckSecrets` clean |
| CROSS-BUILD | 11 целевых бинарников (`windows/amd64`, `linux/{amd64,arm64,armhf}`) | PASS | Сборка `CGO_ENABLED=0 -trimpath -ldflags "-s -w -X main.buildVersion=1.0.0-rc.1"` + SHA-256 в `bin/SHA256SUMS.txt` |
| PACKAGING / OFFLINE | Чистые ZIP OpenQuasar (`741` файл, без `research/` и `docs/{archive,audit,...}/`, с `addons/` и `CHANGELOG.md`) и YASS (`160` файлов) + распаковка и полный `go vet` / `go build` / `go test ./...` с `GOPROXY=off` | PASS | `verify-only` `0` нарушений; оба распакованных архива собираются и полностью проходят `go test -count=1 ./...` вне git |
| LOCAL VOICE BENCH (Stage 15–16) | `vosk==0.3.45` (`vosk-model-small-ru-0.22`), `Piper 1.8.0`, `whisper.cpp v1.8.3` (29-клиповый корпус + 10-клиповый live E2E) | PASS (SW) | [Отчёт локального голоса](../voice/WINDOWS_LOCAL_VOICE.md); живой микрофон на плате — `NOT VERIFIED (HW)` |
| HARDWARE (Station Lite 1) | Проверено в окне RC1 на `10.10.10.143` (kernel `4.9.68`) | PARTIAL PASS | Детали и дефект `'SPK mute'` (`numid=177`) — в [CURRENT_STATUS.md](../compatibility/CURRENT_STATUS.md) и [KNOWN_ISSUES.md](KNOWN_ISSUES.md) |
| HARDWARE (прочие модели и Multiroom HW) | `Mini 1/2/3/3 Pro`, `Lite 2`, `Midi`, `Station 2/3`, `Street`, `Max`, физический Multiroom | NOT VERIFIED (HW) | `Station 1` и `Duo Max` — `UNSUPPORTED`; остальные модели не проверялись на физ. стенде |
| CI (GitHub Actions runner) | Удалённый запуск `.github/workflows/ci.yml` | NOT VERIFIED | Workflow проверен локально по шагам; удалённый раннер в песочнице не запускался |

---

## Исторический базовый прогон PRE-RC (`1.0.0-pre-rc.20261122`, архивный ориентир для stress/30m soak)

Данные 30-минутного soak-теста и 1000-циклового стресса контроллера Mute зафиксированы в предыдущей базовой ревизии PRE-RC:

1. **Контроллер Mute (стресс, Windows amd64):** 12,21 с, пиковый working set 70 090 752 байт, последний RSS 68 055 040 байт, CPU 19,02 с суммарно, 230–249 Windows handles.
2. **Комплексный soak `TestSoak_LongRealistic` (Windows amd64, 30m `1800,41 с`, `17 114` циклов, дисковая SQLite):** RSS `28,68 → 84,22 МБ`, post-GC `HeapAlloc` `1,28 → 3,10 МБ`, `goroutines` `22 → 24`, Windows `handles` `402 → 450`. На текущей ветке очищенная сборка прошла штатный прогон `tests/soak` с `Clang -race`.
