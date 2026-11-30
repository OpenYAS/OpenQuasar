# Device-Facing HTTP API Specification

Данный документ описывает протокол взаимодействия прошивки Yandex Quasar (Яндекс Станция Лайт / Micro / Mini) с облачными бэкендами, снятый и верифицированный в испытательном стенде StationEmu.

Пакет реализации: `openquasar/compatibility/cloud` (`OriginalYandex`, `Client`, `Proxy`).

---

## 1. Обзор архитектуры взаимодействия

```
  [Прошивка Quasar / StationEmu]
         │
         │  HTTP/1.1 (GET / POST)
         ▼
  [OpenQuasar Server Compat Facade (порт 8081)]
         │
         ├──► Режим "upstream" ──► Внешнее облако Яндекса (quasar.yandex.net / clck / scbh)
         ├──► Режим "local"    ──► Локальные эталонные фикстуры (автономный режим)
         └──► Режим "hybrid"   ──► Реальное облако с автоматическим fallback на фикстуры
```

---

## 2. Эндпоинты

### 2.1. `GET /generate_204` (Проверка связности и времени)
- **Целевой хост оригинала**: `http://scbh.yandex.net` (параметр `common.timeOverHttpUrl` в `quasar.cfg`).
- **Назначение**: Проверка доступа в интернет, детектирование Captive Portal и синхронизация монотонного времени устройства.
- **Evidence**: EV-0021 (Observed на живом стенде).
- **Заголовки ответа**:
  - `Connection: Close`
  - `Content-Length: 0`
  - `X-Start-Time: <unix_microseconds>`
- **Код ответа**: `204 No Content`.
- **Тело ответа**: пустое.

---

### 2.2. `GET /ping` (Доступность бэкенда)
- **Целевой хост оригинала**: `https://quasar.yandex.net` (параметр `common.backendUrl`).
- **Назначение**: Быстрая проверка живости бэкенда и балансировки нагрузки.
- **Evidence**: EV-0022 (Observed на живом стенде).
- **Заголовки ответа**:
  - `Connection: Close`
  - `RS-Weight: 1`
  - `Content-Length: 11`
- **Код ответа**: `200 OK`.
- **Тело ответа**:
  ```text
  rs_weight=1
  ```

---

### 2.3. `GET /check_updates` (Проверка OTA-обновлений)
- **Целевой хост оригинала**: `https://quasar.yandex.net` (`updatesd`).
- **Evidence**: EV-0023 (Observed на живом стенде и в логах `updatesd.log`).
- **Query-параметры**:
  - `device_id`: идентификатор устройства.
  - `platform`: платформа устройства (`yandexmicro`).
  - `version`: текущая версия прошивки (например, `0.369.1.24.4711827654.20260928.297`).
  - `revision`: ревизия платы (например, `default`).
  - `locale`: язык интерфейса (`ru_RU`).
  - `wifi_model`: модель адаптера беспроводной сети (`wlan0`).
  - `force_auto_update`: `true` / `false`.
  - `redirects`: `true` / `false`.
- **Заголовки запроса**:
  - `X-YaQuasarClientFeature-SpeakerDriver: true`
- **Код ответа**: `200 OK`.
- **Тело ответа (нет обновлений)**:
  ```json
  {
    "hasUpdate": false
  }
  ```
- **Тело ответа (есть обновление, Observed EV-0023)**:
  ```json
  {
    "hasUpdate": true,
    "version": "0.369.1.50.4794655315.20261021.297",
    "downloadUrl": "https://quasar.s3.yandex.net/yandexmicro/ota/user/.../....zip",
    "critical": 1
  }
  ```

---

### 2.4. `POST /quasar_metrics/write/batch` (Сбор телеметрии)
- **Целевой хост оригинала**: `https://clck.yandex.net` (параметр `clickdaemon` в `quasar.cfg`).
- **Назначение**: Сброс накопленных батчей метрик от демонов `clickdaemon` и `fluent-bitd`.
- **Evidence**: EV-0024 (Observed на живом стенде).
- **Заголовки запроса**:
  - `Content-Type: application/json`
- **Тело запроса**: JSON-массив событий телеметрии.
- **Код ответа**: `200 OK`.
- **Заголовки ответа**:
  - `Access-Control-Allow-Origin: *`
  - `Content-Length: 4`
- **Тело ответа**:
  ```text
  
  OK
  ```

---

### 2.5. `GET /get_sync_info` (Синхронизация конфигурации)
- **Целевой хост оригинала**: `https://quasar.yandex.net` (`sync_endpoint.cpp`).
- **Evidence**: EV-0025 (Observed параметры запроса, Inferred схема ответа из бинарника).
- **Query-параметры**:
  - `device_id`, `platform`, `revision`, `version`, `locale`, `wifi_model`, `uuid`, `fetch_next=true`.
- **Заголовки запроса**:
  - `Authorization: OAuth <token>`
  - `X-Antirobot-Jws-Info: <jwt>`
  - `X-YaMegamindCookie: <cookie>`
  - `X-Quasar-Alice-App-Id: aliced`
  - `X-YaQuasarClientFeature-SpeakerDriver: true`
- **Код ответа**: `200 OK` (при отсутствии антиробот-токена облако возвращает `429`).
- **Тело ответа (схема)**:
  ```json
  {
    "status": "ok",
    "config": {
      "system_config": {
        "adbd": { "forceDisable": false, "remoteActivation": false }
      },
      "glagol": { "enabled": true }
    },
    "group": {},
    "prefetched_configs": {},
    "subscription": {}
  }
  ```

---

## 3. Режимы работы OpenQuasar Server (`--mode=compat` / `--mode=both`)

1. **`upstream`**:
   Запросы прошивки прозрачно проксируются в реальное облако Яндекса с логированием (маскируя персональные токены и идентификаторы).
2. **`local`**:
   Сервер формирует ответ из фикстур `protocol/fixtures/compat/http/`.
3. **`hybrid` (по умолчанию)**:
   Сервер сначала запрашивает облачный ответ. При сбое или таймауте использует локальную фикстуру, если она есть.
