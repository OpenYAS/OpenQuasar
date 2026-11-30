# Errors — коды ошибок

## 1. OpenQuasar Wire Protocol v1 (`server.error.code`, `error_code`)

| Код | HTTP-аналог | Значение |
|---|---|---|
| unauthorized | 401 | неверный токен устройства / admin-ключ |
| forbidden | 403 | доступ запрещён политикой |
| protocol_unsupported | 400 | версия протокола не поддерживается (fatal для реконнекта) |
| invalid_message | 400 | malformed JSON, отсутствие обязательных полей, бинарные кадры |
| unknown_device | 404 | устройство не найдено в реестре |
| command_unsupported | 422 | устройство объявило capability=false для команды |
| invalid_payload | 422 | параметры команды не прошли валидацию (например volume вне 0..100) |
| device_offline | 409 | устройство не подключено или сессия разорвалась |
| command_timeout | 504 | устройство не ответило за command.default_timeout_sec |
| server_closing | 503 | сервер завершает работу / лимит сессий |
| internal | 500 | внутренняя ошибка сервера |
| duplicate | 409 | request_id уже в полёте (идемпотентность) |
| client_closed | 499 | REST-клиент закрыл запрос |
| replaced | — | сессия замещена новым подключением устройства (close 4010) |

WS close-коды приложения: 4001 unauthorized, 4003 protocol_unsupported,
4008 too many invalid messages, 4010 replaced, 1013 observer resync.

Семантика: `status:"error"` в device.command_result — команда ДОСТАВЛЕНА и
исполнена с ошибкой устройства (HTTP 200 для REST-вызова); коды 5xx/409 —
ошибка доставки/ожидания.

## 2. Оригинальный Quasar

Подтверждённые элементы обработки ошибок:

| Где | Что подтверждено | Доказательство |
|---|---|---|
| Glagol onMessage/processToken | close 4000 при невалидном conversationToken; ветви пустого/кэшированного/нового токена | EV-0007 |
| ASIO tokenizer | длина > 0x00A00000 → ошибка канала | EV-0005 |
| quasar_client raw-mode | protobuf parser отклоняет некорректный base64 payload до отправки | отчёт 2026-10-22 |

Полные таблицы кодов ошибок оригинала — UNKNOWN (требует разрешения
прикладного envelope, OQ-001).
