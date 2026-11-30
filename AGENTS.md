# AGENTS.md — постоянные правила проекта OpenQuasar

Этот файл обязателен для любого агента (или человека), продолжающего работу над проектом.

OpenQuasar is a universal, multi-device replacement for Yandex Quasar built on top of YASS. **YASS (`third_party/yass`)** is a standalone, universal Go hardware SDK for the Yandex Station family (independent Go module with zero OpenQuasar imports) that can be used by third-party applications directly without OpenQuasar. **OpenQuasar** is an application consumer (voice pipeline, Spotter, music/BT/Spotify, server, Wire, REST, Web UI) that must use YASS's public Go API (`yass`, `yass/pkg/*`) rather than accessing sysfs, GPIO, evdev, framebuffer, or raw ALSA directly. Do not introduce redundant wrapper layers when existing HAL/SDK interfaces suffice. Station Lite 1 is only an available physical reference test device, NOT the architectural target of either project. Both projects target multiple Station generations, CPU architectures (arm32/arm64), Linux, and Android; device-specific behavior must remain isolated within HAL, YASS drivers, and hardware profiles, and hardware validation on one model does not imply compatibility with other models.

## Архитектурные требования универсальности (Multi-Device)

- **Разделение YASS и OpenQuasar.** YASS не зависит от OpenQuasar и сохраняет самостоятельный Go-модуль (`third_party/yass`). OpenQuasar взаимодействует с аппаратной частью через публичный API YASS и не дублирует аппаратную логику драйверов.

- **Изоляция моделей в HAL/YASS.** Особенности конкретных устройств (sysfs LED, `led_util`, раскладка GPIO/evdev кнопок и Mute, ALSA mixer controls и инверсии вроде `SPK mute`, PDM/TDM микрофонные тракты и раскладки каналов AEC, дисплеи) разрешены ТОЛЬКО в `third_party/yass/internal/drivers/` и профилях `third_party/yass/pkg/device/`.
- **Модель-независимое ядро.** Общие пакеты (`spotter`, `wakeword`, `cloudsync`, `identity`, `bluetooth`, `spotify`, `voice`, `server`, `web`, Wire-протокол) не должны содержать ветвлений под одну станцию или fallback на `station-lite` / `yandexmicro`.
- **Честные capabilities и безопасный отказ.** Устройства объявляют только реально поддерживаемые HAL-возможности; отсутствие функции на модели обрабатывается через `ErrUnsupported` / runtime probe без паники. Неизвестные платы корректно распознаются как `ModelUnknown` (fail closed) или переходят в безопасный программный профиль `generic` с явно отключённым несовместимым железом.
- **Строгие границы верификации.** Проверка на одном физическом стенде (например, Station Lite 1) не переносится на другие модели (`plum`, `mini`, `bergamot`, `midi`, `max`, `orion` и т.д.). В статусах явно разделяются `IMPLEMENTED`, `SOFTWARE VERIFIED`, `HARDWARE VERIFIED`, `PARTIAL`, `NOT VERIFIED`, `UNSUPPORTED`.

## Правила достоверности

1. **Всегда проверяй результаты.** Каждое утверждение об оригинальном Yandex Quasar
   должно иметь проверяемое доказательство: RVA функции, листинг машинного кода,
   байты файла, конфигурационную строку или воспроизводимый тест.
2. **Не выдумывай протоколы.** Наличие строки в бинарнике не означает существования
   API; порт в конфигурации не означает открытый listener; имя функции не означает
   её восстановленной семантики.
3. **Сохраняй адреса функций.** Все RE-факты сопровождаются RVA (runtime address =
   load bias + VA; bit 0 указателя — Thumb) и SHA-256 бинарника.
4. **Не смешивай протоколы.** OpenQuasar Wire Protocol v1 — наш собственный формат.
   ASIO framing, QuasarMessage protobuf, Glagol WS — интерфейсы оригинального
   Quasar. Никогда не описывай одно как другое.
5. **Не публикуй закрытый код и соблюдай clean-room.** Запрещено копировать или
   механически переводить проприетарный C/C++/Java/Kotlin код Яндекса в Go,
   включать закрытые бинарники, нейросетевые модели, звуки, `.led`-анимации,
   ключевые материалы или обходить проверки TLS. Реализация пишется самостоятельно
   по независимым техническим спецификациям; ограничения и однократная проверка
   происхождения кода фиксируются в `docs/compatibility/CLEAN_ROOM.md`.
6. **Продолжай с последнего подтверждённого состояния.** Перед началом работы читай
   PROGRESS.md и TASKS.md; не откатывай подтверждённые результаты.
7. **После изменения кода запускай тесты.** Для итеративных изменений обязательны целевые
   тесты (`go test -race -count=1`) затронутых пакетов и сборка целевой конфигурации
   (для Station Lite — `linux/arm64` / `linux/armhf`, `go vet` по изменённым пакетам).
   Полный прогон (`make test`, `make e2e`, soak, кросс-сборки всех платформ)
   обязателен перед релизной финализацией или при затрагивании общих интерфейсов/протокола.
8. **Документируй препятствия.** Недоступный инструмент, невозможность проверки —
   в PROGRESS.md / research/OPEN_QUESTIONS.md, а не молчаливо.
9. **Соблюдай архитектурные ограничения.** Сервер не знает о деталях клиента кроме
   wire-протокола; клиент не зависит от внутренней реализации сервера; compatibility/
   изолирован от основной реализации и помечен статусами.
10. **Используй воспроизводимые методы.** Скрипты исследования в research/scripts
    детерминированы и описаны в docs/reverse-engineering/METHOD.md.

## Уровни достоверности

- **CONFIRMED** — доказано машинным кодом, точной структурой файла, конфигурацией
  или воспроизводимым экспериментом.
- **STRONGLY INFERRED** — несколько независимых согласованных свидетельств.
- **HYPOTHESIS** — правдоподобно, требует проверки.
- **UNKNOWN** — данных недостаточно.

## Статусы проверки реализации

Для актуальных страниц используйте CONFIRMED, PARTIALLY VERIFIED, NOT VERIFIED,
BROKEN и BLOCKED с областью проверки (оборудование, эмулятор, mock или тест).
Текущие ссылки и правила статусов собраны в [документации](docs/README.md)
и [матрице](docs/compatibility/CURRENT_STATUS.md).

## Границы безопасности

- Исследование направлено на собственное устройство и совместимость.
- Запрещено: подмена инфраструктуры Яндекса на реальных устройствах без явного разрешения
  владельца, публикация проприетарных исходников.
- Динамические тесты на реальном устройстве — только read-only и только с
  явного разрешения пользователя.

## Карта репозитория

- `docs/` — документация (оригинальный Quasar + OpenQuasar).
- `pkg/wire/` — общий wire-протокол OpenQuasar v1 (единственное место, где он определён).
- `server/` — Quasar Server (Go).
- `client/` — Quasar Client (Go; режимы mock и native).
- `compatibility/` — адаптеры к оригинальным интерфейсам со статусами.
- `protocol/` — спецификация протокола, схемы, fixtures.
- `research/` — исследовательские артефакты, скрипты, находки (без бинарников).
- `tests/` — сквозные интеграционные тесты.
- Исходные бинарники Quasar находятся ВНЕ репозитория (см. research/README.md).
