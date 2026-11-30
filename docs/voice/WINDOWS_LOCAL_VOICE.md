# Локальный голос OpenQuasar на Windows

Стенд запускает whisper.cpp, Piper и обычный OpenQuasar Server на loopback.
Клиентский тест передаёт PCM штатному координатору после события активации,
использует Local Commands и проверяет WAV от серверного TTS. Для ввода и
вывода используются файлы. UniProxy и AI Gateway Chat в сценарии отключены.

## Компоненты проверенного стенда

| Компонент | Версия, лицензия и SHA-256 |
|---|---|
| [whisper.cpp, Windows x64 CPU](https://github.com/ggml-org/whisper.cpp/releases/tag/v1.8.3) | v1.8.3, MIT. `whisper-bin-x64.zip` · `d824b1e37599f882b396e73f1ee0bfd5d0529f700314c48311dcbd00b803321d` |
| [Whisper Small multilingual Q5_1](https://huggingface.co/ggerganov/whisper.cpp/blob/main/ggml-small-q5_1.bin) | Модель Whisper от OpenAI, MIT. `ggml-small-q5_1.bin` · `ae85e4a935d7a567bd102fe55afc16bb595bdb618e11b2fc7591bc08120411bb` |
| [Piper](https://pypi.org/project/piper-tts/1.8.0/) | `piper-tts==1.8.0`, GPL-3.0-or-later. SHA-256 опубликованного wheel Windows AMD64 · `5da9bfdb05dfe15da3536859d422e605483ffa6d2b3ec2c5b9593bae6b5aa6a4`. На стенде Python 3.14.8 и ONNX Runtime 1.32.0. |
| [Piper Dmitri medium](https://huggingface.co/rhasspy/piper-voices/blob/main/ru/ru_RU/dmitri/medium/MODEL_CARD) | Ревизия `5ec43b186ef915a195d3ddbcfd9916e76c503c3f`. Датасет OHF-Voice CC0, базовая модель Cori Samuel, Hi-Fi TTS reader 92, CC BY 4.0. ONNX · `9ed9941bac7373f2ec1be36627e0e71a349a59ca5522d4363fd50701db05193a`. JSON · `c3741c9c1558fc38e902fd80d39155c32a7d019d7d17e3a43eac66b7bd3fbe09`. |

Разместите файлы вне исходного дерева, проверьте их `Get-FileHash` и
распакуйте архив whisper.cpp. Используйте отдельное Python-окружение с
`piper-tts==1.8.0` и оставьте `.onnx.json` рядом с моделью. Таблица
указывает SHA-256 официального пакета Piper для установки. На проверенном
хосте использовалось уже подготовленное Python-окружение.

```powershell
./tools/local_voice/Invoke-LocalVoice.ps1 `
    -WhisperExe 'C:/voice-lab/whisper/Release/whisper-server.exe' `
    -WhisperModel 'C:/voice-lab/ggml-small-q5_1.bin' `
    -PiperPython 'C:/voice-lab/venv/Scripts/python.exe' `
    -PiperModel 'C:/voice-lab/ru_RU-dmitri-medium.onnx'
```

По умолчанию Piper готовит пять русских WAV на вход. Для собственных
записей укажите `-InputWavs` с файлами `clock.wav`, `timer.wav`,
`shopping.wav`, `calc.wav`, `repeat.wav` в формате PCM16 mono
продолжительностью до 7 секунд. Стенд печатает путь к WAV-ответам и логам.
Сервер использует SQLite в памяти и случайные учётные данные стенда.

## Результат программного прогона

29 ноября 2026 года, Windows amd64, whisper.cpp CPU с 4 потоками, входные
фразы синтезированы Piper. Время измерено на клиенте и включает локальный
HTTP через OpenQuasar Server.

| Запрос | Распознавание | Синтез | Проверка |
|---|---:|---:|---|
| Который час? | 4,662 с | 113 мс | Ответ о текущем времени |
| Поставь таймер на десять секунд | 4,492 с | 73 мс | Один таймер на 10 секунд |
| Добавь молоко в список покупок | 4,527 с | 79 мс | В хранилище добавлено «молоко» |
| Сколько будет два плюс два? | 4,496 с | 56 мс | «Получится 4» |
| Повтори | 4,540 с | 52 мс | Повтор «Получится 4» |

Пиковый working set процессов составил 369,2 МиБ (whisper.cpp),
210,9 МиБ (Piper) и 67,5 МиБ (OpenQuasar Server). За весь запуск процессы
потребили соответственно 90,89, 5,00 и 0,09 CPU-секунд. Тест проверил,
что PCM из WAV-ответа дошёл до программного аудиоприёмника. Точность на
человеческой речи, акустический wakeword и физическое воспроизведение
требуют отдельных прогонов.

## Stage 14 — локальный ASR на CUDA и CPU

Проверено на Windows amd64, Ryzen 7 5700X (8 физических ядер, 16 потоков),
RTX 4060 Ti (8 ГиБ, драйвер 621.14). whisper.cpp v1.8.3 использовал AVX2,
F16C, FMA и OpenMP на CPU, а CUDA-сборка подтвердила `CUDA0` (compute
capability 8.9) в своём журнале. VAD и параметры сбора команды клиента
в этом сравнении не менялись. Для Whisper использовался batch HTTP.

| Конфигурация | HTTP ready, с | Первый запрос, с | Прогретая медиана, с | CPU-секунды / пик RAM, МиБ | WER crowd | WER farfield | WER Piper |
|---|---:|---:|---:|---:|---:|---:|---:|
| Small q5_1, CPU 4 | 0,55 | 4,57 | 4,66 | 226,05 / 424 | 6/20 | 5/12 | 5/18 |
| Base q5_1, CPU 4 | 0,54 | 1,33 | 1,41 | 70,42 / 196 | 8/20 | 12/12 | 5/18 |
| Base q5_1, CPU 8 | 0,55 | 0,89 | 1,02 | 101,78 / 197 | 8/20 | 12/12 | 5/18 |
| Base q5_1, CPU 4, короткий контекст | 0,53 | 0,13 | 0,17 | 11,55 / 164 | 8/20 | 9/12 | 6/18 |
| Small q5_1, CPU 4, короткий контекст | 0,55 | 0,49 | 0,58 | 30,88 / 324 | 6/20 | 6/12 | 8/18 |
| Small q5_1, CUDA | 2,11 | 21,13 | 0,13 | 21,81 / 611 | 6/20 | 5/12 | 5/18 |
| Vosk Small RU 0.22, CPU | 0,55¹ | — | 0,43² + 0,019² | 6,91 / 236 | 0/20 | 5/12 | 0/18 |

¹ Загрузка модели Vosk внутри процесса. ² Отдельные медианы подачи
кадров и финализации в офлайн-пробе, без HTTP и ожидания окончания
речи. В той пробе 10 из 11 фрагментов дали хотя бы один непустой partial.
CPU-секунды — за запуск, RAM — пик рабочего набора процесса, GPU VRAM
здесь не измерялась. Для Whisper время запроса включает loopback HTTP.
Контрольный GET для CPU baseline и CUDA занимал 0,7–0,8 мс по медиане.
Подготовка WAV измерялась отдельно до старта сервера. В CPU baseline
медиана составила 5,4 мс, диапазон 4,2–16,2 мс (`wav_prep_s` в JSON).
Первый CUDA-запрос включал стоимость начальной инициализации
вычислений, сборка сообщала целевую архитектуру CUDA 5.2.

В WER указано число вставок, удалений и замен на число слов в референсе.
Нормализация убирает пунктуацию и различия `ё/е`, но формат числа
цифрами вместо слов считается ошибкой. Это измерение шести человеческих
записей и пяти синтетических фраз, без стратификации по дикторам, шуму и
громкости. Человеческие записи использовались для WER, отдельной
разметки Local Intent и слотов для этих фраз нет. Длительность входа
1,03–4,43 с. Короткий контекст `max(256, ceil(секунды × 50) + 64)`
оставлен в бенчмарке из-за ошибок на том же наборе.

### Воспроизведение измерений

Для подготовки используйте Python с `pyarrow==26.0.0` и тестовые шарды
Golos от [SberDevices](https://github.com/sberdevices/golos) по
[лицензии корпуса](https://github.com/sberdevices/golos/blob/master/license/en_us.pdf).
Использованы локальные Parquet-конверсии `bond005/sberdevices_golos_10h_crowd`
(`test-00000-of-00003-cad0cfaddbc8fa71.parquet`, строки 1, 21, 23) и
`bond005/sberdevices_golos_100h_farfield`
(`test-00000-of-00001-7fb58d4cda8ff9fe.parquet`, строки 103, 143, 634).
Индексы начинаются с нуля. Скрипт создаёт новую папку и пишет
`manifest.jsonl` с источниками и SHA-256 каждого клипа. Флаг
`--synthetic` принимает каталог `synthetic-inputs` от запуска Stage 13.
Храните клипы и отчёты с транскриптами вне дерева Git.

~~~powershell
python -B tools/local_voice/prepare_golos.py --crowd $crowd --farfield $farfield --synthetic $synthetic --out "$lab/samples"
python -B tools/local_voice/bench_whisper.py --server $whisper --model $model --threads 4 --manifest "$lab/samples/manifest.jsonl" --out "$lab/whisper"
python -B tools/local_voice/bench_vosk.py --model $voskModel --manifest "$lab/samples/manifest.jsonl" --out "$lab/vosk.json"
~~~

Для сравнения меняйте путь к CPU/CUDA исполняемому файлу, модель,
`--threads` или `--short-context` и задавайте новый каталог `--out`.
Запускайте конфигурации по одной.

| Внешний компонент | Версия, лицензия и SHA-256 |
|---|---|
| [whisper.cpp CUDA](https://github.com/ggml-org/whisper.cpp/releases/tag/v1.8.3) | `whisper-cublas-11.8.0-bin-x64.zip`, v1.8.3, MIT · `a5ef69599305bdf3e135047b1a2151dcea79bc0fa201e3ea8681069c2abc7a8c` |
| [NVIDIA cuBLAS](https://developer.download.nvidia.com/compute/cuda/redist/redistrib_11.8.0.json) | Windows x86-64, CUDA 11.8, условия NVIDIA CUDA Toolkit. Из архива по полю `libcublas` нужны `cublas64_11.dll` и `cublasLt64_11.dll` рядом с exe · `67b0934a6359e4ee26fff823c356021589d392c4fd49ca12624f570edc08e2b9` |
| [Whisper Base](https://huggingface.co/ggerganov/whisper.cpp/blob/main/ggml-base-q5_1.bin) | Multilingual `ggml-base-q5_1.bin`, MIT · `422f1ae452ade6f30a004d7e5c6a43195e4433bc370bf23fac9cc591f01a8898` |
| [Vosk API](https://pypi.org/project/vosk/0.3.45/) | `vosk==0.3.45`, Apache-2.0, SHA-256 установленной `libvosk.dll` · `9331c2f6a32cf77141af27c9750e79532718f51bbc2e3cea3c60f14ca4251e4e` |
| [Vosk Small RU](https://alphacephei.com/vosk/models) | `vosk-model-small-ru-0.22.zip`, Apache-2.0 · `961d5ff98a17f4aa6de69864d0aa71fa5bac682301d2b5d17a3f24c5c99a46d4` |

CUDA можно выбрать через `-WhisperExe`, указав бинарник CUDA-сборки из
таблицы. Добавьте `-WarmWhisper` для preflight с одной секундой тишины.
Скрипт ждёт готовности процесса и завершения запроса прогрева до запуска
голосового сценария. Для Vosk используйте отдельное Python-окружение с
`vosk==0.3.45` и замените аргументы Whisper на
`-VoskPython $voskPython -VoskModel $voskModel`. Оба режима используют
те же Piper, speech gateway, Local Intent и Audio Focus.

Сквозная проверка на одинаковых пяти WAV Stage 13 прошла для обоих
вариантов. Путь от завершения сбора PCM до текста через OpenQuasar
занял у CUDA Whisper 58–109 мс, у Vosk 395–598 мс. В обоих прогонах
прошли все пять intent-сценариев, включая проверку значения таймера
и товара в списке. Стенд использует клиентский ресемплер и отдельно
измеряет Piper (52–131 мс). В дополнительном прогоне со вновь
синтезированными WAV Whisper исказил слово «молоко» и сценарий
покупок завершился ошибкой проверки слота. Vosk выявил другой дефект:
калькулятору пришлось добавить распознавание числительных словами,
используя тот же парсер, что и локальные таймеры.

### Контракт локального Vosk

Явная конфигурация сервера: `backend: vosk_local`, `language: ru`,
`model: vosk-model-small-ru-0.22`, `allow_loopback: true` и HTTP endpoint
на литеральном адресе `127.0.0.1`. Device token, разрешённые профили,
лимиты PCM и параллелизма проверяет существующий speech gateway. В
адаптере один декодер на запрос, 20-мс кадры, ограничение в 16 с аудио,
для batch `/recognize` дедлайн 5 с, для потокового `/recognize/stream` —
таймаут простоя чтения 5 с и общий дедлайн 21 с, обратное давление через TCP.
Разрыв соединения прекращает обработку на границе чтения или проверки
сокета. Модель загружается один раз перед готовностью.

### Сквозной потоковый ASR (Stage 14)

- **Петлевой адаптер (`tools/local_voice/vosk_http.py`)**: поддерживает
  `POST /recognize/stream` поверх HTTP/1.1 (`Transfer-Encoding: chunked`
  или `Content-Length`), декодирует 20-мс кадры 16 кГц моно PCM16LE на лету
  и сбрасывает NDJSON-события `{"type":"partial","text":...}` и
  `{"type":"final","text":...}`.
- **Серверный шлюз (`server/internal/speech/asr.go`, `server/internal/api/api.go`)**:
  маршрут `POST /api/v1/asr/recognize/stream` (разрешённый устройствам,
  с метаданными `streaming` и `streaming_partials` в `/api/v1/asr/capabilities`)
  проксирует живой поток в `vosk_local` (`/recognize/stream`) с дедупликацией
  `partial` и без повторных попыток; для `whisper_cpp` / `openai` поток
  загрузки перекрывается с записью на сервере до финального декодирования,
  доступен явный прогрев `Warmup()`.
- **Клиент (`client/pkg/asr/asr.go`, `client/pkg/alice/coordinator.go`)**:
  `Provider.RecognizeStream` подключается к `/api/v1/asr/recognize/stream`;
  `Coordinator.runLocalVoicePipeline` (при реализации `StreamingASRProvider`)
  начинает отправку pre-roll и живых чанков параллельно захвату и VAD.
  Промежуточные `partial` только логируются и никогда не исполняют команд;
  аппаратный или программный `MicMute` немедленно закрывает канал, отменяет
  контекст и обрывает поток без выполнения локальных интентов. Проверено
  контрактными и race-тестами (`Clang -race`, заглушки/mock PCM без живого
  микрофона Station Lite 1).

## Stage 15 — реальный Vosk Streaming, Full-Duplex фикс и матрица на 30 клипах

### Найденные и исправленные ошибки

1. **HTTP/1.1 Full-Duplex Stall (`server/internal/api/api.go`)**: в Go `net/http` `chunkWriter.writeHeader` дренирует `r.Body` до EOF до отправки первого ответа, если не вызван `EnableFullDuplex()`. В `asrRecognizeStream` добавлен `_ = http.NewResponseController(w).EnableFullDuplex()`, благодаря чему живые NDJSON `partial` доходят до клиента параллельно передаче аудио до EOF.
2. **Ограничение параллелизма и ошибки Keep-Alive (`tools/local_voice/vosk_http.py`)**: добавлены семафоры `worker_sem`/`decoder_sem` (`--max-concurrent`, 1..8, по умолчанию `2`, коды `503`/`429`), принудительный `self.wfile.flush()` после заголовков и `self.close_connection = True` в `_fail()` при ошибке на потоковом/обычном пути.
3. **Приватность логов и интент `сделай потише`**: убран сырой текст речи пользователя из дефолтного `partial`-логирования (`count=%d chars=%d`), исправлено сопоставление «сделай потише» в `client/pkg/alice/local_commands.go`, а в `server/cmd/openquasar-server/main.go` добавлен асинхронный неблокирующий прогрев `asr.Warmup` (`25 с`, привязанный к `shutdownCtx`).

### Зафиксированные параметры реального Vosk Small RU (`vosk-0.3.45`)

- Библиотека: `vosk==0.3.45` (Apache-2.0), изолированный virtualenv вне репозитория (`C:\Users\DesConnet\AppData\Local\Temp\oq-stage15-venv`), без глобальной установки.
- Модель: `vosk-model-small-ru-0.22` (Apache-2.0, SHA-256 `961d5ff98a17f4aa6de69864d0aa71fa5bac682301d2b5d17a3f24c5c99a46d4`).
- Пиковый working set: `235.2 МиБ` (`vosk_http.py`), `253.2 МиБ` (`piper_http.py`), `24.1 МиБ` (`openquasar-server`); загрузка на старте `1058.4 мс`. Живой прогон 5/5 `Invoke-LocalVoice.ps1 -VoskPython ...` прошёл за `3.809 с` с реальными `stream=true` и `1..4` partials на фразу.

### Сравнительная матрица на 30 клипах (`synthetic_piper` n=13, `human_golos_cmd` n=5, `human_golos_crowd_wer` n=3, `human_golos_farfield_wer` n=9)

| Конфигурация | Peak RAM (ASR) | CPU (ASR) | WER (synth / cmd / crowd / farfield) | Cmd % (synth / cmd) | Mean post-EOF (synth / cmd / crowd / farfield) | Особенности |
|---|---:|---:|---|---|---|---|
| **Vosk Small RU (`vosk_paced_opt`, 20 мс)** | 235.2 МиБ | 18.625 с | **5.5% / 0.0% / 0.0% / 24.1%** | **84.6% / 100.0%** | **25.1 / 20.2 / 15.0 / 45.2 мс** | Live TTFP `978.4 / 2077.8 / 1120.0 / 646.2 мс`; GPU не нужен |
| Vosk Small RU (`vosk_burst`) | — | — | 5.5% / 0.0% / 0.0% / 24.1% | 76.9% / 80.0% | 583.6 / 497.0 / 787.7 / 635.3 мс | Burst TTFP `302–433 мс` (нагрузочный предел) |
| Whisper CPU Small q5_1 (`-t 4`) | 424.7 МиБ | 579.516 с | 10.9% / 0.0% / 30.0% / 65.5% | 76.9% / 80.0% | 4867.0 / 4709.2 / 4868.7 / 4898.7 мс | Сильно уступает по латентности |
| Whisper CPU Small q5_1 (`-t 8`) | 424.4 МиБ | 824.125 с | 10.9% / 0.0% / 30.0% / 65.5% | 84.6% / 100.0% | 3286.2 / 3542.2 / 3345.7 / 3418.0 мс | На `-t 8` быстрее `-t 4` на 32.5% |
| Whisper CUDA Small q5_1 (`un-warmed`) | 342.6 МиБ | 3.609 с | 12.7% / 0.0% / 30.0% / 51.7% | 69.2% / 80.0% | 97.1 / 65.4 / 120.0 / 129.2 мс | 1-й клип `195 мс` |
| Whisper CUDA Small q5_1 (`autowarm`) | 342.5 МиБ | 3.969 с | 12.7% / 0.0% / 30.0% / 51.7% | 76.9% / 100.0% | 83.6 / 67.0 / 124.7 / 143.4 мс | Серверный warmup снизил 1-й клип до `57 мс` |
| Whisper CUDA Small q5_1 (`paced 20ms`) | 342.6 МиБ | 7.547 с | 12.7% / 0.0% / 30.0% / 51.7% | 69.2% / 80.0% | 188.0 / 180.8 / 319.0 / 252.1 мс | Без инкрементальных `partial` |
| Whisper CUDA Base q5_1 (`warm`) | 342.5 МиБ | 3.547 с | 20.0% / 0.0% / 40.0% / 113.8% | 61.5% / 80.0% | 46.5 / 39.2 / 72.3 / 188.1 мс | Худшее качество на шуме/farfield |

Вывод: для русского автономного голосового контура **Vosk Small RU (`vosk_local`)** является оптимальным основным ASR (минимальный WER по всем группам, live partials при `~20–45 мс` post-EOF, умеренный RAM `235.2 МиБ` и без GPU); **Whisper.cpp** сохраняется в роли резервного/мультиязычного бэкенда с автопрогревом на старте сервера. Аппаратный живой микрофон на Station Lite 1: **NOT VERIFIED (HW)**.

---

## Stage 16 — расширенный русский корпус Vosk, opt-in грамматика и 8-стадийная телеметрия

В `tools/local_voice/vosk_http.py` и `tools/local_voice/bench_vosk.py` добавлена **opt-in грамматика** (`--grammar-file` или `VOSK_GRAMMAR`; по умолчанию **выключена**, чтобы не ограничивать открытые слоты — имена устройств, покупки, названия таймеров).

### Расширенный корпус (29 клипов / 107 слов)

24 фразы синтезированы локально через Piper (`ru_RU-dmitri-medium.onnx`, `9ed9941bac7373f2ec1be36627e0e71a349a59ca5522d4363fd50701db05193a`) + 5 человеческих команд Golos (`human_golos_cmd`), прогон выполнен тем же стендом (`vosk==0.3.45`, `libvosk.dll` `9331c2f6a32cf77141af27c9750e79532718f51bbc2e3cea3c60f14ca4251e4e`, модель `vosk-model-small-ru-0.22` `961d5ff98a17f4aa6de69864d0aa71fa5bac682301d2b5d17a3f24c5c99a46d4`):

| Категория (n / слов) | WER без грамматики (по умолчанию) | Медиана подачи без грамматики | WER с opt-in грамматикой (17 фраз) | Медиана подачи с грамматикой |
|---|---:|---:|---:|---:|
| `dates_time` (4 / 11) | **0.00%** (0/11) | 429.2 мс | 9.09% (1/11) | 29.3 мс |
| `human_golos_cmd` (5 / 6) | **0.00%** (0/6) | 396.2 мс | 116.67% (7/6) | 49.1 мс |
| `music_radio` (4 / 8) | **0.00%** (0/8) | 476.0 мс | **0.00%** (0/8) | 21.6 мс |
| `named_timer` (4 / 21) | 19.05% (4/21) | 534.9 мс | 19.05% (4/21) | 37.6 мс |
| `numerals` (4 / 19) | 5.26% (1/19) | 540.5 мс | **0.00%** (0/19) | 42.6 мс |
| `shopping` (4 / 23) | **13.04%** (3/23) | 588.3 мс | 26.09% (6/23) | 45.4 мс |
| `smart_home` (4 / 19) | **10.53%** (2/19) | 409.4 мс | 57.89% (11/19) | 34.9 мс |
| **Итого (29 / 107)** | **9.35%** (10/107) | **499.8 мс** (`final` 31.7 мс, 236.21 МиБ RAM, 18.391 с CPU) | **27.10%** (29/107) | **38.3 мс** (`final` 5.9 мс, 212.39 МиБ RAM, 2.312 с CPU) |

Вывод: ограниченная грамматика ускоряет декодер в ~13 раз (по `feed_median`), снижает CPU в 8 раз (`2.312 с` против `18.391 с`) и исправляет фонетические искажения фиксированных команд (например, `"громко"` -> `"громкость"`), но разрушает произвольные открытые слоты (`"свежий базилик"` -> `"свет покупок"`, `smart_home` `57.89%` WER), поэтому остаётся строго **opt-in**.

### Живой сквозной E2E-прогон с 8-стадийной телеметрией (`TestLocalVoiceBenchmarkManifest`, n=10, 20 мс paced)

Стенд: `Coordinator -> openquasar-server -> vosk_http.py -> Local Intent -> piper_http.py -> PlaybackStream`:

| Стадия (`VoiceTurnMetrics`, мс) | Без грамматики (мин / медиана / макс) | С opt-in грамматикой (мин / медиана / макс) |
|---|---:|---:|
| `speech_duration_ms` (длительность речи, отдельно от задержки) | 446.97 / **1506.84** / 2115.51 | 446.27 / **1506.91** / 2119.21 |
| `vad_tail_ms` (`last_speech_frame -> vad_endpoint`) | 182.51 / **234.23** / 325.00 | 182.68 / **236.22** / 325.14 |
| `asr_wait_ms` (`vad_endpoint -> asr_final`) | 5.11 / **36.28** / 56.22 | 3.12 / **6.98** / 9.22 |
| `intent_ms` (`asr_final -> intent_completed`) | 0.00 / **0.00** / 25.81 | 0.00 / **0.00** / 33.87 |
| `tts_ms` (`intent_completed -> tts_ready`, n=9) | 60.01 / **97.37** / 168.99 | 56.59 / **93.94** / 164.07 |
| `playback_delay_ms` (`tts_ready -> playback_started`, n=9) | 0.00 / **0.00** / 0.00 | 0.00 / **0.00** / 0.00 |
| `post_speech_total_ms` (`last_speech_frame -> playback_started`) | 227.82 / **395.65** / 485.70 | 189.21 / **341.19** / 451.16 |
| `wakeword_to_playback_ms` (полный ход, n=9) | 1267.26 / **2222.60** / 2845.97 | 1222.95 / **2158.60** / 2814.36 |

Наблюдение по текущему парсеру `Local Intent` в этом прогоне: покупка со свободным товаром (`"свежий базилик"`) прошла без грамматики (`slot=true`), тогда как фразы `"поставь таймер <метка> на <длительность>"` (метка до длительности) и составные словесные числительные в калькуляторе (`"сто двадцать пять плюс сорок"`) не распознались существующими шаблонами `Local Intent` (зафиксировано честно без искажения результатов).
