# Приёмка OpenQuasar и YASS на Station Lite 1

Используйте [безопасное развёртывание](../DEPLOYMENT.md), [паспорт устройства](../hardware/STATION_LITE_1.md) и [аудит Mute](../audit/MUTE_AND_DOCUMENTATION_REVIEW.md). Для каждого результата запишите сборку, модель, условия и наблюдение.

| Проверка | Состояние на 21 ноября 2026 года |
|---|---|
| Device tree и ядро, input0 и input1, ALSA Master ≤15% | **CONFIRMED** для текущего read-only снимка. |
| ARM64-клиент открывает evdev | **CONFIRMED** на исходной сборке по ELF и открытым дескрипторам. |
| JSON TextInput, AAPI VoiceInput и ответы | **CONFIRMED** на локальных WS-фикстурах. Аппаратные границы приведены в [голосовом тракте](../voice/CURRENT_VOICE_PIPELINE.md). |
| Воспроизведение/захват, LED и музыка | **PARTIALLY VERIFIED**. Прежние физические испытания охватили только конкретные сценарии. |
| Десять физических переходов с исправлением, запуск в mute, быстрое/длительное нажатие, TTS с включённым mute | **NOT VERIFIED** на исправленной физической сборке. |
