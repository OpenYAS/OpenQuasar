# CLI — интерфейсы командной строки

## 1. Оригинальный Quasar

### Клавиатурный CLI maind --cli [EV-0009]

Однобуквенный диспетчер (stdin; чтение после создания SDK):

| Клавиша | Действие | RPC |
|---|---|---|
| s | начать разговор | VoiceInput (Remoting) |
| t | переключить разговор | VoiceInput |
| c | отменить разговор | VoiceInput |
| p | playback play | поле 210, enum 1 |
| l | playback pause(?) | поле 210, enum 2 |
| n | next | поле 210, enum 7 |
| o | prev | поле 210, enum 6 |
| q | текстовый запрос (ввод со следующей строки) | legacy VinsRequest |
| m | (audio reader отсутствует — нет отправки) | — |
| x | выход | — |

Таблицы CLI-команд с синтаксисом всех 13 общих инструментальных ключей
dispatcher `0x795f1c` (включая `--gst-launch` из media-tools): `CLI_COMMANDS.md`
в материалах исследования (вне репозитория); сводка — `docs/original-quasar/03`.

### Диагностический режим `--glagol-connections` [EV-0006]

Сериализует запрос в поле 185 QuasarMessage → соединение glagold → ответ
поле 184 LogMessage → JSON выводится с табуляцией.

## 2. OpenQuasar CLI (наши инструменты)

### 2.1 Клиентский CLI: openquasar-client cli

Клиент предоставляет встроенный консольный интерфейс для прямого управления
колонкой (через ADB или локально), как в режиме одиночных команд, так и в
интерактивном режиме с клавиатурными шорткатами:

```bash
# Одиночные команды:
openquasar-client cli volume 15          # установить громкость ALSA
openquasar-client cli volume             # показать текущую громкость
openquasar-client cli play               # запустить воспроизведение
openquasar-client cli pause              # пауза
openquasar-client cli stop               # остановка
openquasar-client cli next               # следующий трек
openquasar-client cli prev               # предыдущий трек
openquasar-client cli state              # вывести текущее состояние JSON
openquasar-client cli info               # параметры устройства и quasar.cfg
openquasar-client cli glagol             # проверить доступность локального Glagol API :1961
openquasar-client cli glagol setVolume 0.5 # отправить команду в Glagol API

# Интерактивная консоль (или openquasar-client --cli):
openquasar-client cli
```

#### Однобуквенные клавиатурные шорткаты (интерактивный режим)

Сохраняют преемственность с оригинальным `maind --cli`:

| Клавиша | Действие |
|---|---|
| `p` | Переключить Play / Pause |
| `+` | Увеличить громкость (+5%) |
| `-` | Уменьшить громкость (-5%) |
| `o` | Пауза (Pause) |
| `n` | Следующий трек (Next) |
| `l` | Предыдущий трек (Prev) |
| `s` | Показать состояние (State JSON) |
| `i` | Показать параметры устройства и quasar.cfg (Info) |
| `g` | Опрос локального Glagol WebSocket API на порту 1961 |
| `x` / `q` | Выход из консоли |

### 2.2 Демон клиента: openquasar-client

```
openquasar-client [-config cfg.yaml] [-quasar-cfg /path/to/quasar.cfg]
                  [-server ws://…] [-id ID] [-token T]
                  [-mode mock|native|quasar] [-glagol :1961] [-cli]
```

- `-quasar-cfg` — парсинг оригинального `quasar.cfg` Яндекса.
- `-mode quasar` — аппаратный профиль YASS. Параметры запуска приведены в [развёртывании](../DEPLOYMENT.md).
- `-glagol :1961` — запуск локального Glagol WSS сервера.
- `-cli` — запуск интерактивной консоли управления в foreground одновременно с сессией демона.

### 2.3 openquasar-cli (администратор сервера)

```
openquasar-cli [-url http://127.0.0.1:8080] [-key KEY] <команда>
  version | devices | device <id> | state <id> | caps <id>
  events [since] [limit] | history <id> [limit]
  send <id> <command> [json]      # напр.: send d1 volume.set {"volume":50}
```

Ключ берётся из `-key` или `OPENQUASAR_ADMIN_KEY`.
