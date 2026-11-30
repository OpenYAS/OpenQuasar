# Glagol Local API Specification

Данный документ описывает протокол **Yandex Glagol Local API**, используемый для локального обнаружения и управления умными колонками Яндекс Станция (Лайт / Micro / Mini) в домашней сети.

Пакет реализации: `openquasar/compatibility/glagol` (`Client`, `Server`, `Backend`).

---

## 1. Сетевые характеристики

| Параметр | Значение | Доказательство |
|---|---|---|
| Транспорт | WebSocket поверх TLS (WSS) или WS | EV-0016 |
| Порт по умолчанию | `1961` (`glagold.externalPort` в `quasar.cfg`) | EV-0007, EV-0015 |
| Сертификат TLS | Self-signed RSA-2048 с `C=RU, CN=localhost, O=Yandex` | EV-0016 |
| HTTP 101 Handshake Server | `Server: WebSocket++/0.8.2` | EV-0016 |
| Обнаружение сервиса | mDNS (DNS-SD), тип `_yandexio._tcp.local` | Inferred из `quasar.cfg` |

---

## 2. Обнаружение устройства через mDNS (`_yandexio._tcp`)

Сервер объявляет сервис `_yandexio._tcp` на порту 1961.

### TXT-записи сервиса:
- `deviceId`: уникальный идентификатор устройства (например, `LG0000000000008046060000b97330df`).
- `platform`: платформа оборудования (`yandexmicro`).
- `model`: модель устройства (`station-lite`).
- `version`: версия установленной прошивки.

---

## 3. Аутентификация и рукопожатие

Клиент устанавливает TLS WebSocket-соединение с `wss://<device_ip>:1961/`.
Каждое входящее JSON-сообщение от клиента обязано содержать поле `conversationToken`.

### Поведение валидации токена оригинала (EV-0016):
- Если токен пустой или недействительный, оригинальный сервис вызывает `processToken` (`0xff4bb8`) и закрывает WebSocket-соединение:
  - **WebSocket Close Code**: `4000`
  - **WebSocket Close Reason**: `Invalid token`
- В OpenQuasar Server поддерживается как строгий режим (проверка токена), так и режим `PermissiveAuth: true` для удобной интеграции в доверенной локальной сети (Home Assistant).

---

## 4. Формат клиентских сообщений (Request Envelope)

Каждое сообщение от клиента к колонке представляет собой JSON-документ следующей структуры:

```json
{
  "conversationToken": "<oauth_token_or_conversation_token>",
  "id": "req-12345678",
  "sentTime": 1793092954000,
  "payload": {
    "command": "<command_name>",
    "...": "..."
  }
}
```

### Поддерживаемые команды:

| Команда | Payload | Ответ сервера | Evidence |
|---|---|---|---|
| `softwareVersion` | `{}` | `{"id":"...","status":"ok","softwareVersion":"0.369..."}` | EV-0019 |
| `ping` | `{}` | `{"id":"...","status":"ok"}` | EV-0019 |
| `setVolume` | `{"volume": 0.0 .. 1.0}` | `{"id":"...","status":"ok"}` | EV-0019 |
| `play` | `{}` | `{"id":"...","status":"ok"}` | EV-0019 |
| `pause` | `{}` | `{"id":"...","status":"ok"}` | EV-0019 |
| `stop` | `{}` | `{"id":"...","status":"ok"}` | EV-0019 |
| `next` | `{}` | `{"id":"...","status":"ok"}` | EV-0019 |
| `prev` | `{}` | `{"id":"...","status":"ok"}` | EV-0019 |
| `sendText` | `{"text": "включи музыку"}` | `{"id":"...","status":"ok"}` | Inferred |

---

## 5. Рассылка состояния (State Broadcast Envelope)

При изменении состояния медиаплеера, громкости или голосового ассистента колонка рассылает всем активным WSS-клиентам следующее сообщение (EV-0019):

```json
{
  "state": {
    "aliceState": "idle",
    "volume": 0.72,
    "playing": false,
    "playerState": {
      "id": "",
      "type": "",
      "title": "",
      "subtitle": "",
      "duration": 0,
      "progress": 0,
      "player_type": "track",
      "live_stream": false,
      "has_play": false,
      "has_pause": false,
      "has_prev": false,
      "has_next": false,
      "show_pause": false,
      "entity_id": "",
      "extra": {}
    }
  }
}
```

---

## 6. Неизвестное и ограничения чистой комнаты (Clean-Room)

- **Облачная ротация токенов Glagol**: оригинальная прошивка периодически синхронизирует локальный хэш токенов с бэкендом `/glagol/token`. В OpenQuasar для автономной работы в домашней сети используется автономный генератор сессионных токенов.
- **Двусторонняя передача PCM через WebSocket**: не доказана на порту 1961 (звуковой поток передаётся через внутренний ALSA/ASIO).
