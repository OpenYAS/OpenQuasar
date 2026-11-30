# OpenQuasar Compatibility Fixtures

Каждая фикстура в этом каталоге получена путём прямых измерений и наблюдений в испытательном стенде StationEmu (дамп Яндекс Станции Лайт, Linux 6.12 aarch64, Buildroot, оригинальный мультивызывной ELF `maind` SHA-256 `b920dc8e2272865b15aa062b78fcc4c751e8307f317e09199b2769188f0bda6f`).

## Индекс доказательств (Evidence)
- **EV-0016**: Glagol TLS WSS handshake и валидация токена (`close 4000: Invalid token`) на порту 1961.
- **EV-0017**: ASIO IPC framing и Protobuf-ответ (поля 252 и 253) на порту 9899 (`glagold`).
- **EV-0019**: Glagol Server команды (`softwareVersion`, `setVolume`, `play`) и рассылка состояния.
- **EV-0021**: `scbh.yandex.net/generate_204` — ответ HTTP 204 No content для проверки связности сети.
- **EV-0022**: `quasar.yandex.net/ping` — ответ HTTP 200 OK `rs_weight=1\n` для проверки доступности облака.
- **EV-0023**: `quasar.yandex.net/check_updates` — формат запроса `updatesd` и JSON-ответ `hasUpdate`.
- **EV-0024**: `clck.yandex.net/quasar_metrics/write/batch` — приём пакета телеметрии HTTP 200 `\nOK`.
- **EV-0025**: `quasar.yandex.net/get_sync_info` — параметры запроса `sync_endpoint.cpp` и антиробот-статус 429.

> **Политика конфиденциальности (Clean-Room)**: Все идентификаторы реальных устройств, серийные номера, OAuth-токены и приватные ключи заменены синтетическими значениями `SYNTHETIC_*`.
