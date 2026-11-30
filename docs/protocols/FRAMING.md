# Framing — транспортный фрейминг ASIO IPC

**Статус: CONFIRMED** по машинному коду токенизатора `0xa99dee` [EV-0005].
Единственный полностью восстановленный протокольный уровень оригинального
Quasar. Реализация в репозитории: `compatibility/ipc/asio` (+ тесты на
эквивалентность поведения).

## Формат кадра

```text
+0   uint32_le  payload_length
+4   bytes      payload[payload_length]
```

## Поведение токенизатора (по инструкциям)

| Адрес | Инструкции | Поведение |
|---|---|---|
| `0xa99e18..1e` | `adds r0,r1,#4; cmp r0,r4; bhi …` | нужно ≥4 байта заголовка, иначе ждать |
| `0xa99e20` | `ldr r1,[r7]` | native little-endian чтение длины |
| `0xa99e22..26` | `cmp.w r1,#0xa00000; bhi …` | длина > 0x00A00000 (10 МиБ) → ошибка |
| `0xa99e28..2e` | `subs r2,r4,r7; adds r6,r1,#4; cmp r6,r2; bhi …` | неполный payload → сохранить до догрузки |
| `0xa99e30..3a` | `ldr r2,[r5,#8]; strd r0,r1,[sp]; blx r2` | callback(p+4, length) — view на payload |
| `0xa99e3c..40` | `adds r1,r7,r6; … bne 0xa99e18` | следующий кадр со смещения length+4 |
| `0xa99e48..52` | `sub.w r1,r7,r8 …` | обработка потреблённого префикса буфера |

## Что НЕ входит в транспортный уровень

В заголовке **нет** доказанных: magic bytes, message ID, request ID, flags,
контрольной суммы, network-byte-order длины. Любые такие поля могут быть
только ВНУТРИ payload (прикладной protobuf envelope) — OQ-001.

Нулевая длина допускается условием токенизатора, но не доказана как допустимое
прикладное сообщение.

## Пример

Payload `48 65 6c 6c 6f` ("Hello") кодируется:

```text
05 00 00 00 48 65 6c 6c 6f
└─ len LE ─┘ └── payload ──┘
```

## Воспроизведение и проверка

```go
frame, _ := asio.EncodeFrame([]byte("Hello"))   // -> 05 00 00 00 48 65 6c 6c 6f
f, _ := asio.DecodeFrame(frame)                 // f.Payload == "Hello"
```

Тесты: `compatibility/ipc/asio/asio_test.go` (round-trip, два кадра в буфере,
неполные кадры, лимит 0x00A00000, потоковая нарезка чанками по 7 байт).
