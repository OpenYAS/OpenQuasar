# Лицензионные уведомления OpenQuasar

Собственный код OpenQuasar распространяется по [AGPL-3.0-or-later](LICENSE).
Copyright (c) 2026 OpenQuasar contributors.
| Компонент | Условия и состав |
| --- | --- |
| Закреплённый YASS | Самостоятельный SDK под [Apache-2.0](third_party/yass/LICENSE). |
| Зависимости Go | MIT, BSD и Apache-2.0 по зафиксированным модулям, в том числе MIT и Apache-2.0 для yaml.v3. Оригинальные тексты и уведомления находятся в [LICENSES/go](LICENSES/go/). SQLite имеет собственное уведомление об общественном достоянии, а Go-обёртка modernc.org/sqlite сохраняет свою лицензию. |
| Встроенная панель | Svelte и Bits UI (MIT), Lucide (ISC), Tailwind CSS (MIT) и закреплённые зависимости. Исходные версии зафиксированы в [package-lock.json](web/package-lock.json). Уведомления из зафиксированных npm-архивов находятся в [LICENSES/npm](LICENSES/npm/). |
| Тестовые аудиофайлы | Уведомления для [Ogg-фикстуры](compatibility/uniproxy/testdata/tiny.ogg.license), [синтетических WAV](tools/e2e_production/testdata/ATTRIBUTION.md) и [синтетического MP3](tools/uniproxy_test/ATTRIBUTION.md) сохраняются вместе с файлами. |
| Spotter | Веса `alisa.oqmw` встроены в клиент. Пока не подтверждены условия исходных материалов для конкретного чекпоинта, исходный архив и бинарники с этими весами предназначены только для закрытой подготовки выпуска. |
| Голосовые runtime | Vosk API (Apache-2.0), Whisper.cpp (MIT) и Piper runtime (GPL-3.0-or-later для используемого piper1-gpl) — отдельные программы. Модели Vosk, Whisper и Piper и их датасеты проверяются по условиям конкретной версии. Веса и runtime не входят в релизный комплект. |
| Spotify Soloist | Внешний плагин на условиях Spotify. Бинарник, учётные данные и пользовательские данные не входят в релиз. |

Происхождение кода и комплектных материалов описано в
[CLEAN_ROOM.md](docs/compatibility/CLEAN_ROOM.md). Для бинарных релизов см.
[Corresponding Source](docs/release/CORRESPONDING_SOURCE.md).
