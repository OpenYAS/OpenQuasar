# State Machines — конечные автоматы

## 1. OpenQuasar Client Session (реализовано в `client/pkg/session`)

```
                dial()             hello отправлен        welcome получен
 ┌──────────┐ ────────> ┌────────────┐ ─────────> ┌─────────────┐ ───────> ┌────────┐
 │disconnect│           │ connecting  │            │ hello_sent  │          │ online │
 └──────────┘ <──────── └────────────┘ <────────  └─────────────┘ <─────── └────────┘
      ^           обрыв/ошибка        ошибка/timeout        read error / goodbye
      │                                                                        │
      │                    backoff (1s→60s, ×2, джиттер ±25%)                  │
      └──────────────────────── <──────────────────────────────────────────── ┘
                                  стабильное (≥30s) → сброс backoff

 online-подсостояния (read-loop):
   device.command   → HandleCommand → command_result (+device.state)
   state.request    → device.state (full)
   server.error     → журнал (unauthorized/protocol → fatal, выход из Run)
```

Состояния: `disconnected, connecting, hello_sent, online, backoff`.
Fatal: несовпадение версии протокола; неверный токен устройства
(реконнект бессмыслен до смены конфигурации).

## 2. Серверная сессия устройства (`server/internal/session`)

```
 upgrade ──> [ожидание первого сообщения ≤ hello_timeout]
                │
     device.hello┤─ неверный тип/поля → server.error(invalid_message) + close 4008
                ├─ version≠1          → server.error(protocol_unsupported) + close 4003
                ├─ токен неверен      → server.error(unauthorized) + close 4001
                └─ ok → registry.Attach:
                        ├─ устройство новое → запись (open_registration) или отказ
                        ├─ есть старая сессия → серверное "replaced" (4010)
                        └─ server.welcome → state.request → read-loop
 read-loop:
   device.heartbeat    → Touch (сброс read-deadline)
   device.state        → registry.UpdateState → bus state.updated
   device.command_result → router.OnResult
   device.event        → bus (проход дальше)
   device.goodbye      → close 1000
   невалидное          → server.error(invalid_message); 3 шт → close 4008
 разрыв:
   registry.Detach → bus device.offline; router.FailPending(device_offline)
```

## 3. Устройство в реестре сервера

```
                hello (auth ok)                        разрыв сессии
 ┌──────────┐ ─────────────────> ┌────────┐ ─────────────────────> ┌───────────┐
 │ unknown  │                    │ online │   замещение новой       │ offline   │
 └──────────┘ <─ open_reg ────── └────────┘   сессией: online       └───────────┘
      │ не прошло аутентификацию: остаётся unknown (close 4001)      │ hello ──> online
      └─ (без open_registration неизвестное устройство не создаётся)
```

## 4. Жизненный цикл команды (server)

```
POST /commands ──> [dedup-проверка request_id]
      │                    │ hit → кэшированный результат (без доставки)
      │ miss               ▼
      │            [проверка capability: известная команда + cap=false → 422]
      ▼            [устройство offline → 409]
 audit INSERT commands(sent) ──> session.Send(device.command)
      │                                   │
      │             ┌── device.command_result ──> dedup-кэш → REST 200 {ok|error}
      │             ├── таймаут (default 10s) ──> 504 + audit timeout
      │             └── разрыв сессии ─────────> FailPending → 409
      └── duplicate in-flight (тот же request_id уже ждёт) → 409
```

## 5. Оригинальный Quasar: подтверждённые фрагменты

Полные автоматы не восстановлены. Подтверждённые элементы:

- Glagol processToken `0xff4bb8`: пустой токен → отказ; кэш → проверка
  устройства и срока → backend validator → callback/ошибка; невалидный →
  close 4000. [EV-0007]
- ConnectorChannel routing `0xa9f108`: presence request_id → поиск в таблице
  correlation `0xa9e4ec` → совпадение: удаление до вызова callback; иначе —
  общий обработчик. [EV-0013]
- GlagolWSServer serverThreadFunc `0xff3384`: цикл настроек → пересоздание
  сервера → ожидание изменений.

Диаграммы последовательности для wire-протокола OpenQuasar:
`protocol/specification/PROTOCOL.md` (разделы 2–8).
