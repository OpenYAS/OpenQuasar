# OpenQuasar

OpenQuasar — сервер, клиент и веб-панель для умных колонок. Клиент управляет звуком, кнопками и подсветкой через YASS. Сервер связывается с клиентом по [Wire v1](protocol/specification/PROTOCOL.md). Клиент может работать без сервера, если выбранный голосовой или музыкальный режим его не требует.

> [!Warning]
> Ахтунг Вайбкод!!
>
> Первоначальная версия проекта создана с помощью ИИ. Дальше я планирую постепенно брать разработку на себя.

## Версия и поддержка

- [OpenQuasar 1.0.0-rc.1](docs/RELEASE_NOTES_RC1.md). В публичной сборке голосовая сессия начинается с кнопки. Для активации по слову можно подключить свою OQMW или записать локальные шаблоны DTW. [Настройка](docs/wakeword-integration.md)
- Сценарии на Station Lite 1 проверены на более ранней сборке. Для публичного клиента с обновлённой зависимостью YASS проведена программная проверка. [Отчёт о приёмке](docs/release/RELEASE_READINESS.md)
- Поддержка других моделей зависит от аппаратного профиля. Station 1 и Duo Max пока не поддерживаются. [Матрица совместимости](docs/compatibility/CURRENT_STATUS.md)

## YASS SDK

[YASS](https://github.com/OpenYAS/yass) — самостоятельный аппаратный SDK. OpenQuasar использует его публичный Go API. Подмодуль `third_party/yass` закреплён на коммите релиза `v0.3.0-alpha.1`. Ревизия записана в `YASS_REVISION`.

```sh
git clone --recurse-submodules https://github.com/OpenYAS/OpenQuasar.git
```

В существующем клоне инициализируйте подмодуль:

```sh
git submodule update --init --recursive
```

Релизный архив исходников уже включает файлы SDK. Для сборки нужен он или клон с подмодулем. Автоматический архив GitHub не включает файлы подмодуля.

## Локальный запуск

Для сборки нужны Go 1.26+ и GNU Make. Node.js 24 нужен для пересборки панели из `web/`.

```sh
make build
./bin/openquasar-server -mode native -config server/config/config.example.yaml
```

Панель доступна по адресу `/panel/` на локальном адресе сервера. Для проверки без колонки создайте `mock-client.yaml`:

```yaml
smart_home:
  provider: none
  glagol_addr: ""
```

Подключите mock-клиент с тестовым устройством из примера конфигурации:

```sh
./bin/openquasar-client -config mock-client.yaml -mode mock -server ws://127.0.0.1:8080/api/v1/ws -id test-speaker-001 -token device-token-1
```

Чтобы проверить управление из CLI, задайте `OPENQUASAR_ADMIN_KEY` из `auth.admin_key` в примере и запустите `./bin/openquasar-cli devices`. Для установки на колонку см. [развёртывание и откат](docs/DEPLOYMENT.md).

## Документация

- [Оглавление](docs/README.md) · [Голосовые профили](deployments/voice-profiles/README.md) · [Известные ограничения](docs/release/KNOWN_ISSUES.md)
- [История изменений](CHANGELOG.md) · [Участие в разработке](CONTRIBUTING.md) · [Безопасность](SECURITY.md)

## Лицензии

[OpenQuasar — AGPL-3.0-or-later](LICENSE). [YASS — Apache-2.0](https://github.com/OpenYAS/yass). См. [сторонние уведомления](THIRD_PARTY_NOTICES.md) и [порядок предоставления исходников установленной версии](docs/release/CORRESPONDING_SOURCE.md). OpenQuasar — независимый проект без официальной связи с Яндексом.
