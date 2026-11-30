# IPC — указатель

Вся восстановленная информация о межпроцессном взаимодействии оригинального
Quasar сосредоточена в:

- `docs/protocols/IPC.md` — слои, endpoint'ы, маршрутизация ответов;
- `docs/protocols/FRAMING.md` — CONFIRMED транспортный фрейминг (EV-0005);
- `docs/protocols/SERIALIZATION.md` — protobuf, wire view;
- `docs/protocols/MESSAGE_CATALOG.md` — каталог сообщений;
- `docs/original-quasar/02_IPC_AND_PROTOBUF.md` — полный разбор.

Реализация подтверждённого фрейминга: `compatibility/ipc/asio`.
Наш протокол (не совместимый с ASIO): `protocol/specification/PROTOCOL.md`.
