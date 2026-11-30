# Аппаратный паспорт: Яндекс Станция 1 (2018)

- **Кодовое имя / плата:** `yandexstation` / `tulip-d1` (`Yandex/tulip_d1/tulip-d1:6.0.1/MOB30J`)
- **Модель:** `YNDX-0001`
- **Архитектура:** `arm64-v8a` (Allwinner R18 / `sun50iw1p1`, 4× Cortex-A53)
- **Операционная система (сток):** Android 6.0.1 (SDK 23, Bionic, Linux 3.10.65)
- **Статус в OpenQuasar / YASS:** **UNSUPPORTED** (`ModelUnknown`, fail-closed)

---

## 1. Подтверждённые факты из первичного дампа (`Station1_ROOT.zip`)

1. **Ядро и платформа (`boot.img` ramdisk):**
   - Сборка `Yandex/tulip_d1/tulip-d1:6.0.1/MOB30J/20261013:user/release-keys`, `ro.zygote=zygote64_32`, `sun50iw1p1`.
   - Загружаемые аудиомодули в `init.sun50iw1p1.rc`: `snd-soc-tas5751m.ko` (TI TAS5751M), `snddaudio.ko`, `sunxi_daudio.ko`, `sunxi-snddaudio0.ko`, `sunxi-snddaudio1.ko`, `sndhdmi.ko`, `sunxi_tdmhdmi.ko`, `sunxi-sndhdmi.ko`, `snd-aloop.ko`.
   - Выдержка энергосбережения ЦАП/интерфейса: `/sys/class/sound/card1/device/sysvoice/pmdown_time`.
2. **SELinux и устройства (`file_contexts` в ramdisk):**
   - `/dev/snd/*` и `/dev/audio.*` маркированы `u:object_r:audio_device:s0`.
   - `/dev/input/*` маркированы `u:object_r:input_device:s0`.
3. **Артефактный зазор:**
   - `Station1_ROOT.zip` содержит только `boot.img` + `dropbear`; образ раздела `/system` / `/vendor` (`rootfs.tar.gz` — это QEMU `alice-qemu`, не Станция 1!) в локальных материалах **отсутствует**.

---

## 2. Сводка сообщества — требует первичной верификации `/system`

- **Подсветка:** 24 RGB LED на двух `SN3236` (клон `IS31FL3236`, I2C-0) + загрузочный MCU STM32.
- **Усилители 2.1:** два `TI TAS5751M` на I2C-1 (`0x2a` НЧ PBTL, `0x2b` ВЧ BTL).
- **Микрофоны:** 7 микрофонов через 5× `TI TLV320ADC3101` по TDM @ 16 кГц + 3 опорных канала с усилителей (для AEC).
- **Питание / сеть:** PMIC `AXP803`, `AP6356S` (`BCM4356` Wi-Fi + BT), HDMI 1080p, батарея отсутствует.
- **Стоковый стек Алисы:** APK `ru.yandex.quasar.app` + нативный `maind` на Bionic.

---

## 3. Почему статус остаётся `UNSUPPORTED`

- Отсутствуют первичные `audio_policy*.conf`, `tinymix`-карта маршрутизации `card0`/`card1`, подтверждённые номера `evdev`/I2C/LED-интерфейсов из `/system` и Bionic/Android Audio HAL-бэкенд в YASS.
- До получения полного дампа `/system` + `/vendor` и проверки на железе идентификаторы `yandexstation` / `station-1` в YASS намеренно отклоняются с ошибкой (`ModelUnknown`, fail-closed).
