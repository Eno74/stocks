package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"stocks/internal/shared"
	"stocks/internal/stocks"
	"stocks/internal/store"
)

// fakeChart is a Yahoo chart answer of bars dated at Seoul midnight.
func fakeChart(dates []time.Time, open, close []float64) []byte {
	ts := make([]int64, len(dates))
	for i, d := range dates {
		ts[i] = d.Unix()
	}
	quote := map[string]any{"open": open, "high": close, "low": close, "close": close, "volume": make([]float64, len(dates))}
	body, _ := json.Marshal(map[string]any{"chart": map[string]any{"result": []any{map[string]any{"timestamp": ts,
		"indicators": map[string]any{"quote": []any{quote}, "adjclose": []any{map[string]any{"adjclose": close}}}}}}})
	return body
}

// The command makes a KOSPI 200 tracker's stand-in from the KOSPI 200's month ends on the KOSPI's daily
// moves with its stored distributions, and a cash ETF's from the policy rate, up to the session before
// each one's stored history starts again. It writes them to its file only: the database stays byte for
// byte as it was, so the engine's reads of it see no stand-in. A backtest given the file names the
// stand-ins in its summary. Every symbol, price and index level is made up.
func TestRunSynthetic(t *testing.T) {
	// The KOSPI on the weekdays from 2020-10 to 2021-07; the KOSPI 200 at each month's first day.
	var days []time.Time
	var kOpen, kClose []float64
	for d := time.Date(2020, 10, 1, 0, 0, 0, 0, shared.Seoul); d.Before(time.Date(2021, 8, 1, 0, 0, 0, 0, shared.Seoul)); d = d.AddDate(0, 0, 1) {
		if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
			continue
		}
		i := float64(len(days))
		c := 3_000 * (1 + 0.001*i) * (1 + 0.03*math.Sin(i/7))
		days = append(days, d)
		kOpen, kClose = append(kOpen, c*0.998), append(kClose, c)
	}
	var months []time.Time
	var mClose []float64
	for d := time.Date(2020, 9, 1, 0, 0, 0, 0, shared.Seoul); d.Year() < 2021 || d.Month() < 8; d = d.AddDate(0, 1, 0) {
		months = append(months, d)
		mClose = append(mClose, 400+7*math.Sin(float64(len(months))))
	}
	month := map[string]float64{}
	for i, m := range months {
		month[m.Format("2006-01")] = mClose[i]
	}
	kospi := map[string]float64{}
	for i, d := range days {
		kospi[d.Format(shared.DateLayout)] = kClose[i]
	}
	yahoo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v8/finance/chart/^KS11" && r.URL.Query().Get("interval") == "1d":
			_, _ = w.Write(fakeChart(days, kOpen, kClose))
		case r.URL.Path == "/v8/finance/chart/^KS200" && r.URL.Query().Get("interval") == "1mo":
			_, _ = w.Write(fakeChart(months, mClose, mClose))
		default:
			http.NotFound(w, r)
		}
	}))
	defer yahoo.Close()
	t.Setenv("YAHOO_BASE_URL", yahoo.URL)

	// 9X0001 has a stored island in early January, then nothing until 2021-03-02, and a distribution in
	// the gap; 9X0002 starts on 2021-02-01.
	dir := t.TempDir()
	src := filepath.Join(dir, "stocks.db")
	db, err := store.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range days {
		date := d.Format(shared.DateLayout)
		island := date >= "2021-01-04" && date <= "2021-01-08"
		if island || date >= "2021-03-02" {
			p := 40_000 * kospi[date] / 3_000
			if _, err := db.Exec(`INSERT INTO stock_yahoo_candles (symbol, date, open, high, low, close, adj_close, volume)
				VALUES ('9X0001', ?, ?, ?, ?, ?, ?, 1)`, date, p, p, p, p, p*0.9); err != nil {
				t.Fatal(err)
			}
		}
		if date >= "2021-02-01" {
			if _, err := db.Exec(`INSERT INTO stock_yahoo_candles (symbol, date, open, high, low, close, adj_close, volume)
				VALUES ('9X0002', ?, 100000, 100000, 100000, 100000, 90000, 1)`, date); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := db.Exec(`INSERT INTO stock_dividends (symbol, date, amount) VALUES ('9X0001', '2021-02-15', 50)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	sum := func() [32]byte {
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		return sha256.Sum256(b)
	}
	before := sum()

	file := filepath.Join(dir, "synthetic.csv")
	var out bytes.Buffer
	args := []string{"-db", src, "-out", file, "-from", "2020-12-01", "-kospi200", "9X0001", "-rate", "9X0002"}
	if err := runSynthetic(args, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if err := runSynthetic(args, &out); err == nil || !strings.Contains(err.Error(), "new file") {
		t.Fatalf("a second run over the same file: %v", err)
	}
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(f).ReadAll()
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	type row struct{ open, close, adj float64 }
	got := map[string]map[string]row{}
	first, last := map[string]string{}, map[string]string{}
	for _, r := range rows[1:] {
		var v [3]float64
		for k := range v {
			v[k], _ = strconv.ParseFloat(r[2+k], 64)
		}
		if got[r[0]] == nil {
			got[r[0]], first[r[0]] = map[string]row{}, r[1]
		}
		got[r[0]][r[1]], last[r[0]] = row{v[0], v[1], v[2]}, r[1]
	}
	for symbol, span := range map[string][2]string{"9X0001": {"2020-12-01", "2021-03-01"}, "9X0002": {"2020-12-01", "2021-01-29"}} {
		if first[symbol] != span[0] || last[symbol] != span[1] {
			t.Errorf("%s stands in from %s to %s, want %s to %s", symbol, first[symbol], last[symbol], span[0], span[1])
		}
	}
	near := func(a, b float64) bool { return math.Abs(a/b-1) < 1e-6 }
	x := got["9X0001"]
	// The months between move as the KOSPI 200 did; the cutover's month as the KOSPI did, and the last
	// session joins the stored close of the cutover.
	for _, m := range [][4]string{{"2020-12-31", "2021-01-29", "2020-12", "2021-01"}, {"2021-01-29", "2021-02-26", "2021-01", "2021-02"}} {
		if want := month[m[3]] / month[m[2]]; !near(x[m[1]].close/x[m[0]].close, want) {
			t.Errorf("%s moves %v, the KOSPI 200 %v", m[3], x[m[1]].close/x[m[0]].close, want)
		}
	}
	if want := kospi["2021-03-01"] / kospi["2021-03-02"] * 40_000 * kospi["2021-03-02"] / 3_000; !near(x["2021-03-01"].close, want) {
		t.Errorf("the session before the cutover closes at %v, want %v", x["2021-03-01"].close, want)
	}
	// The total return carries the distribution of 2021-02-15.
	if want := (x["2021-02-15"].close + 50) / x["2021-02-12"].close; !near(x["2021-02-15"].adj/x["2021-02-12"].adj, want) {
		t.Errorf("the total return across the distribution is %v, want %v", x["2021-02-15"].adj/x["2021-02-12"].adj, want)
	}
	// The cash ETF accrues the policy rate of 2021 (0.50%) a calendar day.
	c := got["9X0002"]
	if want := math.Pow(1+0.005/365, 25); !near(c["2021-01-29"].adj/c["2021-01-04"].adj, want) || c["2021-01-04"].open != c["2021-01-04"].close {
		t.Errorf("the cash ETF grows %v, want %v; open %v close %v", c["2021-01-29"].adj/c["2021-01-04"].adj, want,
			c["2021-01-04"].open, c["2021-01-04"].close)
	}

	// Nothing reached the store, so the engine's reads have the gap as stored.
	if sum() != before {
		t.Fatal("the command changed the database file")
	}
	ro, err := sql.Open("sqlite", "file:"+src+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	daily, err := tradingDaily(stocks.New(ro, stocks.Brokers{}))(context.Background(), []string{"9X0001", "9X0002"}, "")
	if err != nil {
		t.Fatal(err)
	}
	for symbol, closes := range daily {
		for _, cl := range closes {
			stored := cl.Date >= "2021-02-01"
			if symbol == "9X0001" {
				stored = cl.Date >= "2021-03-02" || cl.Date >= "2021-01-04" && cl.Date <= "2021-01-08"
			}
			if !stored {
				t.Fatalf("the engine reads a close of %s on %s", symbol, cl.Date)
			}
		}
	}
	if len(daily["9X0001"]) == 0 || len(daily["9X0002"]) == 0 {
		t.Fatal("the engine reads no stored close")
	}

	// A backtest given the file names the stand-ins; one without it does not.
	for name, value := range map[string]string{"STOCKS_TRADING_SLEEVES": "", "STOCKS_TRADING_CASH_SYMBOL": "9X0002",
		"STOCKS_TRADING_MOMENTUM_SYMBOLS": "9X0001", "STOCKS_TRADING_MOMENTUM_FILTER": "", "STOCKS_TRADING_MOMENTUM_MA_MONTHS": "",
		"STOCKS_TRADING_MOMENTUM_CREDIT_CUT": ""} {
		t.Setenv(name, value)
	}
	for name, stand := range map[string]bool{"with": true, "without": false} {
		args := []string{"-db", src, "-out", filepath.Join(dir, name+".db"), "-strategy", "momentum", "-from", "2021-01-04",
			"-to", "2021-07-30", "-benchmark", "-"}
		if stand {
			args = append(args, "-synthetic", file)
		}
		out.Reset()
		if err := runStrategyBacktest(args, &out); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out.String())
		}
		text := out.String()
		for _, want := range []string{"STAND-IN PRICES", "  9X0001 2020-12-01..2021-03-01, 41 of the run's 150 trading days, 5 stored bars given way",
			"  9X0002 2020-12-01..2021-01-29, 20 of the run's 150 trading days, 0 stored bars given way"} {
			if strings.Contains(text, want) != stand {
				t.Errorf("%s the file, the output has %q %v:\n%s", name, want, !stand, text)
			}
		}
	}
	if sum() != before {
		t.Fatal("a backtest changed the database file")
	}
}
