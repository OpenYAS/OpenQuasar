# Device Registration — регистрация устройств

## Поток

```
WS connect → device.hello{id, capabilities, token}
   ├─ устройство в cfg.auth.devices → сравнение токена (sha256, constant-time)
   ├─ устройство в БД с token_hash → сравнение token_hash
   │    └─ token_hash пуст → закрепить предъявленный токен ТОЛЬКО при
   │       open_registration (иначе отказ)
   └─ неизвестное устройство:
        ├─ open_registration=true → создать запись, сохранить hash токена
        └─ иначе → server.error(unauthorized) + close 4001
успех → registry.Attach: upsert метаданных (name/model/platform/firmware/
caps), замещение прежней сессии, event device.online
```

## Идентичность

- `device.id` — 1..128 символов, ключ реестра.
- Токены НЕ хранятся в открытом виде: sha256(token) hex; сравнение
  constant-time по hash.
- Источники токенов: конфигурация (предвыдача) или первый hello при
  open_registration (dev-режим; НЕ рекомендуется для LAN).

## Замещение сессий

Новое подключение устройства с тем же id закрывает прежнюю сессию
(`server.error{code:"replaced"}`, WS close 4010). Ожидающие команды прежней
сессии завершаются `device_offline`. Это защищает от дублирования сессий
при реконнектах.

## Персистентность

- devices: id, name, model, platform, firmware, token_hash, capabilities,
  first_seen, last_seen, registered_by.
- device_state: полный state JSON + updated.
- После рестарта сервера устройства восстанавливаются из БД в offline;
  при hello снова online.

## Открытые вопросы

- Ротация токенов — не реализована (ROADMAP).
- mDNS-обнаружение устройств (zeroconf) — не входит в v1 (в ROADMAP).
