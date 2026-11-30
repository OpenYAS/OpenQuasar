# Развёртывание OpenQuasar на Station Lite 1

Инструкция для Station Lite 1 с подготовленным доступом владельца. [Аппаратная приёмка](release/RELEASE_READINESS.md) относится к более ранней сборке. Публичный клиент проверен программно.

## Сборка и предварительная проверка

1. Для устройства с ядром `aarch64` используйте `openquasar-client-linux-arm64`. Если собираете клиент сами, выполните `make cross` из [подготовленного дерева исходников](../README.md#yass-sdk).
2. Проверьте активный ADB transport через `adb devices -l`, выберите серийный идентификатор и сверяйте команды с ним. Проверьте модель, ядро, ALSA и узлы ввода read-only скриптом [Invoke-StationLiteDiag.ps1](../tools/diagnostics/Invoke-StationLiteDiag.ps1).
3. Проверьте владельцев звука и процессов, текущий Master и записываемый изолированный каталог. Если звук занят, на станции уже работает другой экземпляр или Master превышает 15%, остановитесь на диагностике до согласованного окна.

## Ручная сессия

На подготовленной станции используйте отдельный временный каталог, например `/tmp/openquasar-audit`. Сборку и YAML переносит владелец в согласованное окно. Сохраните ADB, прошивку, init, launcher, OTA и штатный автозапуск в исходном состоянии. Остановленный штатный Quasar оставьте остановленным.

Минимальный клиентский YAML для ручной аппаратной сессии:

```yaml
mode: native
server_url: ""
device_id: station-lite-audit
lite_volume_state_path: /tmp/openquasar-audit/volume-state
timers_path: /tmp/openquasar-audit/timers.json
cloud:
  enabled: false
  auto_update: false
voice:
  enabled: false
  provider: local
spotter:
  enabled: false
spotify:
  enabled: false
smart_home:
  provider: none
  glagol_addr: ""
```

В подготовленном каталоге произведите ручной foreground-запуск отдельного экземпляра.

```bash
./openquasar-client-linux-arm64 -config client.yaml -station station-lite
```

Для подключения сервера задайте `server_url`, `device_id` и `token` в локальном конфиге клиента, а предвыданный токен в `auth.devices` сервера. Для сетевого стенда используйте аутентифицированный сервер и защищённый транспорт. Серверные режимы `native`, `compat` и `both` выбираются флагом `-mode`. [Серверный YAML](../server/config/config.example.yaml)

Для голосовой сессии включайте только нужные провайдеры. Держите YAML с секретами в закрытом каталоге и используйте [раздельные учётные данные](CREDENTIALS.md). Громкость во всех звуковых сценариях должна оставаться ≤15%, включая ответ Алисы и музыку. Избегайте кнопок увеличения громкости, триггеров будильника и команд, меняющих уровень, во время этого прогона.

## Приёмка

- Сверьте номер сборки, идентификатор физической модели и исходный Master.
- Запишите десять последовательных физических Mute с независимым наблюдением evdev, журнала переходов клиента и LED. Включите быстрые нажатия, удержание, старт при уже активном mute и Mute во время TTS.
- Сверьте TextInput, ASR/TTS и Яндекс Музыку отдельными шагами при Master ≤15%. Завершите собственный foreground-процесс штатно через терминал.

## Установщик и откат (`1.0.0-rc.1`)

На UBIFS сверяйте свободное место через df -k /data. Учитывайте временный файл установки, запас свободного места и резервную копию при замене существующего клиента.

Выберите согласованное окно установки. В примере PowerShell замените 192.0.2.10 на адрес своей станции и укажите выбранный каталог релиза.

1. **Проверка свободного места на flash**:
   ```sh
   df -h /bkupgrade /tmp
   ```
   На `Station Lite 1` раздел `/bkupgrade` (`/data`) вмещает `87.5M`. При установке нового каталога вида `/data/openquasar/release-<commit>` (бинарник ARM64 ~`11.3M` до LZO-сжатия + временная staging-копия) проверьте, что после записи остаётся запас под `timers.json`, `speaker_mute.json` и `client.log`. Старые релизы, `spotify/data`, таймеры, настройки и резервные копии не удаляйте без явного согласования.
2. **Подготовка каталога релиза (без перезаписи пользовательских настроек шаблонными значениями)**:
   Скопируйте существующие `client.yaml` и `client.settings.json` владельца (например из предыдущего рабочего release-каталога), `deployments/station-release.sh` и `deployments/rollback-client.sh` в `/data/openquasar/release-<commit>/`. Убедитесь, что `AllowAudioCapture` отключён (fail-closed) для повседневной эксплуатации.
3. **Установка и health-проверка (`deploy-station.ps1` + `station-release.sh`)**:
   ```powershell
   ./deployments/deploy-station.ps1 -StationIP 192.0.2.10:5555 -LocalBinary ./bin/openquasar-client-linux-arm64 -RemoteDir /data/openquasar/release-<commit> -ADBPath adb
   ```
   Скрипт проверяет размер и SHA-256 staging-файла на станции, останавливает только процесс этого каталога (`/proc/<pid>/exe`), атомарно заменяет `openquasar-client`, проверяет локальный SDK `/api/v1/system/info` на `127.0.0.1:9850` и сверяет SHA-256 запущенного `/proc/<pid>/exe`. При ошибке запуска предыдущий бинарник автоматически восстанавливается из `.backup`. Постоянный системный автозапуск (`/etc/init.d/*`) **не включается** без отдельного согласования владельца; управление запуском и остановкой выполняется через `sh /data/openquasar/release-<commit>/station-release.sh start|stop`.
4. **Завершение после приёмки**:
   Закройте сопряжение Bluetooth командой `bluetooth.stop_pairing` (`discoverable=false`, `pairable=false`) и убедитесь, что `Master` находится на нужном пользовательском уровне (`<= 15%` при автоматических звуковых испытаниях).
5. **Откат к предыдущей версии (`rollback-client.sh` / предыдущий release-каталог)**:
   ```sh
   # Откат внутри того же release-каталога (восстановление openquasar-client.backup с проверкой .backup.sha256):
   adb -s "$STATION_SERIAL" shell 'sh /data/openquasar/release-<commit>/rollback-client.sh'

   # Переключение обратно на сохранённый предыдущий release-каталог (например release-previous):
   adb -s "$STATION_SERIAL" shell 'sh /data/openquasar/release-<commit>/station-release.sh stop && sh /data/openquasar/release-previous/station-release.sh start'
   ```
   После отката сверьте PID, `sha256sum /proc/<pid>/exe`, `/api/v1/system/info` и сохранность `/data/openquasar/{timers.json,speaker_mute.json,spotify}`.

Локальная проверка установщика выполняется сценарием [station-release-test.sh](../tests/deploy/station-release-test.sh). Статус совместимости и ограничений зафиксирован в [матрице совместимости](compatibility/CURRENT_STATUS.md) и [известных ограничениях](release/KNOWN_ISSUES.md).

### Освобождение flash перед новой сборкой

После отдельного разрешения на доступ снимите `df -k /bkupgrade /tmp` и
проверьте, что процесс предыдущего релиза не использует каталог
`/data/openquasar/release-old`. Составьте на станции список обычных файлов
каталога и манифест SHA-256 с относительными путями. Скопируйте каталог на ПК
в защищённое место, пересчитайте SHA-256 на ПК и сравните полный список путей
и хешей. Проверьте, что из копии можно извлечь каждый файл, а рабочий
`release-previous` остаётся доступным для отката.

Удаление проверенной копии старого релиза со станции требует отдельного
согласия владельца. После него снова проверьте `df -k`. На UBIFS с LZO размер
файлов в копии не показывает, сколько блоков освободилось. Перед staging
выставьте `OPENQUASAR_MIN_FREE_KB` по бюджету логов, пользовательского
состояния и отката. После переноса сверьте размер, SHA-256 и свободное
место перед переключением. Сохраните Spotify data, API key, `timers.json`,
`speaker_mute.json`, пользовательские настройки и рабочий rollback.
