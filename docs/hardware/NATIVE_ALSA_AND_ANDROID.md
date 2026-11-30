# Native ALSA (`KernelPCM`) Playback Path & Android Compatibility Research

Документ фиксирует только подтверждённые факты из исходного кода `third_party/yass`, приёмки Station Lite 1 (`1.0.0-rc.1`) и технических материалов сообщества, перечисленных ниже.

---

## 1. Native ALSA Playback (`DirectPlaybackPath` / `KernelPCM`) vs `aplay` + `dmix`

Реализация прямого UAPI ALSA уже присутствует в [`third_party/yass/internal/drivers/internal/alsa/alsa.go`](../../third_party/yass/internal/drivers/internal/alsa/alsa.go) (`DirectPlaybackPath`, `PreferDirectPlayback`, `openKernelPlayback` в `ctl_linux.go`).

| Параметр | `aplay -D default` (`dmix` / `plug`) | Direct `KernelPCM` (`DirectPlaybackPath`, напр. `/dev/snd/pcmC0D0p`) |
|---|---|---|
| **Разделение доступа (Concurrency)** | Позволяет одновременное воспроизведение с `bluealsa` (A2DP), будильниками и системными звуками через ALSA `dmix` (`ipc_perm 0666`). | Эксклюзивное открытие kernel PCM (`open(..., O_RDWR)`): блокируется (`-EBUSY`), пока активен `dmix` или внешний плеер. |
| **Ресемплинг / каналы** | Автоматическая адаптация `plug` (например, mono 16/22/48 kHz TTS → stereo 48 kHz). | Требует точного соответствия аппаратным `hw_params` платы или явного ресемплера на стороне процесса. |
| **Проверка на железе** | **HARDWARE VERIFIED** на Station Lite 1 (TTS, радио, BT, Spotify Soloist, будильники). | Pure-Go PCM `ioctl` / `Drain()` **HARDWARE VERIFIED** на Station Lite 1; выбор `DirectPlaybackPath` по умолчанию **не активирован**, чтобы не ломать параллельный вывод (`aplay`/`dmix`/`bluealsa`). |

Вывод: `DirectPlaybackPath` следует оставлять **opt-in** через конфигурацию конкретной среды без фоновых процессов, занимающих `hw:0,0`.

---

## 2. Границы совместимости с Android-станциями (`yandexmax`, `station-1`, `chiron`)

По материалам сообщества (`station-max-how-it-works.md`, `Сводка_модификаций_для_Яндекс_Станций_и_ТВ_на_Android.md`) и драйверу [`third_party/yass/internal/drivers/max/`](../../third_party/yass/internal/drivers/max/):

1. **Bionic userspace и ABI**: статически слинкованный pure-Go бинарь (`CGO_ENABLED=0`, `linux/arm64` или `linux/arm`) не зависит от Android NDK/glibc и запускается на Android 9 (`yandexstation_2` / Max). Использование JNI / Binder APK пока отсутствует (`NOT IMPLEMENTED`).
2. **Аудио-путь на Android 9 (`Max`)**:
   - В прошивке отсутствует `amixer`/`aplay`; YASS обращается напрямую к Linux kernel ALSA UAPI (`/dev/snd/controlC0` с `Woofer`/`Tweeters` микшерами и fallback на `SoftwareMixer`) и `/dev/snd/pcmC0D1c` (`16ch @ 48 kHz`, `LayoutMics7Ch` / `LayoutMics7Ref4Raw16Ch`).
   - Штатный Android `audioserver` открывает `/dev/snd/pcmC0D1c` эксклюзивно и возвращает `-EBUSY` (маппится в `hal.ErrBusy`). YASS **не реализует** мост `AudioFlinger` / `Binder`.
3. **Разделы и мандатный доступ**:
   - `/system` и `/vendor` защищены `dm-verity`; постоянный запуск сторонних сервисов сообществом проверялся через `/odm` / `/data`. SELinux `Enforcing` блокирует неавторизованный доступ к `/dev/graphics/fb5`, `/dev/graphics/fb0` и `/dev/snd/*` из обычных Android app-контекстов.
4. **Station 1 (`yandexstation`, Allwinner R18, Android 6.0.1)** и **Duo Max (`chiron`, Amlogic A311D2)**:
   - Точные карты каналов, микшеры и интерфейсы дисплея/подсветки в дампе отсутствуют — драйверы честно остаются **`UNSUPPORTED`** (`ModelUnknown`), с обязательным `fail-closed`.

---

## 3. Верифицированные находки Stage C (`plum`, `bergamot`, `mango`)

| Модель | Источник | Подтверждённые факты | Статус YASS / OpenQuasar |
|---|---|---|---|
| **Station Lite 2 (`plum`)** | `plum-fdt.dts`, `0001-plum.patch` | DT: `"yandex,plum-evt2", "yandex,plum", "amlogic, axg"`; усилитель `foursemi,fs2105` (`@68`, prefix `FS2105`); LED-кольцо `aw9110` `plum:{red,green,blue}:ring{1..3}`; часы `issi,is31fl3236` 0-based `plum:white:clock{A..G}{0..3}` + `clockDH/DL/DM/DEGREE/H0..H3`; тач `aw933xx_aw9610x` (`@12`) `linux,keycodes = <0x246 0x72 0x73>` (`582`, `114`, `115`); `gpio-keys` (`SW_MUTE 14`, `KEY_MUTE 113`). | Реализованы 0-based `SegmentClock` (`plum:white:clock`) и non-grab `aw9610x` touch listener; 8ch TDM capture остаётся `LayoutRaw8Ch` (без вымышленного AEC). **NOT VERIFIED (HW)**. |
| **Station Mini 3 (`bergamot`)** | `reverse-mini-3.md` (`[устройство]`, `.117`), заметки сообщества | Кольцо 6×1 `/dev/fb0` (`logo`, 24 bpp, порядок **B,G,R**, 18 B, зеркало `bergamot:*:logo0..5`); 32-сегментные sysfs часы `bergamot:white:clock{A..G}{0..3}` + `clockDH/DL/DM/DEGREE`; тач `aw933xx` (`event1`, shared, `582=Action`, `114/115`); ALSA `default`/`speakers` (`dmix_speakers -> hw:0,0`), `Master` (`hardvold`). | Реализованы `/dev/fb0` BGR888 `fbRing` (с проверкой маркера `bergamot`/`logo`), 0-based `SegmentClock` и профиль. **NOT VERIFIED (HW)**. |
| **Station Street (`mango`)** | `yandex-station-street-clean.zip`, `rootfs/rootfs.tar` | В `etc/asound.conf` playback `speakers` через `plug`/stereo `dmix` на `hw:0,1`, capture через `dspsound`. `etc/hardvold.config` задаёт `Master Playback Volume` и active-high mute ACM8625. | Реализован ALSA userspace playback и микшер. Direct ALSA PCM требует проверки форматов узла, эксклюзивного доступа и совместной работы с `dmix`. DSP захват и аппаратный статус **NOT VERIFIED**. |

## 4. Stage 14 — Station Street и границы профилей

Внутри `yandex-station-street-clean.zip`
использован `yandex-station-street-clean/rootfs/rootfs.tar`. Эти записи
подтверждают состав файлов и настройки маршрутов.

| Путь в rootfs | SHA-256 | Наблюдение |
|---|---|---|
| `etc/asound.conf` | `b6ee1a3fcdbce518bb0b433ef0736ba2f93ef7f44e7a5646c7f76d2abb99ea2f` | `dspsound` для capture, отдельный `pcm.loopback` на `hw:0,3`. Настройки VAD и выбора каналов относятся к DSP-цепочке. |
| `etc/hardvold.config` | `5c4b598359408230d9e654e79a9bdfb9ba411fb93122edfd5712d365c0dd3b77` | `Master Playback Volume` (`0..255`) и active-high mute `speaker Acm8625 AMP mute status` (`value_muted: 1`, `value_unmuted: 0`). |
| `system/vendor/quasar/battery_led_util` | `47f24dcd76b7a1c3a92174b2f604941b647122adbec7aaf48ac0646bf6c17f82` | Штатные sysfs-пути питания: `/sys/devices/virtual/cw2217_cls/cw2217_coulomb/{capacity,battery_vol,battery_current,battery_temp}` и `/sys/devices/virtual/ip2366_cls/ip2366_charger/{charge_status,charge_voltage,is_pd,pd_protocol}`. |
| `usr/lib/systemd/system/upower.service` | `c6d300b60a7dd2e9186152b8bc4fd1557ec2977027d0a24b06304d31f6e4124c` | Образ содержит службу UPower. |
| `etc/UPower/UPower.conf` | `92567aaaac69f9eee445600b1488f18f25614ca2062fb8df41294c67cf2329e8` | Образ содержит настройки UPower. |
| `lib/modules/5.15.137/extra/leds-aw9110.ko` | `dd80bb5f8dbfb8f7929676f3a3bca5d41a695b25c04733314b7d0e6371df9ade` | Файл драйвера присутствует. |
| `lib/modules/5.15.137/extra/leds-aw2101x.ko` | `6cf43ab4103ba5d989ead6d1c0d432a3504849a56a8998e8baa4a7e41a94498e` | Файл драйвера присутствует. |
| `lib/modules/5.15.137/extra/quasar_led_ring.ko` | `ce0156f1d36b05174c106d5266e6cc0452df68918421aa6f4e2c6210099571ff` | Файл драйвера присутствует. |

Драйвер YASS `mango` читает стандартный
[Linux power_supply ABI](https://www.kernel.org/doc/html/latest/power/power_supply_class.html)
и при его отсутствии — read-only vendor sysfs-узлы `cw2217_coulomb/capacity`
и `ip2366_charger/charge_status` (строковые статусы `Charging`/`Discharging`/
`Not charging`/`Full`; неподтверждённые числовые коды игнорируются) по запросу
`System.Stats()`. Профиль `mango` и `pickle` явно объявляют
`audio.mute` (подтверждённый `speaker Acm8625 AMP mute status` и `AudioFormats()`).
Пути проверены на fixture и `-race`, **NOT VERIFIED (HW)**. Привязка реальных
значений `ip2366_charger/charge_status`, фактическая загрузка LED-модулей и
их разметка остаются открытыми. Mic Mute, число raw-каналов (`audiod` 3 mic),
AEC reference, evdev, датчики и управление питанием требуют данных целевого
устройства. Playback продолжает использовать `speakers` через ALSA plug/dmix.

Для Station 1 (`yandexstation`) и Duo Max (`chiron`) в Stage 16 сохраняется честный отказ `ModelUnknown` (`UNSUPPORTED`): `Station1_ROOT.zip` содержит только `boot.img` (`sun50iw1p1`, Android 6.0.1, `snd-soc-tas5751m.ko`, `sunxi_daudio`, SELinux `file_contexts` для `/dev/snd/*` и `/dev/input/*`) без `/system`/`/vendor`, а `station-duo-max.zip` содержит только 3D-модель `.glb`. Для **Station 2 (`yandexmidi`, `YNDX-00051`)** в `yandex-station-midi-backup.zip` подтверждён полный rootfs (`0.369.1.46.4778263334`) и добавлен минимальный драйвер `station-2` (priority `/proc/device-tree/compatible`, 7ch 48 kHz capture+AEC, `/dev/fb0` 89×1 XRGB, `/dev/input/event0` `led_panel`; **NOT VERIFIED (HW)**).

### Уточнения Stage 16 по `mango`, Android HAL и `DirectPlaybackPath`

- **Расширение read-only телеметрии `mango` (`cw2217_coulomb` + `ip2366_charger`):** по трассе чтения в `mango` `maind` (`0xdee288..0xdee3bc`) в `hal.BatteryStats` и `wire.BatteryState` добавлены только единично однозначные поля без вымышленного масштабирования: `soh` (`HealthPercent`, 0..100%), `cycle` (`CycleCount`), `is_pd` (`IsPD`) и `pd_protocol` (`PDProtocol`). Захват DSP, Mic Mute и LED (`fb0`/`fb1`) на `mango` остаются **NOT VERIFIED (HW)** и не заявляются в capabilities.
- **Android AudioFlinger / Audio HAL / Binder (`Max` и `Station 1`):** штатный стек на Android использует `com.yandex.io.sdk` + `audioserver` / Android Audio HAL (`pcmC0D1c` занят с `-EBUSY`). Статический Go-бинарник (`CGO_ENABLED=0`) работает независимо от `Bionic libc`, но интеграция `AudioFlinger`/`Binder` невозможна в чистом UAPI без Android NDK/JNI-сервиса или эксклюзивных прав и не должна обходить SELinux/`dm-verity`.
- **`DirectPlaybackPath` (`KernelPCM`) vs `dmix` (общая политика):** `DirectPlaybackPath` остаётся строго **opt-in**; на всех Buildroot-прошивках (включая добавленную `station-2` с `dmix_spk_plug → hw:0,0`) по умолчанию сохраняется `aplay`/`dmix` для совместимости с BlueALSA, будильниками и многоканальной конвертацией `plug`.

### Уточнения Stage 15 по `mango`, `DirectPlaybackPath` и телеметрии батареи

- **Первичный разбор `mango` (`yandex-station-street-clean.zip`, `rootfs.tar` SHA-256 `dce6a168...`)**:
  - `libasound_module_pcm_dspsound.so` (`_snd_pcm_dspsound_open`): `ioplug` принимает `RW_INTERLEAVED`, `S16_LE`, `48000` / `16000` Гц, `2..1024` каналов (`dsp_device "LOOPBACK"`). В `quasar.cfg` (`audiod`) задано `micChannels: 3`, `spkChannels: 2`, `vadChannels: 1`, `mainChannel: "vqe_0"`. Точная раскладка сырых каналов внутри DSP/FW (`vqe_0` vs raw mics) и аппаратный Mic Mute остаются **NOT VERIFIED (HW)** — capture-возможность на `mango` по-прежнему не объявляется.
  - `etc/asound-bluetooth.conf` и `etc/bluealsa.conf`: BlueALSA использует `softvol` `"Bluetooth Master Playback Volume"` поверх `speakers` (`BLUEALSA_APLAY_VALUE="-6.00dB"`).
  - `quasar_led_ring.ko` (`ledfb_probe` / `ledfb_ring_config`), `leds-aw9110.ko`, `leds-aw2101x.ko`, `maind`: `ledfb` поддерживает `yandex,ledfb-{rgb48,rgbw64,rgbw32}`, `/dev/fb0` (logo, 3 RGBW в `oknix/*.led`) и `/dev/fb1` (индикатор батареи, 4 RGB в `battery/*.led`), ввод через `/dev/input/event1`; без живого `evtest`/DTB точные Linux keycodes кнопок не подтверждены (`NOT VERIFIED (HW)`).
  - Read-only `BatteryStats` (`cw2217_coulomb/capacity`, `ip2366_charger/charge_status`) проброшена в Stage 15 из YASS `hal.SystemStats` через `client/hardware/system.go` и `client/pkg/native` в `wire.DeviceState` (`Battery` + `Extra["battery_percent"]`/`["battery_status"]`), Home Assistant discovery (`sensor` батареи) и Svelte Web UI.
- **Оценка `DirectPlaybackPath` vs `dmix`**:
  - На всех Buildroot/Yocto прошивках (`lite`, `mango`, `plum`, `orion`, `pickle`, `midi`, `mini2`) `/etc/asound.conf` пропускает `speakers` через `plug` + `dmix`, обеспечивая параллельное воспроизведение `bluealsa-aplay`, TTS и Soloist. Включение `DirectPlaybackPath` по умолчанию блокирует устройство (`-EBUSY`) для BlueALSA/фоновых звуков и отключает `plug` конвертацию каналов/частот (например, 6ch на Orion). Поэтому `DirectPlaybackPath` остаётся строго **opt-in** (`""` по умолчанию; прямой UAPI `playDirect` без `dmix` на боевом аудио — **NOT VERIFIED (HW)**), а в Stage 15 дополнительно исправлен data race закрытия writer в `alsa.go` `playDirect`.

При согласованной физической приёмке нужны сопоставление read-only
`/sys/class/power_supply` с зарядкой Station Street, чтение ALSA `hw_params`,
наблюдение захвата и его прекращения при Mic Mute и инвентаризация evdev/LED.
Для direct PCM нужна отдельная проверка арбитража TTS, BT и системного аудио.
