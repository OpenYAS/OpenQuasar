# Матрица фактической совместимости OpenQuasar с сервисами Яндекса

> Исторический срез. Результаты и команды относятся к описанному окружению. [Актуальные сведения](CURRENT_STATUS.md).

Таблицы описывают результаты проверок отдельных сервисов и протоколов. Доступность облачной Алисы, Яндекс Музыки, Glagol и SpeechKit зависит от настроек провайдера и условий конкретной проверки.

## 2. Уровни достоверности и классификация протоколов

- **OFFICIAL API** — публичный документированный API Yandex Cloud (SpeechKit REST v1, OAuth 2.0). Не зависит от реверс-инжиниринга прошивок.
- **IMPLEMENTED & VERIFIED** — закрытый протокол Яндекс Станции, исследованный и полностью реализованный в коде OpenQuasar, функциональность подтверждена воспроизводимыми тестами.
- **EXPERIMENTAL** — протокол реализован в кодовой базе, но имеет архитектурные ограничения или зависит от внешних условий окружения (прокси, нестандартная сеть).
- **UNCONFIRMED / BLOCKED** — интерфейсы, требующие недоступных закрытых ключей прошивки или заблокированные на стороне облачной инфраструктуры.

---

## 3. Сводная матрица совместимости

| Сервис / Протокол | Назначение | Тип интерфейса | Способ авторизации | Статус в OpenQuasar | Поведение при недоступности (Fallback) |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **Yandex Cloud SpeechKit** | Официальный синтез речи (TTS) | **OFFICIAL API** (HTTPS REST) | `Api-Key` или `IAM-Token` | **IMPLEMENTED (MOCK TESTED)** | Локальные звуковые сигналы YASS Chimes |
| **Yandex UniProxy (aliced)** | Голосовой ассистент Алиса, Megamind, ASR | Проприетарный WebSocket (JSON + Protobuf AAPI) | `OAuth <token>`, `DeviceID`, `UUID` | **IMPLEMENTED (MOCK TESTED)** | Локальный ассистент OpenQuasar (быстрые команды, время, плеер, таймеры) |
| **Yandex Music API** | Каталог, плейлисты, «Моя волна», стриминг MP3 | Клиентский HTTPS REST + MDS MD5-подпись | `OAuth <token>` (или анонимно для превью) | **IMPLEMENTED (MOCK TESTED)** | Spotify Soloist Connect или локальный плеер |
| **Glagol Local Protocol** | Локальное управление из приложения «Дом с Алисой» и Home Assistant | Локальный WSS (`:1961`) + mDNS (`_yandexio._tcp`) | `conversationToken` (Cloud verifier или pre-shared allowed_tokens) | **IMPLEMENTED (MOCK TESTED)** | Локальное управление громкостью и плеером без интернета |
| **Quasar Backend Cloud** | Синхронизация профиля (`get_sync_info`), ping/204 | Проприетарный HTTPS REST | `OAuth <token>`, `X-Quasar-Alice-App-Id` | **IMPLEMENTED (MOCK TESTED)** | Кэшированный `user_config.dat` или локальный мок |
| **Yandex Smart Home (IoT)** | Управление сценариями умного дома через облако | Проприетарный HTTPS / Push | `OAuth <token>` | **EXPERIMENTAL** | Локальный Glagol и OpenQuasar Server (Wire v1) |
| **Yandex Telemetry (clck)** | Отправка диагностических метрик станции | Проприетарный HTTPS POST | Анонимно / DeviceID | **IMPLEMENTED (MOCK TESTED)** | Отключается пользователем (`cloud.enabled: false`) |
| **Quasar OTA Updates** | Проверка и установка стоковых обновлений | Проприетарный HTTPS REST | DeviceID, Platform, Version | **ISOLATED & BLOCKED** | Блокируется: автообновление выключено, стоковый Quasar не перезапишет OpenQuasar |

---

## 4. Детальное описание сервисов и реализаций

### 4.1. Yandex Cloud SpeechKit (Официальный TTS)
- **Пакет:** `compatibility/speechkit`
- **Протокол:** `POST https://tts.api.cloud.yandex.net/speech/v1/tts:synthesize`
- **Авторизация:** Официальный `Api-Key` сервисного аккаунта Yandex Cloud или `Bearer <iam_token>`.
- **Подтверждённые параметры:** Формат `lpcm`, частота `48000` Гц (точно соответствует аппаратному стандарту усилителя NTP8910A на Станции Лайт), голоса `shitova`, `alisa`, `filipp`, `jane`, `omazh`, `zahar`, `ermil`.
- **Преимущества:** 100% официальный API, не требует подмены заголовков станции или извлечения ключей из `/data/quasar`.

### 4.2. Yandex UniProxy (Штатная облачная Алиса)
- **Пакеты:** `compatibility/uniproxy`, `client/pkg/alice`
- **Протокол:** Двунаправленный WebSocket (`wss://uniproxy.alice.yandex.net/uni.ws`).
- **Фрейминг:**
  - Текстовые фреймы: JSON-директивы и запросы `Vins.TextInput`, `Vins.VoiceInput`, `streamcontrol`.
  - Бинарные фреймы:
    - Управляющие Protobuf-сообщения с 4-байтным префиксом `AAPI` (`TSynchronizeStateRequest`, `TTtsGenerate`).
    - Аудио-фреймы: 4-байтный Big-Endian `StreamID` + сырой PCM (16 кГц uplink от микрофона, 48 кГц downlink TTS).
- **Авторизация:** Заголовки рукопожатия `Authorization: OAuth <token>`, `X-UPRX-DEVICE-ID`, `X-UPRX-UUID`, `X-UPRX-UID`.
- **Подтверждённые возможности:** Распознавание речи (ASR), ведение контекстного диалога Vins/Megamind, синтез TTS, исполнение серверных директив (`sound_set_level`, `sound_louder`, `sound_quiter`, `sound_mute`, `music_play`, `open_uri`, `set_timer`, `alarm_add_directive`, `start_bluetooth`, `stop_bluetooth`).
- **Обработка разрыва соединения:** Автоматический reconnect с экспоненциальным backoff (1..30 с), очистка зависших запросов `pendingRequests`, индикация ошибки красным кольцом светодиодов и переключение на локальный ассистент.

### 4.3. Yandex Music
- **Пакет:** `client/pkg/yandexmusic`
- **Протокол:** HTTPS REST к `api.music.yandex.net`.
- **Авторизация:** Заголовок `Authorization: OAuth <music_token>`. Поддерживает как личный токен Яндекс Музыки, так и анонимный режим для ознакомительных превью.
- **Разрешение потока:**
  1. `GET /tracks/{id}/download-info` → получение URL XML-дескриптора MDS.
  2. `GET <downloadInfoUrl>` → извлечение параметров `host`, `path`, `ts`, `s`.
  3. Вычисление подписи `MD5(MdsSecret + path + s)` с константой секрета MDS `XGRprocessbm`.
  4. Потоковое скачивание MP3 с `https://{host}/get-mp3/{sign}/{ts}/{path}`.
- **Потоковое воспроизведение:** Декодирование чистым Go-декодером (`go-mp3`), программный ресемплинг 44.1 кГц → 48 кГц под усилитель NTP8910A, прямая передача в YASS `StreamAudioController.PlayReader` через ОС-пайп с backpressure (без буферизации целого трека в RAM).
- **Независимость:** Не зависит от Алисы и UniProxy. Управляется медиаплеером, Glagol, командами OpenQuasar Server или через консоль `openquasar-client music <id>`.

### 4.4. Локальный умный дом Glagol
- **Пакеты:** `compatibility/glagol`, `client/pkg/glagolbridge`
- **Протокол:** Локальный WebSocket поверх TLS на порту `1961` (WSS). Имитирует оригинальный сервер `Server: WebSocket++/0.8.2`.
- **Обнаружение:** Локальное сетевое mDNS-анонсирование сервиса `_yandexio._tcp` на порт 1961 с передачей TXT-записей (`deviceId`, `model`, `platform`). Станция автоматически находится приложением «Дом с Алисой» и интеграцией Home Assistant Yandex Station.
- **Сертификаты:** Использует оригинальный сертификат из `/data/quasar/devices.json` либо генерирует валидный самоподписанный сертификат RSA-2048 в памяти.
- **Авторизация:** Проверка входящего `conversationToken`:
  - Через облако `quasar.yandex.net/glagol/v2.0/check_token` с локальным кэшированием вердиктов на 5 минут.
  - В локальном режиме (loopback / `glagol_permissive`) — валидация токена без обращения к интернету.
- **Автономность:** Команды изменения громкости, паузы, воспроизведения и переключения треков исполняются напрямую через аппаратный HAL локально, даже если интернет отключен.

### 4.5. Облачная синхронизация Quasar Backend и Телеметрия
- **Пакеты:** `compatibility/cloud`, `client/pkg/cloudsync`
- **Протокол:** HTTPS REST к `quasar.yandex.net`.
- **Функции:** Проверка сетевой связности (`/ping`, `/generate_204`), получение настроек устройства (`/get_sync_info`).
- **Управление пользователем:**
  - `cloud.enabled: false` полностью останавливает фоновые горутины синхронизации и сетевые опросы.
  - `cloud.mode: "local"` переключает сервис на встроенную локальную заглушку `localCloud`, возвращающую статические структуры без открытия сетевых соединений.
  - Телеметрия (`clck.yandex.net`) отключается вместе с облачной синхронизацией.

### 4.6. Разделение механизмов обновления и границы OTA

Необходимо строго разграничивать уровни системы, отвечающие за обновление:

1. **OTA OpenQuasar (уровень приложения):**
   - Параметр `cloud.auto_update` в `clientconf.Config` по умолчанию отключен (`false`).
   - Метод `CheckOTA` не содержит встроенных прошивальщиков разделов. Автоматическая установка обновлений возможна исключительно при явном указании абсолютного пути к доверенному скрипту `cloud.ota_script_path`.
2. **Клиентская проверка обновлений Яндекса (`compatibility/cloud`):**
   - Вызовы `CheckUpdates`, `AllowUpdate`, `ConfirmUpdate` к `quasar.yandex.net` носят исключительно информационный характер (запрос доступности новой версии по `platform` и `version`) и никогда напрямую не пишут в блочные устройства flash-памяти.
3. **Штатные демоны пользовательского пространства (userland):**
   - Запуск OpenQuasar заменяет оригинальный супервизор `maind` (который в стоковой прошивке запускал `updatesd`, `telemetry` и др.). Локальный эмулятор IPC `asiod` на запросы статуса `updatesd` всегда возвращает `has_update = false` (код 0).
4. **Низкоуровневый загрузчик (U-Boot) и Recovery:**
   - Системные разделы ядра (`boot_a`/`boot_b`), recovery и таблицы разделов eMMC/NAND управляются загрузчиком SoC Amlogic AXG.
   - OpenQuasar намеренно **не модифицирует** загрузочные разделы, U-Boot environment и recovery-образ устройства в целях аппаратной безопасности и предотвращения «окирпичивания» (brick).

---

## 5. Границы безопасности и управление учетными данными

1. **Раздельное хранение секретов:**
   Вместо единого общего токена в `Config` выделены независимые учетные записи:
   - `voice.token`: OAuth-токен Алисы (UniProxy).
   - `media.yandex_music_token`: токен для каталога и стримов Яндекс Музыки.
   - `cloud.token`: токен синхронизации настроек с `quasar.yandex.net`.
   - `speechkit.api_key`: API-ключ официального сервиса Yandex Cloud SpeechKit.
2. **Работа на «чистых» устройствах без дампа прошивки:**
   OpenQuasar не требует наличия файлов `/system/vendor/quasar/quasar.cfg` или `/data/quasar/account_storage.dat`. При их отсутствии платформа:
   - Генерирует детерминированный `DeviceID` на основе `/etc/machine-id` или MAC-адреса.
   - Считывает токены из YAML-файла конфигурации или переменных окружения:
     - `YANDEX_MUSIC_TOKEN`
     - `YANDEX_OAUTH_TOKEN` / `UNIPROXY_TOKEN`
     - `YANDEX_CLOUD_TOKEN`
     - `SPEECHKIT_API_KEY`
     - `SPEECHKIT_FOLDER_ID`
3. **Строгая проверка TLS:**
   Все исходящие HTTPS/WSS-соединения проверяют цепочку сертификатов удостоверяющего центра (системный CA bundle либо указанный в конфигурации). Запрещено использование `InsecureSkipVerify: true` в продуктовых путях кода.

---

## 6. Примеры конфигурации

### Сценарий А. Полная интеграция с оригинальной облачной Алисой и Яндекс Музыкой
```yaml
device_id: "station-lite-livingroom"
mode: "native"

voice:
  enabled: true
  provider: "alice"         # UniProxy Alice
  asr_provider: "uniproxy"
  tts_provider: "uniproxy"
  token: "y0_AgAAAA..."

media:
  default_provider: "yandex"
  yandex_music_token: "y0_AgAAAA..."

smart_home:
  provider: "glagol"
  glagol_addr: "0.0.0.0:1961"
  glagol_tls: true

cloud:
  enabled: true
  token: "y0_AgAAAA..."
```

### Сценарий Б. Независимый локальный ассистент OpenQuasar + SpeechKit TTS + Spotify
*(Без подключения к UniProxy и без передачи приватных диалогов в облако Megamind)*
```yaml
device_id: "station-lite-independent"
mode: "native"

voice:
  enabled: true
  provider: "openquasar"    # Локальный ассистент: громкость, плеер, время, таймеры
  tts_provider: "speechkit" # Синтез речи через официальный Yandex Cloud API

speechkit:
  enabled: true
  api_key: "AQVN..."
  voice: "shitova"
  speed: 1.0

media:
  default_provider: "spotify" # Музыка через Spotify Connect (Soloist)

smart_home:
  provider: "glagol"
  glagol_addr: "0.0.0.0:1961"
  glagol_tls: true
  glagol_permissive: false  # Безопасный LAN-режим: permissive на 0.0.0.0 запрещён, требуется проверка токенов

cloud:
  enabled: false            # Телеметрия и облачные опросы Яндекса полностью отключены
```

### Сценарий В. Автономный режим без интернета (Air-gapped)
```yaml
device_id: "station-offline"
mode: "native"

voice:
  enabled: false
  provider: "none"

spotter:
  enabled: true             # Встроенный чисто-Go акустический споттер активации

wakeword:
  enabled: true             # Локальное обучение и детекция DTW-слов активации (:8780)
  ui_addr: "127.0.0.1:8780"

smart_home:
  provider: "glagol"
  glagol_addr: "127.0.0.1:1961"
  glagol_permissive: true

cloud:
  enabled: false
```
