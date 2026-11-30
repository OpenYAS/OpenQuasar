# Authentication — аутентификация и доступ

## Модель (три уровня)

| Субъект | Учетные данные | Где проверяется |
|---|---|---|
| Администратор (REST, observer) | admin_key (Bearer) | api.wrap, constant-time |
| Устройство | device token (в device.hello) | registry.Authenticate, sha256 + constant-time |
| Наблюдатель | admin_key (observe.hello или Bearer при upgrade) | api.ws |

## Правила

- **Loopback-по умолчанию.** `listen: 127.0.0.1:8080`; LAN требует явного
  изменения и тогда admin_key обязателен (конфигурация не пройдёт валидацию).
- **Эфемерный ключ** при loopback без заданного ключа: генерируется при
  старте, печатается в лог с предупреждением. Для стабильного доступа задайте
  `auth.admin_key`.
- **Токены устройств**: предвыдача в `auth.devices` (id→token) или
  `open_registration` (первый hello закрепляет токен; только для доверенных
  сетей). Хранение: sha256(token).
- **Открытые эндпоинты**: только health и version (без данных устройств).
- Никаких учётных данных в URL/логах; токен не логируется.

## Таймауты и разрывы

- Первое сообщение WS: hello_timeout (10с) → закрытие.
- Устройство: без сообщений heartbeat_timeout (3×interval, 90с) → разрыв,
  device.offline.
- Observer: переполнение буфера → 1013 resync (переподключение со snapshot).

## Оригинальный Quasar (для сравнения) [EV-0007]

Glagol: conversationToken → processToken `0xff4bb8` (пустой/кэш/новый;
проверка устройства и срока; backend validator; close 4000). Обход
авторизации не выполнялся и не выполняется; ключи/токены не извлекались.

## Чего в v1 НЕТ (ROADMAP)

- TLS на самом сервере (за reverse-proxy в deployments/).
- Ротация/отзыв токенов, срок действия.
- per-capability права администраторов.
