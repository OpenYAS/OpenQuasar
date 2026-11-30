# Интеграция OpenQuasar и YASS

Git-репозиторий подключает [YASS SDK](https://github.com/OpenYAS/yass) как submodule. Релизный исходный ZIP включает файлы точного коммита из `YASS_REVISION`. Отдельную сборку SDK можно выполнить в `third_party/yass`.

[`client/hardware`](../client/hardware/) открывает `yass.Instance` и адаптирует HAL. YASS владеет драйверами моделей и сырым потоком evdev. OpenQuasar использует общий хаб для `ButtonController`, SDK и плагинов. Медленный подписчик хаба отключается при переполнении. При отключении обработчика кнопок OpenQuasar блокирует захват и запрашивает LED muted.

На Lite 1 `KEY_MUTE` 0/1 от `gpio-keys-filter` передаёт защёлкнутое состояние. YASS читает его при открытии, нормализует в `hal.ButtonMicMute` и сохраняет порядок доставки до хаба. [Аппаратный паспорт](hardware/STATION_LITE_1.md) · [Аудит Mute](audit/MUTE_AND_DOCUMENTATION_REVIEW.md)

Поток YASS mono capture передаёт PCM S16_LE 16 кГц в прикладной голосовой тракт. `StreamAudioController.PlayReader` принимает поток воспроизведения с отменой и backpressure. Управление усилением микрофона через `spotter.mic_gain` и управление `SPK mute` затрагивают разные микшеры. [Голосовой тракт](voice/CURRENT_VOICE_PIPELINE.md)

При остановке OpenQuasar завершает потребителей ввода и звука, затем освобождает YASS. Подтверждённые сценарии приведены в [матрице](compatibility/CURRENT_STATUS.md).
