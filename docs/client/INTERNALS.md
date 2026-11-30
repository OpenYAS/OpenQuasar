# Client Internals — внутренности quasar_client (оригинал)

Исследуемый бинарник: побайтная копия основного ELF (`b920dc8e…`) [EV-0002].
Углублённый разбор SDK: `docs/original-quasar/03_NATIVE_CLIENT_AND_SDK.md`.

## Выбор режима [EV-0003]

`quasar_client` выбирается по **basename** исполняемого файла (не по
аргументу): main `0x677c34` → диспетчер `0x12a99ea` → callback raw-message
клиента `0x12a8340`. `maind --cli` — ДРУГОЙ интерфейс (аргументный диспетчер
`0x795f1c` → SDK/keyboard клиент `0x8febfc`).

## Raw-message клиент (`0x12a8340`)

- Читает ввод; base64 payload валидируется protobuf-парсером QuasarMessage
  ДО отправки (подтверждено кодом проверки).
- Подключение к внутреннему endpoint по конфигурации; фрейминг ASIO [EV-0005].
- Полный envelope (routing, handshake) — UNKNOWN (OQ-001).

## SDK/keyboard клиент (`maind --cli`) [EV-0009]

Цепочка: `0x79654e` → фабрика `0x7974e8` → run `0x8febfc` → SDK `0x900f6c`
→ Keyboard `0xa49f58` → цикл `0xa49f78`.

- **stdin подтверждён**: `0x71a304 → 0x71a408 → 0x71a534`, объект `0x1505bd4`.
  Чтение начинается после создания SDK — отсутствие немедленной реакции при
  старте не означает отсутствия чтения.
- Клавиши: s/t/c (голос: start/toggle/cancel), p/l/n/o (playback),
  q (текст со следующей строки), m, x (выход).
- Интерактивной оболочки с таблицей команд нет — однобуквенный диспетчер.
- Аудио-reader в исследованном варианте отсутствует: `m` ничего не отправляет.

## RPC через клавиатуру [EV-0010]

- Playback: Remoting поле **210**, object id `PlaybackControlCapability`,
  method поле **13**, enum 1/2/6/7 (play/pause/prev/next).
- Голос s/t: вложенный `VoiceInput`.
- Текст q: legacy `VinsRequest`.
- Отправка реализована независимо (Rust-клиент предыдущей итерации,
  `CLIENT/rust/` вне репозитория); выполнение backend не подтверждалось.

## Что не восстановлено (OQ-005)

Полный SDK lifecycle: инициализационные RPC, подписки (subscriptions),
маршрутизация входящих state events, завершение голосовых сессий.
Требуется трассировка виртуальных вызовов SDK по смещениям vtable.
