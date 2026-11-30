package spotify

import (
	"regexp"
	"strings"
	"unicode"
)

// CommandAction описывает тип распознанной команды управления воспроизведением.
type CommandAction string

const (
	ActionNone     CommandAction = ""
	ActionNext     CommandAction = "next"
	ActionPrevious CommandAction = "previous"
	ActionPause    CommandAction = "pause"
	ActionResume   CommandAction = "resume"
	ActionStop     CommandAction = "stop"
	ActionRestart  CommandAction = "restart"
)

type commandRule struct {
	action  CommandAction
	pattern *regexp.Regexp
}

// Набор регулярных выражений для русских фраз управления плеером (адаптировано из quasar-bridge).
var defaultCommandRules = []commandRule{
	{
		action: ActionNext,
		pattern: regexp.MustCompile(
			`^(?:(?:включи|поставь|переключи|перейди|переключись)(?: на)? )?` +
				`(?:следующий(?: трек)?|следующую (?:песню|композицию)|следующая (?:песня|композиция)|дальше|вперед)$`,
		),
	},
	{
		action: ActionPrevious,
		pattern: regexp.MustCompile(
			`^(?:(?:включи|поставь|верни|переключи|перейди|переключись)(?: на)? )?` +
				`(?:предыдущий(?: трек)?|предыдущую (?:песню|композицию)|предыдущая (?:песня|композиция)|назад)$`,
		),
	},
	{
		action: ActionPause,
		pattern: regexp.MustCompile(
			`^(?:пауза|(?:поставь|поставьте)(?: (?:музыку|песню|трек|воспроизведение))? на паузу|` +
				`приостанови(?: (?:музыку|песню|трек|воспроизведение))?)$`,
		),
	},
	{
		action: ActionResume,
		pattern: regexp.MustCompile(
			`^(?:(?:продолжи|продолжай|возобнови)(?: (?:музыку|песню|трек|воспроизведение))?|` +
				`сними(?: (?:музыку|песню|трек))? с паузы|играй)$`,
		),
	},
	{
		action: ActionStop,
		pattern: regexp.MustCompile(
			`^(?:хватит|стоп|останови(?: (?:музыку|песню|трек|воспроизведение))?|выключи (?:музыку|песню|трек|радио))$`,
		),
	},
	{
		action: ActionRestart,
		pattern: regexp.MustCompile(
			`^(?:сначала|начни(?: (?:песню|трек|музыку))? сначала|` +
				`включи(?: текущий)? (?:трек|песню) сначала|повтори (?:трек|песню))$`,
		),
	},
}

// ParsePlaybackCommand распознает локальную команду управления воспроизведением ("дальше", "пауза" и т.д.).
func ParsePlaybackCommand(text string) CommandAction {
	cleaned := sanitizeVoiceText(text)
	if cleaned == "" {
		return ActionNone
	}

	for _, rule := range defaultCommandRules {
		if rule.pattern.MatchString(cleaned) {
			return rule.action
		}
	}

	return ActionNone
}

// ParseVoiceMusicQuery извлекает поисковый запрос трека из фразы (напр. "включи Queen в спотифай").
// Возвращает очищенное имя трека/артиста и флаг isSpotifyExplicit, если пользователь явно упомянул Spotify.
func ParseVoiceMusicQuery(rawText string) (query string, isSpotifyExplicit bool) {
	cleaned := sanitizeVoiceText(rawText)
	if cleaned == "" {
		return "", false
	}

	// 1. Проверяем наличие явного упоминания Spotify
	lower := strings.ToLower(cleaned)
	explicitSuffixes := []string{
		" в спотифай", " на спотифай", " через спотифай", " со спотифай",
		" в спотифае", " на спотифае", " по спотифай",
		" в spotify", " на spotify", " через spotify", " со spotify",
	}

	for _, suffix := range explicitSuffixes {
		if strings.Contains(lower, suffix) {
			isSpotifyExplicit = true
			lower = strings.Replace(lower, suffix, "", 1)
			break
		}
	}

	// 2. Убираем вводные глаголы ("включи", "поставь", "сыграй", "запусти")
	cleanQuery := strings.TrimSpace(lower)
	prefixes := []string{
		"включи песню ", "включи трек ", "включи группу ", "включи исполнителя ", "включи альбом ", "включи ",
		"поставь песню ", "поставь трек ", "поставь группу ", "поставь ",
		"сыграй песню ", "сыграй трек ", "сыграй ",
		"запусти песню ", "запусти трек ", "запусти ",
		"найди песню ", "найди трек ", "найди ",
	}

	for _, prefix := range prefixes {
		if strings.HasPrefix(cleanQuery, prefix) {
			cleanQuery = strings.TrimPrefix(cleanQuery, prefix)
			break
		}
	}

	cleanQuery = strings.TrimSpace(cleanQuery)
	return cleanQuery, isSpotifyExplicit
}

// sanitizeVoiceText нормализует голосовой текст: строчные буквы, замена 'ё' на 'е', удаление пунктуации и вежливых слов.
func sanitizeVoiceText(text string) string {
	text = strings.ToLower(text)
	text = strings.ReplaceAll(text, "ё", "е")

	var b strings.Builder
	for _, r := range text {
		if unicode.IsPunct(r) {
			b.WriteRune(' ')
		} else {
			b.WriteRune(r)
		}
	}

	fields := strings.Fields(b.String())
	if len(fields) == 0 {
		return ""
	}

	// Удаляем обращение "алиса" в начале
	if fields[0] == "алиса" {
		fields = fields[1:]
	}
	if len(fields) == 0 {
		return ""
	}

	// Удаляем слово "пожалуйста" в начале или конце
	if fields[0] == "пожалуйста" {
		fields = fields[1:]
	}
	if len(fields) > 0 && fields[len(fields)-1] == "пожалуйста" {
		fields = fields[:len(fields)-1]
	}

	return strings.Join(fields, " ")
}
