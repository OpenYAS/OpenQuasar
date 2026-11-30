package skills

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const DefaultRatesAPIURL = "https://open.er-api.com/v6/latest/USD"

var (
	ErrRatesDisabled       = errors.New("сервис курсов валют отключён")
	ErrUnsupportedCurrency = errors.New("неподдерживаемая валюта")
)

type RatesConfig struct {
	Enabled bool
	APIURL  string
	TTL     time.Duration
}

type RateQuote struct {
	Amount    float64   `json:"amount"`
	From      string    `json:"from"`
	To        string    `json:"to"`
	Result    float64   `json:"result"`
	FetchedAt time.Time `json:"fetched_at"`
	Cached    bool      `json:"cached"`
	Stale     bool      `json:"stale"`
	Warning   string    `json:"warning,omitempty"`
}

type cachedRates struct {
	base      string
	rates     map[string]float64
	fetchedAt time.Time
}

type RatesClient struct {
	mu     sync.Mutex
	cfg    RatesConfig
	http   *http.Client
	nowFn  func() time.Time
	cached *cachedRates
}

func NewRatesClient(cfg RatesConfig) *RatesClient {
	if cfg.APIURL == "" {
		cfg.APIURL = DefaultRatesAPIURL
	}
	if cfg.TTL <= 0 {
		cfg.TTL = time.Hour
	}
	return &RatesClient{
		cfg:   cfg,
		http:  &http.Client{Timeout: 5 * time.Second},
		nowFn: time.Now,
	}
}

func (c *RatesClient) Configure(cfg RatesConfig) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cfg.APIURL == "" {
		cfg.APIURL = DefaultRatesAPIURL
	}
	if cfg.TTL <= 0 {
		cfg.TTL = time.Hour
	}
	if c.cfg.APIURL != cfg.APIURL {
		c.cached = nil
	}
	c.cfg = cfg
}

func (c *RatesClient) SetHTTPClient(cl *http.Client) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cl != nil {
		c.http = cl
	}
}

func (c *RatesClient) fetchTable(ctx context.Context) (cachedRates, bool, error) {
	c.mu.Lock()
	cfg := c.cfg
	cl := c.http
	now := c.nowFn()
	if c.cached != nil && now.Sub(c.cached.fetchedAt) < cfg.TTL && cfg.Enabled {
		cp := cachedRates{base: c.cached.base, fetchedAt: c.cached.fetchedAt, rates: copyRates(c.cached.rates)}
		c.mu.Unlock()
		return cp, false, nil
	}
	var stale *cachedRates
	if c.cached != nil {
		cp := cachedRates{base: c.cached.base, fetchedAt: c.cached.fetchedAt, rates: copyRates(c.cached.rates)}
		stale = &cp
	}
	c.mu.Unlock()

	if !cfg.Enabled {
		return cachedRates{}, false, ErrRatesDisabled
	}
	u, err := url.Parse(cfg.APIURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return cachedRates{}, false, errors.New("некорректный rates_api_url")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		if stale != nil {
			return *stale, true, err
		}
		return cachedRates{}, false, err
	}
	resp, err := cl.Do(req)
	if err != nil {
		if stale != nil {
			return *stale, true, err
		}
		return cachedRates{}, false, fmt.Errorf("курсы валют временно недоступны: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("сервер курсов вернул статус %d", resp.StatusCode)
		if stale != nil {
			return *stale, true, err
		}
		return cachedRates{}, false, err
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSkillHTTPBytes+1))
	if err != nil || len(raw) > maxSkillHTTPBytes {
		err := errors.New("некорректный ответ сервиса курсов")
		if stale != nil {
			return *stale, true, err
		}
		return cachedRates{}, false, err
	}

	var payload struct {
		BaseCode string             `json:"base_code"`
		Rates    map[string]float64 `json:"rates"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || len(payload.Rates) == 0 {
		err := errors.New("ошибка разбора курсов валют")
		if stale != nil {
			return *stale, true, err
		}
		return cachedRates{}, false, err
	}
	base := strings.ToUpper(strings.TrimSpace(payload.BaseCode))
	if base == "" {
		base = "USD"
	}
	rates := copyRates(payload.Rates)
	rates[base] = 1.0
	fresh := cachedRates{base: base, rates: rates, fetchedAt: now}

	c.mu.Lock()
	c.cached = &cachedRates{base: fresh.base, rates: copyRates(fresh.rates), fetchedAt: fresh.fetchedAt}
	c.mu.Unlock()
	return fresh, false, nil
}

func (c *RatesClient) Convert(ctx context.Context, amount float64, fromRaw, toRaw string) (RateQuote, error) {
	if amount <= 0 {
		return RateQuote{}, errInvalidExpression
	}
	from := CanonicalCurrency(fromRaw)
	to := CanonicalCurrency(toRaw)
	if from == "" || to == "" {
		return RateQuote{}, ErrUnsupportedCurrency
	}

	table, stale, fetchErr := c.fetchTable(ctx)
	if fetchErr != nil && !stale {
		return RateQuote{}, fetchErr
	}
	rFrom, okFrom := table.rates[from]
	rTo, okTo := table.rates[to]
	if !okFrom || !okTo || rFrom <= 0 {
		return RateQuote{}, fmt.Errorf("%w: %s/%s", ErrUnsupportedCurrency, from, to)
	}
	res := (amount / rFrom) * rTo
	q := RateQuote{
		Amount:    amount,
		From:      from,
		To:        to,
		Result:    res,
		FetchedAt: table.fetchedAt,
		Stale:     stale,
		Cached:    stale,
	}
	if stale && fetchErr != nil {
		q.Warning = fmt.Sprintf("курс может быть устаревшим (%v)", fetchErr)
	}
	return q, nil
}

func copyRates(m map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(m))
	for k, v := range m {
		out[strings.ToUpper(k)] = v
	}
	return out
}

func CanonicalCurrency(tok string) string {
	switch strings.ToLower(strings.TrimSpace(tok)) {
	case "usd", "доллар", "доллара", "долларов":
		return "USD"
	case "eur", "евро":
		return "EUR"
	case "rub", "rur", "руб", "рубль", "рубля", "рублей", "рублях":
		return "RUB"
	case "cny", "юань", "юаня", "юаней":
		return "CNY"
	case "gbp", "фунт", "фунта", "фунтов":
		return "GBP"
	case "try", "лира", "лиры", "лир":
		return "TRY"
	case "kzt", "тенге":
		return "KZT"
	case "jpy", "иена", "иены", "иен":
		return "JPY"
	default:
		return ""
	}
}
