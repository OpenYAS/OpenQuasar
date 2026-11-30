# Текущая архитектура OpenQuasar

Статусы отдельных сценариев приведены в [матрице совместимости](../compatibility/CURRENT_STATUS.md).

| Слой | Ответственность |
|---|---|
| [Wire v1](../../pkg/wire/) | Типы сообщений, валидация и коды ошибок для собственной WebSocket-сессии. |
| [Сервер](../../server/internal/) | REST, WS устройства и наблюдателя, аутентификация, реестр, маршрутизация команд, SQLite и события. |
| [Клиент](../../client/internal/app/) | Сборка runtime, обработка команд, медиаплеер, голосовой координатор, плагинный runtime. Сессия в [client/pkg/session](../../client/pkg/session/) обслуживает heartbeat и переподключение. |
| [Адаптеры к YASS](../../client/hardware/) | `yass.Instance`, HAL и общий input Hub. Драйверы evdev, ALSA, LED и модели определяет YASS. |
| [Совместимость](../../compatibility/) | Отдельные реализации Glagol, ASIO, UniProxy, оригинальной конфигурации и IPC. |
| [SDK](../sdk/README.md) | Внутрипроцессные Go-плагины и опциональный клиентский HTTP/SSE-шлюз. |

## Запуск клиента

`mock` открывает mock HAL. `native` и `quasar` используют аппаратный профиль YASS, выбираемый автоматически или через `-station`. Голос, ASR, TTS, музыкальный провайдер и умный дом настраиваются в [clientconf.Config](../../client/pkg/clientconf/config.go). При отсутствующем или пустом `server_url` клиент запускается автономно. Явный флаг `-server=` отключает Wire для текущего запуска. [Два режима клиента](STANDALONE_CLIENT.md)

Клиентский Wire v1 идёт на `GET /api/v1/ws`. Команды идут через `POST /api/v1/devices/{id}/commands`, затем по сессии устройства. Для локального SDK `-sdk-gateway 127.0.0.1:9850` поднимает отдельный шлюз. Его маршруты перечислены в [справочнике](../sdk/API_REFERENCE.md).

## Данные с устройства

`/dev/input/event0` → YASS evdev → `touchInput` → общий `input.Hub` → `ButtonController` → `Coordinator` и `Spotter` → LED. На Lite 1 значение KEY_MUTE представляет защёлкнутое состояние. Подробности и ограничения приведены в [паспорте Lite](../hardware/STATION_LITE_1.md).

Spotter передаёт голосовому тракту общий монофонический PCM. Если Spotter выключен, голосовой координатор открывает захват по нажатию кнопки. Жизненный цикл захвата, управления проигрыванием и подавления споттера описан в [голосовом тракте](../voice/CURRENT_VOICE_PIPELINE.md).
