# Command Handlers — обработчики команд

## 1. Оригинальный Quasar (подтверждённое)

Playback через клавиатурный CLI [EV-0010]:

```
клавиша p/l/n/o
  → Remoting-вызов: QuasarMessage поле 210 (Remoting)
  → object id: "PlaybackControlCapability"
  → method: поле 13
  → enum: 1=play, 2=pause, 6=prev, 7=next
```

Диагностический `--glagol-connections` [EV-0006]: поле 185 → glagold →
поле 184 (LogMessage) → JSON.

Входящие директивы (DirectiveSequencer, media directives) — код локализован,
полный wire-формат UNKNOWN. State events — маршрутизация не восстановлена
(OQ-005).

## 2. OpenQuasar Client (реализовано)

Диспетчер в `client/pkg/session.dispatch` (read-loop), выполнение в Handler.

| Команда | Mock | Native | Результат | stateChanged |
|---|---|---|---|---|
| volume.set | volume := payload.volume (0..100, иначе invalid_payload) | AudioAdapter.SetVolume → hardwareErr при недоступности | `{"volume":N}` | да |
| playback.play | playing=true, track++ | Audio.Play | `{"playing":true}` | да |
| playback.pause | playing=false | Audio.Pause | `{"playing":false}` | да |
| playback.stop | playing=false, track=0 | Audio.Stop | `{"playing":false}` | да |
| playback.next | track++ | Audio.Next | `{"index":N}` | да |
| playback.prev | track-- (min 0) | Audio.Prev | `{"index":N}` | да |
| device.getState | полный snapshot | State() из адаптеров | полный state JSON | нет |
| ping | `{"pong":true,"mode":"mock"}` | `{"pong":true,"mode":"native","host":…}` | — | нет |
| другое | CommandError(command_unsupported) | CommandError(command_unsupported) | — | — |

После `stateChanged=true` сессия автоматически отправляет `device.state`
(full=false). Ошибки: `invalid_payload` (параметры), `command_unsupported`
(нет команды/адаптера) — коды в `docs/protocols/ERRORS.md`.
