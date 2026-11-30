# Serialization — сериализация оригинального Quasar

Основной формат прикладного уровня — **Google Protocol Buffers** (сгенерированный
C++ код с vtable, парсерами и сериализаторами присутствует в ELF) [EV-0006].
`.proto`-файлов в поставке нет.

## Подтверждённые схемы (wire view)

Файлы: `research/proto/` (копии из `PROTO/` вне репозитория).

### QuasarMessage — wire view (`quasar_message.wire.partial.proto`)

| Поле | Wire-тип | Подтверждённый nested-тип (внешние схемы) |
|---|---|---|
| 1 | length-delimited | request_id (имя LIKELY из внешних схем) |
| 182 | length-delimited | quasar.proto.GlagolClusterSign |
| 184 | length-delimited | LogMessage (ответ diag-запроса) |
| 185 | length-delimited | debug_connections запрос (diag) |
| 236 | length-delimited | quasar.proto.ConfigCapabilityEvents |
| 237 | length-delimited | quasar.proto.ConfigCapabilitySubscriptions |
| 252 | length-delimited | UNKNOWN |
| 253 | varint (enum) | UNKNOWN; допустимый набор значений неизвестен |

Связка кода: vtable `0x014382a4`; GetTypeName; парсер `0x9b804e`;
сериализатор `0x9b81de`. Диагностический цикл: `0x798354` (запрос, поле 185,
presence `0x10`, вложенный объект `+0x40`) → `0x798150/0x79819c` (ответ,
поле 184 через `0x9b0346`, LogMessage constructor `0x9b5804`, literal
`TYPE_LOG_MESSAGE`).

### GlagoldState.Connection (`glagold_connection.partial.proto`)

vtable `0x0142ae48`; парсер `0x00937e44`; сериализатор `0x0092429c`.
Подтверждено: field 1 (length-delimited), enum 0..3 (varint), presence.
Это НЕ схема состояния всей колонки.

### AliceCapabilityMethod (`alice_capability_method.wire.partial.proto`)

Remoting-вызовы capabilities: object id строки, method поле 13 и др. —
см. `docs/client/COMMAND_HANDLERS.md`, EV-0010.

## Метод восстановления

1. По RTTI/литералам находится класс protobuf-сообщения (GetTypeName).
2. По vtable связываются конструктор/парсер/сериализатор.
3. Дизассемблирование парсера даёт wire-теги (field number + wire type).
4. Имена полей берутся ТОЛЬКО из внешних схем с совпадающими типами;
   иначе `unknown_field_N`.

Воспроизведение: `python research/scripts/recover_proto_evidence.py`
(работает по сохранённым листингам; зависимости в TOOLS/deps вне репозитория).

## Ограничения

- Полная схема QuasarMessage неизвестна (OQ-002): большинство из ~250+
  полей не исследовано.
- Внутренние схемы GlagolClusterSign/ConfigCapabilityEvents/Subscriptions
  не сверены локальным кодом (OQ-006).
- Ничто из этого не даёт права объявлять совместимость со штатной прошивкой.

## OpenQuasar

Наш протокол использует JSON (wire v1) — см. `protocol/specification/PROTOCOL.md`.
Выбор JSON: читаемость, независимые реализации без protobuf-тулчейна,
достаточность для управления состоянием/командами. Protobuf остаётся
вариантом v2 при требованиях бинарной компактности.
