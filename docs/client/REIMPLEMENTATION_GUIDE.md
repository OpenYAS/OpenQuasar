# Reimplementation Guide — как написать свой Quasar Client

> Исторический срез. Результаты и команды относятся к описанному окружению. [Актуальные сведения](../architecture/CURRENT_ARCHITECTURE.md).

Цель: функциональный аналог клиента БЕЗ копирования кода оригинала
(clean-room: описания поведения, не декомпилированный код).

## 1. Против чего предназначен клиент

| Цель | Протокол | Статус |
|---|---|---|
| OpenQuasar Server | OpenQuasar Wire v1 (JSON/WS) | реализовано, тестируется |
| Штатная колонка (ASIO IPC) | protobuf envelope — не восстановлен | НЕВОЗМОЖНО корректно сейчас (OQ-001) |
| Glagol станции | JSON WS 1961 + conversationToken | EXPERIMENTAL, `compatibility/glagol` |

## 2. Минимальный клиент OpenQuasar Wire v1 (любой язык)

Обязательные шаги:

1. WebSocket-подключение к `ws://server/api/v1/ws`.
2. Отправить `device.hello`: `{type, protocol_version:1, device:{id,
   capabilities}, auth:{token}}`.
3. Дождаться `server.welcome` (иначе закрыться; 4003 — несовпадение версии:
   обновить клиент, не ретраить).
4. Ответить на `state.request` полным `device.state`.
5. Цикл чтения:
   - `device.command` → выполнить → `device.command_result` с тем же
     `request_id`; при изменении состояния следом отправить `device.state`;
   - `server.error` — журнал;
   - WS ping → pong (стандарт библиотеки).
6. Отправлять `device.heartbeat` каждые `heartbeat_interval_sec` из welcome.
7. Обрыв → экспоненциальный backoff (1с→60с, ×2, джиттер) → повторить с 1.
   Стабильное соединение ≥30с сбрасывает backoff.
8. Выход: `device.goodbye`, закрыть.

Ограничения: сообщение ≤256 КиБ; только текстовые кадры JSON; `device.id`
1..128 символов.

## 3. Опорные точки реализации в этом репозитории

- Контракт устройства: `client/pkg/device/handler.go` (Handler/Link).
- Сессия с реконнектом: `client/pkg/session/session.go`.
- Примеры устройств: `client/pkg/mock`, `client/pkg/native`.
- Спецификация: `protocol/specification/PROTOCOL.md`.
- Пример клиента-библиотеки: `examples/basic-client/`.
- E2E-сценарий (13 шагов): `tests/e2e/e2e_test.go`.

## 4. Собственные адаптеры (native)

Реализуйте интерфейсы из `client/adapters`:

```go
AudioAdapter  // SetVolume(0..100), Play/Pause/Stop/Next/Prev, Playing
LEDAdapter    // SetRGB
InputAdapter  // Events() <-chan InputEvent
DeviceInfoAdapter  // Info() map[string]string (read-only)
SystemStateAdapter // Snapshot() map[string]string (read-only)
```

Правила безопасности: адаптеры включаются явно; запись в аудио/LED-устройства
— только в реализациях, помеченных и разрешённых конфигурацией; значения по
умолчанию read-only/недоступны. Не заменяйте работающую штатную Алису
автоматически.

## 5. Чего НЕ делать

- Не выдавать wire v1 за протокол Yandex Quasar.
- Не подключаться к штатной колонке, пока ASIO envelope не восстановлен и
  безопасность работы не проверена (см. STATUS_MATRIX).
- Не подменять официальную инфраструктуру Яндекса на реальных устройствах
  без разрешённой схемы тестирования.
- Не переносить декомпилированный код в открытую реализацию.
