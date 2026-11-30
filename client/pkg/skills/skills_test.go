package skills

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestEvalExpressionAndConversions(t *testing.T) {
	cases := []struct {
		expr string
		want float64
	}{
		{"2 + 2 * 2", 6},
		{"(15 + 5) * 3 - 4", 56},
		{"10 плюс 5,5", 15.5},
		{"два плюс два", 4},
		{"(двадцать пять минус пять) * два", 40},
		{"25 процентов от 400", 100},
		{"2 ^ 10", 1024},
	}
	for _, tc := range cases {
		got, err := EvalExpression(tc.expr)
		if err != nil {
			t.Fatalf("EvalExpression(%q): %v", tc.expr, err)
		}
		if got != tc.want {
			t.Fatalf("EvalExpression(%q) = %v, want %v", tc.expr, got, tc.want)
		}
	}

	if _, err := EvalExpression("10 / 0"); err == nil {
		t.Fatal("expected division by zero error")
	}
	if _, err := EvalExpression("os.RemoveAll(\"/\")"); err == nil {
		t.Fatal("expected shell/identifier rejection")
	}

	miles, lbl, err := ConvertUnits(10, "км", "мили")
	if err != nil {
		t.Fatalf("ConvertUnits km->mi: %v", err)
	}
	if lbl == "" || miles < 6.21 || miles > 6.22 {
		t.Fatalf("unexpected conversion result: %v %s", miles, lbl)
	}

	f, _, err := ConvertUnits(0, "c", "f")
	if err != nil || f != 32 {
		t.Fatalf("expected 0C == 32F, got %v err=%v", f, err)
	}
	if _, _, err := ConvertUnits(5, "кг", "км"); err == nil {
		t.Fatal("expected incompatible units error")
	}
}

func TestWeatherClientTTLCacheAndStaleFallback(t *testing.T) {
	var hits atomic.Int32
	var failMode atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if failMode.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"current": map[string]any{
				"temperature_2m":       18.4,
				"apparent_temperature": 17.0,
				"wind_speed_10m":       11.2,
				"weather_code":         1,
			},
		})
	}))
	defer srv.Close()

	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	cl := NewWeatherClient(WeatherConfig{
		Enabled:   true,
		City:      "Москва",
		Latitude:  55.75,
		Longitude: 37.61,
		HasCoords: true,
		APIURL:    srv.URL,
		TTL:       10 * time.Minute,
	})
	cl.nowFn = func() time.Time { return now }

	// Disabled or missing coords must fail cleanly without network call.
	noCoords := NewWeatherClient(WeatherConfig{Enabled: true, APIURL: srv.URL})
	if _, err := noCoords.FetchCurrent(context.Background()); err == nil || hits.Load() != 0 {
		t.Fatalf("expected missing coords rejection without HTTP hit, hits=%d err=%v", hits.Load(), err)
	}

	rep, err := cl.FetchCurrent(context.Background())
	if err != nil {
		t.Fatalf("FetchCurrent: %v", err)
	}
	if rep.Cached || rep.Stale || hits.Load() != 1 || rep.ConditionRU != "малооблачно" {
		t.Fatalf("unexpected fresh weather report: %+v hits=%d", rep, hits.Load())
	}

	// Within TTL: must reuse cache cleanly.
	now = now.Add(5 * time.Minute)
	rep2, err := cl.FetchCurrent(context.Background())
	if err != nil || !rep2.Cached || rep2.Stale || hits.Load() != 1 {
		t.Fatalf("expected cached hit without upstream request, got %+v hits=%d err=%v", rep2, hits.Load(), err)
	}

	// Expired TTL + server failure: returns explicit stale warning.
	failMode.Store(true)
	now = now.Add(15 * time.Minute)
	rep3, err := cl.FetchCurrent(context.Background())
	if err != nil || !rep3.Stale || rep3.Warning == "" {
		t.Fatalf("expected stale fallback report on upstream error, got %+v err=%v", rep3, err)
	}
}

func TestRatesAndVoiceSkillsAndPersistence(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"base_code": "USD",
			"rates": map[string]float64{
				"USD": 1,
				"EUR": 0.9,
				"RUB": 100,
			},
		})
	}))
	defer srv.Close()

	statePath := filepath.Join(t.TempDir(), "skills_state.json")
	p := NewPlugin(statePath)
	if err := p.ApplySetting("rates_enabled", json.RawMessage(`true`)); err != nil {
		t.Fatal(err)
	}
	rawURL, _ := json.Marshal(srv.URL)
	if err := p.ApplySetting("rates_api_url", rawURL); err != nil {
		t.Fatal(err)
	}

	reply, handled, err := p.HandleVoiceQuery(context.Background(), "курс доллара")
	if err != nil || !handled || !strings.Contains(reply, "100.00 RUB") {
		t.Fatalf("unexpected rates reply: %q handled=%v err=%v", reply, handled, err)
	}

	// Shopping list & persistence reload check
	if r, ok, _ := p.HandleVoiceQuery(context.Background(), "добавь молоко в список покупок"); !ok || !strings.Contains(r, "молоко") {
		t.Fatalf("shopping add failed: %q %v", r, ok)
	}
	if r, ok, _ := p.HandleVoiceQuery(context.Background(), "запиши заметку проверить фильтры"); !ok || !strings.Contains(r, "проверить фильтры") {
		t.Fatalf("note add failed: %q %v", r, ok)
	}
	if r, ok, _ := p.HandleVoiceQuery(context.Background(), "когда я скажу статус ночи отвечай работаю автономно"); !ok {
		t.Fatalf("custom phrase add failed: %q", r)
	}

	reloaded := NewPlugin(statePath)
	if items := reloaded.Store().ListShopping(); len(items) != 1 || items[0].Text != "молоко" {
		t.Fatalf("expected persisted shopping item after reload, got %+v", items)
	}
	if r, ok, _ := reloaded.HandleVoiceQuery(context.Background(), "статус ночи"); !ok || r != "работаю автономно" {
		t.Fatalf("expected persisted custom phrase reply, got %q ok=%v", r, ok)
	}
	if r, ok, _ := reloaded.HandleVoiceQuery(context.Background(), "посчитай (12 + 8) * 5"); !ok || r != "Получится 100" {
		t.Fatalf("calc voice reply failed: %q ok=%v", r, ok)
	}
	if r, ok, _ := reloaded.HandleVoiceQuery(context.Background(), "переведи 1000 метров в километры"); !ok || !strings.Contains(r, "1 км") {
		t.Fatalf("unit convert voice reply failed: %q ok=%v", r, ok)
	}
}
