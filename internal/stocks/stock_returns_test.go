package stocks

import (
	"encoding/json"
	"math"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"dashboard/internal/shared"
	"dashboard/internal/testutil"
)

// tradingDays lists the weekdays from from to to (inclusive) except closed.
func tradingDays(t *testing.T, from, to string, closed ...string) []string {
	t.Helper()
	d, err := time.Parse(shared.DateLayout, from)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for ; d.Format(shared.DateLayout) <= to; d = d.AddDate(0, 0, 1) {
		date := d.Format(shared.DateLayout)
		if d.Weekday() != time.Saturday && d.Weekday() != time.Sunday && !slices.Contains(closed, date) {
			out = append(out, date)
		}
	}
	return out
}

// risingCloses gives each date a distinct close, 100 on the first and one more per trading day.
func risingCloses(dates []string) []dailyClose {
	out := make([]dailyClose, len(dates))
	for i, d := range dates {
		out[i] = dailyClose{date: d, close: 100 + float64(i)}
	}
	return out
}

// expectBases checks each period's base date (or no return: "") and its change on closes.
func expectBases(t *testing.T, closes []dailyClose, want map[string]string) {
	t.Helper()
	got, err := periodReturns("X", closes)
	if err != nil {
		t.Fatal(err)
	}
	closeOf := map[string]float64{}
	for _, c := range closes {
		closeOf[c.date] = c.close
	}
	last := closes[len(closes)-1]
	if got.Date == nil || *got.Date != last.date || got.Close == nil || *got.Close != last.close {
		t.Fatalf("as of = %v %v, want %s %v", got.Date, got.Close, last.date, last.close)
	}
	for _, p := range returnPeriods {
		r, ok := got.Returns[p.id]
		if !ok {
			t.Fatalf("%s missing from returns", p.id)
		}
		if want[p.id] == "" {
			if r != nil {
				t.Errorf("%s = %+v, want none", p.id, *r)
			}
			continue
		}
		if r == nil {
			t.Errorf("%s = none, want base %s", p.id, want[p.id])
			continue
		}
		change := last.close/closeOf[want[p.id]] - 1
		if r.From != want[p.id] || math.Abs(r.Change-change) > 1e-12 {
			t.Errorf("%s = %+v, want base %s change %v", p.id, *r, want[p.id], change)
		}
	}
}

func TestMonthsBefore(t *testing.T) {
	for _, tc := range []struct {
		from string
		n    int
		want string
	}{
		{"2026-11-27", 1, "2026-10-27"},
		{"2026-01-15", 1, "2025-12-15"},
		{"2026-03-31", 1, "2026-02-28"}, // shorter month: its last day, not 03-03
		{"2028-03-31", 1, "2028-02-29"},
		{"2026-08-31", 6, "2026-02-28"},
		{"2026-05-31", 3, "2026-02-28"},
		{"2028-02-29", 12, "2027-02-28"},
		{"2026-12-31", 12, "2025-12-31"},
	} {
		d, _ := time.Parse(shared.DateLayout, tc.from)
		if got := monthsBefore(d, tc.n).Format(shared.DateLayout); got != tc.want {
			t.Errorf("monthsBefore(%s, %d) = %s, want %s", tc.from, tc.n, got, tc.want)
		}
	}
}

// TestPeriodReturnsMarketCalendars: the base is the close on the target date or the trading day
// before it, read from each market's own series, so the same as-of date gets different bases.
func TestPeriodReturnsMarketCalendars(t *testing.T) {
	// NYSE: Thanksgiving 2025-11-27 and 2026-11-26 closed, open on 2025-12-31.
	us := tradingDays(t, "2025-06-02", "2026-11-27",
		"2025-07-04", "2025-09-01", "2025-11-27", "2025-12-25", "2026-01-01", "2026-01-19", "2026-02-16",
		"2026-04-03", "2026-05-25", "2026-06-19", "2026-07-03", "2026-09-07", "2026-11-26")
	expectBases(t, risingCloses(us), map[string]string{
		"1d":  "2026-11-25", // target Thanksgiving: the day before
		"1w":  "2026-11-20", // target is a trading day: that day
		"1m":  "2026-10-27",
		"3m":  "2026-08-27",
		"6m":  "2026-05-27",
		"1y":  "2025-11-26", // target Thanksgiving 2025
		"ytd": "2025-12-31",
	})

	// KRX: open on 2026-11-26, closed on the year's last day 2025-12-31 and on Chuseok 2026-09-24~25.
	kr := tradingDays(t, "2025-06-02", "2026-11-27",
		"2025-06-03", "2025-06-06", "2025-08-15", "2025-10-03", "2025-10-06", "2025-10-07", "2025-10-08",
		"2025-10-09", "2025-12-25", "2025-12-31", "2026-01-01", "2026-02-16", "2026-02-17", "2026-02-18",
		"2026-03-02", "2026-05-01", "2026-05-05", "2026-05-25", "2026-06-03", "2026-08-17", "2026-09-24",
		"2026-09-25", "2026-10-05", "2026-10-09", "2026-12-25")
	expectBases(t, risingCloses(kr), map[string]string{
		"1d":  "2026-11-26",
		"1w":  "2026-11-20",
		"1m":  "2026-10-27",
		"3m":  "2026-08-27",
		"6m":  "2026-05-27",
		"1y":  "2025-11-27",
		"ytd": "2025-12-30", // KRX year-end holiday
	})

	// As of Monday 2026-10-26: the weekend and Chuseok push the bases back.
	upTo := slices.IndexFunc(kr, func(d string) bool { return d > "2026-10-26" })
	expectBases(t, risingCloses(kr[:upTo]), map[string]string{
		"1d":  "2026-10-23", // target Sunday: Friday
		"1w":  "2026-10-19",
		"1m":  "2026-09-23", // target Saturday 09-26 after Chuseok 09-24~25
		"3m":  "2026-07-24", // target Sunday 07-26
		"6m":  "2026-04-24", // target Sunday 04-26
		"1y":  "2025-10-24", // target Sunday 2025-10-26
		"ytd": "2025-12-30",
	})
}

// TestPeriodReturnsShortSeries: a period whose target is before the first stored close has no return,
// never a zero; a target on the first close itself is still covered.
func TestPeriodReturnsShortSeries(t *testing.T) {
	// Listed 2026-08-27, exactly the 3-month target of 2026-11-27.
	expectBases(t, risingCloses(tradingDays(t, "2026-08-27", "2026-11-27")), map[string]string{
		"1d": "2026-11-26", "1w": "2026-11-20", "1m": "2026-10-27", "3m": "2026-08-27",
	})
	// One trading day later: 3 months is not covered any more.
	expectBases(t, risingCloses(tradingDays(t, "2026-08-28", "2026-11-27")), map[string]string{
		"1d": "2026-11-26", "1w": "2026-11-20", "1m": "2026-10-27",
	})
	// A single close: nothing to compare with.
	expectBases(t, risingCloses([]string{"2026-11-27"}), map[string]string{})

	got, err := periodReturns("X", nil)
	if err != nil || got.Date != nil || got.Close != nil || len(got.Returns) != len(returnPeriods) {
		t.Fatalf("no closes = %+v, %v", got, err)
	}
	for id, r := range got.Returns {
		if r != nil {
			t.Errorf("no closes: %s = %+v", id, *r)
		}
	}
}

// TestStockReturnsRoute: rows follow the watchlist order, each market is measured on its own stored
// series (including the base before the longest target), and a symbol without candles has no values.
func TestStockReturnsRoute(t *testing.T) {
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["AAPL","005930","000660"]`), http.StatusNoContent)

	insert := func(symbol string, dates []string) {
		candles := make([]gradeCandle, len(dates))
		for i, c := range risingCloses(dates) {
			candles[i] = gradeCandle{date: c.date, high: c.close, close: c.close}
		}
		insertCandles(t, s, symbol, candles)
	}
	// US closed on Thanksgiving 2025-11-27, so the 1-year base is the 2025-11-26 close before the target.
	insert("AAPL", tradingDays(t, "2025-11-20", "2026-11-27", "2025-11-27", "2026-11-26"))
	insert("005930", tradingDays(t, "2026-06-15", "2026-11-27"))
	// An index series under a watched symbol's name stays out of the stock rows.
	if _, err := s.db.Exec(`INSERT INTO stock_daily_candles (kind, symbol, date, open, high, low, close, volume)
		VALUES ('index', '005930', '2026-11-30', 1, 1, 1, 1, 0)`); err != nil {
		t.Fatal(err)
	}

	var rows []StockReturns
	if err := json.Unmarshal([]byte(testutil.Body(t, h, http.MethodGet, "/api/stocks/returns", "", http.StatusOK)), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[0].Symbol != "AAPL" || rows[1].Symbol != "005930" || rows[2].Symbol != "000660" {
		t.Fatalf("rows = %+v", rows)
	}
	base := func(row StockReturns, id string) string {
		if r := row.Returns[id]; r != nil {
			return r.From
		}
		return ""
	}
	if *rows[0].Date != "2026-11-27" || base(rows[0], "1d") != "2026-11-25" || base(rows[0], "1y") != "2025-11-26" ||
		base(rows[0], "ytd") != "2025-12-31" {
		t.Errorf("AAPL = %+v", rows[0])
	}
	if *rows[1].Date != "2026-11-27" || base(rows[1], "1d") != "2026-11-26" || base(rows[1], "3m") != "2026-08-27" ||
		base(rows[1], "6m") != "" || base(rows[1], "ytd") != "" {
		t.Errorf("005930 = %+v", rows[1])
	}
	if rows[2].Date != nil || rows[2].Close != nil || len(rows[2].Returns) != len(returnPeriods) || rows[2].Returns["1d"] != nil {
		t.Errorf("000660 = %+v", rows[2])
	}
}
