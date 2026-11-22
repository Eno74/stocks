package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fredSeries renders FRED observations for every day of the last 400 days; value gets the days before
// the last one. Every seventh day is "." (no value), as FRED marks holidays.
func fredSeries(end time.Time, value func(daysBack int) float64) string {
	var obs []string
	for back := 400; back >= 0; back-- {
		v := fmt.Sprint(value(back))
		if back%7 == 3 {
			v = "."
		}
		obs = append(obs, fmt.Sprintf(`{"realtime_start":"x","realtime_end":"x","date":%q,"value":%q}`,
			end.AddDate(0, 0, -back).Format(time.DateOnly), v))
	}
	return `{"units":"lin","count":401,"observations":[` + strings.Join(obs, ",") + `]}`
}

func TestMarketWeather(t *testing.T) {
	end := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	now := time.Date(2026, 11, 22, 8, 0, 0, 0, seoul)
	bodies := map[string]string{
		// Inverted curve: risk.
		"T10Y2Y": fredSeries(end, func(int) float64 { return -0.12 }),
		// 3.5% spread: calm.
		"BAMLH0A0HYM2": fredSeries(end, func(int) float64 { return 3.5 }),
		// VIX 28: risk.
		"VIXCLS": fredSeries(end, func(back int) float64 { return 28 - float64(back)/100 }),
		// 10-year at 4.0 after 3.6 a month ago: +0.4, below the 0.5 rise.
		"DGS10": fredSeries(end, func(back int) float64 {
			if back < 30 {
				return 4.0
			}
			return 3.6
		}),
	}
	var mu sync.Mutex
	calls := map[string]int{}
	redirected := false
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected = true }))
	defer elsewhere.Close()
	fred := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		mu.Lock()
		calls[q.Get("series_id")]++
		body, ok := bodies[q.Get("series_id")]
		mu.Unlock()
		if r.URL.Path != "/fred/series/observations" || q.Get("api_key") != "fred-test-key" || q.Get("file_type") != "json" ||
			len(q.Get("observation_start")) != len("2025-10-18") {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if !ok {
			http.Redirect(w, r, elsewhere.URL+r.URL.RequestURI(), http.StatusFound)
			return
		}
		w.Write([]byte(body))
	}))
	defer fred.Close()

	s, h := newTestServer(t, t.TempDir()+"/d.db")
	enableStocks(t, s)
	get := func() (MarketWeather, string) {
		t.Helper()
		rec := do(h, http.MethodGet, "/api/stocks/market-weather", "")
		expect(t, rec, http.StatusOK)
		var got MarketWeather
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got, rec.Body.String()
	}

	t.Setenv("FRED_API_KEY", "")
	s.weather = newWeatherCollector(s.db)
	if got, _ := get(); got.Status != "unconfigured" || got.Weather != nil || len(got.Signals) != 4 || got.Signals[0].Value != nil {
		t.Fatalf("unconfigured = %+v", got)
	}

	t.Setenv("FRED_API_KEY", "fred-test-key")
	t.Setenv("FRED_BASE_URL", fred.URL)
	s.weather = newWeatherCollector(s.db)
	if got, _ := get(); got.Status != "pending" || got.Weather != nil {
		t.Fatalf("before the first run = %+v", got)
	}
	if !s.weather.collect(context.Background(), now) {
		t.Fatal("collect failed")
	}
	got, raw := get()
	if got.Status != "ok" || got.Weather == nil || *got.Weather != "rain" || got.Risks != 2 {
		t.Fatalf("weather = %+v, want rain with 2 risks", got)
	}
	if strings.Contains(raw, "fred-test-key") {
		t.Fatal("key in the response")
	}
	byID := map[string]MarketWeatherSignal{}
	for _, sig := range got.Signals {
		byID[sig.ID] = sig
	}
	curve, us10y, vix := byID["curve"], byID["us10y"], byID["vix"]
	if curve.Series != "T10Y2Y" || *curve.Value != -0.12 || *curve.Date != "2026-11-20" || !*curve.Risk {
		t.Errorf("curve = %+v", curve)
	}
	if !near(us10y.Change, 0.4) || *us10y.Risk || us10y.Threshold != 0.5 {
		t.Errorf("us10y = %+v", us10y)
	}
	if *byID["highYield"].Risk || !*vix.Risk {
		t.Errorf("high yield %+v, vix %+v", byID["highYield"], vix)
	}
	// 92 days of history minus the "." days, oldest first.
	if n := len(vix.History); n < 75 || n > 80 || vix.History[0].Date < "2026-08-20" || vix.History[n-1].Date != "2026-11-20" {
		t.Errorf("history: %d points, %v .. %v", n, vix.History[0], vix.History[n-1])
	}

	// A fresh store is not fetched again.
	if !s.weather.collect(context.Background(), now.Add(time.Hour)) || calls["DGS10"] != 1 {
		t.Fatalf("fresh series fetched again: %v", calls)
	}

	// A day later the 10-year jumps to +0.6: three risks. VIX answers with a redirect, which is
	// refused: that series keeps its stored value and the status shows the failure.
	mu.Lock()
	bodies["DGS10"] = fredSeries(end.AddDate(0, 0, 1), func(back int) float64 {
		if back < 30 {
			return 4.2
		}
		return 3.6
	})
	delete(bodies, "VIXCLS")
	mu.Unlock()
	later := now.AddDate(0, 0, 1)
	t.Setenv("FRED_BASE_URL", fred.URL)
	if s.weather.collect(context.Background(), later) {
		t.Fatal("collect with a redirect succeeded")
	}
	if redirected {
		t.Fatal("redirect followed")
	}
	got, _ = get()
	if got.Status != "failed" || *got.Weather != "rain" || got.Risks != 3 {
		t.Fatalf("after failure = %+v", got)
	}
}

// A value FRED would never send means the format changed: the series is not stored. A huge value would
// otherwise overflow the change to +Inf and break the JSON answer.
func TestMarketWeatherRejectsBadValue(t *testing.T) {
	value := ""
	fred := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"observations":[{"date":"2026-11-19","value":"1"},{"date":"2026-11-20","value":%q}]}`, value)
	}))
	defer fred.Close()
	t.Setenv("FRED_API_KEY", "k")
	t.Setenv("FRED_BASE_URL", fred.URL)
	s, _ := newTestServer(t, t.TempDir()+"/d.db")
	c := newWeatherCollector(s.db)
	now := time.Date(2026, 11, 22, 8, 0, 0, 0, seoul)
	for _, value = range []string{"n/a", "NaN", "+Inf", "1e308"} {
		if _, err := c.fetch(context.Background(), "VIXCLS", now); err == nil {
			t.Errorf("value %q accepted", value)
		}
	}
}
