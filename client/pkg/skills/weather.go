package skills

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"
)

const (
	DefaultWeatherAPIURL = "https://api.open-meteo.com/v1/forecast"
	maxSkillHTTPBytes    = 256 * 1024
)

var (
	ErrWeatherDisabled = errors.New("навык погоды отключён")
	ErrCoordsMissing   = errors.New("координаты для прогноза погоды не заданы")
)

type WeatherConfig struct {
	Enabled   bool
	City      string
	Latitude  float64
	Longitude float64
	HasCoords bool
	APIURL    string
	TTL       time.Duration
}

type WeatherReport struct {
	City        string    `json:"city,omitempty"`
	TempC       float64   `json:"temperature_c"`
	ApparentC   float64   `json:"apparent_c"`
	WindKMH     float64   `json:"wind_kmh"`
	WeatherCode int       `json:"weather_code"`
	ConditionRU string    `json:"condition_ru"`
	FetchedAt   time.Time `json:"fetched_at"`
	Cached      bool      `json:"cached"`
	Stale       bool      `json:"stale"`
	Warning     string    `json:"warning,omitempty"`
}

type WeatherClient struct {
	mu     sync.Mutex
	cfg    WeatherConfig
	http   *http.Client
	nowFn  func() time.Time
	cached *WeatherReport
}

func NewWeatherClient(cfg WeatherConfig) *WeatherClient {
	if cfg.APIURL == "" {
		cfg.APIURL = DefaultWeatherAPIURL
	}
	if cfg.TTL <= 0 {
		cfg.TTL = 15 * time.Minute
	}
	return &WeatherClient{
		cfg:   cfg,
		http:  &http.Client{Timeout: 5 * time.Second},
		nowFn: time.Now,
	}
}

func (c *WeatherClient) Configure(cfg WeatherConfig) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cfg.APIURL == "" {
		cfg.APIURL = DefaultWeatherAPIURL
	}
	if cfg.TTL <= 0 {
		cfg.TTL = 15 * time.Minute
	}
	if c.cfg.Latitude != cfg.Latitude || c.cfg.Longitude != cfg.Longitude || c.cfg.APIURL != cfg.APIURL {
		c.cached = nil
	}
	c.cfg = cfg
}

func (c *WeatherClient) Config() WeatherConfig {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg
}

func (c *WeatherClient) SetHTTPClient(cl *http.Client) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cl != nil {
		c.http = cl
	}
}

func (c *WeatherClient) FetchCurrent(ctx context.Context) (WeatherReport, error) {
	c.mu.Lock()
	cfg := c.cfg
	cl := c.http
	now := c.nowFn()
	if c.cached != nil && now.Sub(c.cached.FetchedAt) < cfg.TTL && cfg.Enabled && cfg.HasCoords {
		rep := *c.cached
		rep.Cached = true
		rep.Stale = false
		c.mu.Unlock()
		return rep, nil
	}
	var stale *WeatherReport
	if c.cached != nil {
		cp := *c.cached
		stale = &cp
	}
	c.mu.Unlock()

	if !cfg.Enabled {
		return WeatherReport{}, ErrWeatherDisabled
	}
	if !cfg.HasCoords {
		return WeatherReport{}, ErrCoordsMissing
	}
	u, err := url.Parse(cfg.APIURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return WeatherReport{}, fmt.Errorf("некорректный weather_api_url")
	}
	q := u.Query()
	q.Set("latitude", fmt.Sprintf("%.4f", cfg.Latitude))
	q.Set("longitude", fmt.Sprintf("%.4f", cfg.Longitude))
	q.Set("current", "temperature_2m,apparent_temperature,wind_speed_10m,weather_code")
	q.Set("timezone", "auto")
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return c.staleOrErr(stale, err)
	}
	req.Header.Set("User-Agent", "OpenQuasar-Skills/1.0")
	resp, err := cl.Do(req)
	if err != nil {
		return c.staleOrErr(stale, fmt.Errorf("погода временно недоступна: %w", err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return c.staleOrErr(stale, fmt.Errorf("сервер погоды вернул статус %d", resp.StatusCode))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSkillHTTPBytes+1))
	if err != nil || len(raw) > maxSkillHTTPBytes {
		return c.staleOrErr(stale, errors.New("некорректный ответ сервиса погоды"))
	}

	var payload struct {
		Current struct {
			Temperature2m       float64 `json:"temperature_2m"`
			ApparentTemperature float64 `json:"apparent_temperature"`
			WindSpeed10m        float64 `json:"wind_speed_10m"`
			WeatherCode         int     `json:"weather_code"`
		} `json:"current"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return c.staleOrErr(stale, errors.New("ошибка разбора прогноза погоды"))
	}

	rep := WeatherReport{
		City:        cfg.City,
		TempC:       payload.Current.Temperature2m,
		ApparentC:   payload.Current.ApparentTemperature,
		WindKMH:     payload.Current.WindSpeed10m,
		WeatherCode: payload.Current.WeatherCode,
		ConditionRU: describeWMOCodeRU(payload.Current.WeatherCode),
		FetchedAt:   now,
	}

	c.mu.Lock()
	cp := rep
	c.cached = &cp
	c.mu.Unlock()
	return rep, nil
}

func (c *WeatherClient) staleOrErr(stale *WeatherReport, cause error) (WeatherReport, error) {
	if stale != nil {
		stale.Cached = true
		stale.Stale = true
		stale.Warning = fmt.Sprintf("данные устарели (%v)", cause)
		return *stale, nil
	}
	return WeatherReport{}, cause
}

func (r WeatherReport) FormatRussianSpeech() string {
	place := ""
	if r.City != "" {
		place = "в городе " + r.City + " "
	}
	msg := fmt.Sprintf("Сейчас %s%s, %.0f градусов (ощущается как %.0f), ветер %.0f км/ч.",
		place, r.ConditionRU, r.TempC, r.ApparentC, r.WindKMH)
	if r.Stale {
		msg += " Внимание: использованы сохранённые данные, актуальный прогноз сейчас недоступен."
	}
	return msg
}

func describeWMOCodeRU(code int) string {
	switch code {
	case 0:
		return "ясно"
	case 1, 2:
		return "малооблачно"
	case 3:
		return "пасмурно"
	case 45, 48:
		return "туман"
	case 51, 53, 55, 56, 57:
		return "морось"
	case 61, 63, 65, 80, 81, 82:
		return "дождь"
	case 66, 67:
		return "ледяной дождь"
	case 71, 73, 75, 77, 85, 86:
		return "снег"
	case 95, 96, 99:
		return "гроза"
	default:
		return "облачно"
	}
}
