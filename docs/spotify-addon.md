# Дополнение Spotify (Spotify Connect) в OpenQuasar

Статус: **CONFIRMED** на Yandex Station Lite (ARM64, прошивка 0.369, RAM-only деплой).
Документ описывает архитектуру, развертывание, модель громкости, голосовые
сценарии, эксплуатационные находки и восстановление после перезагрузки.

---

## 1. Что это даёт

Колонка становится полноценным приемником **Spotify Connect** на базе официального
демона [Spotify Soloist](https://github.com/spotify/soloist):

| Возможность | Как пользоваться |
|---|---|
| Spotify Connect | Колонка видна в приложении Spotify (телефон/ПК) как «Station Lite Spotify» |
| Голосовой поиск треков | «Алиса, включи Bohemian Rhapsody» — поиск в каталоге Spotify и запуск |
| Жанры и настроения | «Алиса, включи рок» / «музыку 80-х» — играется плейлист, а не случайный трек с таким названием |
| Любимые треки | «Алиса, включи мои любимые треки» — личная медиатека (до 50 треков в очередь) |
| Быстрые команды | «дальше / назад / пауза / продолжи / стоп / сначала» — мгновенно, без сетевого круга |
| Перехват отказа «Плюс» | Яндекс отказал из-за подписки → трек автоматически ищется и играется в Spotify |
| Сенсорные кнопки | Play/Pause, Vol+/Vol- на корпусе управляют Spotify |
| Ползунок в приложении Spotify | Синхронизируется с физической громкостью колонки |
| Voice Ducking | При «Алиса…» громкость приглушается, после ответа восстанавливается |
| Wire API | Команды `spotify.play|pause|next|prev|status` через plugin.Manager |
| CLI | `openquasar-client cli spotify [status|play|pause|next|prev|vol]` |

Без включенного дополнения клиент работает как раньше: все потребители зависят
только от интерфейса и проверяют его на nil.

---

## 2. Архитектура

### 2.1 Границы (главный принцип)

Ядро OpenQuasar **не импортирует** пакет `client/pkg/spotify`. Точка сборки
(`client/internal/app/builder.go`) — единственное место, знающее о дополнении.
Все потребители работают через нейтральный контракт:

```
client/adapters/addons.go          ← контракт PlaybackAddon + AddonState
client/pkg/spotify/                ← реализация дополнения (может быть вынесена)
client/internal/app/builder.go     ← композиция: создается только при spotify.enabled
```

```
                 ┌─────────────────────────────────────────────┐
                 │        app/builder.go (точка сборки)        │
                 └───────┬──────────────────┬──────────────┬───┘
      adapters.PlaybackAddon│   plugin.Plugin│              │ VolumeApplier
                 ▼          ▼                  ▼              ▼
        ┌──────────────┐ ┌──────────────┐ ┌─────────────┐ ┌──────────────┐
        │ alice.Coord  │ │ control.     │ │ sdk/plugin  │ │ hal.Audio    │
        │ (голос)      │ │ ButtonCtrl   │ │ (Wire v1)   │ │ (ALSA микшер)│
        └──────────────┘ └──────────────┘ └─────────────┘ └──────────────┘
```

Контракт `PlaybackAddon` (см. `client/adapters/addons.go`): `Suspend()`
(ducking), `Play/Pause/Stop/Next/Prev/Seek/SetVolume`, `State() AddonState`,
`RouteUserQuery(query) (action, searchQuery, explicit)` и `PlayQuery(ctx, q)`.

### 2.2 Компоненты пакета `client/pkg/spotify`

| Файл | Ответственность |
|---|---|
| `types.go` | Протокол WebSocket API Soloist (`CommandRequest`, `Event`, `TrackItem`) и `PlaybackState` |
| `client.go` | WS-клиент Soloist: команды, автопереподключение (2 c), события `track_changed`/`playback_changed`/`volume_changed`/`auth_state`/`error` |
| `search.go` | Spotify Web API: Client Credentials (каталог), user refresh-token (медиатека), SNI-прокси, жанровая эвристика |
| `command.go` | Регулярный парсер русских плеерных фраз (адаптация quasar-bridge) и извлечение поискового запроса |
| `manager.go` | Конфиг, жизненный цикл менеджера, WS-connect loop |
| `process.go` | Поиск бинарника, подготовка (flash/memfd), bundled-загрузчик, супервизия с backoff, зачистка сирот, окружение (malloc/apulse/zram) |
| `extract.go` | Атомарная распаковка `soloist.gz` на постоянный носитель |
| `memfd_linux.go` / `memfd_other.go` | Fallback-распаковка в memfd (fileless exec) |
| `sysproc_linux.go` / `sysproc_other.go` | `PDEATHSIG` + зачистка сирот по cmdline (Linux); no-op на прочих ОС |
| `adapter.go` | `PlaybackAddon`: управление, громкость через ALSA, ducking, PlayQuery/PlayLiked |
| `plugin.go` | Регистрация Wire-команд `spotify.*` |

### 2.3 Цепочка голосового запуска трека

```
«Алиса, включи Bohemian Rhapsody»
  → ASR → resp.UserQuery = "включи bohemian rhapsody"
  → (a) быстрая команда? ParsePlaybackCommand → нет
  → Megamind отвечает «нужна подписка Плюс» (или music_play)
  → musicFallbackForPlus(): RouteUserQuery → searchQuery="bohemian rhapsody"
  → SearchResolver: SNI-прокси → api.spotify.com → spotify:track:2JiDi0qA...
  → Soloist WS: play URI → apulse → ALSA → динамик
```

Быстрые команды («дальше» и т.п.) перехватываются **до** ответа Megamind
и исполняются локально (~мс): в голосовом пути (`OnWakeWord`) и в текстовом
(`Ask` — работает и для приложения «Дом с Алисой» через Glagol).

---

## 3. Запуск Soloist на Станции

Актуальный способ локальной сборки, диагностики и ограничения перезапусков описан в [Soloist Lite Runtime](architecture/SOLOIST_LITE_RUNTIME.md). Упоминания memfd, zram по умолчанию и зачистки сирот ниже относятся к историческим прогонам.

### 3.1 Проблемы совместимости и их решения

| Проблема | Факт | Решение |
|---|---|---|
| glibc | Официальный Soloist требует **glibc 2.38**, в прошивке Станции — **2.30** (`/lib/libc-2.30.so`) | Дистрибутив поставляется с `lib64/` (собственный glibc); запуск через `lib64/ld-linux-aarch64.so.1 --library-path lib64` |
| Звук | Soloist поддерживает только PulseAudio/PipeWire; в Станции — чистая ALSA | **apulse** (`libpulse.so.0` из комплекта) транслирует PA→ALSA; `APULSE_PLAYBACK_DEVICE=plug:default` |
| RAM | Станция Лайт — **238 МБ**; memfd с распакованным бинарником = 27 МБ shmem → **OOM-kill** через минуту игры | Распаковка на flash: `<extract_dir>/soloist.run` (по умолчанию `/data/openquasar/spotify/bin`); исполняемый образ живет в page cache и выгружается ядром под давлением |
| Кэш аудио | Рост кэша в tmpfs (= RAM) при воспроизведении | Кэш на flash: `/data/openquasar/spotify/cache`, `--cache-size 100` (Soloist принимает только ≥100 или 0) |
| Сироты | `kill -9` демона оставлял Soloist, держащий singleton-lock data-каталога («another session is running») + WS-порт; memfd-сироту нельзя найти по слову «soloist» в cmdline | `PDEATHSIG=SIGKILL` на ребенке + зачистка сирот перед стартом (поиск по data-каталогу в `/proc/*/cmdline`) |
| Ключ | Soloist **не читает** `SOLOIST_API_KEY` из окружения | Передача флагом `--api-key` (маскируется в логах) |
| Гео-блок | `api.spotify.com` из РФ: 403 «Spotify is unavailable in this country» (токен при этом выдается) | SNI-прокси в `SearchResolver` (`search_proxy: "5.175.161.40"`): TLS завершается на Spotify, ключи через прокси не проходят |
| Истечение сборки | Soloist завершается с **exit code 10** через 90 дней после сборки | Супервизор распознает и не ретраит до обновления бинарника |

### 3.2 Runtime-каталог дополнения

Дополнение владеет собственным каталогом (по умолчанию `/tmp/openquasar/spotify`):

```
/tmp/openquasar/spotify/          ← runtime (RAM, исчезает при перезагрузке)
├── bin/soloist.gz                # сжатый бинарник (12.6 МБ вместо 32.7 МБ)
├── lib64/                        # bundled glibc + apulse + alsa-lib
│   ├── ld-linux-aarch64.so.1
│   ├── libc.so.6, libpulse.so.0, ...
│   └── alsa-lib/                 # плагины ресемплинга
├── data/                         # сессия Spotify (привязка аккаунта)
└── cache/                        # не используется при кэше на flash

/data/openquasar/spotify/         ← flash (переживает перезагрузку)
├── bin/soloist.run               # распакованный бинарник (page cache)
└── cache/                        # аудио-кэш Soloist (лимит 100 МБ)
```

Допустимы и несжатый `bin/soloist`, и оба варианта одновременно — супервизор
предпочитает несжатый, затем `.gz`. Никакие сторонние проекты не требуются:
их релиз лишь один из способов получить совместимый набор `bin/ + lib64/`.

### 3.3 Супервизия

- Рестарт с экспоненциальным backoff 2→30 c; exit 10 не ретраится.
- Вывод ребенка пробрасывается в лог демона (при заданных `ExtraFiles` Go
  направляет nil-Stdout/Stderr в `/dev/null` — без этого ошибки Soloist невидимы).
- CLI-режим (`-cli`, подкоманды `ask/spotify/...`) **не порождает** свой Soloist
  (`AutoStart=false`): без этого каждый cli-вызов создает конкурирующий процесс.
- glibc malloc тюнинг (`MALLOC_ARENA_MAX=1`, TRIM/MMAP thresholds) — RSS ~22 МБ.

---

## 4. Модель громкости

apulse **не применяет** громкость Soloist к звуку (механизмов Mixer-маппинга
нет; `APULSE_EXTERNAL_VOLUME` требует внешний контроллер; yield-файл — это
освобождение ALSA-устройства для 32-битной Алисы, не громкость). Поэтому:

```
Soloist  ──(полная шкала, initial_volume=100)──▶ apulse ──▶ ALSA dmix ──▶ динамик
                                                              ▲
   кнопки Vol+/Vol- ──────────────────────────────────────────┤
   «Алиса, громче/тише» (sound_set_level) ────────────────────┤
   ползунок Spotify (volume_changed событие) ─────────────────┤
   Voice Ducking (Suspend/restore) ───────────────────────────┘
                             адаптер: applyVolume → hal.Audio().SetVolume
```

Единая точка — `Adapter.SetVolumeApplier(fn)`. Синхронизация из приложения
Spotify реагирует **только на явные события `volume_changed`** (не на снапшоты
состояния), обратной петли нет: `applyVolume` не меняет громкость Soloist.

---

## 5. Настройка

### 5.1 `client.yaml`

```yaml
spotify:
  enabled: true
  device_name: "Station Lite Spotify"
  api_key: "spak_..."                    # developer.spotify.com/dashboard/soloist
  client_id: "..."                       # developer.spotify.com/dashboard (Web API)
  client_secret: "..."
  search_proxy: "5.175.161.40"           # SNI-прокси (гео-блок); опционально
  user_refresh_token: "AQAB..."          # «любимые треки»; см. spotify-login
  runtime_dir: "/tmp/openquasar/spotify"
  extract_dir: "/data/openquasar/spotify/bin"
  cache_dir: "/data/openquasar/spotify/cache"
  ws_port: 9090
  cache_limit_mb: 100                    # Мягкий лимит, MiB. Soloist получает --cache-size при >=100
  initial_volume: 100                    # Soloist на полной шкале (см. раздел 4)
  auto_start: true                       # в CLI-режиме игнорируется
  enable_zram: true

media:
  default_provider: "spotify"            # "yandex" | "spotify"
```

OpenQuasar подчищает кэш управляемого Soloist перед запуском и после
завершения процесса. `cache_dir` и `data_dir` должны быть отдельными,
не вложенными друг в друга каталогами. Значения от 1 до 99 MiB применяются
только при этой очистке. При непрерывно работающем процессе или ошибке
удаления размер кэша может превысить заданное значение.

### 5.2 CLI-флаги `openquasar-client`

`-spotify`, `-spotify-bin`, `-spotify-loader`, `-spotify-libs`, `-spotify-name`,
`-spotify-key`, `-spotify-client-id`, `-spotify-client-secret`, `-spotify-ws`,
`-spotify-auto`, `-music-provider`.

### 5.3 Пошаговое развертывание

1. **Дистрибутив Soloist** — получить совместимый набор `bin/soloist(.gz) + lib64/`
   (официальная сборка arm64 + bundled glibc; релиз проекта Horohi содержит готовый
   набор) и распаковать в `/tmp/openquasar/spotify/`.
2. **Ключ Soloist** — [developer.spotify.com/dashboard/soloist](https://developer.spotify.com/dashboard/soloist)
   (нужен Premium) → `spotify.api_key`.
3. **Ключи Web API** — [developer.spotify.com/dashboard](https://developer.spotify.com/dashboard)
   → Create app (Web API) → `client_id` + `client_secret`.
4. **Гео-блок** — если поиск возвращает 403, включить `search_proxy`.
5. **Привязка аккаунта** — открыть Spotify на устройстве в той же сети →
   Devices → «Station Lite Spotify» → запустить любой трек. Проверка:
   `cli spotify status` → `Logged in: true`. Привязка хранится в RAM
   (`data/`) и исчезает при перезагрузке.
6. **Любимые треки** — на ПК: `openquasar-client spotify-login <client_id> <client_secret>`
   → браузер → полученный `user_refresh_token` добавить в конфиг.

### 5.4 Восстановление после перезагрузки колонки

RAM-инсталляция исчезает; на flash остаются только
`/data/openquasar/spotify/bin/soloist.run` и кэш. Восстановление одной командой:

```bash
tools/spotify_redeploy.sh
```

Скрипт собирает клиент (ARM64), закидывает на колонку бинарник, `client.yaml`,
скрипты управления и re-provisioning Soloist-дистрибутива из локального архива
(переменные окружения: `ADB`, `SPEAKER`, `SOLOIST_TARBALL`, `SPOTIFY_API_KEY`).
После перезагрузки требуется заново привязать аккаунт в приложении Spotify (п. 5.3.5).

---

## 6. Диагностика

| Симптом | Проверка / причина |
|---|---|
| `Logged in: false` | Не выполнена привязка из приложения Spotify (п. 5.3.5) |
| `resolve failed: ... 403` | Гео-блок; включить `search_proxy` |
| `resolve failed: ... requires client_id` | Не заданы `client_id`/`client_secret` |
| `another session is running for data directory` | Сирота Soloist держит lock; зачистка происходит автоматически перед стартом, при повторении проверьте владельца lock и состояние собственного экземпляра |
| `soloist process exited: signal: killed` + `dmesg` содержит oom-kill | Не хватает RAM; проверить, что бинарник исполняется с flash (`extracted to ... soloist.run` в логе), кэш на flash |
| Громкость не меняется | Проверить, что в логе демона нет `APULSE_EXTERNAL_VOLUME`; проверить `amixer get Master` при `cli spotify vol N` |
| `command requires authentication` | Безобидно: `get_state` до привязки аккаунта |
| `CRITICAL: Soloist binary has expired` | Истек 90-дневный срок сборки — скачать свежую |
| `Permission denied` при запуске cli | После `adb push` бинарник теряет право выполнения: `chmod 755` |
| Диагностика memfd | `openquasar-client memfdtest <bin.gz> <loader> <libdir>` (Linux) |

---

## 7. Ограничения

- **RAM-only**: `/tmp`-часть runtime и привязка аккаунта исчезают при
  перезагрузке (на flash остаются только `soloist.run` и кэш).
- Сборки Soloist живут **90 дней** — нужен периодический redeploy свежего бинарника.
- «Любимые треки» — до 50 треков за раз (первая страница `/v1/me/tracks`).
- Поиск требует Client ID/Secret; медиатека — пользовательский refresh-токен.
- `--cache-size` Soloist: только ≥100 МБ или 0.
- Аудио-кэш на flash: раздел `/data` (~87 МБ) делится между `soloist.run`
  (33 МБ) и кэшем — при заполнении кэш перестает пополняться.

---

## 8. История подтверждений

- 2026-11-10: Soloist 1.3.10.13 (linux/aarch64) запущен на Станции Лайт через
  bundled glibc; WS API 127.0.0.1:9090; подключение клиента OpenQuasar; перехват
  «Плюс» → поиск → play URI — подтверждено логами (`playing URI spotify:track:...`).
- 2026-11-11: громкость через ALSA (30→[30%], 80→[80%]), переключение трека
  «дальше» (URI сменился), OOM устранен переносом образа и кэша на flash
  (90 c воспроизведения без рестартов, MemAvailable 93 МБ).
