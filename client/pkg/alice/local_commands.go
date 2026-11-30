package alice

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"openquasar/client/adapters"
	"openquasar/client/internal/russian"
	"openquasar/client/pkg/alarms"
	"openquasar/client/pkg/media"
)

func unitSeconds(tok string) (int, bool) {
	switch tok {
	case "с", "сек", "секунда", "секунду", "секунды", "секунд":
		return 1, true
	case "м", "мин", "минута", "минуту", "минуты", "минут":
		return 60, true
	case "ч", "час", "часа", "часов":
		return 3600, true
	default:
		return 0, false
	}
}

// parseRussianDuration parses phrases such as "5 минут", "двадцать пять секунд",
// "полчаса", "полтора часа", "час и 15 минут".
func parseRussianDuration(tokens []string) (totalSec int, consumed int, ok bool) {
	i := 0
	parsePart := func(ts []string) (sec int, used int, matched bool) {
		if len(ts) == 0 {
			return 0, 0, false
		}
		switch ts[0] {
		case "полминуты":
			return 30, 1, true
		case "полчаса":
			return 1800, 1, true
		case "полтора":
			if len(ts) > 1 {
				if mult, uok := unitSeconds(ts[1]); uok {
					return mult + mult/2, 2, true
				}
			}
			return 0, 0, false
		}
		if mult, uok := unitSeconds(ts[0]); uok {
			return mult, 1, true
		}
		n, nUsed, nOK := russian.ParseInt(ts)
		if !nOK || n <= 0 || len(ts) <= nUsed {
			return 0, 0, false
		}
		if mult, uok := unitSeconds(ts[nUsed]); uok {
			return n * mult, nUsed + 1, true
		}
		return 0, 0, false
	}

	sec, used, matched := parsePart(tokens[i:])
	if !matched {
		return 0, 0, false
	}
	totalSec += sec
	i += used

	for i < len(tokens) {
		nextIdx := i
		if tokens[nextIdx] == "и" {
			nextIdx++
		}
		if nextIdx >= len(tokens) {
			break
		}
		sec2, used2, ok2 := parsePart(tokens[nextIdx:])
		if !ok2 {
			break
		}
		totalSec += sec2
		i = nextIdx + used2
	}
	if totalSec <= 0 || totalSec > 7*24*3600 {
		return 0, 0, false
	}
	return totalSec, i, true
}

func formatDurationWords(sec int) string {
	if sec < 60 {
		return fmt.Sprintf("%d сек", sec)
	}
	h := sec / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	parts := make([]string, 0, 3)
	if h > 0 {
		parts = append(parts, fmt.Sprintf("%d ч", h))
	}
	if m > 0 {
		parts = append(parts, fmt.Sprintf("%d мин", m))
	}
	if s > 0 && h == 0 {
		parts = append(parts, fmt.Sprintf("%d сек", s))
	}
	return strings.Join(parts, " ")
}

func stripLeadingTokens(tokens []string, prefixes ...string) ([]string, bool) {
	for _, p := range prefixes {
		pToks := strings.Fields(p)
		if len(tokens) >= len(pToks) {
			match := true
			for i := range pToks {
				if tokens[i] != pToks[i] {
					match = false
					break
				}
			}
			if match {
				return tokens[len(pToks):], true
			}
		}
	}
	return tokens, false
}

// handleLocalVoiceCommand processes device-local Russian voice commands without
// consulting cloud assistants. Unmatched conversational phrases return ("", false)
// so they flow to configured AI providers or plugin aliases.
func (c *Coordinator) handleLocalVoiceCommand(text string) (string, bool) {
	normalized := normalizePhrase(text)
	if normalized == "" {
		return "", false
	}
	tokens := strings.Fields(normalized)

	c.mu.Lock()
	timers := c.timers
	c.mu.Unlock()

	// 1. Остановка звенящего будильника / таймера и откладывание (snooze)
	switch normalized {
	case "хватит", "хватит звенеть", "стоп будильник", "выключи будильник",
		"отключи будильник", "останови будильник", "стоп таймер", "выключи таймер",
		"отключи таймер", "останови таймер", "заткнись":
		if timers != nil && timers.StopRinging() {
			return "Остановлено", true
		}
		if normalized == "стоп будильник" || normalized == "выключи будильник" ||
			normalized == "отключи будильник" || normalized == "останови будильник" {
			return "Сейчас будильник не звенит", true
		}
		if normalized == "хватит" {
			c.CancelAssistant()
			if !c.execPlaybackAction(adapters.AddonActionStop) {
				_ = c.audio.Pause()
			}
			return "Остановлено", true
		}
	}

	if rest, ok := stripLeadingTokens(tokens, "установи повтор на", "поставь повтор на", "настрой повтор на"); ok {
		if sec, _, dok := parseRussianDuration(rest); dok {
			if sec < 60 || sec > 3600 {
				return "Повтор будильника должен быть от 1 минуты до 1 часа", true
			}
			c.SetDefaultSnoozeSec(sec)
			return fmt.Sprintf("Буду откладывать на %s", formatDurationWords(c.DefaultSnoozeSec())), true
		}
	}

	if normalized == "отложи" || normalized == "отложи будильник" || normalized == "дремать" ||
		strings.HasPrefix(normalized, "отложи на ") || strings.HasPrefix(normalized, "отложи будильник на ") {
		if timers == nil {
			return "Таймеры недоступны на этом устройстве", true
		}
		snoozeSec := c.DefaultSnoozeSec()
		if rest, ok := stripLeadingTokens(tokens, "отложи будильник на", "отложи на"); ok {
			if sec, _, dok := parseRussianDuration(rest); dok {
				snoozeSec = sec
			} else {
				return "", false
			}
		}
		if !timers.Snooze("", snoozeSec) {
			return "Сейчас ничего не звенит", true
		}
		return fmt.Sprintf("Отложила на %s", formatDurationWords(snoozeSec)), true
	}

	// 2. Громкость (шаг / точное значение / mute / unmute / статус)
	if reply, ok := c.handleLocalVolumeCommand(normalized, tokens); ok {
		return reply, true
	}

	// 3. Управление воспроизведением и статус трека
	switch normalized {
	case "стоп", "пауза", "поставь на паузу", "хватит играть", "выключи музыку":
		if timers != nil && timers.IsRinging() {
			timers.StopRinging()
			return "Остановлено", true
		}
		if !c.execPlaybackAction(adapters.AddonActionPause) {
			_ = c.audio.Pause()
		}
		return "Пауза", true
	case "продолжи", "играй", "плей", "включи музыку", "продолжи воспроизведение", "возобнови":
		if !c.execPlaybackAction(adapters.AddonActionResume) {
			_ = c.audio.Play()
		}
		return "Воспроизведение", true
	case "следующий", "дальше", "следующий трек", "дальше трек", "вперед":
		if !c.execPlaybackAction(adapters.AddonActionNext) {
			_ = c.audio.Next()
		}
		return "Следующий трек", true
	case "предыдущий", "назад", "предыдущий трек", "прошлый трек":
		if !c.execPlaybackAction(adapters.AddonActionPrevious) {
			_ = c.audio.Prev()
		}
		return "Предыдущий трек", true
	case "что сейчас играет", "что играет", "какой трек", "какая песня", "какая музыка играет":
		return c.describeNowPlaying(), true
	}

	if normalized == "какие радиостанции" || normalized == "список радио" || normalized == "список радиостанций" || normalized == "какое радио есть" {
		c.mu.Lock()
		radio := c.radio
		c.mu.Unlock()
		if radio == nil {
			return "Радио недоступно на этом устройстве", true
		}
		if browser, ok := radio.(interface{ ListRadioStations() []string }); ok {
			names := browser.ListRadioStations()
			if len(names) == 0 {
				return "Список сохранённых радиостанций пуст", true
			}
			return "Сохранённые радиостанции: " + strings.Join(names, ", "), true
		}
		return "Список радиостанций недоступен", true
	}

	if normalized == "следующее радио" || normalized == "переключи радио" || normalized == "другое радио" {
		c.mu.Lock()
		radio := c.radio
		c.mu.Unlock()
		if radio == nil {
			return "Радио недоступно на этом устройстве", true
		}
		if browser, ok := radio.(interface {
			NextRadioStation(context.Context) (string, error)
		}); ok {
			name, err := browser.NextRadioStation(c.ctx)
			if err != nil {
				return "Не удалось переключить радиостанцию", true
			}
			return fmt.Sprintf("Включаю радио %s", name), true
		}
		name, err := radio.PlayRadioByName(c.ctx, "")
		if err != nil {
			return "Список сохранённых радиостанций пуст", true
		}
		return fmt.Sprintf("Включаю радио %s", name), true
	}

	switch normalized {
	case "переключи музыку на спотифай", "переключи источник на спотифай", "источник спотифай", "включи спотифай":
		c.mu.Lock()
		addon := c.spotify
		c.mu.Unlock()
		if addon == nil {
			return "Spotify не подключён на этом устройстве", true
		}
		c.SetMusicProvider(addon.ID())
		return "Основной источник музыки — Spotify", true
	case "переключи музыку на яндекс", "переключи источник на яндекс", "источник яндекс":
		c.SetMusicProvider("yandex")
		return "Основной источник музыки — Яндекс", true
	}

	if normalized == "включи радио" || strings.HasPrefix(normalized, "включи радио ") || strings.HasPrefix(normalized, "поставь радио ") {
		query := ""
		if rest, ok := stripLeadingTokens(tokens, "включи радио", "поставь радио"); ok {
			query = strings.TrimSpace(strings.Join(rest, " "))
		}
		c.mu.Lock()
		radio := c.radio
		c.mu.Unlock()
		if radio == nil {
			return "Радио недоступно на этом устройстве", true
		}
		name, err := radio.PlayRadioByName(c.ctx, query)
		if err != nil {
			c.lg.Printf("[alice] radio playback failed (%q): %v", query, err)
			if query == "" {
				return "Список сохранённых радиостанций пуст", true
			}
			return fmt.Sprintf("Радиостанция «%s» не найдена", query), true
		}
		return fmt.Sprintf("Включаю радио %s", name), true
	}

	c.mu.Lock()
	mediaExt := c.radio
	c.mu.Unlock()
	if handler, ok := mediaExt.(interface {
		HandleVoiceMediaCommand(context.Context, string) (string, bool)
	}); ok {
		if reply, handled := handler.HandleVoiceMediaCommand(c.ctx, normalized); handled {
			return reply, true
		}
	}

	// 4. Текущее время и дата
	switch normalized {
	case "время", "сколько времени", "который час", "подскажи время", "какое время":
		now := time.Now()
		return fmt.Sprintf("Сейчас %d часов %d минут", now.Hour(), now.Minute()), true
	case "какое сегодня число", "какая сегодня дата", "какая дата", "сегодняшняя дата",
		"какой сегодня день", "какой сегодня день недели", "какой день недели", "подскажи дату":
		return formatRussianDate(time.Now()), true
	}

	// 5. Таймеры и напоминания (с парсером русских числительных и снятием неоднозначности)
	if reply, ok := c.handleLocalTimerOrReminderCommand(normalized, tokens, timers); ok {
		return reply, true
	}

	// 6. Будильники (постановка на дни недели, список, точечная отмена)
	if reply, ok := c.handleLocalAlarmCommand(normalized, tokens, timers); ok {
		return reply, true
	}

	// 7. Управление и статус Bluetooth
	return c.handleLocalBluetoothCommand(normalized)
}

func (c *Coordinator) handleLocalVolumeCommand(normalized string, tokens []string) (string, bool) {
	switch normalized {
	case "громче", "сделай громче", "прибавь звук", "увеличь громкость", "погромче":
		return c.stepLocalVolume(c.VolumeStep()), true
	case "тише", "сделай тише", "сделай потише", "убавь звук", "уменьши громкость", "потише":
		return c.stepLocalVolume(-c.VolumeStep()), true
	case "какая громкость", "текущая громкость", "уровень громкости":
		vol, err := c.audio.Volume()
		if err != nil {
			return "Не удалось определить громкость", true
		}
		if muter, ok := c.audio.(interface{ IsMuted() (bool, error) }); ok {
			if muted, merr := muter.IsMuted(); merr == nil && muted {
				return fmt.Sprintf("Звук выключен, громкость %d процентов", vol), true
			}
		}
		return fmt.Sprintf("Громкость %d из 10 (%d процентов)", vol/10, vol), true
	case "выключи звук", "отключи звук", "убери звук", "без звука":
		if err := c.muteSpeaker(); err != nil {
			c.lg.Printf("[alice] mute speaker failed: %v", err)
			return "Не удалось выключить звук", true
		}
		return "Звук выключен", true
	case "включи звук", "верни звук":
		if err := c.unmuteSpeaker(); err != nil {
			c.lg.Printf("[alice] unmute speaker failed: %v", err)
			if errors.Is(err, errPreviousVolumeUnknown) {
				return "Не удалось включить звук: предыдущая громкость неизвестна", true
			}
			return "Не удалось включить звук", true
		}
		return "Звук включен", true
	}

	if rest, ok := stripLeadingTokens(tokens,
		"поставь громкость на", "установи громкость на", "сделай громкость на", "громкость на",
		"поставь громкость", "установи громкость", "сделай громкость", "громкость"); ok {
		n, used, nok := russian.ParseInt(rest)
		if !nok {
			return "", false
		}
		tail := rest[used:]
		isPercent := len(tail) > 0 && strings.HasPrefix(tail[0], "процент")
		if len(tail) > 1 || (len(tail) == 1 && !isPercent) {
			return "", false
		}
		if n < 0 || n > 100 {
			return "", false
		}
		volPct := n
		if !isPercent && n <= 10 {
			volPct = n * 10
		}
		if err := c.audio.SetVolume(volPct); err != nil {
			c.lg.Printf("[alice] set volume %d%% failed: %v", volPct, err)
			return "Не удалось изменить громкость", true
		}
		actualVol, err := c.audio.Volume()
		if err != nil {
			actualVol = volPct
		}
		return fmt.Sprintf("Громкость %d", actualVol/10), true
	}

	return "", false
}

var errPreviousVolumeUnknown = errors.New("previous volume before mute is unknown")

func (c *Coordinator) speakerMuted(fallbackVol int) bool {
	if c.audio == nil || !c.audio.AudioAvailable() {
		return fallbackVol == 0
	}
	if im, ok := c.audio.(interface{ IsMuted() (bool, error) }); ok {
		if muted, err := im.IsMuted(); err == nil {
			return muted
		}
	}
	return fallbackVol == 0
}

func (c *Coordinator) speakerMuteSupported() bool {
	if c.audio == nil {
		return false
	}
	if ma, ok := c.audio.(interface{ MuteAvailable() bool }); ok {
		return ma.MuteAvailable()
	}
	_, ok := c.audio.(interface{ SetMuted(bool) error })
	return ok
}

func (c *Coordinator) muteSpeaker() error {
	if c.audio == nil || !c.audio.AudioAvailable() {
		return adapters.ErrUnavailable
	}
	if c.speakerMuteSupported() {
		if sm, ok := c.audio.(interface{ SetMuted(bool) error }); ok {
			err := sm.SetMuted(true)
			if err == nil {
				if im, ok := c.audio.(interface{ IsMuted() (bool, error) }); ok {
					muted, merr := im.IsMuted()
					if merr != nil {
						return merr
					}
					if !muted {
						return fmt.Errorf("%w: speaker remained unmuted", adapters.ErrMuteUnverified)
					}
				}
				return nil
			}
			if !errors.Is(err, adapters.ErrUnsupported) {
				return err
			}
		}
	}

	// Only fall back to SetVolume(0) when mute is unsupported (never on hardware/readback errors).
	cur, vErr := c.audio.Volume()
	c.mu.Lock()
	if vErr == nil && cur > 0 {
		c.savedMuteVol = cur
		c.savedMuteVolKnown = true
	} else if vErr == nil && cur == 0 && !c.savedMuteVolKnown {
		c.savedMuteVol = 0
		c.savedMuteVolKnown = true
	}
	c.mu.Unlock()

	if err := c.audio.SetVolume(0); err != nil {
		return err
	}
	after, rErr := c.audio.Volume()
	if rErr != nil {
		return rErr
	}
	if after != 0 {
		return fmt.Errorf("%w: volume remained %d%% after mute", adapters.ErrMuteUnverified, after)
	}
	return nil
}

func (c *Coordinator) unmuteSpeaker() error {
	if c.audio == nil || !c.audio.AudioAvailable() {
		return adapters.ErrUnavailable
	}
	if c.speakerMuteSupported() {
		if sm, ok := c.audio.(interface{ SetMuted(bool) error }); ok {
			err := sm.SetMuted(false)
			if err == nil {
				if im, ok := c.audio.(interface{ IsMuted() (bool, error) }); ok {
					muted, merr := im.IsMuted()
					if merr != nil {
						return merr
					}
					if muted {
						return fmt.Errorf("%w: speaker remained muted", adapters.ErrMuteUnverified)
					}
				}
				return nil
			}
			if !errors.Is(err, adapters.ErrUnsupported) {
				return err
			}
		}
	}

	// Only reach here when speaker mute is unsupported: restore strictly from saved prior volume.
	if cur, rErr := c.audio.Volume(); rErr == nil && cur > 0 {
		c.mu.Lock()
		c.savedMuteVol = 0
		c.savedMuteVolKnown = false
		c.mu.Unlock()
		return nil
	}
	c.mu.Lock()
	restore := c.savedMuteVol
	known := c.savedMuteVolKnown
	c.mu.Unlock()
	if !known {
		return errPreviousVolumeUnknown
	}
	if err := c.audio.SetVolume(restore); err != nil {
		return err
	}
	after, rErr := c.audio.Volume()
	if rErr != nil {
		return rErr
	}
	if (restore == 0 && after != 0) || (restore > 0 && after == 0) {
		return fmt.Errorf("%w: unexpected volume %d%% after unmute", adapters.ErrMuteUnverified, after)
	}
	c.mu.Lock()
	c.savedMuteVol = 0
	c.savedMuteVolKnown = false
	c.mu.Unlock()
	return nil
}

func (c *Coordinator) stepLocalVolume(delta int) string {
	cur, err := c.audio.Volume()
	if err != nil {
		return "Не удалось определить громкость"
	}
	next := cur + delta
	if next > 100 {
		next = 100
	} else if next < 0 {
		next = 0
	}
	if err := c.audio.SetVolume(next); err != nil {
		return "Не удалось изменить громкость"
	}
	actualVol, err := c.audio.Volume()
	if err != nil {
		actualVol = next
	}
	return fmt.Sprintf("Громкость %d", actualVol/10)
}

func isReminderItem(it alarms.TimerInfo) bool {
	return it.Label == "Напоминание" || strings.HasPrefix(it.Label, "Напоминание: ")
}

func displayTimerLabel(it alarms.TimerInfo, reminderOnly bool) string {
	label := strings.TrimSpace(it.Label)
	if reminderOnly {
		trimmed := strings.TrimPrefix(label, "Напоминание: ")
		if trimmed != "" && trimmed != "Напоминание" {
			return trimmed
		}
		return "Напоминание"
	}
	if label == "" {
		return "Таймер"
	}
	return label
}

func formatTimerStatusList(items []alarms.TimerInfo, reminderOnly bool) string {
	parts := make([]string, 0, len(items))
	for _, it := range items {
		status := formatDurationWords(it.RemainingSec)
		if it.Paused {
			status = "на паузе, осталось " + status
		}
		parts = append(parts, fmt.Sprintf("%s — %s", displayTimerLabel(it, reminderOnly), status))
	}
	return strings.Join(parts, "; ")
}

func filterNamedTimerItems(all []alarms.TimerInfo, nameQuery string, reminderOnly bool, includeBothKindsOnUnfiltered bool) []alarms.TimerInfo {
	q := normalizePhrase(nameQuery)
	out := make([]alarms.TimerInfo, 0, len(all))
	for _, it := range all {
		if it.Kind == "alarm" && !(reminderOnly && isReminderItem(it)) {
			continue
		}
		rem := isReminderItem(it)
		if reminderOnly && !rem {
			continue
		}
		if !reminderOnly && !includeBothKindsOnUnfiltered && rem {
			continue
		}
		if q != "" {
			labelNorm := normalizePhrase(strings.TrimPrefix(it.Label, "Напоминание: "))
			if labelNorm == "" || (!strings.Contains(labelNorm, q) && !strings.Contains(q, labelNorm)) {
				continue
			}
		}
		out = append(out, it)
	}
	return out
}

func (c *Coordinator) handleLocalTimerOrReminderCommand(normalized string, tokens []string, timers *alarms.TimerManager) (string, bool) {
	// Запросы списка и оставшегося времени таймеров/напоминаний (включая именованные)
	if normalized == "какие напоминания" || normalized == "список напоминаний" ||
		normalized == "мои напоминания" {
		if timers == nil {
			return "Напоминания недоступны", true
		}
		rems := filterNamedTimerItems(timers.ActiveTimers(), "", true, false)
		if len(rems) == 0 {
			return "Активных напоминаний нет", true
		}
		return "Напоминания: " + formatTimerStatusList(rems, true), true
	}

	if rest, ok := stripLeadingTokens(tokens,
		"сколько осталось до таймера", "сколько времени осталось на таймере",
		"сколько на таймере", "остаток таймера", "статус таймера",
		"какие таймеры", "список таймеров"); ok {
		if timers == nil {
			return "Таймеры недоступны", true
		}
		query := strings.TrimSpace(strings.Join(rest, " "))
		matches := filterNamedTimerItems(timers.ActiveTimers(), query, false, query == "")
		if len(matches) == 0 {
			if query != "" {
				return fmt.Sprintf("Таймер «%s» не найден", query), true
			}
			return "Активных таймеров нет", true
		}
		return "Таймеры: " + formatTimerStatusList(matches, false), true
	}

	switch normalized {
	case "отмени все таймеры", "удали все таймеры", "сбрось все таймеры":
		if timers == nil {
			return "Таймеры недоступны", true
		}
		cancelled := 0
		for _, it := range timers.ActiveTimers() {
			if it.Kind != "alarm" && timers.CancelTimer(it.ID) {
				cancelled++
			}
		}
		if cancelled == 0 {
			return "Активных таймеров нет", true
		}
		return "Все таймеры отменены", true
	case "отмени все напоминания", "удали все напоминания":
		if timers == nil {
			return "Напоминания недоступны", true
		}
		cancelled := 0
		for _, it := range timers.ActiveTimers() {
			if isReminderItem(it) && timers.CancelTimer(it.ID) {
				cancelled++
			}
		}
		if cancelled == 0 {
			return "Активных напоминаний нет", true
		}
		return "Все напоминания отменены", true
	}

	// Отмена конкретного (или единственного) напоминания / таймера без неоднозначности
	if rest, ok := stripLeadingTokens(tokens, "отмени напоминание", "удали напоминание"); ok {
		if timers == nil {
			return "Напоминания недоступны", true
		}
		query := strings.TrimSpace(strings.Join(rest, " "))
		matches := filterNamedTimerItems(timers.ActiveTimers(), query, true, false)
		if len(matches) == 0 {
			if query != "" {
				return fmt.Sprintf("Напоминание «%s» не найдено", query), true
			}
			return "Активных напоминаний нет", true
		}
		if len(matches) > 1 {
			return "Найдено несколько напоминаний: " + formatTimerStatusList(matches, true) + ". Уточните название или скажите «отмени все напоминания».", true
		}
		if timers.CancelTimer(matches[0].ID) {
			return fmt.Sprintf("Напоминание «%s» отменено", displayTimerLabel(matches[0], true)), true
		}
		return "Не удалось отменить напоминание", true
	}

	if rest, ok := stripLeadingTokens(tokens, "отмени таймер", "удали таймер", "сбрось таймер"); ok {
		if timers == nil {
			return "Таймеры недоступны", true
		}
		if len(rest) > 0 && rest[0] == "на" {
			rest = rest[1:]
		}
		query := strings.TrimSpace(strings.Join(rest, " "))
		matches := filterNamedTimerItems(timers.ActiveTimers(), query, false, query != "")
		if len(matches) == 0 {
			if query != "" {
				return fmt.Sprintf("Таймер «%s» не найден", query), true
			}
			return "Активных таймеров нет", true
		}
		if len(matches) > 1 {
			return "Найдено несколько таймеров: " + formatTimerStatusList(matches, false) + ". Уточните название или скажите «отмени все таймеры».", true
		}
		if timers.CancelTimer(matches[0].ID) {
			return "Таймер отменён", true
		}
		return "Активных таймеров нет", true
	}

	// Пауза и возобновление конкретного (или единственного) таймера
	pauseQuery := ""
	pauseMatched := false
	if normalized == "поставь таймер на паузу" || normalized == "пауза таймер" || normalized == "приостанови таймер" {
		pauseMatched = true
	} else if rest, ok := stripLeadingTokens(tokens, "приостанови таймер", "поставь на паузу таймер"); ok {
		pauseMatched = true
		pauseQuery = strings.TrimSpace(strings.Join(rest, " "))
	} else if rest, ok := stripLeadingTokens(tokens, "поставь таймер"); ok && len(rest) >= 2 && rest[len(rest)-2] == "на" && rest[len(rest)-1] == "паузу" {
		pauseMatched = true
		pauseQuery = strings.TrimSpace(strings.Join(rest[:len(rest)-2], " "))
	}
	if pauseMatched {
		if timers == nil {
			return "Таймеры недоступны", true
		}
		all := filterNamedTimerItems(timers.ActiveTimers(), pauseQuery, false, pauseQuery != "")
		var candidates []alarms.TimerInfo
		for _, it := range all {
			if !it.Paused {
				candidates = append(candidates, it)
			}
		}
		if len(candidates) == 0 {
			return "Нет активного таймера для паузы", true
		}
		if len(candidates) > 1 {
			return "Найдено несколько активных таймеров: " + formatTimerStatusList(candidates, false) + ". Уточните название.", true
		}
		if timers.PauseTimer(candidates[0].ID) {
			return "Таймер на паузе", true
		}
		return "Нет активного таймера для паузы", true
	}

	if rest, ok := stripLeadingTokens(tokens, "продолжи таймер", "возобнови таймер"); ok {
		if timers == nil {
			return "Таймеры недоступны", true
		}
		query := strings.TrimSpace(strings.Join(rest, " "))
		all := filterNamedTimerItems(timers.ActiveTimers(), query, false, query != "")
		var candidates []alarms.TimerInfo
		for _, it := range all {
			if it.Paused {
				candidates = append(candidates, it)
			}
		}
		if len(candidates) == 0 {
			return "Нет приостановленного таймера", true
		}
		if len(candidates) > 1 {
			return "Найдено несколько приостановленных таймеров: " + formatTimerStatusList(candidates, false) + ". Уточните название.", true
		}
		if timers.ResumeTimer(candidates[0].ID) {
			return "Таймер возобновлён", true
		}
		return "Нет приостановленного таймера", true
	}

	// Постановка таймера: "(поставь|установи|заведи|включи)? таймер (на|через)? <dur> [label]"
	if rest, ok := stripLeadingTokens(tokens,
		"поставь таймер на", "постав таймер на", "установи таймер на", "заведи таймер на", "включи таймер на", "таймер на",
		"поставь таймер через", "таймер через", "поставь таймер", "установи таймер", "таймер"); ok {
		if sec, used, dok := parseRussianDuration(rest); dok {
			if timers == nil {
				return "Таймеры недоступны", true
			}
			label := strings.TrimSpace(strings.Join(rest[used:], " "))
			if label == "" {
				label = "Таймер"
			}
			timers.SetTimer(sec, label)
			return fmt.Sprintf("Таймер на %s установлен", formatDurationWords(sec)), true
		}
	}

	// Голосовые напоминания по длительности или точному времени
	if rest, ok := stripLeadingTokens(tokens,
		"напомни мне через", "напомни через", "поставь напоминание через", "создай напоминание через", "напоминание через",
		"поставь напоминание на", "напоминание на"); ok {
		if sec, used, dok := parseRussianDuration(rest); dok {
			if timers == nil {
				return "Таймеры недоступны", true
			}
			note := strings.TrimSpace(strings.Join(rest[used:], " "))
			label := "Напоминание"
			if note != "" {
				label = "Напоминание: " + note
			}
			timers.SetTimer(sec, label)
			return fmt.Sprintf("Напомню через %s", formatDurationWords(sec)), true
		}
	}
	if rest, ok := stripLeadingTokens(tokens, "напомни мне", "напомни", "поставь напоминание", "создай напоминание"); ok {
		if targetDay, dateTag, remToks, dok := parseLeadingDatePhrase(rest, time.Now()); dok {
			remToks, _ = stripLeadingTokens(remToks, "в", "во")
			if h, m, used, cok := parseClockTime(remToks); cok {
				if timers == nil {
					return "Напоминания недоступны", true
				}
				note := strings.TrimSpace(strings.Join(remToks[used:], " "))
				label := "Напоминание"
				if note != "" {
					label = "Напоминание: " + note
				}
				target := time.Date(targetDay.Year(), targetDay.Month(), targetDay.Day(), h, m, 0, 0, targetDay.Location())
				if !target.After(time.Now()) {
					return "Указанное время уже прошло", true
				}
				if timers.SetAlarm(target, label) == "" {
					return "Не удалось поставить напоминание", true
				}
				return fmt.Sprintf("Напомню %s в %02d:%02d", dateTag, h, m), true
			}
		}
	}
	if rest, ok := stripLeadingTokens(tokens, "напомни мне в", "напомни в", "поставь напоминание в", "поставь напоминание на"); ok {
		if h, m, used, cok := parseClockTime(rest); cok {
			if timers == nil {
				return "Напоминания недоступны", true
			}
			note := strings.TrimSpace(strings.Join(rest[used:], " "))
			label := "Напоминание"
			if note != "" {
				label = "Напоминание: " + note
			}
			now := time.Now()
			target := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, now.Location())
			if !target.After(now) {
				target = target.Add(24 * time.Hour)
			}
			if timers.SetAlarm(target, label) == "" {
				return "Не удалось поставить напоминание", true
			}
			return fmt.Sprintf("Напомню в %02d:%02d", h, m), true
		}
	}

	return "", false
}

var rusWeekdays = map[string]int{
	"понедельник": 1, "понедельникам": 1, "пн": 1,
	"вторник": 2, "вторникам": 2, "вт": 2,
	"среда": 3, "среду": 3, "средам": 3, "ср": 3,
	"четверг": 4, "четвергам": 4, "чт": 4,
	"пятница": 5, "пятницу": 5, "пятницам": 5, "пт": 5,
	"суббота": 6, "субботу": 6, "субботам": 6, "сб": 6,
	"воскресенье": 7, "воскресеньям": 7, "вс": 7,
}

func parseClockTime(tokens []string) (hour, minute, used int, ok bool) {
	h, idx, hOK := russian.ParseInt(tokens)
	if !hOK || h > 23 {
		return 0, 0, 0, false
	}
	if idx < len(tokens) && (tokens[idx] == "час" || tokens[idx] == "часа" || tokens[idx] == "часов") {
		idx++
	}
	m := 0
	if idx < len(tokens) {
		if tokens[idx] == "ровно" {
			idx++
		} else if mv, mUsed, mOK := russian.ParseInt(tokens[idx:]); mOK && mv >= 0 && mv <= 59 {
			m = mv
			idx += mUsed
			if idx < len(tokens) && (tokens[idx] == "минута" || tokens[idx] == "минуты" || tokens[idx] == "минут") {
				idx++
			}
		}
	}
	if idx < len(tokens) {
		switch tokens[idx] {
		case "утра":
			if h == 12 {
				h = 0
			}
			idx++
		case "дня":
			if h >= 1 && h <= 5 {
				h += 12
			}
			idx++
		case "вечера":
			if h >= 1 && h <= 11 {
				h += 12
			}
			idx++
		case "ночи":
			if h == 12 {
				h = 0
			}
			idx++
		}
	}
	return h, m, idx, true
}

func parseAlarmWeekdays(tokens []string) ([]int, bool) {
	if len(tokens) == 0 {
		return nil, true
	}
	seen := make(map[int]struct{})
	addDay := func(d int) { seen[d] = struct{}{} }
	idx := 0
	for idx < len(tokens) {
		tok := tokens[idx]
		switch tok {
		case "и", "по", "в", "во", "на":
			if tok == "по" || tok == "на" {
				if idx+1 < len(tokens) {
					if tokens[idx+1] == "будням" {
						for d := 1; d <= 5; d++ {
							addDay(d)
						}
						idx += 2
						continue
					}
					if tokens[idx+1] == "выходным" || tokens[idx+1] == "выходные" {
						addDay(6)
						addDay(7)
						idx += 2
						continue
					}
				}
			}
			idx++
		case "ежедневно":
			for d := 1; d <= 7; d++ {
				addDay(d)
			}
			idx++
		case "каждый", "каждую", "каждое":
			if idx+1 < len(tokens) && tokens[idx+1] == "день" {
				for d := 1; d <= 7; d++ {
					addDay(d)
				}
				idx += 2
				continue
			}
			if idx+1 < len(tokens) {
				if wd, ok := rusWeekdays[tokens[idx+1]]; ok {
					addDay(wd)
					idx += 2
					continue
				}
			}
			return nil, false
		default:
			wd, ok := rusWeekdays[tok]
			if !ok {
				return nil, false
			}
			addDay(wd)
			idx++
		}
	}
	if len(seen) == 0 {
		return nil, false
	}
	days := make([]int, 0, len(seen))
	for d := range seen {
		days = append(days, d)
	}
	sort.Ints(days)
	return days, true
}

func alarmItemsOnly(all []alarms.TimerInfo) []alarms.TimerInfo {
	var out []alarms.TimerInfo
	for _, it := range all {
		if it.Kind == "alarm" && !isReminderItem(it) {
			out = append(out, it)
		}
	}
	return out
}

func formatAlarmTimeList(items []alarms.TimerInfo) []string {
	now := time.Now()
	list := make([]string, 0, len(items))
	for _, it := range items {
		if t, err := time.Parse(time.RFC3339, it.TargetTime); err == nil {
			localT := t.In(now.Location())
			entry := fmt.Sprintf("%02d:%02d", localT.Hour(), localT.Minute())
			if len(it.DaysOfWeek) == 0 && localT.Sub(now) > 36*time.Hour {
				entry += " (" + formatShortDayMonthRU(localT) + ")"
			}
			list = append(list, entry)
		} else {
			list = append(list, it.ID)
		}
	}
	return list
}

var rusMonthsGenitive = map[string]time.Month{
	"января": time.January, "февраля": time.February, "марта": time.March,
	"апреля": time.April, "мая": time.May, "июня": time.June,
	"июля": time.July, "августа": time.August, "сентября": time.September,
	"октября": time.October, "ноября": time.November, "декабря": time.December,
}

func formatShortDayMonthRU(t time.Time) string {
	months := [...]string{
		"", "января", "февраля", "марта", "апреля", "мая", "июня",
		"июля", "августа", "сентября", "октября", "ноября", "декабря",
	}
	return fmt.Sprintf("%d %s", t.Day(), months[t.Month()])
}

func parseLeadingDatePhrase(tokens []string, now time.Time) (dayDate time.Time, label string, rest []string, ok bool) {
	if len(tokens) == 0 {
		return time.Time{}, "", nil, false
	}
	idx := 0
	if tokens[idx] == "на" {
		idx++
	}
	if idx >= len(tokens) {
		return time.Time{}, "", nil, false
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	switch tokens[idx] {
	case "сегодня":
		return today, "сегодня", tokens[idx+1:], true
	case "завтра":
		return today.AddDate(0, 0, 1), "завтра", tokens[idx+1:], true
	case "послезавтра":
		return today.AddDate(0, 0, 2), "послезавтра", tokens[idx+1:], true
	}
	dayNum, used, dok := russian.ParseInt(tokens[idx:])
	if !dok || dayNum < 1 || dayNum > 31 || idx+used >= len(tokens) {
		return time.Time{}, "", nil, false
	}
	month, mok := rusMonthsGenitive[tokens[idx+used]]
	if !mok {
		return time.Time{}, "", nil, false
	}
	year := now.Year()
	candidate := time.Date(year, month, dayNum, 0, 0, 0, 0, now.Location())
	if candidate.Month() != month || candidate.Day() != dayNum {
		return time.Time{}, "", nil, false
	}
	if candidate.Before(today) {
		candidate = time.Date(year+1, month, dayNum, 0, 0, 0, 0, now.Location())
	}
	return candidate, formatShortDayMonthRU(candidate), tokens[idx+used+1:], true
}

func (c *Coordinator) handleLocalAlarmCommand(normalized string, tokens []string, timers *alarms.TimerManager) (string, bool) {
	switch normalized {
	case "через сколько будильник", "когда будильник", "когда следующий будильник", "сколько до будильника":
		if timers == nil {
			return "Будильники недоступны", true
		}
		items := alarmItemsOnly(timers.ActiveTimers())
		if len(items) == 0 {
			return "Активных будильников нет", true
		}
		sort.Slice(items, func(i, j int) bool {
			return items[i].RemainingSec < items[j].RemainingSec
		})
		next := items[0]
		t, err := time.Parse(time.RFC3339, next.TargetTime)
		if err != nil {
			return fmt.Sprintf("До следующего будильника осталось %s", formatDurationWords(next.RemainingSec)), true
		}
		lt := t.In(time.Now().Location())
		return fmt.Sprintf("До будильника в %02d:%02d осталось %s", lt.Hour(), lt.Minute(), formatDurationWords(next.RemainingSec)), true
	case "отмени все будильники", "выключи все будильники", "удали все будильники":
		if timers == nil {
			return "Будильники недоступны", true
		}
		n := 0
		for _, it := range alarmItemsOnly(timers.ActiveTimers()) {
			if timers.CancelTimer(it.ID) {
				n++
			}
		}
		if n == 0 {
			return "Активных будильников нет", true
		}
		return "Будильник отменён", true
	case "отмени будильник", "удали будильник", "выключи будильник":
		if timers == nil {
			return "Будильники недоступны", true
		}
		list := alarmItemsOnly(timers.ActiveTimers())
		if len(list) == 0 {
			return "Активных будильников нет", true
		}
		if len(list) > 1 {
			return "Найдено несколько будильников: " + strings.Join(formatAlarmTimeList(list), ", ") + ". Укажите время или скажите «отмени все будильники».", true
		}
		if timers.CancelTimer(list[0].ID) {
			return "Будильник отменён", true
		}
		return "Активных будильников нет", true
	case "какие будильники", "список будильников", "на сколько стоит будильник":
		if timers == nil {
			return "Будильники недоступны", true
		}
		items := alarmItemsOnly(timers.ActiveTimers())
		if len(items) == 0 {
			return "Активных будильников нет", true
		}
		return "Будильники: " + strings.Join(formatAlarmTimeList(items), ", "), true
	}

	if rest, ok := stripLeadingTokens(tokens, "отмени будильник на", "удали будильник на", "выключи будильник на"); ok {
		if h, m, used, cok := parseClockTime(rest); cok && used == len(rest) {
			if timers == nil {
				return "Будильники недоступны", true
			}
			cancelled := 0
			for _, it := range alarmItemsOnly(timers.ActiveTimers()) {
				if t, err := time.Parse(time.RFC3339, it.TargetTime); err == nil && t.Hour() == h && t.Minute() == m {
					if timers.CancelTimer(it.ID) {
						cancelled++
					}
				}
			}
			if cancelled == 0 {
				return fmt.Sprintf("Будильник на %02d:%02d не найден", h, m), true
			}
			return fmt.Sprintf("Будильник на %02d:%02d отменён", h, m), true
		}
	}

	rest, ok := stripLeadingTokens(tokens,
		"поставь будильник на", "установи будильник на", "заведи будильник на", "включи будильник на", "будильник на",
		"поставь будильник", "установи будильник", "заведи будильник", "будильник")
	if !ok {
		return "", false
	}

	if targetDay, dateTag, dateRest, dok := parseLeadingDatePhrase(rest, time.Now()); dok {
		dateRest, _ = stripLeadingTokens(dateRest, "в", "во", "на")
		h, m, idx, cok := parseClockTime(dateRest)
		if !cok || idx != len(dateRest) {
			return "", false
		}
		if timers == nil {
			return "Будильники недоступны", true
		}
		target := time.Date(targetDay.Year(), targetDay.Month(), targetDay.Day(), h, m, 0, 0, targetDay.Location())
		if !target.After(time.Now()) {
			return "Указанное время уже прошло", true
		}
		if timers.SetAlarm(target, "Будильник") == "" {
			return "Не удалось поставить будильник", true
		}
		return fmt.Sprintf("Будильник на %s в %02d:%02d установлен", dateTag, h, m), true
	}

	h, m, idx, cok := parseClockTime(rest)
	if !cok {
		return "", false
	}
	days, dok := parseAlarmWeekdays(rest[idx:])
	if !dok {
		return "", false
	}

	if timers == nil {
		return "Будильники недоступны", true
	}
	if len(days) > 0 {
		if _, err := timers.SetRecurringAlarm("", h, m, days, "", "Будильник"); err != nil {
			return "Не удалось поставить будильник", true
		}
		return fmt.Sprintf("Повторяющийся будильник на %02d:%02d установлен", h, m), true
	}

	now := time.Now()
	target := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, now.Location())
	if !target.After(now) {
		target = target.Add(24 * time.Hour)
	}
	if timers.SetAlarm(target, "Будильник") == "" {
		return "Не удалось поставить будильник", true
	}
	return fmt.Sprintf("Будильник на %02d:%02d установлен", h, m), true
}

func formatRussianDate(t time.Time) string {
	weekdays := [...]string{
		"воскресенье", "понедельник", "вторник", "среда", "четверг", "пятница", "суббота",
	}
	months := [...]string{
		"", "января", "февраля", "марта", "апреля", "мая", "июня",
		"июля", "августа", "сентября", "октября", "ноября", "декабря",
	}
	return fmt.Sprintf("Сегодня %s, %d %s %d года", weekdays[t.Weekday()], t.Day(), months[t.Month()], t.Year())
}

func (c *Coordinator) describeNowPlaying() string {
	c.mu.Lock()
	mp, addon := c.media, c.spotify
	c.mu.Unlock()
	if mp != nil {
		st, meta := mp.GetState()
		if st == media.StatePlaying {
			switch {
			case meta.Artist != "" && meta.Title != "":
				return fmt.Sprintf("Сейчас играет %s — %s", meta.Artist, meta.Title)
			case meta.Title != "":
				return fmt.Sprintf("Сейчас играет %s", meta.Title)
			default:
				return "Сейчас играет аудиопоток"
			}
		}
	}
	if addon != nil {
		if st := addon.State(); st.Status == "playing" {
			return "Сейчас играет Spotify"
		}
	}
	return "Сейчас ничего не играет"
}

func (c *Coordinator) handleLocalBluetoothCommand(normalized string) (string, bool) {
	if normalized == "включи режим сопряжения" || normalized == "режим сопряжения" ||
		normalized == "включи блютуз" || normalized == "включи bluetooth" ||
		normalized == "блютуз" || normalized == "bluetooth" {
		c.mu.Lock()
		bt := c.bluetooth
		btEnabled := c.bluetoothEnabled
		c.mu.Unlock()
		if bt == nil {
			return "Bluetooth не поддерживается на этом устройстве", true
		}
		if !btEnabled {
			return "Bluetooth отключен в настройках устройства", true
		}
		if err := bt.StartPairing(180 * time.Second); err != nil {
			c.lg.Printf("[alice] start pairing failed: %v", err)
			return "Не удалось включить режим сопряжения Bluetooth", true
		}
		return "Включаю режим сопряжения Bluetooth. Колонка готова к подключению.", true
	}

	if normalized == "выключи режим сопряжения" || normalized == "отключи режим сопряжения" ||
		normalized == "отключи сопряжение" || normalized == "выключи сопряжение" {
		c.mu.Lock()
		bt := c.bluetooth
		btEnabled := c.bluetoothEnabled
		c.mu.Unlock()
		if bt == nil {
			return "Bluetooth не поддерживается на этом устройстве", true
		}
		if !btEnabled {
			return "Bluetooth отключен в настройках устройства", true
		}
		if err := bt.StopPairing(); err != nil {
			c.lg.Printf("[alice] stop pairing failed: %v", err)
			return "Не удалось выключить режим сопряжения", true
		}
		return "Режим сопряжения выключен.", true
	}

	if normalized == "статус блютуз" || normalized == "состояние блютуз" ||
		normalized == "статус bluetooth" || normalized == "состояние bluetooth" {
		c.mu.Lock()
		bt := c.bluetooth
		btEnabled := c.bluetoothEnabled
		c.mu.Unlock()
		if bt == nil {
			return "Bluetooth не поддерживается на этом устройстве", true
		}
		if !btEnabled {
			return "Bluetooth отключен в настройках устройства", true
		}
		st, err := bt.GetStatus()
		if err != nil {
			return "Не удалось получить статус Bluetooth", true
		}
		if st.Connected {
			return "Bluetooth включен, устройство подключено", true
		}
		if st.Powered {
			return "Bluetooth включен, подключенных устройств нет", true
		}
		return "Bluetooth выключен", true
	}

	if normalized == "выключи блютуз" || normalized == "выключи bluetooth" ||
		normalized == "отключи блютуз" || normalized == "отключи bluetooth" {
		c.mu.Lock()
		bt := c.bluetooth
		btEnabled := c.bluetoothEnabled
		c.mu.Unlock()
		if bt == nil {
			return "Bluetooth не поддерживается на этом устройстве", true
		}
		if !btEnabled {
			return "Bluetooth отключен в настройках устройства", true
		}
		if err := bt.SetPower(false); err != nil {
			c.lg.Printf("[alice] power off bluetooth failed: %v", err)
			return "Не удалось выключить Bluetooth", true
		}
		return "Bluetooth выключен.", true
	}

	return "", false
}
