# OpenQuasar — Универсальная мульти-устройственная архитектура и матрица поддержки

## 1. Архитектурный принцип: Universal Core и Peripheral HAL

OpenQuasar спроектирован как **универсальная платформа** для различных моделей умных колонок Яндекс Станций и сторонних Linux-устройств. Яндекс Станция Лайт первого поколения является приоритетной моделью аппаратной приёмки. Актуальный статус описан в [матрице совместимости](../compatibility/CURRENT_STATUS.md).

### Принцип разделения ответственности

```
+---------------------------------------------------------------+
|                      OpenQuasar Server                        |
|   (Wire v1, SQLite DB, Device Registry, Cloud/Megamind Proxy) |
+-------------------------------+-------------------------------+
                                | Wire Protocol v1
+-------------------------------+-------------------------------+
|                      OpenQuasar Client                        |
|  - Universal Client Core                                      |
|  - Assistant Router & Voice Pipeline                          |
|  - Business Plugin Runtime (Spotify, Bluetooth, Alarms)        |
|  - Settings SDK & Web Admin Panel                             |
+-------------------------------+-------------------------------+
                                | HAL Interface (YASS)
+-------------------------------+-------------------------------+
|                   Hardware Abstraction Layer                  |
|  - Device Identification & Capability Model                   |
|  - Audio HAL (ALSA dynamic mixers, volume limits, ducking)    |
|  - Input HAL (evdev buttons, touch pads, mic mute switch)     |
|  - LED HAL (semantic states, RGB, animations, patterns)       |
|  - Stream HAL (PCM capture, spotter feed, gain controller)    |
|  - Bluetooth HAL (BlueZ, bluealsa, pairing lifecycle)         |
+---------------------------------------------------------------+
```

### Запрет на аппаратные хаки в ядре
1. **Ядро клиента и сервера никогда не ветвится по именам моделей.**
   Запрещены конструкции вида `if model == "station-lite"`.
2. **Все функции запрашиваются через Capability Model.**
   Компоненты проверяют возможности (`stationDev.Has(...)`, `led.LEDAvailable()`, `micGain.Available()`).
3. **Моделе-зависимая специфика изолирована в YASS (Device Profiles).**
   Конкретные GPIO, I2C-адреса чипов LED, имена регуляторов ALSA и форматы захвата звука описываются исключительно в профилях оборудования YASS.

---

## 2. Идентификация устройств (Device Identification)

Для корректной работы на разнообразном парке устройств OpenQuasar реализует многоуровневую систему детекции:

### 2.1. Разделение архитектур ядра и userspace
Критически важно не путать архитектуру ядра (`uname -m`) и системных библиотек userspace:
- **Station Lite (1-е поколение)**: Ядро `aarch64` (64-bit Linux 4.9.68), но окружение userspace — 32-bit ARMv7/Thumb2 (`armhf`) с GLIBC 2.30.
- **Station Mini (1-е поколение)**: 32-bit ARMv7 (Allwinner).
- **Station Midi / Max**: Полный 64-bit userspace (`aarch64`).
- **Сборка и развертывание бинарников**:
  - Бинарники клиента OpenQuasar на Station Lite компилируются под `GOARCH=arm64` (ядро 64-бит позволяет запускать статические ARM64 ELF).
  - Сторонние разделяемые библиотеки и дистрибутивы (например, Soloist/apulse) зависят от системного dynamic loader и glibc, поэтому требуют точного соответствия userspace-библиотекам (`armhf` vs `aarch64`).

### 2.2. Механизм автоопределения модели
1. **Device Tree Compatible**:
   Чтение `/proc/device-tree/compatible`.
   - `yandex,station-lite` → Station Lite. Общий `amlogic,axg` сам по себе профиль Lite не определяет.
   - `yandex,station-mini` -> Station Mini
   - `yandex,station-midi` -> Station Midi
   - `yandex,station-max` -> Station Max
2. **Системные файлы конфигурации**:
   `/etc/yandex/station.json`, `/etc/os-release`, `/etc/buildinfo`.
3. **ALSA Soundcards & Codecs**:
   Парсинг `/proc/asound/cards` для сопоставления с аудиокодеками (Amlogic AXG, Allwinner, Realtek).
4. **Fallback / Override**:
   Флаг запуска `-station <model>` или секция конфигурации `device.model` позволяют принудительно переопределить профиль.

---

## 3. Матрица поддерживаемых устройств

Чтобы избежать расхождений между копиями таблиц, канонический статус моделей поддерживается в единых справочниках:

- **Актуальный статус моделей и границы верификации**: [Текущий статус совместимости](../compatibility/CURRENT_STATUS.md)
- **Реестр профилей YASS и аппаратные паспорта**: [Аппаратные профили](../hardware/README.md)
- **Ограничения `1.0.0-rc.1`**: [Известные ограничения](../release/KNOWN_ISSUES.md)

---

## 4. Аппаратные адаптеры и подсистемы

### 4.1. Управление звуком и синхронизация громкости
- **Диапазон**: Все устройства обязаны поддерживать полный диапазон 0–100%. Ограничение в 15% допускается исключительно во время выполнения автоматических тестов агента.
- **Калибровка кривой громкости**: YASS преобразует человеческий процент 0–100% в аппаратные значения чипа (например, нелинейная калибровка TAS5805 на AXG).
- **Статусы применения громкости**: Различаются уровни `VolumeAppliedHAL`, `VolumeSyncedSoloist`, `VolumePartiallyApplied`, `VolumeFailed`. Ошибки WebSocket синхронизации Soloist не подавляются молчаливо, а типизируются как `ErrVolumePartiallyApplied`.
- **Voice Ducking**: Реализован в `spotify.Adapter` и `media.MediaPlayer`:
  - Никогда не повышает громкость (если исходная $\le 15\%$, громкость не меняется).
  - Вложенные вызовы (`duckDepth`) учитывают счетчик ссылок.
  - Изменение громкости пользователем во время сессии голоса запоминается и восстанавливается по окончании сессии.

### 4.2. Bluetooth Subsystem (BlueZ)
- Полностью абстрагирована от платформы: использует стандартный стек BlueZ (`bluetoothctl`) и BlueALSA.
- Чёткое разделение операций: Power On/Off, Start/Stop Pairing, Discoverable On/Off, Pairable On/Off, Connect/Disconnect.
- Валидация таймаута сопряжения: от 10с до 600с (по умолчанию 180с).
- Изоляция данных (Clean-room): OpenQuasar хранит список устройств в `/data/openquasar/bluetooth/known_devices.json`. Оригинальный файл вендора `/data/quasar/data/bt_known_devices.dat` остаётся нетронутым.
- Интеграция с локальными голосовыми командами («Алиса, включи блютуз» -> сопряжение; «выключи блютуз» -> питание off; «выключи режим сопряжения» -> сопряжение off) и директивами Megamind (`start_bluetooth`, `stop_bluetooth`).
- Экспорт команд в OpenQuasar Wire Protocol v1 (`bluetooth.status`, `bluetooth.power`, `bluetooth.start_pairing`, `bluetooth.stop_pairing`, `bluetooth.discoverable`, `bluetooth.pairable`, `bluetooth.connect`, `bluetooth.disconnect`, `bluetooth.devices`).

### 4.3. Оптимизация для устройств с малым объемом RAM ($\le 256$ МБ)
На Station Lite свободно всего ~35–45 МБ оперативной памяти. OpenQuasar включает:
1. **Сетевой интерфейс Wi-Fi**: Штатно используется интерфейс `wlan0` станции.
2. **ZRAM Swap**: Поддержка сжатого подкачивающего устройства на `/dev/zram0` (64 МБ, `swappiness=20`) является опциональной и активируется только в случае, если ядро хоста загрузило модуль `zram`. В стандартной заводской прошивке Station Lite модуль отсутствует, система стабильно работает без ZRAM благодаря оптимизациям ниже.
3. **Glibc Malloc Tuning**: `MALLOC_ARENA_MAX=1`, `MALLOC_TRIM_THRESHOLD_=131072` (снижает RSS в 2 раза).
4. **File-backed execution**: Распаковка сжатых бинарников на flash (`/data`), исключающая удержание десятков мегабайт в `tmpfs` / `memfd`.

---

## 5. Добавление нового устройства (New Device Integration Guide)

1. **Профиль и драйвер в YASS (`third_party/yass`)**:
   - Описать `device.Model*`, `Platform*` и `capability.Device` в `third_party/yass/pkg/device/`.
   - Реализовать драйвер в `third_party/yass/internal/drivers/<model>/` (ALSA mixer controls, LED, кнопки, дисплей) и зарегистрировать его в `third_party/yass/internal/drivers/register.go`.
2. **Запуск интеграционных тестов**:
   - `go test -v ./client/hardware`
   - `go test -v ./client/internal/app`
3. **Валидация на физическом устройстве**:
   - Проверка захвата микрофона (`spotter`).
   - Проверка кнопок громкости и Mute.
   - Проверка воспроизведения Spotify Connect и Bluetooth.

---

## 6. База знаний сообщества YSE (Yandex Station Extended) и исследовательские решения

В проекте проанализирована база знаний Telegram-сообщества YSE (`docs/knowledge/yse/`, 137k сообщений, 46 верифицированных карточек источников). На основе анализа внедрены следующие архитектурные и технические решения:

### 6.1. Подсистема Bluetooth и BlueALSA (YSE #58046, #148176, #148204, #148216, #148218, #158864)
- **Устранение жесткой привязки к init-скриптам**: Выявлено, что в зависимости от модели и версии прошивки имена init-скриптов различаются (`S51bluetoothd` vs `S40bluetoothd`). OpenQuasar сканирует активные процессы в `/proc`, определяя наличие `bluetoothd`, `bluez-agent` и `bluealsa` без зависимости от системных путей запуска.
- **Расширенные runtime-статусы**: В структуру `bluetooth.Status` введены поля: `controller_present`, `agent_running`, `bluealsa_running`, `a2dp_sink_ready`, `a2dp_source_ready`, `pcm_active`, `active_device_mac`.
- **Разделение A2DP Sink и Source**: A2DP Sink (прием аудио с телефона на станцию) изолирован от сценариев A2DP Source (вещание со станции на внешнюю BT-колонку, #158864).
- **Диагностический эндпоинт**: Зарегистрирована команда Wire `bluetooth.diagnostics`, возвращающая полный срез готовности аудиостека Bluetooth.

### 6.2. Spotify Connect и диагностика PCM (YSE #56660, #148886, #142645)
- **Разделение авторизации и реального воспроизведения**: Случай Mini 2 (#148886) показал, что переход `READY → LOADING → PAUSED` и статус `Connected=true` могут происходить при закрытом аудиотракте PCM.
- **Аппаратный зонд PCM**: В `spotify.Adapter` добавлен метод `ProbePCMState()`, считывающий статус аппаратного ALSA PCM (`/proc/asound/.../status`: `running` / `closed` / `n/a`). Это позволяет отличать активную передачу звука от зависшей сессии.
- **Индикация активности**: В `AddonState` и эндпоинт `spotify.status` передается флаг `active` (`is_active` в Soloist), показывающий, выбрана ли данная колонка в качестве целевого устройства в Spotify Connect.

### 6.3. Предотвращение конфликтов громкости ALSA (YSE #137496, #158810)
- **Единый владелец громкости**: На Station 3 / Orion (#137496) выявлен конфликт между штатным `hardvold` и пользовательским `softvol` с одинаковым именем `Master`. На Mini 2 (#158810) обнаружен разрыв между логической громкостью Quasar и аппаратным ALSA Master. В OpenQuasar логическая громкость строго привязана к физическому регулятору HAL через `volumeApply` и `volumeGet`, исключая двоеглавие регуляторов.

### 6.4. Сетевая безопасность локальных интерфейсов (YSE #158721, #97442)
- Анализ инцидентов сторонних приложений (Luna) показал угрозу неавторизованного бинда на `0.0.0.0:8099` с доступом к записи микрофона и управлению Bluetooth.
- В OpenQuasar все локальные сервисы (SDK IPC, Soloist WebSocket, телеметрия) по умолчанию биндятся строго на `127.0.0.1`. Привязка к внешним адресам требует флага `AllowExternal: true` и обязательного непустого `AuthToken`.

### 6.5. Надежность развертывания с проверкой SHA-256 (YSE #135732)
- Инцидент на Station 1 Android (#135732) продемонстрировал, что перезапуск `adbd` может приводить к ложному успеху `adb push` с неполным (обрезанным) файлом на устройстве.
- Разработан скрипт `deployments/deploy-station.ps1`, который выполняет сверку SHA-256 хэша и размера файла на самом устройстве перед атомарной заменой рабочего бинарника.

### 6.6. Сохранение триггеров светодиодов Midi (YSE #96876)
- При прямой записи в sysfs триггеры ядра `ledfb-ring` и `ledfb-logo` на Station Midi сбрасываются в `none`. В драйвере YASS `midi/led.go` реализован протокол предварительного захвата и обязательного восстановления штатных триггеров при вызове `Stop()`.

### 6.7. Разоблачение ложных сведений и безопасность (YSE #121971, #105258, #125079)
- **Lite 1 SoC**: Утверждение из сообщения #121971 о MediaTek MT8167S на Lite 1 отвергнуто аппаратным baseline OpenQuasar (Amlogic Meson AXG A113X). В ранней документации встречалось ошибочное упоминание S805X (видео/STB чипсет); фактический процессор — специализированный 4-ядерный аудио-SoC Amlogic Meson AXG (A113X, Cortex-A53).
- **ZigBee Midi**: Опровергнута первоначальная версия о выходе из строя чипа от команд HCI 0x0041-0x0047 (#105258 -> #125079). Подтвержден строгий запрет на исследовательские OTA/MMIO манипуляции на рабочем железе.
