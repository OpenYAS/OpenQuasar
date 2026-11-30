# Soloist Lite Runtime

**PARTIALLY VERIFIED**. Обе официальные сборки проверены как ELF. Для ARM64 собран локальный архив и проверен запуск загрузчика на Station Lite первого поколения с ранее установленным Soloist. Свежий официальный executable и Spotify Connect ещё требуют отдельного аппаратного прогона. [Замеры](../audit/SOLOIST_LITE_BENCHMARK.md)

## Локальная сборка

Из корня репозитория подготовь выбранный архив и распакуй `soloist` и `THIRD_PARTY_LICENSES.txt` на ПК. Для runtime library input используй собранный согласованный набор той же архитектуры с glibc 2.38 или новее, apulse и ALSA. Каталог notices должен содержать применимые уведомления от всех поставщиков. Архив Soloist и готовый локальный пакет хранятся вне Git.

```powershell
./addons/soloist-lite/fetch.ps1 -Architecture arm64 -Output ./bin/soloist-arm64.tar.gz
go run ./tools/soloist-lite inspect ./bin/official/soloist
go run ./tools/soloist-lite bundle -arch arm64 -soloist ./bin/official/soloist -libs ./bin/runtime-libs -notices ./bin/notices -out ./bin/soloist-lite-arm64
go run ./tools/soloist-lite verify ./bin/soloist-lite-arm64
```

В `lib64/` входят ELF interpreter, замыкание `DT_NEEDED`, и явно выбранные корни `libpulse.so.0` и `libasound.so.2`. Утилита проверяет архитектуру и затребованные версии символов. Входные SONAME-ссылки материализуются файлами. Манифест и SHA-256 фиксируют содержимое локального пакета. Дополнительные библиотеки, открываемые через `dlopen`, нужно подтверждать во время активного сеанса.

## Запуск

В OpenQuasar используй существующий Spotify Plugin с `runtime_dir` на flash. Укажи каталог пакета и отдельные `data_dir`, `cache_dir`. Для проверки без OpenQuasar Server есть `sh addons/soloist-lite/launch.sh BUNDLE --version`. Скрипт вызывает bundled loader через `exec`. Для запуска демона требуется ключ владельца. Сохранённый Connect-сеанс остаётся в `data_dir`. Официальное значение `cache_size=0` отключает лимит, а нижняя граница конечного лимита — 100 MB. На Lite это отдельное ограничение по хранилищу. [Загрузка и лицензии Spotify](https://developer.spotify.com/documentation/soloist/reference/downloads-and-updates) · [Параметры CLI](https://developer.spotify.com/documentation/soloist/reference/command-line)

Супервизор завершает только свой дочерний процесс, ограничивает число коротких аварийных рестартов и прекращает повтор при exit code 10. Linux отклоняет tmpfs и ramfs как место распаковки. Неудачная распаковка оставляет существующий файл и прерывает попытку. Zram по умолчанию выключен. Настройки ядра в аппаратном прогоне не менялись.

`spotify.status` добавляет поле `runtime` с состоянием, PID собственного процесса, числом перезапусков и наблюдённым кодом выхода. WebSocket и Connect авторизация отображаются отдельно. Svelte Music читает результат на устройствах, объявивших capability `spotify.status`, и показывает только заявленные действия воспроизведения при авторизованном Connect. Диагностика процесса доступна для чтения. API ключ, пути, аргументы и тексты ошибок процесса не входят в результат.

## Диагностика Station Lite

`probe-station.ps1` принимает проверенный ARM64 bundle и SHA-256 установленного `/data/openquasar/spotify/bin/soloist.run`. Он проверяет свободную память, flash и идентичность executable, копирует только библиотеки, проверяет SHA-256 на станции, вызывает `--verify`, `--list` и `--version`. Затем удаляет перечисленные тестовые файлы и их каталог. Данные авторизации, кэш и рабочий Client в этом сценарии не участвуют.

```powershell
./addons/soloist-lite/probe-station.ps1 -Adb 'R:/Software/ADB/adb.exe' -Station '10.10.10.143:5555' -Bundle ./bin/soloist-lite-arm64 -ResidentSHA256 '<SHA-256 существующего soloist.run>'
```

Перед полноценным Spotify-прогоном требуется место для отдельного runtime и кэша и ключ владельца для тестового сеанса. Зафиксируй исходные PID, состояние Wire и Master, используй отдельный WS-порт на loopback и держи Master не выше 15%. По завершении останови собственный экземпляр и проверь прежний Client, Wire и закрытие PCM. Подтверждение слышимого результата, клики, Bluetooth и музыкальные сервисы оцениваются отдельно.
