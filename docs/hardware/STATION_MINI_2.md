# Аппаратный паспорт: Яндекс Станция Мини 2 / Мини с часами (2021)

- **Кодовое имя:** `yandexmini_2`
- **Модели:**
  - `YNDX-00021` — базовая версия без экрана;
  - `YNDX-00020` — версия со светодиодным экраном часов.
- **Архитектура:** `aarch64` (ARMv8 64-bit)
- **Операционная система:** Linux (Buildroot, ядро Rockchip 4.4 / 4.19)

---

## 1. Вычислительная платформа

| Компонент | Спецификация | Примечания |
| :--- | :--- | :--- |
| **SoC** | Rockchip RK3308 | 4 ядра ARM Cortex-A35 @ 1.3 ГГц, DSP |
| **ОЗУ (RAM)** | 256 МБ / 512 МБ DDR3 | Зависит от аппаратной ревизии |
| **ПЗУ (Flash)** | 128 МБ SPI NAND / 4 ГБ eMMC | Хранение прошивки и разделов восстановления |
| **Питание** | DC круглый разъём (15V, 1.2A) | 18 Вт (переход на повышенное питание ради 10 Вт звука) |

---

## 2. Звуковой тракт

- **Выходная мощность:** 10 Вт (широкополосный динамик 42 мм против 3 Вт у Мини 1).
- **Звуковой кодек:** Встроенный аудиокодек Rockchip RK3308 (`rk3308-codec`).
- **Линейный выход AUX Out:** 3.5 мм стерео-разъём для подключения внешней акустики.
- **Микрофонный массив:** 4 микрофона с круговой диаграммой направленности.
- **ALSA-конфигурация (`30bf8d0aded1d62d`, `/etc/asound.conf`, `quasar.cfg`):**
  - Воспроизведение: `default` → `"Master Playback Volume"` (`softvol` → `dmix` `hw:0,0`, стерео 48 кГц `S16_LE`).
  - Захват: `default` (`type multi`): `48000 Hz, 6ch S16_LE`, каналы `0..3` — 4 микрофона (`hw:0,1` ch `0,2,4,6`), каналы `4..5` — 2 канала speaker loopback (`hw:0,0` ch `0,1`).
  - В YASS для Mini 2 (runtime-детект по `mini2:*` или DT `mini2`) настроены децимация `48 -> 16 kHz` (27-tap AA FIR), `RawCapture` (4ch) и AEC (`LayoutMicsLoopback6Ch`); аппаратная приёмка (вкл. взаимодействие с `hardvold`) — **NOT VERIFIED**.

---

## 3. Светодиодная индикация (RGB Ring)

Верхнее кольцо индикации состоит из **6 RGB-светодиодов** (всего 18 каналов яркости), управляемых через стандартную подсистему `sysfs`.

### Узлы управления в Linux Sysfs:
```text
/sys/class/leds/mini2:red:ring{1..6}/brightness     # 6 красных каналов (0..255)
/sys/class/leds/mini2:green:ring{1..6}/brightness   # 6 зелёных каналов (0..255)
/sys/class/leds/mini2:blue:ring{1..6}/brightness    # 6 синих каналов (0..255)
```

Запись текстового числа `0..255` в каждый файл мгновенно меняет яркость соответствующего цветового канала без накладных расходов.

---

## 4. Светодиодный экран часов (модель YNDX-00020)

В модели с часами за тканевой оплёткой передней панели расположен монохромный светодиодный дисплей белого свечения (32 узла `/sys/class/leds/mini2:white:clock{loc}/brightness`, `0..255`, `quasar.cfg:840-913` в образе `30bf8d0aded1d62d`).

- **Подтверждённая карта сегментов:** `A1..G4` (4 цифры `0..9`, `-`, пробел), `PLUS1` + `PLUS2` (двоеточие `:`), `MINUS` (`-`), `PLUS1` + `PLUS2` + `MINUS` (`+`), `DEGREE` (символ `°` / `'`).
- YASS активирует `Display()` и `display.text` динамически только при наличии `/sys/class/leds/mini2:white:clockA1/brightness`, поэтому безэкранная `YNDX-00021` и `Mini 1` честно сообщают `ErrUnsupported`.
- Аппаратная приёмка экрана и фотосенсора на физическом устройстве — **NOT VERIFIED**.

---

## 5. Органы управления (Input)

По прошивке `30bf8d0aded1d62d` (`/etc/init.d/S60touch_buttons_settings`, `/etc/input-event-daemon.conf`, `maind` SHA-256 `7FF114E08D46D48394F9D794F89DC941F3B217BDCD3FF1EF46F1CD80FADA6EC1` RVA `0xc568e8..0xc58740`):
1. **Верхняя сенсорная панель (`CY8MBR31xx`, обычно `/dev/input/event0`):**
   - `KEY 115` (`KEY_VOLUMEUP`): громкость `+`;
   - `KEY 114` (`KEY_VOLUMEDOWN`): громкость `-`;
   - `KEY 582` (`KEY_VOICECOMMAND`): кнопка действия/Алисы (`hal.ButtonAction`).
   - Устройство `/dev/input/event1` (`"AML-AUGESOUND Headphones"`) отвечает за аудиоразъём AUX и пропускается при выборе кнопок.
2. **Физическая кнопка/тумблер Mute:** `KEY_MUTE` (`113`, latched) / `SW_MUTE_DEVICE` (`14`). Аппаратная проверка ввода — **NOT VERIFIED**.

---

## 6. Подтверждённые ревизии усилителей и `hardvold` (`yse-mini2-system-clean-20261022T064326Z.tar.xz`)

- **`S45tas58xx`:** при старте усилитель **TI TAS5805M / TAS5825M** инициализируется воспроизведением 3 с тишины (`48 kHz`, `2 ch`, `S16_LE`), а `/sys/module/card/parameters/suppress_hp_det` переключается в `0` или `1` в зависимости от `fw_printenv factory_mode`.
- **`S46hardvold` и DT-маркеры ревизий (`/proc/device-tree/amlogic-dt-id`):**
  - `axg_mini2_es`, `axg_mini2_uni` → `/etc/hardvold_es_tas.config`;
  - `axg_mini2_nau` → `/etc/hardvold_nau_tas.config`;
  - `axg_mini2_revf-nxp`, `axg_mini2_revf-uni` → `/etc/hardvold_es_sy.config`.
- **BlueALSA:** в прошивке присутствуют `libasound_module_ctl_bluealsa.so` и `libasound_module_pcm_bluealsa.so`.
