# Client IPC Connections — подключения клиентов

## 1. Оригинальный quasar_client / maind --cli

### Установленные соединения

| Соединение | Транспорт | Доказательство | Статус |
|---|---|---|---|
| Внутренний capability IPC | ASIO; TCP и/или Unix (MixedConnector: ILocalServer + сетевая ветвь) | EV-0005, EV-0013 | CONFIRMED (механизм); выбор endpoint'а на устройстве не наблюдён |
| iohub_clients (порт 9910) | ссылка из SDK `0x8ff05e` | quasar.cfg + xref | CONFIRMED (как конфигурация + ссылка) |
| glagold (9899) | диагностический режим --glagol-connections | EV-0006 | CONFIRMED (диагностический путь) |
| Облако | TLS, форматы UNKNOWN | строки/символы | UNKNOWN |

AsioConnector: `0xa9d754` берёт порт через `0xa7e818` (JSON-параметр сервиса),
`0xa9d794` принимает порт аргументом; обе вызывают vtable slot `+0x34`
(host, port). Default host — localhost; это не означает, что ВСЕ соединения
всегда loopback.

### Handshake

НЕ восстановлен: первый прикладного сообщение envelope неизвестен (OQ-001).
Корреляция ответов — request_id presence + таблица callback'ов `0xa9e4ec`.

## 2. OpenQuasar Client

Одно WebSocket-соединение к `server_url` (`/api/v1/ws`, подпротокол
`openquasar.v1`). Порядок:

```
connect → device.hello → server.welcome → state.request → device.state(full)
        → [read-loop] device.command / server.error
        → heartbeat каждые interval
        → обрыв → backoff → повтор
```

Писатели: read-loop (результаты команд, state), heartbeat-горутина,
Link.SendEvent/SendState из устройства — сериализуются мьютексом `wmu`;
deadline записи 10 с. При отмене контекста нижележащий TCP закрывается
принудительно (read-loop не виснет до серверного таймаута).
