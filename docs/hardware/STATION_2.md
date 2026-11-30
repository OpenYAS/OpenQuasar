# Аппаратный паспорт: Яндекс Станция 2 (2022)

- **Кодовое имя:** `yandexmidi` *(внутренний идентификатор Станции 2 в прошивке; DT `compatible: yandex,station-midi`, `amlogic,axg`; hostname `Yandex-Station-gen2` — **не путать** с `cucumber` — Станцией Миди, и с `yandexstation_2` — Станцией Макс!)*
- **Модель:** `YNDX-00051`
- **Архитектура:** `aarch64` (ARMv8 64-bit, userspace Buildroot 2020.02.1 ARMv7 hf в дампе `4778263334`)
- **Операционная система:** Linux (ядро `4.9.68`, `quasar 3.21`, сборка `0.369.1.46.4778263334.20261013.295`)
- **Статус в YASS / OpenQuasar:** **IMPLEMENTED (PARTIAL)** / **SOFTWARE VERIFIED** / **NOT VERIFIED (HW)**

---

## 1. Вычислительная платформа и питание

| Компонент | Спецификация | Первичный источник |
|---|---|---|
| **SoC** | Amlogic A113X (`axg`), 4× Cortex-A53 | `device-info.txt`, `compatible: yandex,station-midi amlogic,axg` |
| **USB Power Delivery** | HUSB238 (`husb238_pd`) на `/sys/class/power_supply/ya_pd/*` | `etc/init.d/S30pd_controller` (профили `15/12/9/5 В`) |
| **LED-контроллер** | Gowin FPGA по SPI (`/dev/fb0`, драйвер `gowin_led_device.ko`) | SHA-256 `523e310ff2dd52242fbbbc064f912bbac74b7fb2bb4f2723e56e253ef1f3ae84` |
| **Zigbee 3.0 / BT** | Zigbee GPIO `474` (reset) / `475` (boot), `/dev/ttyS3`; BT `/dev/ttyS1` | `etc/init.d/S30zigbee`, `station2-zigbee.md` |
| **Датчик освещённости** | `ltr308als01` (`/sys/bus/iio/devices/iio:device0`) | `maind` (`0xfc8d1c`), `0.369.1.46.4778263334` |

---

## 2. Подтверждённый аудиотракт (`yandex-station-midi-backup.zip`)

- **ALSA (`etc/asound.conf`, SHA-256 `619f19f40edf3d2bdc828954ba55924e58421c986d495182016a4518d816e111`):**
  - Воспроизведение: `default` → `dmix_spk_plug` → `playback_metrics_tap` → `dmix_spk` (`hw:0,0`, stereo, `48000` Hz `S16_LE`, `buffer_size 7680`, `period_size 960`).
  - Захват: `default` (`hw_feedback_and_mics`) → `hw:0,2` `route` `16ch → 7ch @ 48000 Hz S16_LE` (`ttable`: `0→0, 1→2, 2→4, 3→7` микрофоны `raw_mic_0..3`; `4→8, 5→9` loopback reference `raw_spk_0..1`; `6→6`). Профиль `etc/alsa-audio-diagnostics/devices/yandexmidi.json` (`1a20596a...`) и `quasar.cfg` (`audiod`: `inRate=48000`, `micChannels=4`, `outRate=16000`, `spkChannels=2`).
  - Инициализация ADC (`etc/init.d/S40adc`, `e0e7de5f...`): включает `"Loopback Enable"`, `"Loopback Digital"` (24), `"Loopback PGA"` (26) и держит фоновый dummy readout `arecord -D hw:0,1 -r 48000 -f S16_LE -c 2` для поступления feedback в `hw:0,2` каналы `8, 9`.
- **Усилитель и громкость (`etc/hardvold.config` `6cdef4e3...`, `S47amplifiers_fw`, `snd-soc-sy6045s.ko`):**
  - Softvol/hardvold контроллер `"Master Playback Volume"` (`0..255`), на большинстве ревизий — Silergy `SY6045S` (`1-002a`, `"SY6045S Master Playback Volume"`, `"Master Playback Switch"`, `"STBY Switch"`), на отдельных ревизиях — TI `TAS5825M`.
- **В YASS (`third_party/yass/internal/drivers/station2`):**
  - Реализованы stereo playback `default`, `DecimateTo16kMono` (`48 kHz 7ch → 16 kHz mono`, микрофоны `[0..3]`), `RawCapture` (`4ch @ 48 kHz`, `LayoutMics4Ch`), и `AEC` (`7ch @ 48 kHz`, `LayoutMics4Ref2Raw7Ch`). Hardware mute (`audio.mute`) намеренно не заявлен из-за разных ревизий усилителя (`sy6045s` vs `tas5825m`).

---

## 3. Панель подсветки (`/dev/fb0`) и кнопки (`evdev`)

- **Подсветка (`gowin_led_device.ko`, `rev2res_panel`, `rev2res_screen`):**
  - В режиме `ya,led_panel` (`station-2`): `/dev/fb0` с ID `"YNDX LED screen"`, геометрия **89 × 1**, `32 bpp` **XRGB8888** (`red={16,8}, green={8,8}, blue={0,8}`, строка `356 B`).
  - Драйвер YASS (`fbPanel`) проверяет `FBIOGET_*SCREENINFO` (`Width==89 && Height==1 && BitsPerPixel==32`) перед открытием/записью и возвращает `hal.ErrUnavailable` на чужой геометрии; опциональный матричный режим `ya,led_screen` (`25×16`/`21×12`) не смешивается с панелью `89×1` (`Display` возвращает `NoDisplay`).
- **Органы управления (`maind` SHA-256 `9ad1476e...`, RVA `0xd08734` и таблица `0x513b00`; имя устройства `led_panel` в `gowin_led_device.ko`):**
  - `/dev/input/event0` (non-grab, `evdev.WithActionKey582()`, `evdev.WithSwitchMute()`): `582` (`ACTIVATE` → `ButtonAction`), `114` (`VOLUME_DOWN`), `115` (`VOLUME_UP`), `113` (`KEY_MUTE`), `14` (`SW_MUTE_DEVICE`), плюс внутренние коды `148`/`149`.

---

## 4. Идентификация в Device Tree

На Станции 2 `/proc/device-tree/model` содержит строку `"Yandex Station Midi"`, совпадающую по словам с коммерческой Моделью Миди (`cucumber`). Поэтому `platform.Registry.Detect` сначала читает `/proc/device-tree/compatible` (`yandex,station-midi` → `station-2` / `yandexmidi`) до `/proc/device-tree/model`, а на `cucumber` сохраняет приоритет системных нод `cucumber:red:ring0` и DT `cucumber`.
