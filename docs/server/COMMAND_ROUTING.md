# Command Routing — маршрутизация команд

## Путь команды

```
POST /api/v1/devices/{id}/commands {request_id?, command, payload}
 1. Валидация тела (JSON, ≤16KiB, DisallowUnknownFields)
 2. request_id пуст → генерация "req-<24hex>"
 3. Устройство существует?                     иначе 404 unknown_device
 4. Известное соответствие команда→capability
    и устройство объявило capability=false?    иначе 422 command_unsupported
 5. Устройство online?                          иначе 409 device_offline
 6. Dedup: (device_id, request_id) в кэше?      да → кэшированный результат (200)
    уже в полёте?                               да → 409 duplicate
 7. Аудит: INSERT commands(status=sent)         конфликт → 409 duplicate
 8. session.Send(device.command{request_id, command, payload})
 9. Ожидание device.command_result | таймаут | ctx
      ├─ result ok    → UPDATE commands ok   → 200 {request_id,status,result}
      ├─ result error → UPDATE commands error→ 200 {status:"error",error,code}
      ├─ таймаут      → UPDATE timeout       → 504 command_timeout
      └─ разрыв       → FailPending          → 409 device_offline
10. Events: command.sent → command.completed|command.failed
```

Таймаут: `command.default_timeout_sec` (10с), переопределяется query-параметром
`timeout_sec` (1..120).

## Идемпотентность

- Ключ: `(device_id, request_id)`.
- Результаты успешных доставок кэшируются в LRU (16384 записей; вытеснение
  FIFO). Повтор запроса возвращает сохранённый ответ БЕЗ доставки устройству.
- Пограничный случай: если первый вызов завершился таймаутом/разрывом,
  результат не кэшируется — повторный вызов доставит команду заново
  (at-least-once; устройство должно быть готово к дубликату по одному
  request_id после сбоя).
- Аудит в БД гарантирует единственность (device_id, request_id) через UNIQUE.

## Capability-проверка

Соответствие «команда → capability» известно серверу только для эталонных
команд (PROTOCOL.md §4). Отсутствие ключа в capabilities устройства НЕ
блокирует маршрутизацию (forward-совместимость); явный `false` — блокирует.

## Ограничения

- Одновременные разные команды на устройство: не ограничены (каждая ждёт
  своего результата); порядок доставки = порядок записи в сессию.
- Приоритезация/очереди с приоритетом — вне v1.
