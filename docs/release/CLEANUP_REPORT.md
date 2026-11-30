# Очистка OpenQuasar 1.0.0

**PRE-RC**, 25 ноября 2026. База `3447ea7`, ветка `codex/openquasar-cleanup-optimization`. Рабочее дерево финализации и пользовательские данные сохранены.

## Spotter

Исправлены три воспроизводимых дефекта. Остановка возвращала управление до освобождения reader. Сброс счётчика Chen оставлял прежнюю позицию кольца. Встроенная модель сохраняла временные активации SVDF после сброса тракта. Теперь остановка ждёт закрытия reader, а границы аудиосессии очищают фонетическую, модельную и DTW-историю. Защищены обновление шаблонов одновременно с обработкой PCM и вычисление уверенности при точном совпадении. Счётчик аудио расширен для ARM32. Пороги сохранены.

В [руководстве](../wakeword-integration.md) описаны владение микрофоном, формат, настройки, Mute, enrollment и передача события Voice. Причина отказа на конкретной физической станции остаётся открытой. Доступные материалы YSE не доказывают точность детектора. В проверенных путях экспорта `result.json` не оказалось.

## Упрощение и приватность

- Убраны тестовый адаптер с пятью ненужными методами, неиспользуемые поля признаков и обёртка выбора последних кадров. Общий mutex защищает подписки и выдачу PCM. Комментарии в коде объясняют владение буфером и момент закрытия reader.
- Инициализация окна вынесена в конструктор. Коэффициенты FFT вычисляются один раз. Заполненная очередь подписчика больше не создаёт выбрасываемую копию кадра. Получатели по-прежнему получают независимые буферы.
- Удалён вывод текста распознавания, пользовательского запроса, ответа и URL воспроизведения из изменённых штатных сообщений. Тест проверяет, что обработчик получает текст, а обычный лог его не раскрывает.
- В исходном этапе Codex (`4701d9e`) удалённых файлов и зависимостей было 0. Последующие коммиты ветки (`8289887`–финал) удалили мёртвый код и 7 отслеживаемых артефактов (`.zcode/plans/*`, `build/openquasar-client-arm64`, `tone16k.raw`, `tone48k.raw`, `tools/inspect_mp3.go`), а также временные `bin/evidence/probe*`. YASS закреплён локально. Go tidy для YASS чист, у корневого модуля сравнение `go mod tidy -diff` даёт те же строки `go.sum` с другими окончаниями строк (`go.mod` без изменений). Прямые зависимости панели используются, в том числе bits-ui в форме настроек. Архивные свидетельства сохранены.

## Измерения до и после

Windows amd64, Ryzen 7 5700X, Go 1.27.4. Медиана трёх запусков. Микробенчмарки выполнялись при фоновой нагрузке сборки. Для тракта использован отдельный процесс без HAL с одним движком в штатной конфигурации и 100 000 вызовов ProcessChunk с 320 нулевыми байтами после GC. CPU и пиковый working set процесса опрашивались каждые 50 мс.

| Показатель | 3447ea7 | После очистки |
|---|---:|---:|
| Полная очередь, нс/операцию | 91,95 | 25,61 |
| Полная очередь, байт / аллокаций на операцию | 320 / 1 | 0 / 0 |
| FFT512, нс/операцию | 9 792 | 4 044 |
| FFT512, аллокаций на операцию | 0 | 0 |
| Обработка 10 мс PCM, нс/кадр | 10 338 | 6 098 |
| CPU процесса, мс на 100 000 кадров | 1 000 | 609 |
| Пиковый working set, байт | 14 303 232 | 14 524 416 |
| Выделено за 100 000 кадров, байт / аллокаций | 1 792 / 1 | 0 / 0 |
| Goroutines после цикла | 1 | 1 |
| Клиент Linux amd64 / arm64 / ARMv7, байт | 11 428 000 / 10 616 992 / 11 010 208 | те же размеры |
| Клиент Windows amd64, байт | 11 759 616 | 11 760 640 |
| Отслеживаемые Go-файлы / каталоги с Go | 374 / 111 | 374 / 111 |
| Go-файлы без тестов / строки, включая инструменты и YASS | 215 / 54 988 | 215 / 54 999 |
| Модули в go list -m all, включая основной | 41 | 41 |

Первый запуск каждой версии дал пиковый working set около 53 МБ. Разброс исключает вывод об экономии памяти процесса. Таймер инициализации движка вернул 0 мкс на обеих версиях. Время запуска полного клиента, CPU и RSS физической станции остаются без сопоставимого измерения.

## Проверки и ограничения

| Область | Результат |
|---|---|
| Go | PASS — make test, e2e, vet, fmt-check, matrix-check, check-secrets, cross и go test -race ./... |
| Spotter | PASS — синтетическая активация до и после Mute, изоляция истории, 20 повторов целевых тестов, фрагментированный reader и закрытие захвата |
| YASS и панель | PASS — тесты Go YASS, Svelte check, два теста Vitest, проверка вшитой сборки и два сценария Chromium с mock REST |
| Голос на Lite 1 | BLOCKED до отдельной сессии с владельцем. Предыдущая read-only диагностика показала Master 50% и штатный maind с открытым захватом. Для приёмки согласованы свободный PCM, Master ≤15%, десять нажатий Mute и проверка слышимости |
| Точность на речи, длительный soak и удалённый CI для этой ревизии | NOT VERIFIED |

Промежуточный тест повторной активации зависел от разрешения таймера Windows. После перехода на виртуальное время он прошёл 20 повторов и общий прогон. Сырьё измерений и локальные журналы находятся в игнорируемом каталоге `bin/evidence`. На этой ветке аппаратные операции и развёртывание на production не выполнялись.

## Коммиты

- `78af014` — таблица коэффициентов FFT и бенчмарк.
- `ae4c973` — владение capture, сброс истории и регрессии spotter и wakeword.
- `445cd53` — приватность журналов Voice.
- `4701d9e` — руководство, матрица и первичная версия этого отчёта.
- `8289887` — `spotter.Engine.Running()`, сброс состояния при `SetKeyword`, подписка до `suspendPlayback()` в UniProxy, earcon-подавление для `asrMode == "none"`, общий захват в CLI и регрессионные тесты.
- `e37e882` — удаление мёртвого кода (25 файлов, +61/-630 строк) и дедупликация Rotor/Bluetooth-обработчиков.
- `3828353` — оптимизация ресемплера `client/pkg/media/resample.go` и кеширование пулов корневых сертификатов (`quasarcfg.DefaultRootCAs`, `yandexmusic.cachedRootCAs`).
- `c86c31e` — удаление 7 отслеживаемых артефактов/планов/утилиты и обновление `.gitignore`.
- Замена placeholder-тестов в `client/pkg/yandexmusic/music_test.go` на вызовы реальных методов клиента через mock HTTP transport и актуализация отчётов.

## Продолжение очистки и оптимизации (`4701d9e`..финал)

1. **Spotter, Voice и CLI (`8289887`).** В `client/pkg/spotter/spotter.go` добавлен `Running()`, а `SetKeyword()` сбрасывает акустическое состояние через `resetProcessingLocked()`. В `client/pkg/alice/coordinator.go` выделены `suspendPlayback()` и `subscribeVoiceAudio()`: UniProxy подписывается синхронно до приостановки воспроизведения и запуска горутины чтения, канал проверяется на `nil`, очистка объединена через `sync.OnceFunc`; режим `asrMode == "none"` подавляет споттер на время earcon через `acquireSuppression()` + `suspendPlayback()`. В `client/pkg/clientcli/cli.go` команда `testSpotterListening` переиспользует подписку запущенного `SpotterEngine.SubscribeAudio()` вместо конкурирующего `StartCapture`.
2. **Мёртвый код и упрощение (`e37e882`, `c86c31e`).** Удалены неиспользуемые функции/структуры (включая `BuildTextInputProto`, `BuildVoiceInputJSON`, `newCloudProvider`, `ResolveSessionFirstTrackID`, неиспользуемые поля/константы/тестовые хелперы), дедуплицированы запросы Rotor и статусы Bluetooth (25 файлов, +61/-630 строк в `e37e882`), а также удалены `.zcode/plans/*` (3 файла), `build/openquasar-client-arm64` (15 163 166 байт), `tone16k.raw`, `tone48k.raw` и `tools/inspect_mp3.go`. Отслеживаемых `.go` файлов стало 373 (каталогов 111), без тестов — 214 (54 577 строк), модулей в `go list -m all` — 41.
3. **Производительность (`3828353`, Ryzen 7 5700X, Go, `-count=3`, медиана).**
   - `BenchmarkResampler44kTo48k-16`: 2 351 214 нс/op (398 905 Б, 60 allocs) -> 518 051 нс/op (18 992 Б, 3 allocs), ~4,5x быстрее и на 95,2% меньше аллоцированной памяти за счёт курсора `head` вместо сдвига `copy(r.frames, r.frames[drop:])` и встроенного входного буфера.
   - `BenchmarkResampler48kTo16k-16`: 1 108 795 нс/op (430 909 Б, 64 allocs) -> 326 172 нс/op (18 992 Б, 3 allocs), ~3,4x быстрее и на 95,6% меньше аллоцированной памяти.
   - `BenchmarkNewHTTPClient-16`: 34 066 нс/op (1 776 Б, 14 allocs) -> 271,9 нс/op (240 Б, 2 allocs) за счёт кеша пула корневых сертификатов, чувствительного к `CA_CERTIFICATES`.
   - `BenchmarkEngineProcessChunk-16`: 6 128 нс/op, 0 Б/op, 0 allocs/op.
4. **Регрессионные тесты и статус.** Заглушки в `client/pkg/yandexmusic/music_test.go` заменены на тесты реальных `ResolveTrackURL`, `ResolveSessionTrackList` и `FetchNextRotorBatch` через локальный mock transport (`TestMP3Decoder` пропускается без `OPENQUASAR_LIVE_TESTS=1`). Статус релиза остаётся **PRE-RC**; реальная голосовая приёмка на Lite 1 ждёт окна владельца.

## Доводка клиента и финальная верификация (после `54b1f60`)

1. **Spotter и Wakeword (`client/pkg/spotter`, `client/pkg/wakeword`).**
   - В `client/pkg/wakeword/wav.go` добавлен пропущенный 4-байтовый размер чанка `fmt ` (`16`) и выравнивание нечётных чанков в `readWav` — без этого `SaveTake`/`RecordTake` WAV-файлы не открывались при построении шаблонов. В `enroll.go` и `detector.go` исправлен `trimSilence` на ненулевом шумовом фоне (`minE + (maxE-minE)*pct/100`), убран штраф `+8` кадров (`qLen := len(tmpl)`), добавлен счётчик `validFrames` (исключает 2-секундное «глухое окно» после `Reset()`) и перекалиброван `wordThreshold` (`2.0 + sensitivity*2.2`).
   - В `client/pkg/spotter/phonetic.go` и `spotter.go` устранено замерзание `noiseFloor` (двусторонняя адаптация по 30-кадровому `blockMin` и пополосным `nfLow`/`nfMid`/`nfHigh`/`nfSib`), вычитание шума переведено в энергетическую область (`subtractNoiseFloor`), разведены `/s/` и `/i/` (`cSib > cHigh+0.2`), добавлен учёт пауз (`missFrames`), исправлен расчёт прогресса `"Яндекс"` (`PhonemeYA..SY`, устранён перелив `score=2.000`) и вес фонетического score в пороге активации (`0.80*pScore + 0.20*smoothScore`).
   - **Честная оценка точности на речи (Irina TTS и синтетические пробы, `sensitivity=medium`).** Встроенный `PhoneticSpotter` + `nnet.AcousticModel` являются облегчённой clean-room аппроксимацией (`BenchmarkPhoneticSpotter_ProcessFrame-16`: медиана **100,8 нс/op**, **0 Б/op / 0 allocs**; `BenchmarkEngineProcessChunk-16`: медиана **6 174 нс/op**, **51,83 МБ/с**, **0 Б/op / 0 allocs**) и **не эквивалентны** нейросетевым ML-моделям оригинальной Алисы.
     - «Алиса»: уверенно детектирует чистые и музыкальные фразы (`pos_alisa`: 0.896, `fast`: 0.949, `slow`: 0.909, `vkluchi`/`gromche`/`skazka`/`music`/`time`/`weather`, `pos_alisa+music`: 0.809, `pos_alisa_mus+music`: 0.906) при 0 `FP` на `neg_alibi`, `neg_privet`, `neg_stakan`, `neg_stop`, `neg_alice_en`, `neg_alisa_no_slisno`, `neg_politsiya`, 5 контрольных фразах `phrase_*.wav`, `skolko_vremeni.mp3`, `music_bed_3s`, `white_noise_3s`; пропускает (`FN`) сильный шум (`pos_alisa+noise600`, `pos_alisa_mus+noise600`) и сильно пониженный голос (`pos_alisa_deep`); сохраняет `FP` на фонетически близких или длинных фрагментах (`neg_dialog`: 1, `neg_lisa`: 2, `neg_ulitsa`: 1, `neg_melissa` с подстрокой «Василиса»: 1, `neg_news`: 2).
     - «Яндекс»: детектирует `pos_yandex` / `fast` / `slow` / `music`, но остаётся склонным к `FP` на произвольной русской речи и пропускам в шуме.
     - Персональный DTW `wakeword` (2 эталона Irina): при `sens=0.5` — 3 попадания (`pos_alisa`, `fast`, `slow`) и 0 `FP`; при `sens=0.7` — 4 попадания (+ `pos_alisa_gromche`) и 1 `FP` (`neg_alibi`).
     - На Station Lite драйвер `third_party/yass/internal/drivers/lite/station.go` читает 48 кГц 8-канальный PDM → 16 кГц моно PCM без активного AEC в `StartCapture` (`AECDevice: "multi_capture"` выделен отдельно), поэтому устойчивость при громкой музыке требует натурной проверки.
2. **Унификация ресемплера (`pkg/audiowav`, `client/pkg/media`, `client/pkg/yandexmusic`).**
   - Удалён дублирующий `streamResampler` из `yandexmusic`; единый ресемплер вынесен в `pkg/audiowav` (`Resampler`, `NewResampler`, `NewChannelResampler`, `Reset`) для mono и stereo без накопления ошибки сдвига и 32-битного переполнения на длинных потоках (`r.phase -= float64(drop)`), с обработкой неполного кадра (`ErrUnexpectedEOF`).
   - Добавлены тесты точности относительно эталона `float64` (`<= 1 LSB` на 44,1→48, 48→16, 22,05→16, 16→48, 8→44,1 кГц), инвариантности произвольного разбиения на фрагменты и `FuzzResampler_SplitInvariance` (107 225 запусков без сбоев).
   - Производительность (Ryzen 7 5700X, Go, `-count=3`, медиана): `BenchmarkResampler44kTo48k-16` **597 848 нс/op** (295,06 МБ/с, **18 992 Б / 3 allocs**), `BenchmarkResampler48kTo16k-16` **372 562 нс/op** (515,35 МБ/с, **18 992 Б / 3 allocs**).
3. **Кеш Root CA (`pkg/rootca`) и lifecycle-исправления.**
   - Общий кеш `rootca.DefaultCache` отслеживает `CA_CERTIFICATES`, `os.Stat` и SHA-256 содержимого, безопасно откатывается на системные сертификаты при удалении или повреждении PEM-файла и возвращает `pool.Clone()` для изоляции вызывающей стороны (`BenchmarkNewHTTPClient-16`: медиана **14 306 нс/op**, **1 120 Б / 12 allocs**, ценой обязательного клонирования пула).
   - В `client/pkg/alice/coordinator.go` 3 дублирующиеся LED-горутины громкости сведены к `flashLED` с `ledFlashTimer` и отменой в `Close()`; в `client/pkg/bluetooth/bluetooth.go` добавлены проверки `m.closed` при старте/таймерах сопряжения.
4. **Секреты, документация и soak-тесты.**
   - Удалены реальные значения токена/учётной записи в `PROGRESS.md` и реалистичный шаблон OAuth-токена в `quasarcfg_test.go`; расширен `tools/check_secrets_test.go` (PEM-ключи, `spak_`, `y0__`, `AQVN`, `2:AAA:`, `AIza`, `sk-`, без вывода значений).
   - Упорядочен [индекс документации](../README.md); генератор `tools/matrix_gen/main.go` помечает `docs/compat/matrix.md` как исторический срез со ссылкой на [текущую матрицу](../compatibility/CURRENT_STATUS.md).
   - Добавлены программные soak-тесты `tests/soak`: **500 переподключений Wire** (2,08 с; горутины 9 → 7; heap 752 704 → 2 881 168 Б) и **500 переподключений SSE** (0,44 с; горутины 6 → 6; heap 808 264 → 894 424 Б), а также проверка error recovery (0,23 с; горутины 2 → 2). Статический контракт `deployments/station-release.sh` и `rollback-client.sh` подтверждён (`TestDeploy_InstallerAndRollbackContract` пропускает выполнение bash-скрипта на Windows без POSIX `sh`/`sha256sum`).
   - Аппаратная приёмка на Station Lite 1 (`10.10.10.143`) остаётся **BLOCKED** до явного окна владельца; статус релиза — **PRE-RC**.

## Финальная стабилизация Spotter, `multi_capture` AEC, RootCA/HTTP и soak (после `16919df`)

1. **`multi_capture` AEC (`pkg/audiowav/aec.go`, `client/hardware/audio.go`, `client/pkg/clientconf/config.go`, `client/internal/app/builder.go`, `client/pkg/spotter`, `client/pkg/alice/coordinator.go`).**
   - Реализован синхронный 6-канальный декодер `NewAECReader` (`48 → 16 кГц` через 27-отводный Hamming sinc антиалиасинговый КИХ-фильтр `fc = 5800 Гц`, DC-блокер `0,995`, двухконтурный 16 кГц PFDAF `B=128, N=256, P=20` = 160 мс хвост, `0 B/op`). Замеры `pkg/audiowav`: **59,69 дБ** подавления алиасинга (10→6 кГц против 500 Гц), **64,74 дБ** ERLE на имитации ИХ Lite (32,5 мс), **63,72 дБ** SNR при double-talk, **18,20 → 34,68 дБ** ERLE после +9 дБ шага тракта.
   - `StreamAdapter.StartAECCapture` и `aecFallbackReader` автоматически откатываются на `StartCapture` при отсутствии или раннем EOF `multi_capture`. В `spotter_test.go` подтверждены `TestAECReaderAndSpotter_PlaybackRejectionAndBargeIn` (подавление эха воспроизведения + обнаружение ближнего barge-in) и `TestSpotter_CooldownSensitivitiesAndReactivation` (`high/medium/low`: пороги `0,38 < 0,44 < 0,52`, cooldown 600 мс и реактивация после подавления/TTS).
2. **Точность `PhoneticSpotter` и честные границы (разделённый корпус: `calibration` / `val_pos` / `val_neg`).**
   - В `client/pkg/spotter/phonetic.go` добавлены оценка голосовой полосы `eVoice` (`bins 1..5`), стационарная шумовая адаптация, пополосное вычитание шума (`snrLow`/`snrMid`/`snrHigh`/`snrSib`), валидация открытого `/a/` по F2 (отсечение `/u/` и `/e,i/`), обязательный провал `/l/`, вокализованность `/i/` (`>=3` кадров), фильтр аффрикаты `[t]` перед `/s/` (`iStopGapFrames`) и требование падения `eVoice` на глухом `/s/`.
   - **Разделённые замеры на синтетическом + TTS-корпусе (`eval_spotter_split.go`, база — русские TTS пробы Irina + OLA/шумовые/реверб/AEC-трансформации; реальные записи разных живых дикторов с микрофонов в этой сессии не проверялись):**
     - `alisa low`: `calibration` `TP=4/4 FN=0 (0,0% FRR, avgLat=424 мс) | FP=5 / 40,9 с (439,9 FA/ч)`; `val_pos` `TP=11/16 FN=5 (31,2% FRR, avgLat=532 мс)`; `val_neg` `FP=6 / 126,4 с (170,9 FA/ч)` (`-45,5%` от исходных `11 FP`).
     - `alisa medium`: `calibration` `TP=4/4 FN=0 | FP=6 / 40,9 с (527,9 FA/ч)`; `val_pos` `TP=11/16 FN=5` (пропуски на `vp_male_m5st`, `vp_child_p35st`, `vp_snr10dB_noise`, `vp_snr5dB_noise`, `vp_music_overlay`); `val_neg` `FP=7 / 126,4 с (199,4 FA/ч)` против базовых `11 FP / 313,3 FA/ч` (`-36,4%`), при **0 `FP`** на «Елизавета», «Лиза» (былина), «улица» (снег), TTS-ответе и `phrase_*.wav`.
     - `alisa high`: `calibration` `TP=4/4 | FP=6`; `val_pos` `TP=11/16`; `val_neg` `FP=8 / 126,4 с (227,9 FA/ч)`.
     - `"yandex"` (`medium`): `calibration` `TP=2/2 | FP=11`; `val_pos` `TP=3/3`; `val_neg` **`FP=39 / 126,4 с (1110,9 FA/ч)`** — **экспериментальный режим**, не пригоден для продакшена без нейросетевого KWS (сравнение ARM-кандидатов вынесено в [руководство wakeword](../wakeword-integration.md)).
3. **Fail-closed RootCA, переиспользование HTTP `Transport` и даунсемплинг `48 → 16 кГц`.**
   - `pkg/rootca`: при явно заданном `CA_CERTIFICATES` (отсутствующий, нечитаемый, пустой или повреждённый PEM) кеш **не откатывается** на `SystemCertPool()` и вендорские пути (`fail-closed`, возвращает пустой `*x509.CertPool`), а повторное хеширование SHA-256 ограничено окном `<2 с` от сборки кеша (`statesMatch` вне 2 с работает только по `os.Stat`), добавлен `PoolIfChanged(knownGen)` без лишнего `Clone()`.
   - `client/pkg/yandexmusic`: `NewHTTPClient` переиспользует общий keep-alive `*http.Transport` с привязкой к поколению `rootca.DefaultCache` (при смене `CA_CERTIFICATES` создаёт новый `Transport` и закрывает idle-соединения прежнего); `BenchmarkNewHTTPClient-16`: ~**13 812–16 510 нс/op**, **976 Б/op**, **9 allocs/op**.
   - Проверен антиалиасинг даунсемплинга `48 → 16 кГц`: линейная интерполяция даёт `-3,52 дБ` SNR при 10→6 кГц и срывает Spotter (`hits=0` при гармонике 10,5 кГц на речи `pos_alisa.wav`), тогда как 27-отводный КИХ `AECReader` сохраняет **`+56,23 дБ` SNR** и уверенную детекцию (`hits=1`, оценка `0,981`). Линейный `audiowav.Resampler` намеренно оставлен эталонным (`<= 1 LSB`) для апсемплинга (`44,1 → 48 кГц`).
4. **Аудит истории секретов, ABI и `-race` / Soak-тесты.**
   - История Git подтвердила утечку старого ключа Soloist `spak_` в `PROGRESS.md` (коммит `965d322`, зачищено в `aab09e9`; в `HEAD` и архивах секретов нет) — владельцу необходимо отозвать/перевыпустить ключ.
   - Lite 1: ядро `aarch64` Linux `4.9.68` с `armhf` ELF32 userspace (`maind` / `libc-2.30.so`); статически собранный `CGO_ENABLED=0 linux/arm64` клиент работает нативно рядом с ARM64 Soloist (`ld-linux-aarch64.so.1`), что подлежит окончательной проверке `/proc/<pid>/maps` на этапе A.
   - Устранена гонка закрытия SSE в `tests/soak/soak_test.go` (`TestSoak_SSE500Reconnects`: `DisableKeepAlives: true`, `reqCancel()` до `resp.Body.Close()`, ограниченное ожидание освобождения `503`); полный прогон `go test -race -count=1 ./...` в основном модуле и `third_party/yass` (Go 1.27.4 + Clang, `CGO_ENABLED=1`) выполнен с **0 ошибок**.
   - Добавлен управляемый комплексный soak-тест `TestSoak_LongRealistic` (`tests/soak/long_soak_test.go`, `OPENQUASAR_LONG_SOAK=1`, по умолчанию `30m`, дисковая SQLite БД). Подтверждены: `-race` `15 с` (`314` циклов: `rss=118,4 → 126,5 МБ`, `heapAlloc=1,30 → 1,52 МБ`, `goroutines=22 → 24`, `handles=413 → 429`), не-race `90 с` (`3 029` циклов: `rss=28,6 → 75,3 МБ`, `heapAlloc=1,27 → 3,01 МБ`, `goroutines=22 → 22`, `handles=390 → 436`) и **полный 30-минутный прогон (`1800,41 с`, `17 114` циклов):** `rss=28,7 → 84,2 МБ` (`81,2 МБ` на 10 м), post-GC `heapAlloc=1,28 → 3,10 МБ` (`3,15 МБ` на 10 м → `3,10 МБ` на 30 м — нулевой рост кучи на стационарном участке), `heapInuse=3,33 → 6,34 МБ`, `goroutines=22 → 24`, Windows `handles=402 → 450` (выход на плато `450` с 11-й по 30-ю минуту), `cpuDelta=87,17 с` (~4,8% 1 ядра), `numGC=9 → 450`.

Для допуска RC требуется пройти [аппаратную приёмку](HARDWARE_ACCEPTANCE.md). Архив, его хеш и результат сборки из независимой распаковки идентифицируются в сообщении о передаче.
