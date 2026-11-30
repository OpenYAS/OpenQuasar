# Audio — аудиоподсистема

Статус: локализовано конфигурационно и по зависимостям; полный пайплайн НЕ
восстановлен.

## Подтверждённое

- DT_NEEDED libasound.so.2 — ALSA [DEPENDENCIES.md].
- Конфигурация `quasar.cfg`: volume_manager (порт 9922), audioclient (9906),
  media-группы ключей dispatcher (например `--gst-launch` — media-tools;
  GStreamer-стек).
- Аппаратные интерфейсы платформы AXG: PDM (микрофоны), TDM/I2S (выход) —
  типовые для платформы; конкретный device-tree поставки не анализировался.
- tcp_alsa_writer — basename-режим основного ELF (аудио-утилита).
- Playback-управление через SDK: Remoting поле 210, enum 1/2/6/7 [EV-0010].
- Audio focus/volume_manager capability-классы локализованы.

## Не восстановлено

- Внутренний формат аудиопотоков между сервисами (mediad/audioclient).
- Sample format/rate/layout конкретного устройства (требует динамических
  read-only проверок ALSA на устройстве — с разрешения).
- AudioFilePlayerCapability wire envelope.

## OpenQuasar

Native-клиент использует `client/hardware` и аудио HAL YASS. Mock-клиент имитирует изменения состояния без физического звука. Подтверждённые форматы и сценарии приведены в [паспорте Lite 1](../hardware/STATION_LITE_1.md) и [голосовом тракте](../voice/CURRENT_VOICE_PIPELINE.md).
