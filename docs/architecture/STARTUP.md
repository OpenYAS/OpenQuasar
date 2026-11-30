# Startup — алгоритмы запуска

## 1. Оригинальный Quasar (восстановлено) [EV-0003, EV-0004, EV-0012]

### 1.1 Entry → main

- ELF entry `0x66f001` (бит 0 = Thumb; инструкция `0x66f000`).
- Startup-код `0x66f010..0x66f02c` вычисляет GOT (`0x014bebd0`), загружает
  из GOT+8 указатель `0x00677c35` (Thumb main) и вызывает `__libc_start_main`
  через ARM PLT `0x013ee9f0`. Следовательно **main = 0x677c34**. [EV-0004]

### 1.2 Диспетчер basename

main строит на стеке таблицу {basename → callback} (5 записей) и вызываетет
`0x12a99ea(argc, argv, aliases)`:

1. выделяет basename после последнего `/`;
2. сравнивает с таблицей;
3. при совпадении вызывает callback и завершает процесс (символ `exit` рядом);
4. при несовпадении — продолжает общую инициализацию → dispatcher `0x795f1c`.

`quasar_client` как basename запускает raw-message клиент `0x12a8340`
(отличается от `maind --cli`). [EV-0003]

### 1.3 Аргументный диспетчер

`0x795f1c` регистрирует 13 общих инструментальных ключей; daemon/media-группы
передаются отдельно (`--gst-launch` — из media-tools). Фактический запуск
платформы по `launch.json`: maind с `--platformd --mediad --updatesd
--telemetry --fluent-bitd`; скрипты `onboot.sh`/`run.sh` поднимают окружение.

### 1.4 Цепочка --cli (интерактивный SDK-клиент)

`0x79654e` → фабрика `0x7974e8` → CLI run `0x8febfc` → создание SDK `0x900f6c`
→ объект Keyboard `0xa49f58` → цикл `0xa49f78`. Привязка stdin доказана
статически: `0x71a304 → 0x71a408 → 0x71a534`, объект `0x1505bd4`. [EV-0009]

## 2. OpenQuasar Server

```
main
 ├─ config.Load(path)             YAML поверх дефолтов + валидация
 │    └─ LAN-правило: не-loopback listen ⇒ admin_key ОБЯЗАТЕЛЕН
 ├─ cfg.EnsureAdminKey()          loopback без ключа → эфемерный ключ в лог
 ├─ storage.Open(path)            SQLite, WAL, busy_timeout 5000
 ├─ metrics.New()                 + gauges devices_registered/online
 ├─ bus.New(store, history)       персистентная история событий
 ├─ registry.New(...)             загрузка devices/state из БД
 ├─ commands.New(...)             router + dedup LRU
 ├─ api.New(deps)                 REST + WS + security headers
 ├─ go ListenAndServe()           сигнальный контекст (SIGINT/SIGTERM)
 ├─ bus.Publish("server.started")
 └─ на сигнал:
      ├─ httpSrv.Shutdown(grace)  ожидающие REST завершаются
      ├─ сессии WS закрываются    (ctx отмены → close conn)
      ├─ bus.Publish("server.stopped")
      └─ store.Checkpoint()       wal_checkpoint(TRUNCATE)
```

## 3. OpenQuasar Client

```
main
 ├─ clientconf.Load(path)   YAML поверх дефолтов (без валидации)
 ├─ флаги -server/-id/-token/-mode/-chaos/-events → override()
 ├─ cfg.Validate()
 ├─ handler: mock.New(cfg) | native.New(deps)
 ├─ signal ctx
 ├─ go: по отмене — session.Goodbye() (best-effort device.goodbye)
 └─ session.Run(ctx)        цикл:
        connectOnce:
          dial WS (subprotocol openquasar.v1)
          → device.hello (protocol_version=1, capabilities, token)
          → ожидание server.welcome (hello_timeout)
          → OnLink(handler)      // mock: старт chaos/event-горутин
          → heartbeat-loop       // interval из welcome
          → read-loop            // команды, state.request, ошибки
        при разрыве:
          backoff = min×multiplier^n, джиттер ±25%, cap max
          стабильное соединение (≥ stable_after_sec) сбрасывает backoff
          → повтор connectOnce
        fatal (protocol_unsupported / unauthorized): без реконнекта
```
