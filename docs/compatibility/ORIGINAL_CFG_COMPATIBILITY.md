# Совместимость с оригинальным quasar.cfg

## Назначение

Модуль `compatibility/quasarcfg` позволяет **OpenQuasar Client** напрямую читать,
парсить и использовать оригинальный конфигурационный файл Яндекс Станции —
`/system/vendor/quasar/quasar.cfg`.

Благодаря этому OpenQuasar Client на колонке:
1. Автоматически извлекает параметры оборудования, имя устройства и версии без ручной настройки;
2. Настраивает порты локальных сервисов (включая Glagol 1961);
3. Считывает сохранённые учётные данные из `account_storage.dat`;
4. Проверяет доступность облачных эндпоинтов Яндекса (UniProxy, Backend, ARPC, Passport).

## Поддерживаемые секции quasar.cfg

| Секция | Ключи | Использование в OpenQuasar |
|---|---|---|
| `aliced` | `uniProxyUrl` (`wss://uniproxy.alice.yandex.net/uni.ws`), `uniProxyQuicUrl`, `port` (9875) | Мониторинг доступности UniProxy; информация в карточке устройства |
| `authd` | `deviceName` (`"Яндекс.Станция Лайт"`), `port` (9878), `loginUrl`, `passportUrl`, `accountStorageFile` (`account_storage.dat`), `codeUrl` | Автоматическое имя устройства; чтение токенов из `account_storage.dat` |
| `common` | `backendUrl` (`https://quasar.yandex.net`), `softwareVersion` (`0.369.1.24...`), `accessPointName` (`Yandex-Lite`), `ipc.net` | Версия прошивки; модель устройства; опрос бэкенда |
| `arpc_client` | `server_url` (`https://rpc.alice.yandex.net`) | Опрос доступности ARPC RPC-сервера Алисы |
| `glagold` | `externalPort` (`1961`), `port` (`9899`), `serviceType` (`_yandexio._tcp`) | Автоматическая привязка открытого Glagol WSS сервера к порту 1961 |

## Запуск клиента с оригинальным конфигом

```bash
/data/openquasar-client \
  -quasar-cfg /system/vendor/quasar/quasar.cfg \
  -server ws://<IP-сервера>:8080/api/v1/ws \
  -id station-lite-001 \
  -token station-token \
  -mode quasar
```

При старте клиент выведет:
```text
[client] loaded original quasar.cfg from /system/vendor/quasar/quasar.cfg (device: Яндекс.Станция Лайт, uniproxy: wss://uniproxy.alice.yandex.net/uni.ws, backend: https://quasar.yandex.net)
[client] [glagol] listening on 0.0.0.0:1961 (TLS=true)
[client] session: online
```

## Информация в OpenQuasar Server / CLI

Команда `openquasar-cli send station-lite-001 ping '{}'` возвращает:

```json
{
  "result": {
    "host": {
      "backend": "original-quasar",
      "device_id": "LG0000000000008046060000b97330df",
      "firmware": "0.369.1.24.4711827654.20260928.297",
      "platform": "yandexmicro",
      "revision": "559041b6ade5f36d62cc2bfc1c0a97c0b4d7971c",
      "yandex_device_name": "Яндекс.Станция Лайт",
      "yandex_backend_url": "https://quasar.yandex.net",
      "yandex_uniproxy_url": "wss://uniproxy.alice.yandex.net/uni.ws",
      "yandex_uniproxy_quic_url": "uniproxy-quic.alice.yandex.net:8443/uni.ws",
      "yandex_arpc_server_url": "https://rpc.alice.yandex.net",
      "yandex_authd_port": "9878",
      "yandex_glagold_external_port": "1961",
      "yandex_glagold_port": "9899",
      "yandex_login_url": "https://login.yandex.ru",
      "yandex_passport_url": "https://oauth.yandex.ru",
      "yandex_account_present": "true",
      "yandex_account_xtoken_present": "true",
      "probe_uniProxyUrl": "TLS Handshake SUCCESS",
      "probe_passportUrl": "HTTP 200 (200 OK)",
      "probe_backendUrl": "HTTP 404 (404 Not found)",
      "probe_arpc_client": "HTTP 404 (404 Not found)"
    },
    "mode": "native",
    "pong": true
  },
  "status": "ok"
}
```

А в карточке устройства (`openquasar-cli devices`) имя устройства автоматически
становится `"Яндекс.Станция Лайт"`, а модель — `"station-lite"`.
