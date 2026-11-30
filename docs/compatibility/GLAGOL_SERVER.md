# Glagol Server — открытая реализация локального API Яндекса

## Назначение

Модуль `compatibility/glagol/server.go` реализует серверную сторону оригинального
локального протокола **Yandex Glagol WebSocket API** (порт 1961).

Совместимость с локальными клиентами **PARTIALLY VERIFIED**. Границы проверок конкретных команд, приложений и прошивок указаны в [матрице](CURRENT_STATUS.md).

## Сетевые характеристики

| Параметр | Значение |
|---|---|
| Порт по умолчанию | `1961` (соответствует `glagold.externalPort` из `quasar.cfg`) |
| Транспорт | WebSocket поверх TLS (WSS) или обычный WS |
| Заголовок ответа HTTP 101 | `Server: WebSocket++/0.8.2` (сигнатура оригинального Quasar) |
| Сертификат TLS | Автоматически генерируемый в памяти RSA-2048 с `C=RU, CN=localhost, O=Yandex` (совпадает с оригиналом) |
| Режим авторизации | В обычном режиме действуют разрешённые локальные токены или настроенный verifier. Permissive допускается только на явном loopback с непустым токеном. |

## Формат протокола

### 1. Входящее сообщение от клиента (JSON)

```json
{
  "conversationToken": "example-non-empty-token",
  "id": "req-123456",
  "sentTime": 1793086700000,
  "payload": {
    "command": "setVolume",
    "volume": 0.65
  }
}
```

### 2. Поддерживаемые команды

| Команда | Параметры payload | Действие |
|---|---|---|
| `softwareVersion` | `{}` | Возвращает текущее состояние в реализованном ответе |
| `ping` | `{}` | Проверка живости, возвращает текущее состояние |
| `setVolume` | `{"volume": 0.0 .. 1.0}` | Передаёт громкость 0–100% в адаптер клиентского режима |
| `play` | `{}` | Запуск воспроизведения |
| `pause` | `{}` | Пауза воспроизведения |
| `stop` | `{}` | Остановка воспроизведения |
| `next` | `{}` | Следующий трек |
| `prev` | `{}` | Предыдущий трек |
| `sendText` | `{"text": "..."}` | Текстовая команда Алисе |

### 3. Ответ сервера клиенту (JSON)

```json
{
  "requestId": "req-123456",
  "status": "SUCCESS",
  "state": {
    "volume": 0.65,
    "playerState": {
      "playing": true
    }
  }
}
```

### 4. Широковещательное обновление состояния (Broadcast)

Glagol Server передаёт состояние подписанным клиентам при вызове BroadcastState:

```json
{
  "state": {
    "volume": 0.65,
    "playerState": {
      "playing": true
    }
  }
}
```

## Двусторонняя интеграция в OpenQuasar Client

`client/pkg/glagolbridge/bridge.go` обеспечивает двусторонний мост:
1. **Команда через Glagol (например Home Assistant):**
   Glagol WSS (1961) → `Bridge.SetVolume(0.65)` → ALSA `set_volume.sh 65` / `amixer` → аппаратный звук меняется → `link.SendState` → **OpenQuasar Server** получает обновлённое состояние в реальном времени!
2. **Команда через OpenQuasar Server / REST API:**
   OpenQuasar Server (8080) → `session.dispatch` → `glagolBroadcastingHandler` → ALSA звук меняется → `glagolSrv.BroadcastState()` → все клиенты Glagol (Home Assistant / приложение) получают обновлённое состояние!
