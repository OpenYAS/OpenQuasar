# Аппаратный паспорт: Яндекс Станция 3 (`orion`, `YNDX-00055`)

- **Кодовое имя / DT:** `orion` (`yandex,orion-pvt`, `yandex,orion`, `amlogic,a5`)
- **Модель:** `YNDX-00055`
- **Архитектура:** `aarch64` ядро (Linux 5.4, Amlogic A5 / a113x2, 4× Cortex-A55)
- **Статус в YASS:** **IMPLEMENTED (Audio / Addressable Ring LED / Dot-Matrix `fb1` / Input) / SOFTWARE VERIFIED / NOT VERIFIED (HW OpenQuasar)**

---

## 1. Аудиотракт

- **ALSA card 0 (`AMLAUGESOUND`):**
  - Воспроизведение: `default` → `speakers` (`dmix` `hw:0,1` `"TDM-B acm8625-speakers"`, `6 ch S16_LE @ 48 kHz`).
  - Три усилителя **ACM8625** (`fr1`, `fr2`, `wf`): громкость регулируется через `"Master Playback Volume"` (`0..255`, асинхронное применение демоном `hardvold` с задержкой ~100–150 мс); размьют по 3 инвертированным контролам `fr1 Acm8625 AMP mute status`, `fr2 Acm8625 AMP mute status`, `wf Acm8625 AMP mute status` (`0 = unmuted`, `1 = muted`).
  - Захват: `"default"` → `mroute` (13 каналов @ `96 kHz`): индексы `0..5` (петля loopback `0,2,3,4,5,6`) — 6 микрофонов, `6..10` (loopback `8,9,11,12,13`) — 5 референсных каналов динамиков (`LayoutMics6Ref5Raw13Ch`), индекс `11..12` — RX слоты ультразвукового тракта (`hw:0,0` TDM-A). Регулятор усиления микрофонов: `'Loopback PDM Gain'` (`0..24`).
  - В YASS реализована децимация `96 → 16 kHz` (53-tap Hamming sinc AA FIR), `StartRawCapture` (`6 ch`) и `StartAECCapture` (`LayoutMics6Ref5Raw13Ch`); приёмка непосредственно через OpenQuasar на физической плате — **NOT VERIFIED**.

## 2. Подсветка и матрица экрана

- **Кольцо (`ledfb` + sysfs):** 36 RGB-светодиодов по часовой стрелке `/sys/class/leds/orion:{red,green,blue}:ring{0..35}/brightness` (триггер `ledfb-ring`, временно отключается на время прямой записи и восстанавливается на `Stop()`), на драйверах `3× AW21036` (`I2C 2-0034`/`2-0035`). Защёлка `:sync` не требуется.
- **Матричный экран (`fb1`):** `/dev/fb1` `"YNDX LED screen"`, геометрия **21×12** пикселей (252 px, Gowin FPGA). Экран защёлкивает кадр с лагом в 1 запись, поэтому драйвер `fbscreen` поддерживает фоновое обновление (15 Hz).
- **Задняя подсветка (Ambilight):** 12 позиций RGBW (`orion:*:ambilight{0..11}{a,b}`) в исследовании подтверждены, но **пока не подключены** в `YASS` LED subsystem.

## 3. Органы управления (`evdev`)

- **Верхняя емкостная панель (`aw933xx`, `event3`):**
  - Центр: `EV_KEY 582` (`KEY_VOICECOMMAND` → `hal.ButtonAction`);
  - Внутренняя дуга: `EV_KEY 581` (`KEY_SCREENSAVER`);
  - Внешнее кольцо-энкодер: `EV_ABS ABS_X` в диапазоне `0..992` (драйвер YASS пинит шкалу `0..1000`, 1/20 оборота → шаг громкости).
- **Переключатель микрофонов (`mute`, `event2`):** физический тумблер `EV_SW 14` (`SW_MUTE_DEVICE`) с сопровождающим `EV_KEY 113` (`KEY_MUTE`); `EVIOCGSW` считывает начальное состояние на старте.

## 4. Прочее оборудование (не реализовано в YASS)

- **ZigBee (`zigbee` / `/dev/ttyS2`):** модуль Telink (`yandex,zigbee-control`, пины boot 84 / reset 82); протокол W2L проприетарен (не EZSP/ZNP).
- **Датчик освещённости:** `ltr308` (`I2C 1-0053`, IIO `light-sensor-top`).
- **Питание:** USB-C PD контроллер `HUSB238` (`I2C 2-0008`), подтверждённый контракт `20 V / 3.25 A` (65 W).
- **Ультразвук:** пьезоизлучатель на TDM-A `hw:0,0` (`quasar.cfg`: `ultrasound.enabled=false`).

---

*Источники: исследование сообщества `orion(1).md` (2026-10-23..25) и реализация `third_party/yass/internal/drivers/orion/station.go`.*
