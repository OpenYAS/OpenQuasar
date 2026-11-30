# Проверки выпуска OpenQuasar 1.0.0-rc.1

Аппаратная приёмка ниже относится к Station Lite 1 и клиенту `bf7a49e`. Публичный вариант без встроенной модели и с YASS как подмодулем проверен программно. См. [матрицу проверок](TEST_MATRIX.md) и [известные ограничения](KNOWN_ISSUES.md).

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

Исправленный клиент оставлен работающим из `/tmp` на стенде. Постоянный
релиз `c0b2d01` и rollback `230d1aa` на месте. После перезапуска свободно
9812 КиБ на `/data`. Постоянная установка новой копии требует отдельного
места. Автозапуск системы оставлен как есть.

Владелец согласовал OpenQuasar `1.0.0-rc.1` и отдельный YASS
`0.3.0-alpha.1` с IPC `1.1`. Ключ Soloist заменён на Station Lite 1 с
сохранением Connect-сессии. Публикация зависит от подтверждения отзыва
исторических ключей. [Комплект и команды публикации](PUBLISH_RC1.md).

- **Changelog и границы RC1**: [CHANGELOG.md](../../CHANGELOG.md) · [RELEASE_NOTES_RC1.md](../RELEASE_NOTES_RC1.md)
- **Матрица проверок RC1**: [TEST_MATRIX.md](TEST_MATRIX.md)
- **Совместимость моделей**: [COMPATIBILITY_MATRIX.md](COMPATIBILITY_MATRIX.md) · [CURRENT_STATUS.md](../compatibility/CURRENT_STATUS.md)
- **Известные ограничения**: [KNOWN_ISSUES.md](KNOWN_ISSUES.md)
- **Установка и откат**: [DEPLOYMENT.md](../DEPLOYMENT.md)
- **Автономный голос (ASR/TTS)**: [AUTONOMOUS_VOICE.md](../voice/AUTONOMOUS_VOICE.md)
- **Чеклист допуска**: [RELEASE_CHECKLIST.md](RELEASE_CHECKLIST.md)

Лицензионная готовность новых артефактов учитывается отдельно от аппаратной приёмки. См. [Corresponding Source и условия допуска](CORRESPONDING_SOURCE.md).
