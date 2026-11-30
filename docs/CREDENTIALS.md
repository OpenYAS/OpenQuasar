# Credentials: источники, приоритеты, legacy-режим

Документ фиксирует, откуда каждый провайдер OpenQuasar Client получает
учётные данные, в каком порядке разрешаются источники и как работает
режим совместимости с конфигурациями оригинального Quasar.

---

## 1. Карта credentials

| Провайдер | Поле конфигурации | Переменная окружения | Источник в identity (артефакты стоковой прошивки) |
| :--- | :--- | :--- | :--- |
| **UniProxy / облачная Алиса** | `voice.token` | `UNIPROXY_TOKEN`, `YANDEX_OAUTH_TOKEN` | `id.Token` — **только** через legacy-режим |
| **Пользователь UID** | `voice.uid` | `YANDEX_UID` | `id.UID` (идентификатор, не авторизующий токен) |
| **Станция в UniProxy** | `voice.device_id` | — | ID станции из `identity.Resolve`, при отсутствии используется корневой `device_id` |
| **Яндекс Музыка** | `media.yandex_music_token` | `YANDEX_MUSIC_TOKEN` | `id.MusicToken` — родной токен этого провайдера |
| **Quasar Cloud Sync** | `cloud.token` | `YANDEX_CLOUD_TOKEN` | `id.Token` — **только** через legacy-режим |
| **SpeechKit (TTS)** | `speechkit.api_key` / `speechkit.iam_token` | `SPEECHKIT_API_KEY` / `SPEECHKIT_IAM_TOKEN` | **не используется** |
| **OpenQuasar Server / Wire v1** | `token` (регистрация устройства) | — | — |

Правила неизменны для всех режимов:

- `id.MusicToken` используется **только** Яндекс Музыкой и никогда не
  покидает её пространство;
- credentials SpeechKit берутся **только** из своих полей и переменных и
  никогда не передаются другим провайдерам;
- явно заданный токен (YAML или env) **никогда** не перезаписывается
  обнаруженным;
- значения токенов не попадают в логи, ошибки и диагностические ответы;
- TLS-проверка не отключается.

## 2. Порядок приоритета

Для каждого поля провайдера источники проверяются по цепочке, первый
непустой выигрывает:

```text
YAML-поле провайдера  →  переменная окружения провайдера  →  identity
```

Пример для UniProxy: `voice.token` (YAML) → `UNIPROXY_TOKEN` /
`YANDEX_OAUTH_TOKEN` (env) → `id.Token` (только в legacy-режиме).

## 3. Legacy-режим (`compatibility.legacy_credentials`)

```yaml
compatibility:
  legacy_credentials: true   # по умолчанию: false
```

- **false (по умолчанию)** — полная изоляция: `id.Token` из
  `account_storage.dat` не применяется никуда. Провайдеры работают только
  с явно настроенными credentials.
- **true** — разрешён единственный документированный fallback:
  обнаруженный device OAuth-токен (`id.Token`) заполняет `voice.token` и
  `cloud.token`, если те не заданы. Это историческое поведение
  конфигураций, унаследованных от оригинального Quasar, где
  `account_storage.dat` был единственным источником OAuth.
- Яндекс Музыка и SpeechKit в legacy-режиме **не участвуют**: у Музыки —
  собственный токен (`id.MusicToken`), у SpeechKit — собственные ключи.
- При каждом применении fallback выводится предупреждение **без значений
  токенов** с указанием поля и переменной для миграции.
- При выключенном legacy и наличии неиспользованного `id.Token` в лог
  пишется миграционная подсказка (имена `voice.token` / `cloud.token` и
  переменных окружения) — настройки не перестают работать молча.

## 4. Путь миграции

1. Узнать OAuth-токен устройства: он уже есть в `account_storage.dat`
   (`id.Token`) — либо получить его штатным способом Яндекса.
2. Прописать его в YAML явно:

   ```yaml
   voice:
     token: "y0_AgAAAA..."        # фиктивный пример
   cloud:
     token: "y0_AgAAAA..."        # фиктивный пример
   ```

   или через окружение: `YANDEX_OAUTH_TOKEN`, `YANDEX_CLOUD_TOKEN`.
3. Убрать `compatibility.legacy_credentials: true` (или не задавать).
4. Проверить запуск: при включённом legacy в логе есть предупреждение;
   после миграции предупреждений нет.

## 5. Независимые сценарии

**Только UniProxy без остального:**

```yaml
voice:
  enabled: true
  provider: alice
  token: "y0_AgAAAA..."   # фиктивный пример
# cloud, media, speechkit не настроены — соответствующие сервисы отключены
```

**Только Яндекс Музыка (без Алисы и облака):**

```yaml
media:
  yandex_music_token: "y0_AgBBBB..."   # фиктивный пример
```

**Отключить облачную синхронизацию, не теряя Алису и Музыку:**

```yaml
cloud:
  enabled: false        # синхронизация и телеметрия выключены
voice:
  enabled: true
  provider: alice
  token: "y0_AgAAAA..." # фиктивный пример — Алиса продолжает работать
media:
  yandex_music_token: "y0_AgBBBB..." # фиктивный пример — Музыка работает
```

## 7. Аппаратный mic gain (`spotter.mic_gain`) — приоритеты

`spotter.mic_gain` — `*int`: **nil** (поле отсутствует) и **явный 0** — разные
состояния.

| Ситуация | Результат |
| :--- | :--- |
| `mic_gain` отсутствует (nil), CLI-флага нет | Аппаратный gain **не меняется** при старте |
| `mic_gain: 0` (явно) | Применяется gain 0 через YASS `MicrophoneGainController` |
| `mic_gain: 1..48` | Применяется соответствующее значение |
| `mic_gain: -1 / 49` | Отклоняется валидацией конфигурации (ошибка старта) |
| CLI `--spotter-gain N` | Побеждает YAML (`fs.Visit` определяет явность флага) |
| Сохранённое состояние (`spotter.json`) | Восстанавливается **только в software-состояние** споттера; аппаратный gain меняется исключительно явной конфигурацией или ручной CLI-командой `spotter gain` |

Проверка: `client/cmd/openquasar-client/runtime_config_test.go`
(`TestSpotterGainFlag_CLI`, `TestSpotterGainFlag_PriorityOverYAML`) и
`client/internal/app/app_test.go` (`TestBuilder_MicGain_Table`).

## 8. Проверка

## 6. Проверка

Регрессионные тесты: `client/cmd/openquasar-client/runtime_config_test.go`
(table-driven, 14 сценариев изоляции/приоритета/legacy/логов) и
`client/pkg/clientconf` (парсинг и дефолт `legacy_credentials: false`).
Все тесты выполняются на фиктивных токенах без обращения к реальным
серверам.
