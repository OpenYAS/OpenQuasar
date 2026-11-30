# Приёмка OpenQuasar на Station Lite 1

Аппаратная приёмка ниже относится к Station Lite 1 и клиенту `bf7a49e`. Публичный RC1 собран из коммита a7ad89d и проверен программно. Результаты сборки и проверок доступны в [GitHub Actions](https://github.com/OpenYAS/OpenQuasar/actions/runs/46440818639).

## Финальная аппаратная приёмка Station Lite 1, 30 ноября 2026

**READY WITH KNOWN LIMITATIONS.** Исходный релиз стенда `c0b2d01`.
Голосовой стоп радио исправлен и перепроверен на клиенте `bf7a49e`,
Linux ARM64, SHA-256
`dc8b62c94a0467fd51979759fd7138d476bdb6486c0cfbb58367f244e8529e6d`.
Целевая регрессия Local Voice и Audio Focus прошла с Clang Race Detector.
Полная программная верификация относится к базовой сборке `c0b2d01`.

| Сценарий | Статус и наблюдение |
|---|---|
| Local Fast, Spotify | **PASS**. Wakeword, ответ о времени, восстановление музыки и голосовая пауза. Post-speech latency ответа о времени 1,355 с по VoiceTurnMetrics. |
| Именованный таймер | **PARTIAL**. На первую фразу с «тридцать» записано 3 с, при повторе записаны имя «чай» и 30 с. Владелец подтвердил звучание и отбой кнопкой. |
| Original Alice | **PASS**. Владелец подтвердил слышимый ответ, изменение громкости и возврат Spotify. Выбранный Local Fast восстановлен. |
| Spotify Connect | **PASS**. Обнаружение, Pause/Resume, Next/Prev, метаданные, громкость и сохранение сессии. |
| Bluetooth, HONOR 20 | **PASS**. Сопряжённое подключение, звук, изменение громкости, Speaker Mute и Audio Focus. BlueALSA `SoftVolume=false`, pairing закрыт. |
| Интернет-радио | **PASS на `bf7a49e`**. Воспроизведение Radio Paradise и голосовой «стоп» проверены владельцем, MediaPlayer перешёл в `Stopped`. |
| Завершение и запуск клиента | **PASS**. Клиент остался в режиме Local Fast, настройки сохранились, соединение с сервером по LAN TLS восстановлено с установленным CA. |
| Custom AI | **NOT TESTED** в этой аппаратной приёмке. |

- [Известные ограничения](KNOWN_ISSUES.md)
- [Установка и откат](../DEPLOYMENT.md)
- [Релиз RC1](https://github.com/OpenYAS/OpenQuasar/releases/tag/v1.0.0-rc.1)
