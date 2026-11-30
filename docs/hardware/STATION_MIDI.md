# Аппаратный паспорт: Яндекс Станция Миди (2023)

- **Кодовое имя:** `cucumber` *(**не путать** с `yandexmidi` — коммерческой **Станцией 2**, для которой DT `compatible` = `yandex,station-midi`, а в YASS отдельный драйвер `station-2`)*
- **Модель:** `YNDX-00054`
- **Архитектура:** `aarch64` (ARMv8 64-bit)
- **Операционная система:** Linux (ядро 5.4.180 / 6.1-lts)

---

## 1. Вычислительная платформа и NPU

| Компонент | Спецификация | Примечания |
| :--- | :--- | :--- |
| **SoC** | Synaptics AS370 | 4 ядра ARM Cortex-A53 @ 1.5 ГГц |
| **Нейропроцессор (NPU)** | Встроенный NPU (до 2 TOPS) | Аппаратное ускорение споттера «Алиса» и локальной обработки речи |
| **ОЗУ (RAM)** | 512 МБ / 1 ГБ DDR4 | Запас под локальные алгоритмы обработки звука |
| **ПЗУ (Flash)** | 4 ГБ eMMC | Хранение прошивки, резервных разделов и кэша |
| **Питание** | Блок питания 15V, 2A | 30 Вт |

---

## 2. Акустический тракт (24 Вт)

- **Архитектура акустики:**
  - 1 низкочастотный динамик (63 мм);
  - 2 высокочастотных твитера (20 мм);
  - 2 пассивных излучателя для глубокого баса.
- **Суммарная мощность:** 24 Вт.
- **Микрофоны:** 4 микрофона с аппаратным loopback в ALSA `pcm.loopback` (`hw:0,2`).
- **ALSA-конфигурация (`dd7c72de3aa67fb8`, `/etc/asound.conf`, `quasar.cfg`, `/etc/init.d/S94alsa`):**
  - Воспроизведение: `default` → `"speakers"` (`softvol` `"Master Playback Volume"` → `dmix` `hw:0,0`, 96 kHz, 4ch; `DefaultRate=48000`, `2ch` через `plug`).
  - Захват: `default` (`pcm.loopback` `hw:0,2`): `96000 Hz, 8ch S16_LE` (`[0..3]` — `raw_mic_0..3`, `[4..7]` — `raw_spk_0..3` loopback reference); аппаратный регулятор чувствительности микрофонов `'Loopback PDM Gain'` (`0..24`).
  - В OpenQuasar/YASS реализованы децимация `96 -> 16 kHz` (53-tap Hamming sinc AA FIR), `RawCapture` (4ch) и AEC (`LayoutMics4Ref4Raw8Ch`); программный статус: **SOFTWARE VERIFIED**, на живом устройстве — **NOT VERIFIED**.

---

## 2a. Органы управления (evdev, `maind` SHA-256 `9ACBC4A9CF017F84ADB28E4EECE85BD73E56C38D614172BB6FD580ECAFDA1EB9`)

- Сенсорная панель `"awinic_sar"` (`ButtonsHandler` RVA `0x2488f20`, таблица `0xa5a934`): `EV_KEY 582` (activate → `ButtonAction`), `115` (`KEY_VOLUMEUP`), `114` (`KEY_VOLUMEDOWN`).
- Аппаратный переключатель микрофонов `"mute"`: `EV_KEY 113` (`KEY_MUTE`, latched) и `EV_SW 14` (`SW_MUTE_DEVICE`).

---

## 3. Светодиодная индикация (Ring + Logo)

В Станции Миди реализована двухзонная полноцветная подсветка: круговое кольцо под верхней крышкой и подсветка логотипа.

### Разделение зон:
1. **Кольцо (`ring`):** 24 полноцветных RGB-светодиода (72 канала яркости).
2. **Логотип (`logo`):** 6 RGB-светодиодов подсветки логотипа.

### Узлы управления в Linux Sysfs:
```text
# 24 светодиода кольца (0-based):
/sys/class/leds/cucumber:red:ring{0..23}/brightness
/sys/class/leds/cucumber:green:ring{0..23}/brightness
/sys/class/leds/cucumber:blue:ring{0..23}/brightness

# 6 светодиодов логотипа (0-based):
/sys/class/leds/cucumber:red:logo{0..5}/brightness
/sys/class/leds/cucumber:green:logo{0..5}/brightness
/sys/class/leds/cucumber:blue:logo{0..5}/brightness
```

### Системные триггеры ядра (Hardware Triggers):
- Кольцо: запись `ledfb-ring` в `/sys/class/leds/cucumber:*:ring*/trigger`
- Логотип: запись `ledfb-logo` в `/sys/class/leds/cucumber:*:logo*/trigger`

---

## 4. Встроенный модуль умного дома (Zigbee 3.0)

Станция Миди содержит встроенный чип **Zigbee 3.0** (Silicon Labs EFR32MG21), подключенный по шине UART (`/dev/ttyS*`).

- **Функционал:**
  - Прямое локальное сопряжение с датчиками движения, открытия, температуры и лампочками;
  - Возможность управления умным домом даже при отсутствии подключения к внешнему интернету;
  - В открытых прошивках может использоваться как стандартный Zigbee-координатор (через Zigbee2MQTT или ZHA).

---

## 5. Дисплей часов и анимаций

- За передней тканью расположен монохромный 7-сегментный дисплей (`maind` `CucumberClockLedController` RVA `0x1fc17ec..0x1fc3500`, sysfs `/sys/class/leds/cucumber:white:clock-{loc}/brightness`, `0..255`).
- Подтверждённые сегменты для текста времени/температуры: 4 разряда `a1..g4`, двоеточие `p3`/`q3`, символ градуса `deg` (`HasClock` gated динамически по наличию `clock-a1/brightness` в sysfs).
- Отображает время, температуру с отрицательным знаком и символом `°`; аппаратная приёмка на физическом устройстве — **NOT VERIFIED**.

---

## 6. Подтверждённые детали инициализации (`yandex-station-midi-0.9.1.14-20261022.tar.gz`)

- **Усилители и I2C (`S42fs2105-settings`):** два цифровых усилителя FourSemi **FS2105** на шине I2C 2 — `/sys/bus/i2c/devices/2-0068` (woofer) и `/sys/bus/i2c/devices/2-006a` (tweeters); профили `cucumber-fs2105-{lc0101|lc0102|sideload}-{woofer|tweeters}.cfg` выбираются по `unifykey assembly`.
- **Оверлей верхней платы и коэффициенты LED (`S93i2ctop`, `S61leds-current-coefficients`):** на загрузке применяется `/boot/yandex-cucumber-i2ctop-overlay.dtb` (ожидание `/dev/fb0`); драйверы часов сидят на I2C `3-0021` и `3-0037` с калибровкой `current_coefs` по цвету корпуса.
- **ALSA/Bluetooth (`S94alsa`, `S52bluealsa`, `/etc/asound.conf`):** `pcm.mixer` (`dmix` `hw:0,0` 96 kHz, 4ch, `buffer_size 15360`, `period_size 1920`), отдельные softvol `Master Playback Volume`, `Ultrasound Playback Volume` и `Bluetooth Master Playback Volume` (card 0), захват `pcm.mics` (`hw:0,1` 4ch) и `pcm.loopback` (`hw:0,2`); на старте `S94alsa` выбирает `'Loopback PDM Gain'` (`24` vs `0`) по PCBA/errata `W02MICS_ERRATA` и поднимает `bluealsa` + `bluealsa-aplay`.
