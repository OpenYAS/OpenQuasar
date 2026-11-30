package skills

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"openquasar/sdk/plugin"
)

// Plugin implements built-in local & network-optional skills (weather,
// calculator/unit converter, currency rates, shopping list, notes, custom phrases).
type Plugin struct {
	mu      sync.RWMutex
	weather *WeatherClient
	rates   *RatesClient
	store   *StateStore

	latSet bool
	lonSet bool
}

var (
	_ plugin.Plugin       = (*Plugin)(nil)
	_ plugin.Configurable = (*Plugin)(nil)
)

func NewPlugin(statePath string) *Plugin {
	return &Plugin{
		weather: NewWeatherClient(WeatherConfig{Enabled: false, TTL: 15 * time.Minute}),
		rates:   NewRatesClient(RatesConfig{Enabled: false, TTL: time.Hour}),
		store:   NewStateStore(statePath),
	}
}

func (p *Plugin) ID() string      { return "skills" }
func (p *Plugin) Name() string    { return "OpenQuasar Built-in Skills" }
func (p *Plugin) Version() string { return "1.0.0" }

func (p *Plugin) Weather() *WeatherClient { return p.weather }
func (p *Plugin) Rates() *RatesClient     { return p.rates }
func (p *Plugin) Store() *StateStore      { return p.store }

func (p *Plugin) Init(_ context.Context, env plugin.Environment) error {
	env.RegisterCommand("skills.status", func(_ context.Context, _ json.RawMessage) (json.RawMessage, error) {
		return json.Marshal(p.StatusSnapshot())
	})

	env.RegisterCommand("skills.weather", func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
		rep, err := p.weather.FetchCurrent(ctx)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{
			"weather": rep,
			"reply":   rep.FormatRussianSpeech(),
		})
	})

	env.RegisterCommand("skills.calc", func(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Expression string `json:"expression"`
		}
		if err := json.Unmarshal(params, &req); err != nil || strings.TrimSpace(req.Expression) == "" {
			return nil, errors.New("skills.calc requires expression")
		}
		res, err := EvalExpression(req.Expression)
		if err != nil {
			return nil, err
		}
		formatted := FormatCalcNumber(res)
		return json.Marshal(map[string]any{
			"expression": req.Expression,
			"result":     res,
			"formatted":  formatted,
			"reply":      "Получится " + formatted,
		})
	})

	env.RegisterCommand("skills.convert", func(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Value float64 `json:"value"`
			From  string  `json:"from"`
			To    string  `json:"to"`
		}
		if err := json.Unmarshal(params, &req); err != nil || req.From == "" || req.To == "" {
			return nil, errors.New("skills.convert requires value, from, to")
		}
		out, label, err := ConvertUnits(req.Value, req.From, req.To)
		if err != nil {
			return nil, err
		}
		formatted := FormatCalcNumber(out)
		return json.Marshal(map[string]any{
			"value":     req.Value,
			"from":      req.From,
			"to":        req.To,
			"result":    out,
			"formatted": formatted + " " + label,
			"reply":     fmt.Sprintf("%s %s — это %s %s", FormatCalcNumber(req.Value), req.From, formatted, label),
		})
	})

	env.RegisterCommand("skills.rates", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		req := struct {
			Amount float64 `json:"amount"`
			From   string  `json:"from"`
			To     string  `json:"to"`
		}{Amount: 1, From: "USD", To: "RUB"}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, err
			}
			if req.Amount <= 0 {
				req.Amount = 1
			}
			if req.From == "" {
				req.From = "USD"
			}
			if req.To == "" {
				req.To = "RUB"
			}
		}
		quote, err := p.rates.Convert(ctx, req.Amount, req.From, req.To)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{
			"quote": quote,
			"reply": formatRateSpeech(quote),
		})
	})

	env.RegisterCommand("skills.shopping", func(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Action  string `json:"action"`
			ID      string `json:"id,omitempty"`
			Text    string `json:"text,omitempty"`
			Checked bool   `json:"checked,omitempty"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, err
			}
		}
		switch req.Action {
		case "", "list":
			return json.Marshal(map[string]any{"items": p.store.ListShopping()})
		case "add":
			it, err := p.store.AddShopping(req.Text)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{"item": it, "items": p.store.ListShopping()})
		case "remove":
			q := req.ID
			if q == "" {
				q = req.Text
			}
			ok, err := p.store.RemoveShoppingByQuery(q)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{"removed": ok, "items": p.store.ListShopping()})
		case "toggle":
			it, ok, err := p.store.ToggleShopping(req.ID, req.Checked)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{"updated": ok, "item": it, "items": p.store.ListShopping()})
		case "clear":
			if err := p.store.ClearShopping(); err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{"items": p.store.ListShopping()})
		default:
			return nil, fmt.Errorf("unknown skills.shopping action %q", req.Action)
		}
	})

	env.RegisterCommand("skills.notes", func(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Action string `json:"action"`
			ID     string `json:"id,omitempty"`
			Text   string `json:"text,omitempty"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, err
			}
		}
		switch req.Action {
		case "", "list":
			return json.Marshal(map[string]any{"notes": p.store.ListNotes()})
		case "add":
			it, err := p.store.AddNote(req.Text)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{"note": it, "notes": p.store.ListNotes()})
		case "remove":
			q := req.ID
			if q == "" {
				q = req.Text
			}
			ok, err := p.store.RemoveNoteByQuery(q)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{"removed": ok, "notes": p.store.ListNotes()})
		default:
			return nil, fmt.Errorf("unknown skills.notes action %q", req.Action)
		}
	})

	env.RegisterCommand("skills.phrases", func(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Action string `json:"action"`
			Phrase string `json:"phrase,omitempty"`
			Reply  string `json:"reply,omitempty"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, err
			}
		}
		switch req.Action {
		case "", "list":
			return json.Marshal(map[string]any{"phrases": p.store.ListPhrases()})
		case "set", "add":
			entry, err := p.store.SetPhrase(req.Phrase, req.Reply)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{"phrase": entry, "phrases": p.store.ListPhrases()})
		case "remove":
			ok, err := p.store.RemovePhrase(req.Phrase)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{"removed": ok, "phrases": p.store.ListPhrases()})
		default:
			return nil, fmt.Errorf("unknown skills.phrases action %q", req.Action)
		}
	})

	return nil
}

func (p *Plugin) Start(_ context.Context) error { return nil }
func (p *Plugin) Stop() error                   { return nil }

func (p *Plugin) StatusSnapshot() map[string]any {
	wCfg := p.weather.Config()
	return map[string]any{
		"weather": map[string]any{
			"enabled":    wCfg.Enabled,
			"city":       wCfg.City,
			"has_coords": wCfg.HasCoords,
		},
		"shopping_count": len(p.store.ListShopping()),
		"notes_count":    len(p.store.ListNotes()),
		"phrases_count":  len(p.store.ListPhrases()),
		"shopping":       p.store.ListShopping(),
		"notes":          p.store.ListNotes(),
		"phrases":        p.store.ListPhrases(),
	}
}

func (p *Plugin) Settings() []plugin.Setting {
	minLat, maxLat := -90.0, 90.0
	minLon, maxLon := -180.0, 180.0
	return []plugin.Setting{
		{ID: "weather_enabled", Type: plugin.Boolean, Default: false, Runtime: true, Description: "Enable explicit Open-Meteo weather skill (requires coordinates)"},
		{ID: "weather_city", Type: plugin.String, Default: "", Runtime: true, Description: "City label announced in weather replies"},
		{ID: "weather_latitude", Type: plugin.Float, Default: 0.0, MinFloat: &minLat, MaxFloat: &maxLat, Runtime: true, Description: "Latitude for weather forecast"},
		{ID: "weather_longitude", Type: plugin.Float, Default: 0.0, MinFloat: &minLon, MaxFloat: &maxLon, Runtime: true, Description: "Longitude for weather forecast"},
		plugin.IntSetting("weather_ttl_minutes", "Weather cache TTL in minutes", 15, 1, 180),
		{ID: "weather_api_url", Type: plugin.String, Default: DefaultWeatherAPIURL, Runtime: true, Description: "Weather forecast API endpoint (Open-Meteo compatible)"},
		{ID: "rates_enabled", Type: plugin.Boolean, Default: false, Runtime: true, Description: "Enable currency exchange rates skill"},
		plugin.IntSetting("rates_ttl_minutes", "Currency exchange rate cache TTL in minutes", 60, 1, 1440),
		{ID: "rates_api_url", Type: plugin.String, Default: DefaultRatesAPIURL, Runtime: true, Description: "Currency rates JSON API endpoint"},
	}
}

func (p *Plugin) ApplySetting(id string, value json.RawMessage) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	wCfg := p.weather.Config()
	p.rates.mu.Lock()
	rCfg := p.rates.cfg
	p.rates.mu.Unlock()

	switch id {
	case "weather_enabled":
		var b bool
		if err := json.Unmarshal(value, &b); err != nil {
			return err
		}
		wCfg.Enabled = b
		p.weather.Configure(wCfg)
	case "weather_city":
		var s string
		if err := json.Unmarshal(value, &s); err != nil {
			return err
		}
		wCfg.City = strings.TrimSpace(s)
		p.weather.Configure(wCfg)
	case "weather_latitude":
		var v float64
		if err := json.Unmarshal(value, &v); err != nil || math.IsNaN(v) || v < -90 || v > 90 {
			return errors.New("invalid weather_latitude")
		}
		wCfg.Latitude = v
		if v != 0 || wCfg.City != "" || p.lonSet {
			p.latSet = true
		}
		wCfg.HasCoords = p.latSet || p.lonSet || wCfg.Latitude != 0 || wCfg.Longitude != 0
		p.weather.Configure(wCfg)
	case "weather_longitude":
		var v float64
		if err := json.Unmarshal(value, &v); err != nil || math.IsNaN(v) || v < -180 || v > 180 {
			return errors.New("invalid weather_longitude")
		}
		wCfg.Longitude = v
		if v != 0 || wCfg.City != "" || p.latSet {
			p.lonSet = true
		}
		wCfg.HasCoords = p.latSet || p.lonSet || wCfg.Latitude != 0 || wCfg.Longitude != 0
		p.weather.Configure(wCfg)
	case "weather_ttl_minutes":
		var mins int
		if err := json.Unmarshal(value, &mins); err != nil || mins < 1 {
			return errors.New("invalid weather_ttl_minutes")
		}
		wCfg.TTL = time.Duration(mins) * time.Minute
		p.weather.Configure(wCfg)
	case "weather_api_url":
		var s string
		if err := json.Unmarshal(value, &s); err != nil {
			return err
		}
		wCfg.APIURL = strings.TrimSpace(s)
		p.weather.Configure(wCfg)
	case "rates_enabled":
		var b bool
		if err := json.Unmarshal(value, &b); err != nil {
			return err
		}
		rCfg.Enabled = b
		p.rates.Configure(rCfg)
	case "rates_ttl_minutes":
		var mins int
		if err := json.Unmarshal(value, &mins); err != nil || mins < 1 {
			return errors.New("invalid rates_ttl_minutes")
		}
		rCfg.TTL = time.Duration(mins) * time.Minute
		p.rates.Configure(rCfg)
	case "rates_api_url":
		var s string
		if err := json.Unmarshal(value, &s); err != nil {
			return err
		}
		rCfg.APIURL = strings.TrimSpace(s)
		p.rates.Configure(rCfg)
	}
	return nil
}

// HandleVoiceQuery processes dynamic natural-language Russian queries for
// custom user phrases, weather, calculator, unit conversion, exchange rates,
// shopping list, and personal notes.
func (p *Plugin) HandleVoiceQuery(ctx context.Context, text string) (string, bool, error) {
	// ASR transcripts often end in a sentence mark. Leave decimal
	// separators inside expressions available to the calculator.
	norm := strings.TrimRight(normalizeSkillPhrase(text), "., ")
	if norm == "" {
		return "", false, nil
	}

	if reply, ok := p.store.MatchPhrase(norm); ok {
		return reply, true, nil
	}

	// Custom phrase voice definition: "когда я скажу <phrase> отвечай <reply>"
	if strings.HasPrefix(norm, "когда я скажу ") {
		rest := strings.TrimPrefix(strings.TrimSpace(text), "когда я скажу ")
		restLower := strings.ToLower(rest)
		if idx := strings.Index(restLower, " отвечай "); idx > 0 {
			phrase := rest[:idx]
			reply := rest[idx+len(" отвечай "):]
			if _, err := p.store.SetPhrase(phrase, reply); err != nil {
				return err.Error(), true, nil
			}
			return "Запомнила пользовательскую фразу", true, nil
		}
	}

	// Shopping list
	if norm == "список покупок" || norm == "что в списке покупок" || norm == "покажи список покупок" || norm == "что купить" {
		items := p.store.ListShopping()
		if len(items) == 0 {
			return "Список покупок пуст", true, nil
		}
		names := make([]string, 0, len(items))
		for _, it := range items {
			names = append(names, it.Text)
		}
		return "В списке покупок: " + strings.Join(names, ", "), true, nil
	}
	if norm == "очисти список покупок" || norm == "удали весь список покупок" {
		if err := p.store.ClearShopping(); err != nil {
			return "Не удалось очистить список покупок", true, nil
		}
		return "Список покупок очищен", true, nil
	}
	for _, pfx := range []string{"добавь в список покупок ", "в список покупок ", "запиши в список покупок ", "добавь купить "} {
		if strings.HasPrefix(norm, pfx) {
			item := strings.TrimSpace(strings.TrimPrefix(norm, pfx))
			added, err := p.store.AddShopping(item)
			if err != nil {
				return err.Error(), true, nil
			}
			return fmt.Sprintf("Добавила %s в список покупок", added.Text), true, nil
		}
	}
	if strings.HasPrefix(norm, "добавь ") && strings.HasSuffix(norm, " в список покупок") {
		item := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(norm, "добавь "), " в список покупок"))
		added, err := p.store.AddShopping(item)
		if err != nil {
			return err.Error(), true, nil
		}
		return fmt.Sprintf("Добавила %s в список покупок", added.Text), true, nil
	}
	for _, pfx := range []string{"удали из списка покупок ", "убери из списка покупок ", "вычеркни из списка покупок "} {
		if strings.HasPrefix(norm, pfx) {
			item := strings.TrimSpace(strings.TrimPrefix(norm, pfx))
			removed, err := p.store.RemoveShoppingByQuery(item)
			if err != nil || !removed {
				return fmt.Sprintf("Не нашла «%s» в списке покупок", item), true, nil
			}
			return fmt.Sprintf("Убрала %s из списка покупок", item), true, nil
		}
	}

	// Notes
	if norm == "список заметок" || norm == "какие заметки" || norm == "мои заметки" || norm == "покажи заметки" {
		notes := p.store.ListNotes()
		if len(notes) == 0 {
			return "Сохранённых заметок пока нет", true, nil
		}
		texts := make([]string, 0, len(notes))
		for _, n := range notes {
			texts = append(texts, n.Text)
		}
		return "Ваши заметки: " + strings.Join(texts, "; "), true, nil
	}
	for _, pfx := range []string{"запиши заметку ", "добавь заметку ", "сделай заметку ", "новая заметка "} {
		if strings.HasPrefix(norm, pfx) {
			body := strings.TrimSpace(strings.TrimPrefix(norm, pfx))
			added, err := p.store.AddNote(body)
			if err != nil {
				return err.Error(), true, nil
			}
			return fmt.Sprintf("Заметка сохранена: %s", added.Text), true, nil
		}
	}
	if strings.HasPrefix(norm, "удали заметку ") {
		q := strings.TrimSpace(strings.TrimPrefix(norm, "удали заметку "))
		removed, err := p.store.RemoveNoteByQuery(q)
		if err != nil || !removed {
			return "Заметка не найдена", true, nil
		}
		return "Заметка удалена", true, nil
	}

	// Weather
	if norm == "погода" || norm == "какая погода" || norm == "какая сейчас погода" || norm == "прогноз погоды" || norm == "сколько градусов на улице" {
		rep, err := p.weather.FetchCurrent(ctx)
		if err != nil {
			return err.Error(), true, nil
		}
		return rep.FormatRussianSpeech(), true, nil
	}

	// Unit conversion: "переведи 10 км в мили", "конвертируй 25 цельсия в фаренгейт"
	for _, pfx := range []string{"переведи ", "конвертируй "} {
		if strings.HasPrefix(norm, pfx) {
			if msg, ok := handleConvertPhrase(strings.TrimSpace(strings.TrimPrefix(norm, pfx))); ok {
				return msg, true, nil
			}
		}
	}

	// Exchange rates: "курс доллара", "курс евро", "сколько стоит 100 долларов в рублях"
	if reply, ok := p.handleRatesPhrase(ctx, norm); ok {
		return reply, true, nil
	}

	// Calculator: "посчитай ...", "сколько будет ...", "вычисли ..."
	for _, pfx := range []string{"посчитай ", "сколько будет ", "вычисли "} {
		if strings.HasPrefix(norm, pfx) {
			expr := strings.TrimSpace(strings.TrimPrefix(norm, pfx))
			val, err := EvalExpression(expr)
			if err != nil {
				return err.Error(), true, nil
			}
			return "Получится " + FormatCalcNumber(val), true, nil
		}
	}

	return "", false, nil
}

func handleConvertPhrase(body string) (string, bool) {
	fields := strings.Fields(strings.ReplaceAll(body, ",", "."))
	if len(fields) != 4 || fields[2] != "в" {
		return "", false
	}
	val, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return "", false
	}
	out, label, err := ConvertUnits(val, fields[1], fields[3])
	if err != nil {
		if errors.Is(err, errIncompatibleUnits) || errors.Is(err, errInvalidExpression) {
			return err.Error(), true
		}
		return "", false
	}
	return fmt.Sprintf("%s %s — это %s %s", FormatCalcNumber(val), fields[1], FormatCalcNumber(out), label), true
}

func (p *Plugin) handleRatesPhrase(ctx context.Context, norm string) (string, bool) {
	if strings.HasPrefix(norm, "курс ") {
		curTok := strings.TrimSpace(strings.TrimPrefix(norm, "курс "))
		cur := CanonicalCurrency(curTok)
		if cur == "" {
			return "", false
		}
		quote, err := p.rates.Convert(ctx, 1, cur, "RUB")
		if err != nil {
			return err.Error(), true
		}
		return formatRateSpeech(quote), true
	}
	if strings.HasPrefix(norm, "сколько стоит ") || strings.HasPrefix(norm, "сколько стоят ") {
		rest := strings.TrimPrefix(norm, "сколько стоит ")
		rest = strings.TrimPrefix(rest, "сколько стоят ")
		fields := strings.Fields(strings.ReplaceAll(rest, ",", "."))
		if len(fields) >= 2 {
			amount := 1.0
			idx := 0
			if n, err := strconv.ParseFloat(fields[0], 64); err == nil {
				amount = n
				idx = 1
			}
			if idx < len(fields) {
				from := CanonicalCurrency(fields[idx])
				to := "RUB"
				if idx+2 < len(fields) && fields[idx+1] == "в" {
					if c := CanonicalCurrency(fields[idx+2]); c != "" {
						to = c
					}
				}
				if from != "" {
					quote, err := p.rates.Convert(ctx, amount, from, to)
					if err != nil {
						return err.Error(), true
					}
					return formatRateSpeech(quote), true
				}
			}
		}
	}
	return "", false
}

func formatRateSpeech(q RateQuote) string {
	msg := fmt.Sprintf("%s %s — это %.2f %s", FormatCalcNumber(q.Amount), q.From, q.Result, q.To)
	if q.Stale {
		msg += " (использованы сохранённые данные, обновление сейчас недоступно)"
	}
	return msg
}

func normalizeSkillPhrase(text string) string {
	text = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(text)), "ё", "е")
	var out strings.Builder
	space := false
	for _, r := range text {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '+' || r == '-' || r == '*' || r == '/' || r == '%' || r == '^' || r == '(' || r == ')' || r == '.' || r == ',':
			out.WriteRune(r)
			space = false
		case unicode.IsSpace(r):
			if out.Len() > 0 && !space {
				out.WriteByte(' ')
				space = true
			}
		default:
			if out.Len() > 0 && !space {
				out.WriteByte(' ')
				space = true
			}
		}
	}
	return strings.TrimSpace(out.String())
}
