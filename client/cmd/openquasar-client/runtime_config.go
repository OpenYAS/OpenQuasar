package main

import (
	"io"
	"log"
	"os"

	"openquasar/client/pkg/clientconf"
	"openquasar/client/pkg/identity"
	"openquasar/compatibility/glagol"
)

// applyDiscoveredCredentials заполняет credentials каждого провайдера из
// ЕГО собственного пространства: YAML → переменная окружения → артефакты
// идентичности. Кросс-сервисное переиспользование токенов по умолчанию
// отключено; единственный задокументированный fallback — device OAuth-токен
// (id.Token из account_storage.dat) в Voice.Token и Cloud.Token — включается
// явно полем compatibility.legacy_credentials (см. docs/CREDENTIALS.md).
//
// Гарантии:
//   - явно заданный токен (YAML или env) никогда не перезаписывается;
//   - id.MusicToken используется только для Яндекс Музыки;
//   - SpeechKit credentials берутся только из своих полей/переменных и
//     никогда не передаются другим провайдерам;
//   - значения токенов никогда не попадают в логи и ошибки.
func applyDiscoveredCredentials(cfg *clientconf.Config, id *identity.DeviceIdentity, lg *log.Logger) {
	if lg == nil {
		lg = log.New(io.Discard, "", 0)
	}

	// ── 1. Собственное пространство: Яндекс Музыка ─────────────────────────
	// id.MusicToken — родной токен Музыки из артефактов идентичности; он
	// принадлежит именно этому провайдеру и никогда не покидает его.
	if cfg.Media.YandexMusicToken == "" {
		if t := os.Getenv("YANDEX_MUSIC_TOKEN"); t != "" {
			cfg.Media.YandexMusicToken = t
		} else if id != nil && id.MusicToken != "" {
			cfg.Media.YandexMusicToken = id.MusicToken
		}
	}

	// ── 2. Собственное пространство: Quasar Cloud Sync ─────────────────────
	if cfg.Cloud.Token == "" {
		if t := os.Getenv("YANDEX_CLOUD_TOKEN"); t != "" {
			cfg.Cloud.Token = t
		} else if legacy := cLegacyFallback(cfg, "cloud.token", "YANDEX_CLOUD_TOKEN", id, lg); legacy != "" {
			cfg.Cloud.Token = legacy
		}
	}

	// ── 3. Собственное пространство: голосовой клиент UniProxy / Алиса ─────
	if cfg.Voice.Token == "" {
		if t := os.Getenv("UNIPROXY_TOKEN"); t != "" {
			cfg.Voice.Token = t
		} else if t := os.Getenv("YANDEX_OAUTH_TOKEN"); t != "" {
			cfg.Voice.Token = t
		} else if legacy := cLegacyFallback(cfg, "voice.token", "YANDEX_OAUTH_TOKEN / UNIPROXY_TOKEN", id, lg); legacy != "" {
			cfg.Voice.Token = legacy
		}
	}
	if cfg.Voice.DeviceID == "" && id != nil {
		cfg.Voice.DeviceID = id.DeviceID
	}
	if cfg.Voice.UID == "" {
		// UID — идентификатор пользователя, не авторизующий токен; его
		// перенос из идентичности не является кросс-сервисным переиспользованием.
		if uid := os.Getenv("YANDEX_UID"); uid != "" {
			cfg.Voice.UID = uid
		} else if id != nil {
			cfg.Voice.UID = id.UID
		}
	}

	// ── 4. Собственное пространство: Yandex Cloud SpeechKit ────────────────
	// Credentials SpeechKit берутся ТОЛЬКО из своих полей и переменных;
	// из артефактов идентичности и от других провайдеров не заимствуются,
	// как и сами они никому не передаются.
	if cfg.SpeechKit.APIKey == "" {
		if key := os.Getenv("SPEECHKIT_API_KEY"); key != "" {
			cfg.SpeechKit.APIKey = key
		} else if key := os.Getenv("YANDEX_API_KEY"); key != "" {
			cfg.SpeechKit.APIKey = key
		}
	}
	if cfg.SpeechKit.IAMToken == "" {
		if tok := os.Getenv("SPEECHKIT_IAM_TOKEN"); tok != "" {
			cfg.SpeechKit.IAMToken = tok
		}
	}
	if cfg.SpeechKit.FolderID == "" {
		if f := os.Getenv("SPEECHKIT_FOLDER_ID"); f != "" {
			cfg.SpeechKit.FolderID = f
		}
	}
}

// cLegacyFallback возвращает обнаруженный device OAuth-токен (id.Token)
// только при включённом compatibility.legacy_credentials — историческом
// режиме для конфигураций, унаследованных от оригинального Quasar, где
// account_storage.dat был единственным источником OAuth. Возвращает пустую
// строку, когда fallback отключён или неприменим. Значения токенов не
// логируются — только имена полей и переменных окружения.
func cLegacyFallback(cfg *clientconf.Config, targetField, targetEnv string, id *identity.DeviceIdentity, lg *log.Logger) string {
	if id == nil || id.Token == "" {
		return ""
	}
	if !cfg.Compatibility.LegacyCredentials {
		// Миграционная подсказка: пользовательские данные не должны
		// переставать работать молча.
		lg.Printf("[client] legacy credentials: discovered device OAuth token is NOT used for %s "+
			"(compatibility.legacy_credentials is disabled); set %s, the %s environment variable, "+
			"or enable compatibility.legacy_credentials: true",
			targetField, targetField, targetEnv)
		return ""
	}
	lg.Printf("[client] legacy credentials: using the discovered device OAuth token for %s "+
		"(compatibility.legacy_credentials is enabled); migrate to %s / %s",
		targetField, targetField, targetEnv)
	return id.Token
}

func validateGlagolListener(addr string, permissive bool) error {
	return glagol.ValidateListener(addr, permissive)
}
