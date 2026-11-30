# Multiroom Audio Prototype — Engineering Specification & Verification Boundary

Статус: **PROTOTYPE / EXPERIMENTAL (`NOT VERIFIED` on multi-device physical audio hardware)**

Этот документ описывает экспериментальный прототип синхронизации мультирума в `client/pkg/multiroom/` (`clock_sync.go`, `jitter.go`, `multiroom.go`) и чётко отделяет программно проверенные механизмы от того, что невозможно подтвердить без двух физических устройств и ALSA hardware delay loop.

---

## 1. Подтверждено тестами (loopback / synthetic unit tests)

1. **UDP Control & Replay Guard (порт `11124`)**:
   - Изоляция сессии (`SessionID`), защита от повторов (`SeqNum > lastSeq`), привязка к доверенным `peers` (`MultiroomManager`), режимы `standalone` / `master` / `slave`.
2. **Symmetric 4-Timestamp LAN Clock Offset Estimation (`clock_sync.go`)**:
   - Обмен `sync_ping` (Slave -> Master, `t1_ns`) и `sync_pong` (Master -> Slave, `t1_ns, t2_ns, t3_ns`, получение `t4_ns`).
   - Расчёт смещения часов и RTT:
     - `offset = ((t2 - t1) + (t3 - t4)) / 2`
     - `rtt = (t4 - t1) - (t3 - t2)`
   - Фильтрация выбросов Wi-Fi по минимальной квартили RTT (`maxClockSamples = 16`, сходимость при `>= 3` валидных семплах).
   - Проверено в loopback UDP (`TestMultiroomManager_UDPClockSyncPingPong`) и на синтетическом Wi-Fi выбросе (`TestClockSyncEstimator_NTPOffsetAndOutlierSuppression`).
3. **Ordered Jitter Buffer & Drift State Machine (`jitter.go`)**:
   - Упорядочивание кадров по `seq`, фильтрация дубликатов и опоздавших пакетов (`LateDrops`), ограничение ёмкости (`OverflowDrops`), выдержка `playoutDelay = 150 ms` относительно `masterNowNs`.
   - Классификация дрейфа (`ComputeDriftCorrection`):
     - `|delta| <= 20 ms`: `in_sync`
     - `+20..+250 ms`: `hold_ahead` (вставка тишины / замедление)
     - `-20..-250 ms`: `drop_behind` (пропуск микроинтервала PCM)
     - `> 250 ms`: `hard_resync` (жёсткий пересинхронизирующий seek)

---

## 2. Не подтверждено и ограничения до реального HIL на двух устройствах

Следующие компоненты **НЕ** проверены и **НЕ** заявляются как работающий синхронный аудиовывод:

- **ALSA hardware buffer feedback (`snd_pcm_delay`)**: прототип пока не читает реальную задержку DMA-кольца YASS AudioController для динамической коррекции `actualPosMs`.
- **Sample-accurate PCM resampling / micro-pitch adjustment**: `hold_ahead` / `drop_behind` вычисляются детерминированно как решения, но реальное сглаживание PCM потока (48000 Hz ±0.1%) не подключено в `MediaPlayer.run()`.
- **Многоустройственная физическая приёмка**: по правилам безопасности и из-за наличия единственного устройства Station Lite 1 живая акустическая синфазность на двух реальных колонках остаётся `NOT VERIFIED (HW)`.

## 3. Изолированный PCM-плейаут Stage 14

`pcm_experiment.go` передаёт PCM S16_LE по Go-каналам двум программным
приёмникам и использует существующие оценки offset и jitter buffer.
Кадр длится 20 мс, частота 16/48 кГц, один или два канала. Плейаут
привязан к timestamp мастера. В очереди до 64 кадров, потеря заменяется
тишиной, кадры с чужим stream ID и опоздавшие кадры отбрасываются.
При скачке часов или отставании свыше 250 мс требуется новая сессия.

Тест подаёт кадры в изменённом порядке с задержкой, искусственными
смещениями часов +35/−70 мс и потерей кадра у второго получателя.
Проверяются содержимое, тишина на месте потери, разница времени первого
вывода до 35 мс и пересоздание потока. Используются реальные таймеры Go
и программные выходы.

Эксперимент не подключён к медиаплееру. PCM-сеть ещё требует
аутентифицированного транспорта, согласования формата и ограничений.
Текущий UDP control plane применяет peer/session/replay checks.
Сквозные измерения через сеть, ALSA, DMA и динамики остаются
`NOT VERIFIED`. Для физической приёмки нужны два устройства и общий
измерительный вход для сравнения времени прихода сигнала.

---

## 4. Экспериментальный аутентифицированный сетевой PCM-транспорт (`pcm_transport.go`)

Поверх изоляционного плейаут-ядра (`schedulePCM`) реализован бинарный UDP-транспорт `OQPM v1` (`client/pkg/multiroom/pcm_transport.go`):

- **Формат дейтаграммы `OQPM v1`**: фиксированный 52-байтный заголовок (`magic="OQPM"`, `ver=1`, `channels`, `rate`, `stream_id`, `seq`, `start_ns`, `total_frames`, `at_ns`, `payload_len`), за ним сырой PCM S16_LE кадр длиной строго 20 мс и 32-байтный `HMAC-SHA256` тег (`<= 4096` байт).
- **Аутентификация и изоляция**: ключ `HMAC-SHA256` выводится из общего секрета (`>= 16` байт) с доменным разделением по `session_id`; при настроенном списке доверенных `peers` отбрасываются пакеты с посторонних UDP-источников.
- **Проверка формата и повторов**: `PCMReceiver` проверяет `rate`/`channels`, `payload_len`, соответствие `at_ns = start_ns + (seq - 1) * 20 ms`, отбрасывает подделки (`RejectedAuth`), посторонние пиры (`RejectedPeer`), чужие форматы/потоки (`RejectedFormat`) и старые/дублирующиеся `seq`, передавая принятые кадры в `schedulePCM` с часовым смещением `ClockSyncEstimator` и маскированием потерь тишиной.
- **Интеграция в `Manager`**: добавлены `ClockSync()` и `StartSlavePCM(...)`, связывающие сетевой control plane (порт `11124`, NTP `sync_ping`/`sync_pong`) с приёмом UDP PCM.

Как и §3, этот транспорт **не подключён** в боевой тракт `MediaPlayer` / `alsa.Audio` и проверен только программно по loopback UDP с `go test -race` (физическая аппаратная приёмка на двух устройствах: `NOT VERIFIED (HW)`).

---

## 5. Изменения Stage 15: sub-MTU кадры, аутентификация синхронизации часов, MediaPlayer bridge и калибровка задержки

В Stage 15 экспериментальный тракт обновлён для снижения фрагментации, закрытия дыр в синхронизации и интеграции с одиночным плеером на программном уровне:

- **Sub-MTU кадры 5 мс (`pcm_experiment.go`, `pcm_transport.go`)**:
  - `DefaultPCMFramePeriod = 5 * time.Millisecond` (`MaxPCMDatagramBytes = 1232` байт). Для стерео PCM 48 кГц S16_LE один 5 мс кадр даёт 960 байт полезной нагрузки + 52-байтный заголовок `OQPM v1` + 32-байтный тег HMAC-SHA256 = **1044 байт** (без IPv6/Ethernet MTU-фрагментации; 20 мс кадры `> 1232` байт отклоняются как `ErrPCMDatagramTooLarge`).
  - Поддерживаются непрерывные потоки (`total_frames == 0`) и проверка переполнения `seq` при вычислении `at_ns` (`math.MaxUint64` guard).
- **Явное примечание по конфиденциальности (Plaintext PCM)**:
  - Полезная нагрузка аудио передаётся в **открытом виде (plaintext PCM)**. Тег `HMAC-SHA256` защищает только целостность и происхождение пакета (при настроенном общем секрете), **без шифрования трафика**.
- **Аутентификация `ClockSync` и управление сессиями (`multiroom.go`)**:
  - `sync_ping` / `sync_pong` требуют `AuthHMAC`; при заданном `authKey` управляющие команды также проверяются по HMAC. `SetRole`, `SetPeers` и `Close` очищают активную PCM-сессию.
- **Калибровка выходной задержки (`OutputDelay`)**:
  - Конфигурируемое смещение компенсации тракта вывода (по умолчанию `0`); на программных приёмниках корректно сдвигает момент подачи буфера без изменения wire-формата. Реальная аппаратная калибровка ALSA/DMA на Station Lite 1 / других моделях: `NOT VERIFIED (HW)`.
- **Программный мост к `MediaPlayer` (`media_bridge.go`, opt-in в `client/internal/app/builder.go`)**:
  - `AttachMediaPlayer` добавляет tee-поток от одиночного `MediaPlayer` к группе multiroom, а `StartSlavePCMPlayback` принимает поток на ведомых клиентах.
  - Замер `go test -race -count=1 ./client/pkg/multiroom` (`TestExperimentalMediaBridge_SinglePlayerToTwoSoftwareSlaves`): `masterBytes=9600`, `s1Bytes=9600`, `s2Bytes=12480`, `skew(M,S1)=0s`, `skew(S1,S2_15msDelay)=15.3531ms`, `s1Accepted=32`, `s1Lost=0`, `heapDeltaKB=795`, `0` гонок.
  - `DiagnosticsSnapshot` явно маркирует `PayloadEncrypted: false` и `PhysicalHWVerified: false`.
  - Статус: `EXPERIMENTAL` / `SOFTWARE VERIFIED`; сквозная приёмка на реальных колонках и реальном ALSA/DMA: `NOT VERIFIED (HW)`.

---

## 6. Изменения Stage 16: шифрование AES-256-GCM (`OQPM v2`), виртуальные часы и групповое управление

В Stage 16 экспериментальный тракт дополнен опциональным шифрованием аудиопотока, виртуальными тестами жизненного цикла и групповым API:

- **Шифрование полезной нагрузки `OQPM v2` (`pcm_transport.go`)**:
  - При `PCMAuthConfig.EncryptPayload = true` (или `Manager.SetPayloadEncryptionEnabled(true)`) транспорт переходит на формат `OQPM v2` (`AES-256-GCM`):
    - Ключ AEAD выводится из общего секрета с доменным разделением через `HMAC-SHA256` (`"openquasar-multiroom-pcm-aead-v2:"` + `session_id`);
    - 96-битный nonce строится из 4-байтового случайного префикса отправителя (`crypto/rand`) и 8-байтового монотонного `seq`;
    - 52-байтный бинарный заголовок `OQPM` передаётся как AAD;
    - при включённом шифровании пакеты `OQPM v1` (downgrade) отклоняются.
  - `DiagnosticsSnapshot` динамически отражает состояние шифрования (`PayloadEncrypted`, а также `ControlPort`); `PhysicalHWVerified` по-прежнему остаётся `false`.
- **Тесты жизненного цикла и виртуальных часов (`lifecycle_test.go`)**:
  - `TestAES256GCMEncryption_RoundTripAndTamperRejection` — проверка расшифровки и отклонения искажённых заголовков/ciphertext/tag и v1 downgrade;
  - `TestVirtualClock_DriftOffsetStepJitterAndBurstLoss` — устойчивость к дрейфу, скачкам offset, джиттеру и пакетной потере;
  - `TestMultiroomLifecycle_PauseResumeStopMasterSwitchSlaveReconnect` — пауза, возобновление, остановка, смена мастера и переподключение ведомого.
- **Групповой протокол и оркестрация (`pkg/wire`, `client/pkg/native`, `client/internal/app`, `server/internal/api/multiroom_groups.go`)**:
  - Добавлена возможность `CapMultiroom = "device.multiroom"` и команды `CmdMultiroomConfigure`, `CmdMultiroomStatus`, `CmdMultiroomStop`, активируемые opt-in только при настроенном multiroom-контроллере (`dev.d.Multiroom != nil`; по умолчанию UDP-порт закрыт).
  - Серверные маршруты `/api/v1/groups/{id}/multiroom{,/play,/pause,/stop}` выдают эфемерный 32-байтовый PSK и координируют участников; источники `"spotify"` и `"bluetooth_capture"` честно отклоняются как `ErrCommandUnsupported` (HTTP `422 Unsupported`).
  - Статус: `EXPERIMENTAL` / `SOFTWARE VERIFIED` (`Clang -race`); физическая проверка на реальных колонках — `NOT VERIFIED (HW)`.
