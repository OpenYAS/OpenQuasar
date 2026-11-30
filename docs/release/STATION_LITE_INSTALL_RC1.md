# Station Lite 1 — постоянная установка RC1

> Отчёт о прежней установке. Хеши, объёмы и команды относятся к описанным бинарникам и состоянию стенда. Для актуального клиента используйте [инструкцию развёртывания](../DEPLOYMENT.md).

Устанавливаем ARM64-бинарник, проверенный на станции, из сборки
`bf7a49e` (11 862 176 байт). Ожидаемый SHA-256
`dc8b62c94a0467fd51979759fd7138d476bdb6486c0cfbb58367f244e8529e6d`.
Файл в комплекте выпуска называется
`openquasar-client-hardware-verified-bf7a49e-linux-arm64`.
Финальный ARM64-клиент с YASS `0.3.0-alpha.1` имеет отдельный хеш.

## Бюджет UBIFS

Последний замер дал 9 732 КиБ свободного места на `/data` и 19 504 КиБ
по `du` для `spotify/cache`. На свежем каталоге установщик использует
11 585 КиБ под staging. Переименование staging в рабочий бинарник на
том же разделе атомарно и не создаёт второй копии. С запасом
`OPENQUASAR_MIN_FREE_KB=4096` требуется **15 681 КиБ по `df` уже после
подготовки каталога и профиля**. При замене существующего 11 862 176-байтного
бинарника установщик делает временную резервную копию и требует
**27 266 КиБ** при том же запасе.

Предпочтительный вариант — с разрешения владельца освободить только
воспроизводимый кэш `/data/openquasar/spotify/cache` при остановленном
Soloist и создать отдельный `release-bf7a49e`. Сверьте фактическую
прибавку через `df -k /data`: расчёт по `du` не учитывает сжатие и
сборку мусора UBIFS. После очистки, если места мало, альтернативный
вариант — создать закрытую копию `release-c0b2d01` на ПК, сверить полный
список и SHA-256 файлов, затем отдельно согласовать снятие именно этого
каталога со станции. Перед таким переносом подготовьте новый профиль
из него. Оставьте `release-230d1aa` на flash и проверьте готовность
его средства запуска. `spotify/data`, таймеры, настройки и прошивка
остаются вне очистки. Процедура ниже рассчитана на сохранение обоих
старых каталогов.

## Установка в согласованное окно

1. В новом каталоге подготовьте копии работающих `client.local-fast.yaml`
   и `client.local-fast.settings.json` под именами `client.yaml` и
   `client.settings.json`, а также `ca-bundle.pem`,
   `station-release.sh` и `rollback-client.sh`. Сверьте, что профиль
   указывает на существующие данные и сертификаты. Права на YAML/JSON
   с учётными данными — `0600`. Копирование сохраняет значения
   настроек. До переключения оставьте исходный профиль на месте.
2. На станции запустите preflight ниже. При нехватке места остановитесь
   до загрузки бинарника. Загрузите файл на тот же раздел под
   `.openquasar-client-rc1.stage`, убедившись, что такого файла ещё нет.

   ~~~sh
   release=/data/openquasar/release-bf7a49e
   df -k /data /tmp
   test ! -e "$release/.openquasar-client-rc1.stage" &&
     OPENQUASAR_MIN_FREE_KB=4096 sh "$release/station-release.sh" check-space 11862176
   ~~~

   ~~~powershell
   adb -s $StationSerial push $VerifiedARM64 /data/openquasar/release-bf7a49e/.openquasar-client-rc1.stage
   ~~~

3. Сверьте хеш staging. Убедитесь, что RAM-клиент завершён штатно:
   прочтите его PID из `/tmp/oq-final-radio-stop/client.pid`, проверьте
   точное совпадение `readlink /proc/<pid>/exe` с
   `/tmp/oq-final-radio-stop/openquasar-client`, отправьте SIGTERM
   этому PID и дождитесь выхода. Soloist должен завершиться вслед за
   своим владельцем. Следующая команда запускает новый релиз с LAN CA.

   ~~~sh
   release=/data/openquasar/release-bf7a49e
   cd "$release" || exit
   export SSL_CERT_FILE="$PWD/ca-bundle.pem"
   OPENQUASAR_MIN_FREE_KB=4096 sh ./station-release.sh install \
     .openquasar-client-rc1.stage \
     dc8b62c94a0467fd51979759fd7138d476bdb6486c0cfbb58367f244e8529e6d 11862176
   ~~~

4. Проверьте `/api/v1/system/info` на loopback, наличие станции online
   по LAN TLS, профиль Local Fast, Spotify Connect и `df -k /data`.
   Постоянный автозапуск остаётся в прежнем состоянии.

## Откат

Если запуск или одна из проверок не прошла, остановите новый каталог
с его `station-release.sh stop`. Запустите сохранённый `c0b2d01` с
его явными аргументами Local Fast из блока ниже. Альтернативный
аппаратно проверенный rollback — `release-230d1aa` с его существующим
профилем. Перед каждым запуском убедитесь, что предыдущий процесс
завершился и локальный SDK-порт свободен.

~~~sh
cd /data/openquasar/release-c0b2d01 || exit
export SSL_CERT_FILE="$PWD/ca-bundle.pem"
nohup ./openquasar-client -config "$PWD/client.local-fast.yaml" \
  -settings "$PWD/client.local-fast.settings.json" -auto-update=false \
  -sdk-gateway 127.0.0.1:9850 -log-file "$PWD/client-local-fast.log" \
  -log-max-bytes 524288 >> "$PWD/client-local-fast.err" 2>&1 < /dev/null &
echo "$!" > "$PWD/client.pid"
~~~

Повторите локальный health и проверку LAN TLS. Поиск процесса выполняйте
через PID и `readlink /proc/<pid>/exe`. Полный вывод аргументов Soloist
содержит ключ.
