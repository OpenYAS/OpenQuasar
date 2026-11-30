# Security — аспекты безопасности

## Исследование оригинального Quasar

- Hardening основного ELF: PIE (DF_1_PIE), NX-стек, partial RELRO
  (BIND_NOW отсутствует) — `docs/binaries/INVENTORY.md`.
- Авторизация Glagol: conversationToken → processToken (проверка устройства,
  срока, backend validator) [EV-0007]. **Не обходилась.**
- Токены/ключи/идентификаторы устройств не извлекались; TEE (keymaster)
  не атаковался.
- PKI: ca-certificates.crt, certs/, platformKey.h.sha256 (контрольная сумма).
- OTA: подпись скрипта ota_script.pub; автоматических прошивок не выполнялось.

Сводка по нашей реализации: `../../SECURITY.md`, модель доступа:
`docs/server/AUTHENTICATION.md`.

## Правила для контрибьюторов

- Не отключать TLS-проверки в compatibility/glagol без явного разрешения.
- Не добавлять код записи в аппаратные интерфейсы вне явно включаемых
  адаптеров.
- Секреты — только через env/конфиг вне git.
