package trading

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"stocks/internal/shared"
	"stocks/internal/store"
)

// Every symbol, price, distribution and report here is made up.

// madeUpSymbol is a made-up symbol of market whose price starts near base and drifts by step a day.
type madeUpSymbol struct {
	symbol, market string
	base, step     float64
}

// madeUpData has a weekday bar of each symbol from first to last (market-local dates) on a fixed wavy
// path, its total-return close a little above the close.
func madeUpData(t *testing.T, first, last string, symbols ...madeUpSymbol) BacktestData {
	t.Helper()
	data := BacktestData{Prices: map[string]PriceHistory{}, Daily: map[string][]Close{}}
	for k, m := range symbols {
		loc, currency := shared.Seoul, "KRW"
		if m.market == "US" {
			loc, currency = shared.NewYork, "USD"
		}
		d0, err := time.ParseInLocation(shared.DateLayout, first, loc)
		if err != nil {
			t.Fatal(err)
		}
		d1, _ := time.ParseInLocation(shared.DateLayout, last, loc)
		ph := PriceHistory{Market: m.market, Currency: currency}
		i := 0
		for d := d0; !d.After(d1); d = d.AddDate(0, 0, 1) {
			if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
				continue
			}
			i++
			p := m.base * (1 + m.step*float64(i)) * (1 + 0.08*math.Sin(float64(i)/float64(9+4*k)))
			date := d.Format(shared.DateLayout)
			ph.Bars = append(ph.Bars, Bar{Date: date, Open: p * 0.997, Close: p})
			data.Daily[m.symbol] = append(data.Daily[m.symbol], Close{Date: date, Close: p * (1 + 0.0001*float64(i))})
		}
		data.Prices[m.symbol] = ph
	}
	return data
}

// judged are the stocks sleeve's candidates of mixData.
var judged = []string{"9B0005", "9B0006", "BJUS"}

// mixData is a made-up history for the five kinds of sleeves: an accumulated ETF, a cash ETF, two
// momentum candidates, a US stock with quarterly reports that beat, and three graded stocks (two
// domestic, one US) whose grades swing on periods of their own, with an adverse filing, the results
// releases of one and an announced release date.
func mixData(t *testing.T) BacktestData {
	data := madeUpData(t, "2021-06-01", "2023-12-29",
		madeUpSymbol{"9B0001", "KR", 20_000, 0.0006}, madeUpSymbol{"9B0002", "KR", 100_000, 0.0001},
		madeUpSymbol{"9B0003", "KR", 30_000, 0.0009}, madeUpSymbol{"9B0004", "KR", 15_000, -0.0002},
		madeUpSymbol{"BTUS", "US", 20, 0.0004}, madeUpSymbol{"9B0005", "KR", 8_000, 0.0005},
		madeUpSymbol{"9B0006", "KR", 12_000, 0.0003}, madeUpSymbol{"BJUS", "US", 15, 0.0002})
	data.Grades, data.Filings = map[string][]Grade{}, map[string]FilingCover{}
	for k, symbol := range judged {
		for i, bar := range data.Prices[symbol].Bars {
			wave := math.Sin(float64(i) / float64(23+11*k))
			data.Grades[symbol] = append(data.Grades[symbol], Grade{Date: bar.Date, Grade: int(math.Round(2 * wave)), Score: 0.5 + 0.5*wave})
		}
		data.Filings[symbol] = FilingCover{From: "2021-06-01", Company: true}
	}
	data.Notices = []Notice{{"9B0005", "2023-03-20", NoticeOffering}, {"BJUS", "2023-09-05", NoticeEarningsDue}}
	for _, date := range []string{"2022-02-10", "2022-05-12", "2022-08-11", "2022-11-10", "2023-02-09", "2023-05-11", "2023-08-10", "2023-11-09"} {
		data.Notices = append(data.Notices, Notice{"9B0006", date, NoticeEarnings})
	}
	data.Dividends = []Dividend{{"9B0001", "2023-04-27", 150}, {"9B0001", "2023-10-27", 150}, {"BTUS", "2023-06-15", 0.2}}
	// A high-yield spread that swings across the credit rule's level of 5 on the US weekdays.
	for i, bar := range data.Prices["BTUS"].Bars {
		data.HighYield = append(data.HighYield, Observation{Date: bar.Date, Value: 4 + 1.6*math.Sin(float64(i)/37)})
	}
	// Estimates stored the day before each release.
	before := func(date string) time.Time {
		d, _ := time.ParseInLocation(shared.DateLayout, date, shared.NewYork)
		return d.Add(-7 * time.Hour)
	}
	data.Earnings = []Earnings{
		{Symbol: "BTUS", Date: "2023-01-25", Timing: "post", Estimate: 1, EstimateAt: before("2023-01-25"), EPS: 1.2},
		{Symbol: "BTUS", Date: "2023-04-25", Timing: "pre", Estimate: 1, EstimateAt: before("2023-04-25"), EPS: 1.1},
		{Symbol: "BTUS", Date: "2023-07-25", Timing: "", Estimate: 1, EstimateAt: before("2023-07-25"), EPS: 1.3},
		{Symbol: "BTUS", Date: "2023-10-25", Timing: "post", Estimate: 1, EstimateAt: before("2023-10-25"), EPS: 0.9},
	}
	return data
}

// spied records every snapshot its strategy decides on.
type spied struct {
	Strategy
	seen *[]Snapshot
}

func (s spied) Decide(snap Snapshot) Decision {
	*s.seen = append(*s.seen, snap)
	return s.Strategy.Decide(snap)
}

func mixSleeves(wrap func(Strategy) Strategy) []Sleeve {
	return []Sleeve{
		{ID: "dca", Weight: 0.55, PositionWeight: 1, Strategy: wrap(Accumulate{Symbol: "9B0001", Day: 1, Months: 12})},
		{ID: "cash", Weight: 0.15, PositionWeight: 1, Sweep: true, Strategy: wrap(Park{Symbol: "9B0002"})},
		{ID: "momentum", Weight: 0.15, PositionWeight: 1,
			Strategy: wrap(DualMomentum{Candidates: []string{"9B0003", "9B0004"}, Cash: "9B0002", Months: 12, Top: 1,
				Credit: CreditRule{Cut: 0.5, Level: 5, Rise: 1}})},
		{ID: "drift", Weight: 0.05, PositionWeight: 0.2, Strategy: wrap(EarningsDrift{Candidates: []string{"BTUS"}, Hold: 20, Entry: 2})},
		{ID: "stocks", Weight: 0.10, PositionWeight: 0.25,
			Strategy: wrap(Stocks{Candidates: judged, Max: 2, MinGrade: 1, VetoDays: 30, Before: 7, After: 3})},
	}
}

func mixConfig(sleeves []Sleeve) BacktestConfig {
	return BacktestConfig{Sleeves: sleeves, Capital: 5_000_000, From: "2023-01-02", To: "2023-12-29", USDKRW: 1_300,
		Benchmark: "9B0001", Costs: Costs{FeeKR: 0.00015, FeeUS: 0.001, SellTaxKR: 0.002, DividendTax: 0.154,
			TaxFree: map[string]bool{"9B0001": true, "9B0002": true, "9B0003": true, "9B0004": true}}}
}

func backtestLedger(t *testing.T) *Ledger {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "backtest.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	// As the backtest command does: the ledger file is scratch.
	if _, err := db.Exec(`PRAGMA synchronous = OFF`); err != nil {
		t.Fatal(err)
	}
	return NewLedger(db)
}

// closedBy reports whether market's regular session of date had closed at now.
func closedBy(market, date string, now time.Time) bool {
	loc, close := shared.Seoul, 15*time.Hour+30*time.Minute
	if market == "US" {
		loc, close = shared.NewYork, 16*time.Hour
	}
	d, _ := time.ParseInLocation(shared.DateLayout, date, loc)
	return !now.Before(d.Add(close))
}

// A strategy never sees what was not known at its tick: total-return closes of sessions that had not
// closed, a price other than today's open or a settled close, a report not yet out, a session after
// today, a grade of a day either market had not closed, a filing of today or later, or an announced
// release date.
func TestBacktestSeesNoFuture(t *testing.T) {
	data := mixData(t)
	var seen []Snapshot
	cfg := mixConfig(mixSleeves(func(s Strategy) Strategy { return spied{s, &seen} }))
	l := backtestLedger(t)
	res, err := Backtest(context.Background(), l, cfg, data)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range res.Sleeves {
		if s.Orders == 0 {
			t.Errorf("sleeve %s placed no order: the run does not exercise it", s.ID)
		}
	}
	if len(seen) < 5*400 {
		t.Fatalf("%d snapshots, want a run of every sleeve at each of about 500 ticks", len(seen))
	}
	graded, noticed, spread := 0, 0, 0
	for _, s := range seen {
		if n := len(s.HighYield); n > 0 {
			spread++
			if last := s.HighYield[n-1].Date; storedFrom(last).After(s.Now) {
				t.Fatalf("at %v the high-yield spread of %s, before the server stored it", s.Now, last)
			}
		}
		for symbol, grades := range s.Grades {
			graded++
			if last := grades[len(grades)-1]; !closedBy("KR", last.Date, s.Now) || !closedBy("US", last.Date, s.Now) {
				t.Fatalf("at %v %s's grade of %s, before both markets closed that day", s.Now, symbol, last.Date)
			}
		}
		for _, n := range s.Notices {
			noticed++
			loc := shared.Seoul
			if data.Prices[n.Symbol].Market == "US" {
				loc = shared.NewYork
			}
			if n.Kind == NoticeEarningsDue || n.Date >= s.Now.In(loc).Format(shared.DateLayout) {
				t.Fatalf("at %v the %s notice of %s dated %s is seen", s.Now, n.Kind, n.Symbol, n.Date)
			}
		}
		for symbol, c := range s.Filings {
			if !c.ReadAt.Equal(s.Now) || !c.Company || c.From != "2021-06-01" {
				t.Fatalf("at %v the filings of %s are %+v", s.Now, symbol, c)
			}
		}
		for symbol, closes := range s.Daily {
			market := data.Prices[symbol].Market
			if last := closes[len(closes)-1]; !closedBy(market, last.Date, s.Now) {
				t.Fatalf("at %v %s's close of %s, before its session closed", s.Now, symbol, last.Date)
			}
		}
		for symbol, q := range s.Quotes {
			ph := data.Prices[symbol]
			loc := shared.Seoul
			if ph.Market == "US" {
				loc = shared.NewYork
			}
			date := q.At.In(loc).Format(shared.DateLayout)
			var bar Bar
			for _, b := range ph.Bars {
				if b.Date == date {
					bar = b
				}
			}
			switch {
			case q.At.After(s.Now):
				t.Fatalf("at %v a quote of %s from %v", s.Now, symbol, q.At)
			case q.At.Equal(s.Now) && q.Price != bar.Open:
				t.Fatalf("at %v %s quoted %v, not the open %v", s.Now, symbol, q.Price, bar.Open)
			case !q.At.Equal(s.Now) && (q.Price != bar.Close || !closedBy(ph.Market, date, s.Now)):
				t.Fatalf("at %v %s quoted %v of %s, not a settled close", s.Now, symbol, q.Price, date)
			}
		}
		if len(s.Grades) != len(judged) || len(s.Filings) != len(judged) {
			t.Fatalf("at %v grades of %d symbols and filings of %d", s.Now, len(s.Grades), len(s.Filings))
		}
		for _, r := range s.Earnings {
			d, _ := time.ParseInLocation(shared.DateLayout, r.Date, shared.NewYork)
			out := map[string]time.Time{"pre": d, "post": d.Add(16 * time.Hour), "": d.AddDate(0, 0, 1)}[r.Timing]
			if s.Now.Before(out) {
				t.Fatalf("at %v the report of %s (%s) is seen", s.Now, r.Date, r.Timing)
			}
		}
		for market, loc := range map[string]*time.Location{"KR": shared.Seoul, "US": shared.NewYork} {
			local := s.Now.In(loc)
			for i := 1; i <= 3; i++ {
				if day := time.Date(local.Year(), local.Month(), local.Day()+i, 0, 0, 0, 0, loc); s.Calendar(market, day) {
					t.Fatalf("at %v the calendar shows the %s session of %v", s.Now, market, day)
				}
			}
		}
	}
	if graded == 0 || noticed == 0 || spread == 0 {
		t.Fatalf("%d grades, %d notices and %d spreads were seen: the run does not exercise them", graded, noticed, spread)
	}
}

// The credit rule cuts the momentum picks' buys at the month ends whose spread was under stress, and
// the run names those month ends.
func TestBacktestCreditRule(t *testing.T) {
	l := backtestLedger(t)
	res, err := Backtest(context.Background(), l, mixConfig(mixSleeves(func(s Strategy) Strategy { return s })), mixData(t))
	if err != nil {
		t.Fatal(err)
	}
	c := res.Credit
	if c == nil || len(c.Stressed) == 0 || len(c.Stressed) == 12 || len(c.Unread) != 0 || c.FirstReading != "2021-06-01" {
		t.Fatalf("credit = %+v, want some of the twelve month ends under stress, each read", c)
	}
	rows, err := l.db.Query(`SELECT evidence FROM trade_signals WHERE sleeve = 'momentum'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	stressed := map[float64]bool{}
	for _, d := range c.Stressed {
		day, _ := time.Parse(shared.DateLayout, d)
		stressed[float64(day.Year()*10000+int(day.Month())*100+day.Day())] = true
	}
	n := 0
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var ev map[string]float64
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			t.Fatal(err)
		}
		if want := stressed[ev["month_end"]]; (ev["hy_stress"] == 1) != want {
			t.Fatalf("a signal of the month end %v has hy_stress %v", ev["month_end"], ev["hy_stress"])
		}
		n++
	}
	if n == 0 {
		t.Fatal("the momentum sleeve gave no signal")
	}
}

// ledgerBefore dumps the ledger rows written before the Seoul date cut, every table in its own order.
func ledgerBefore(t *testing.T, l *Ledger, cut string) []string {
	t.Helper()
	at, _ := time.ParseInLocation(shared.DateLayout, cut, shared.Seoul)
	ms := at.UnixMilli()
	var out []string
	for _, q := range []struct {
		query string
		arg   any
	}{
		{`SELECT sleeve, strategy, version, as_of, symbol, target_kind, target, evidence, created_at FROM trade_signals
			WHERE created_at < ? ORDER BY id`, ms},
		{`SELECT client_order_id, sleeve, symbol, side, quantity, expected_amount, state, created_at FROM trade_intents
			WHERE created_at < ? ORDER BY id`, ms},
		{`SELECT intent_id, kind, filled_quantity, avg_price, fx, at FROM trade_order_events WHERE at < ? ORDER BY id`, ms},
		{`SELECT date, sleeve, symbol, quantity, avg_price, cost, close, fx FROM trade_positions_daily WHERE date < ?
			ORDER BY date, sleeve, symbol`, cut},
		{`SELECT date, sleeve, realized, unrealized, fees, taxes, capital FROM trade_pnl_daily WHERE date < ?
			ORDER BY date, sleeve`, cut},
	} {
		rows, err := l.db.Query(q.query, q.arg)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			out = append(out, fmt.Sprint(vals...))
		}
		rows.Close()
	}
	return out
}

// Changing everything from a date on (prices, total-return closes, grades, a new distribution, a new
// report and new filings) changes nothing the run wrote before that date.
func TestBacktestFutureDoesNotChangeThePast(t *testing.T) {
	const cut = "2023-07-03"
	run := func(data BacktestData) *Ledger {
		l := backtestLedger(t)
		if _, err := Backtest(context.Background(), l, mixConfig(mixSleeves(func(s Strategy) Strategy { return s })), data); err != nil {
			t.Fatal(err)
		}
		return l
	}
	data := mixData(t)
	before := run(data)

	changed := mixData(t)
	for symbol, ph := range changed.Prices {
		for i := range ph.Bars {
			if ph.Bars[i].Date >= cut {
				ph.Bars[i].Open, ph.Bars[i].Close = ph.Bars[i].Open*1.7, ph.Bars[i].Close*0.6
			}
		}
		for i, c := range changed.Daily[symbol] {
			if c.Date >= cut {
				changed.Daily[symbol][i].Close = c.Close * 3
			}
		}
	}
	changed.Dividends = append(changed.Dividends, Dividend{"9B0002", "2023-07-05", 5_000})
	for i, o := range changed.HighYield {
		if o.Date >= cut {
			changed.HighYield[i].Value = 9 - o.Value
		}
	}
	changed.Earnings = append(changed.Earnings, Earnings{Symbol: "BTUS", Date: cut, Timing: "pre", Estimate: 1, EPS: 0.5})
	for _, symbol := range judged {
		for i, g := range changed.Grades[symbol] {
			if g.Date >= cut {
				changed.Grades[symbol][i] = Grade{Date: g.Date, Grade: -g.Grade, Score: 1 - g.Score}
			}
		}
		// A release date announced for a day before the cut is not replayed either: when it became
		// known is not stored.
		changed.Notices = append(changed.Notices, Notice{symbol, cut, NoticeAudit}, Notice{symbol, "2023-06-30", NoticeEarningsDue})
	}
	after := run(changed)

	past, again := ledgerBefore(t, before, cut), ledgerBefore(t, after, cut)
	if len(past) == 0 || !reflect.DeepEqual(past, again) {
		t.Fatalf("the ledger before %s changed with the data after it (%d rows, then %d)", cut, len(past), len(again))
	}
	if reflect.DeepEqual(ledgerBefore(t, before, "2024-01-01"), ledgerBefore(t, after, "2024-01-01")) {
		t.Fatal("changing the data after the cut changed nothing at all: the test proves nothing")
	}
}

// script holds Shares of its one symbol from each Seoul date it names on.
type script map[string]float64

func (s script) Name() string      { return "script" }
func (s script) Version() int      { return 1 }
func (s script) Symbols() []string { return []string{"9C0001"} }
func (s script) Decide(snap Snapshot) Decision {
	if v, ok := s[snap.Now.In(shared.Seoul).Format(shared.DateLayout)]; ok {
		return Decision{Targets: []Target{{Symbol: "9C0001", Kind: TargetQuantity, Value: v}}}
	}
	return Decision{}
}

// A buy and a sale fill at the open 0.1% worse, pay the commission and, a KRX stock's sale, the
// transaction tax; a distribution on the shares held before its ex-date is realized less its tax. The
// ledger keeps it all in the paper format, and the benchmark holds the symbol from the first session.
func TestBacktestCosts(t *testing.T) {
	data := BacktestData{Prices: map[string]PriceHistory{"9C0001": {Market: "KR", Currency: "KRW", Bars: []Bar{
		{Date: "2023-03-06", Open: 10_000, Close: 10_050}, {Date: "2023-03-07", Open: 10_100, Close: 10_150},
		{Date: "2023-03-08", Open: 10_200, Close: 10_250}, {Date: "2023-03-09", Open: 10_300, Close: 10_350},
		{Date: "2023-03-10", Open: 10_400, Close: 10_450},
	}}}, Dividends: []Dividend{{"9C0001", "2023-03-08", 100}}}
	cfg := BacktestConfig{Sleeves: []Sleeve{{ID: "s", Weight: 1, PositionWeight: 1, Strategy: script{"2023-03-06": 10, "2023-03-09": 0}}},
		Capital: 1_000_000, From: "2023-03-01", To: "2023-03-12", Benchmark: "9C0001",
		Costs: Costs{FeeKR: 0.001, SellTaxKR: 0.002, DividendTax: 0.1}}
	l := backtestLedger(t)
	res, err := Backtest(context.Background(), l, cfg, data)
	if err != nil {
		t.Fatal(err)
	}
	near := func(what string, got, want float64) {
		t.Helper()
		if math.Abs(got-want) > 1e-6 {
			t.Errorf("%s = %.6f, want %.6f", what, got, want)
		}
	}
	buy, sale := 10*10_010.0, 10*10_289.7
	near("equity", res.Equity, 1_000_000+(sale-buy)+1_000-buy*0.001-100-sale*0.001-sale*0.002)
	near("fees", res.Fees, (buy+sale)*0.001)
	near("taxes", res.Taxes, 100+sale*0.002)
	near("distributions", res.Distributions, 1_000)
	if res.Days != 5 || res.From != "2023-03-06" || res.To != "2023-03-10" || res.Orders != 2 {
		t.Errorf("days %d %s..%s, orders %d", res.Days, res.From, res.To, res.Orders)
	}
	// The distribution buys the benchmark more shares at that day's open.
	shares := math.Floor(1_000_000 / (10_010 * 1.001))
	cash, unit := 1_000_000-shares*10_010*1.001+shares*100*0.9, 10_200*1.001*1.001
	more := math.Floor(cash / unit)
	near("benchmark", res.Benchmark.Equity, cash-more*unit+(shares+more)*10_450)

	pnl, err := l.PnL(context.Background(), BrokerPaper, "2023-03-01", "2023-03-31")
	if err != nil || len(pnl) != 5 {
		t.Fatalf("pnl rows %+v (%v)", pnl, err)
	}
	near("day 1 fees", pnl[0].Fees, buy*0.001)
	near("day 1 unrealized", pnl[0].Unrealized, 10*10_050-buy)
	near("day 3 realized", pnl[2].Realized, 1_000)
	near("day 3 taxes", pnl[2].Taxes, 100)
	near("day 4 realized", pnl[3].Realized, sale-buy)
	near("day 4 taxes", pnl[3].Taxes, sale*0.002)
	fills, err := l.fills(context.Background(), BrokerPaper)
	if err != nil || len(fills) != 2 {
		t.Fatalf("fills %+v (%v)", fills, err)
	}
	if held := replay(fills, nil, nil)["s"].held("9C0001"); held != 0 {
		t.Errorf("the ledger's fills leave %v shares", held)
	}
	positions, err := l.Positions(context.Background(), "2023-03-07", BrokerPaper)
	if err != nil || len(positions) != 1 || positions[0].Quantity != 10 || positions[0].Close != 10_150 {
		t.Errorf("positions of day 2 %+v (%v)", positions, err)
	}

	// An ETF's sale pays no transaction tax.
	cfg.Costs.TaxFree = map[string]bool{"9C0001": true}
	res, err = Backtest(context.Background(), backtestLedger(t), cfg, data)
	if err != nil {
		t.Fatal(err)
	}
	near("ETF taxes", res.Taxes, 100)
}

// A stand-in history takes the whole time up to its last date and the stored bars and closes the time
// after it: a stored island before a gap gives way, the strategy sees stand-in prices and closes before
// the cutover and stored ones from it, the result names the span, and the caller's data stays as given.
func TestBacktestStandIns(t *testing.T) {
	data := madeUpData(t, "2022-03-01", "2022-06-30", madeUpSymbol{"9S0001", "KR", 20_000, 0.0002})
	stored := data.Prices["9S0001"]
	island := []Bar{}
	for _, d := range []string{"2022-01-03", "2022-01-04", "2022-01-05", "2022-01-06", "2022-01-07"} {
		island = append(island, Bar{Date: d, Open: 30_000, Close: 30_000})
		data.Daily["9S0001"] = append([]Close{{Date: d, Close: 30_000}}, data.Daily["9S0001"]...)
	}
	stored.Bars = append(island, stored.Bars...)
	data.Prices["9S0001"] = stored
	stand := Synthetic{Source: "made up", Market: "KR", Currency: "KRW"}
	for d := time.Date(2021, 12, 1, 0, 0, 0, 0, shared.Seoul); d.Month() != 3; d = d.AddDate(0, 0, 1) {
		if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
			continue
		}
		date := d.Format(shared.DateLayout)
		stand.Bars = append(stand.Bars, Bar{Date: date, Open: 499, Close: 500})
		stand.Closes = append(stand.Closes, Close{Date: date, Close: 400})
	}
	data.Synthetic = map[string]Synthetic{"9S0001": stand}
	var seen []Snapshot
	cfg := BacktestConfig{Sleeves: []Sleeve{{ID: "cash", Weight: 1, PositionWeight: 1,
		Strategy: spied{Park{Symbol: "9S0001"}, &seen}}}, Capital: 1_000_000, From: "2022-01-03", To: "2022-04-29"}
	res, err := Backtest(context.Background(), backtestLedger(t), cfg, data)
	if err != nil {
		t.Fatal(err)
	}
	want := []SyntheticSpan{{Symbol: "9S0001", Source: "made up", From: "2021-12-01", To: "2022-02-28", Replaced: 5, Days: 41}}
	if !reflect.DeepEqual(res.Synthetic, want) {
		t.Errorf("spans %+v, want %+v", res.Synthetic, want)
	}
	for _, s := range seen {
		today := s.Now.In(shared.Seoul).Format(shared.DateLayout)
		q := s.Quotes["9S0001"]
		if stand := today <= "2022-02-28"; stand != (q.Price < 1_000) {
			t.Fatalf("on %s the quote is %v", today, q.Price)
		}
		for _, c := range s.Daily["9S0001"] {
			if stand := c.Date <= "2022-02-28"; stand != (c.Close == 400) {
				t.Fatalf("on %s the close of %s is %v", today, c.Date, c.Close)
			}
		}
	}
	if len(seen) == 0 || seen[len(seen)-1].Daily["9S0001"][0].Date != "2021-12-01" {
		t.Fatal("the stand-in closes do not reach back before the cutover")
	}
	if got := data.Prices["9S0001"].Bars; len(got) != len(stored.Bars) || got[0].Date != "2022-01-03" {
		t.Errorf("the caller's bars changed: %d from %s", len(got), got[0].Date)
	}

	stand.Market = "US"
	data.Synthetic["9S0001"] = stand
	if _, err := Backtest(context.Background(), backtestLedger(t), cfg, data); !errors.Is(err, ErrBacktest) {
		t.Errorf("a stand-in of another market: %v", err)
	}
}

// A delisted holding is sold at the first tick from its delisting on, at the close of its last bar, as
// an ordinary sale; one whose last bar is too long before the delisting is written off without an
// order.
func TestBacktestDelisting(t *testing.T) {
	data := madeUpData(t, "2023-03-01", "2023-06-30", madeUpSymbol{"9C0002", "KR", 5_000, 0})
	data.Prices["9C0001"] = PriceHistory{Market: "KR", Currency: "KRW", Bars: []Bar{
		{Date: "2023-03-06", Open: 10_000, Close: 10_050}, {Date: "2023-03-07", Open: 10_100, Close: 10_200}}}
	data.Delisted = map[string]string{"9C0001": "2023-03-18"}
	cfg := BacktestConfig{Sleeves: []Sleeve{{ID: "s", Weight: 1, PositionWeight: 1, Strategy: script{"2023-03-06": 10}}},
		Capital: 1_000_000, From: "2023-03-01", To: "2023-03-31", Costs: Costs{FeeKR: 0.001, SellTaxKR: 0.002}}
	near := func(what string, got, want float64) {
		t.Helper()
		if math.Abs(got-want) > 1e-6 {
			t.Errorf("%s = %.6f, want %.6f", what, got, want)
		}
	}
	res, err := Backtest(context.Background(), backtestLedger(t), cfg, data)
	if err != nil {
		t.Fatal(err)
	}
	buy, sale := 10*10_010.0, 10*10_200*0.999
	near("equity", res.Equity, 1_000_000+sale-buy-buy*0.001-sale*0.001-sale*0.002)
	want := []DelistedHolding{{Date: "2023-03-20", Sleeve: "s", Symbol: "9C0001", Shares: 10, Price: 10_200}}
	if !reflect.DeepEqual(res.Delisted, want) || res.Orders != 2 {
		t.Errorf("delisted %+v, orders %d", res.Delisted, res.Orders)
	}

	data.Delisted["9C0001"] = "2023-05-10"
	cfg.To = "2023-05-31"
	res, err = Backtest(context.Background(), backtestLedger(t), cfg, data)
	if err != nil {
		t.Fatal(err)
	}
	near("equity written off", res.Equity, 1_000_000-buy-buy*0.001)
	want = []DelistedHolding{{Date: "2023-05-10", Sleeve: "s", Symbol: "9C0001", Shares: 10}}
	if !reflect.DeepEqual(res.Delisted, want) || res.Orders != 1 {
		t.Errorf("written off: delisted %+v, orders %d", res.Delisted, res.Orders)
	}
}

// A point-in-time pool picks each week among that week's members only.
func TestBacktestPicksMembersOnly(t *testing.T) {
	data := madeUpData(t, "2023-01-02", "2023-06-30", madeUpSymbol{"9C0001", "KR", 10_000, 0}, madeUpSymbol{"9C0002", "KR", 20_000, 0})
	data.Pool = []string{"9C0001", "9C0002"}
	data.Grades, data.Filings = map[string][]Grade{}, map[string]FilingCover{}
	for grade, symbol := range map[int]string{1: "9C0001", 2: "9C0002"} {
		for _, bar := range data.Prices[symbol].Bars {
			data.Grades[symbol] = append(data.Grades[symbol], Grade{Date: bar.Date, Grade: grade, Score: 0.4 + 0.2*float64(grade)})
		}
		data.Filings[symbol] = FilingCover{From: "2022-01-03", Company: true}
	}
	cfg := BacktestConfig{Sleeves: []Sleeve{{ID: "stocks", Weight: 1, PositionWeight: 0.25,
		Strategy: Stocks{Max: 1, MinGrade: 1, VetoDays: 30, Before: 7, After: 3, Pool: &UniverseRule{Size: 1, MaxPrice: 1e9}}}},
		Capital: 1_000_000, From: "2023-03-01", To: "2023-04-28"}
	res, err := Backtest(context.Background(), backtestLedger(t), cfg, data)
	if err != nil {
		t.Fatal(err)
	}
	if u := res.Universe; u.Weeks != 9 || !reflect.DeepEqual(u.Picked, map[string]int{"9C0002": 9}) || u.MeanPool != 2 {
		t.Fatalf("today's pool: %+v", u)
	}
	data.Members = map[string][]Span{"9C0001": {{From: "2022-01-03"}}, "9C0002": {{From: "2023-04-01"}}}
	res, err = Backtest(context.Background(), backtestLedger(t), cfg, data)
	if err != nil {
		t.Fatal(err)
	}
	if u := res.Universe; u.Weeks != 9 || !reflect.DeepEqual(u.Picked, map[string]int{"9C0001": 5, "9C0002": 4}) ||
		math.Abs(u.MeanPool-13.0/9) > 1e-9 {
		t.Fatalf("point-in-time pool: %+v", u)
	}
}

// A run refuses a span, capital or symbol it cannot replay.
func TestBacktestRefuses(t *testing.T) {
	data := madeUpData(t, "2023-01-02", "2023-03-31", madeUpSymbol{"9C0001", "KR", 10_000, 0}, madeUpSymbol{"CUS", "US", 10, 0})
	one := func(symbol string) []Sleeve {
		return []Sleeve{{ID: "s", Weight: 1, PositionWeight: 1, Strategy: Park{Symbol: symbol}}}
	}
	for name, cfg := range map[string]BacktestConfig{
		"to before from":   {Sleeves: one("9C0001"), Capital: 1, From: "2023-03-01", To: "2023-02-01"},
		"no capital":       {Sleeves: one("9C0001"), From: "2023-02-01", To: "2023-03-01"},
		"no bars":          {Sleeves: one("9C0002"), Capital: 1, From: "2023-02-01", To: "2023-03-01"},
		"no dollar rate":   {Sleeves: one("CUS"), Capital: 1, From: "2023-02-01", To: "2023-03-01"},
		"no session":       {Sleeves: one("9C0001"), Capital: 1, From: "2023-06-01", To: "2023-06-30"},
		"benchmark bars":   {Sleeves: one("9C0001"), Capital: 1, From: "2023-02-01", To: "2023-03-01", Benchmark: "9C0009"},
		"overweight mix":   {Sleeves: append(one("9C0001"), Sleeve{ID: "t", Weight: 0.5}), Capital: 1, From: "2023-02-01", To: "2023-03-01"},
		"date not a date":  {Sleeves: one("9C0001"), Capital: 1, From: "2023-2-1", To: "2023-03-01"},
		"two sweep sleeve": {Sleeves: []Sleeve{{ID: "a", Sweep: true}, {ID: "b", Sweep: true}}, Capital: 1, From: "2023-02-01", To: "2023-03-01"},
	} {
		if _, err := Backtest(context.Background(), backtestLedger(t), cfg, data); !errors.Is(err, ErrBacktest) {
			t.Errorf("%s: %v, want ErrBacktest", name, err)
		}
	}
	// One kind alone runs with the whole capital; an unknown kind is refused.
	sleeves, _, err := BacktestSleeves(BookA, "momentum", nil)
	if err != nil || len(sleeves) != 1 || sleeves[0].Weight != 1 || sleeves[0].ID != "momentum" {
		t.Fatalf("momentum alone: %+v (%v)", sleeves, err)
	}
	t.Setenv("STOCKS_TRADING_STOCKS_UNIVERSE", "watchlist")
	sleeves, _, err = BacktestSleeves(BookA, "stocks", []string{"9C0001", "CUS"})
	if err != nil || len(sleeves) != 1 || sleeves[0].Weight != 1 || sleeves[0].PositionWeight != 0.25 ||
		!reflect.DeepEqual(sleeves[0].Strategy.Symbols(), []string{"9C0001", "CUS"}) {
		t.Fatalf("stocks alone: %+v (%v)", sleeves, err)
	}
	if _, _, err := BacktestSleeves(BookA, "grades", nil); err == nil || !strings.Contains(err.Error(), "grades") {
		t.Fatalf("unknown kind: %v", err)
	}
	// Book B's run reads its own settings where it has them, book A's elsewhere.
	t.Setenv("STOCKS_TRADING_SLEEVES", "dca:0.5,momentum:0.5")
	t.Setenv("STOCKS_TRADING_B_SLEEVES", "dca:0.7,momentum:0.3")
	t.Setenv("STOCKS_TRADING_B_DCA_MONTHS", "1")
	for book, want := range map[BookID][2]float64{BookA: {0.5, defaultDCAMonths}, BookB: {0.7, 1}} {
		sleeves, _, err := BacktestSleeves(book, "all", nil)
		if err != nil || len(sleeves) != 2 || sleeves[0].Weight != want[0] || float64(sleeves[0].Strategy.(Accumulate).Months) != want[1] {
			t.Fatalf("book %s: %+v (%v)", book, sleeves, err)
		}
	}
}

// A reset sets each sleeve's capital to its weight of the equity at the first tick of the month (or of
// the day a band is crossed): the sleeve that doubled sells down to its capital and pays the gains tax
// of its symbol, the other buys up to its new capital, and grow only buys. Off never resets, and a
// band wider than the drift does not either.
func TestBacktestRebalance(t *testing.T) {
	bars := func(jan, feb float64) PriceHistory {
		ph := PriceHistory{Market: "KR", Currency: "KRW"}
		for d := time.Date(2023, 1, 2, 0, 0, 0, 0, shared.Seoul); d.Month() < 3; d = d.AddDate(0, 0, 1) {
			if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
				continue
			}
			p := jan
			if d.Month() == 2 {
				p = feb
			}
			ph.Bars = append(ph.Bars, Bar{Date: d.Format(shared.DateLayout), Open: p, Close: p})
		}
		return ph
	}
	data := BacktestData{Prices: map[string]PriceHistory{"9R0001": bars(10_000, 20_000), "9R0002": bars(10_000, 10_000)}}
	run := func(mode string) (BacktestResult, map[string]float64) {
		t.Helper()
		r, err := ParseRebalance(mode)
		if err != nil {
			t.Fatal(err)
		}
		cfg := BacktestConfig{Capital: 1_000_000, From: "2023-01-02", To: "2023-02-28", Rebalance: r,
			Sleeves: []Sleeve{{ID: "up", Weight: 0.5, PositionWeight: 1, Strategy: Park{Symbol: "9R0001"}},
				{ID: "flat", Weight: 0.5, PositionWeight: 1, Strategy: Park{Symbol: "9R0002"}}},
			Costs: Costs{GainsTax: 0.154, GainsTaxed: map[string]bool{"9R0001": true}}}
		l := backtestLedger(t)
		res, err := Backtest(context.Background(), l, cfg, data)
		if err != nil {
			t.Fatal(err)
		}
		fills, err := l.fills(context.Background(), BrokerPaper)
		if err != nil {
			t.Fatal(err)
		}
		books := replay(fills, nil, nil)
		return res, map[string]float64{"up": books["up"].held("9R0001"), "flat": books["flat"].held("9R0002")}
	}
	// Each buys 50 shares at 10,010 on 2023-01-02. On 2023-02-01 the equity at the open is
	// 1,000,000 + 50×20,000 − 500,500 + 50×10,000 − 500,500 = 1,499,000, half of it 749,500.
	for mode, want := range map[string]map[string]float64{
		"off":     {"up": 50, "flat": 50},
		"abs:0.2": {"up": 50, "flat": 50}, // up is 999,500 of 1,499,000: 16.7 points over its weight
		"monthly": {"up": 37, "flat": 74}, // keeps ⌊50 × 749,500 / 1,000,000⌋, buys ⌊249,500 / 10,000⌋
		"abs:0.1": {"up": 37, "flat": 74},
		"rel:0.2": {"up": 37, "flat": 74},
		"grow":    {"up": 50, "flat": 74},
	} {
		res, held := run(mode)
		if !reflect.DeepEqual(held, want) {
			t.Errorf("%s: holds %v, want %v", mode, held, want)
		}
		resets, gains := []string{"2023-02-01"}, 13*(19_980-10_010)*0.154
		if want["flat"] == 50 {
			resets = []string{}
		}
		if want["up"] == 50 {
			gains = 0
		}
		if !reflect.DeepEqual(res.Rebalances, resets) || math.Abs(res.GainsTaxes-gains) > 1e-6 || math.Abs(res.Taxes-gains) > 1e-6 {
			t.Errorf("%s: resets %v, gains tax %v, taxes %v; want %v, %v", mode, res.Rebalances, res.GainsTaxes, res.Taxes, resets, gains)
		}
	}
}

func TestParseRebalance(t *testing.T) {
	for in, want := range map[string]string{"": "off", "off": "off", "monthly": "monthly", "grow": "grow", "yearly": "yearly", "abs:0.05": "abs:0.05",
		" rel:0.2 ": "rel:0.2"} {
		if r, err := ParseRebalance(in); err != nil || r.String() != want {
			t.Errorf("%q: %v (%v), want %s", in, r, err, want)
		}
	}
	for _, in := range []string{"weekly", "abs", "abs:0", "abs:1", "rel:-0.1", "rel:x", "band:0.1", "monthly:0.1"} {
		if _, err := ParseRebalance(in); err == nil {
			t.Errorf("%q: no error", in)
		}
	}
}

// The stop sells a holding whole once its symbol trades the width under the holding's average price:
// at the trigger when the session's low reaches it, at the open when the session opens under it. The
// symbol is not bought again before the re-entry days are over, and a run without the stop holds on.
func TestBacktestStop(t *testing.T) {
	ctx := context.Background()
	data := BacktestData{Daily: map[string][]Close{}, Prices: map[string]PriceHistory{"9S0001": {Market: "KR", Currency: "KRW", Bars: []Bar{
		{Date: "2023-01-02", Open: 10_000, Close: 10_000, Low: 9_950}, // bought at 10,010: the trigger is 9,009
		{Date: "2023-01-03", Open: 9_900, Close: 9_500, Low: 9_400},
		{Date: "2023-01-04", Open: 9_400, Close: 9_100, Low: 9_000}, // the low reaches the trigger
		{Date: "2023-01-05", Open: 9_200, Close: 9_300, Low: 9_100}, // no buy for three days
		{Date: "2023-01-06", Open: 9_300, Close: 9_400, Low: 9_250},
		{Date: "2023-01-09", Open: 9_500, Close: 9_600, Low: 9_450}, // bought again at 9,509.5: the trigger is 8,558.55
		{Date: "2023-01-10", Open: 8_000, Close: 8_100, Low: 7_900}, // opens under the trigger
		{Date: "2023-01-11", Open: 8_100, Close: 8_200},
		{Date: "2023-01-12", Open: 8_200, Close: 8_300},
	}}}}
	cfg := BacktestConfig{Capital: 1_000_000, From: "2023-01-02", To: "2023-01-12",
		Sleeves: []Sleeve{{ID: "core", Weight: 1, PositionWeight: 1, Strategy: hold("9S0001", 10)}}}
	held, err := Backtest(ctx, backtestLedger(t), cfg, data)
	if err != nil {
		t.Fatal(err)
	}
	if held.Orders != 1 || held.Stops != nil || math.Abs(held.Equity-(1_000_000+(8_300-10_010)*10)) > 1e-6 {
		t.Fatalf("without the stop: %d orders, stops %+v, equity %v", held.Orders, held.Stops, held.Equity)
	}

	cfg.Stop = StopRule{Width: 0.1, Reentry: 3}
	l := backtestLedger(t)
	res, err := Backtest(ctx, l, cfg, data)
	if err != nil {
		t.Fatal(err)
	}
	want := []StopOut{{Date: "2023-01-04", Sleeve: "core", Symbol: "9S0001"}, {Date: "2023-01-10", Sleeve: "core", Symbol: "9S0001", Gap: true}}
	if !reflect.DeepEqual(res.Stops, want) {
		t.Fatalf("stops = %+v", res.Stops)
	}
	equity := 1_000_000 + (9_009*0.999-10_010)*10 + (8_000*0.999-9_509.5)*10
	if res.Orders != 4 || math.Abs(res.Equity-equity) > 1e-6 || res.Sleeves[0].Value != 0 {
		t.Fatalf("with the stop: %d orders, equity %v (want %v), value %v", res.Orders, res.Equity, equity, res.Sleeves[0].Value)
	}
	intents, err := l.Intents(ctx, time.UnixMilli(0), time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || len(intents) != 4 {
		t.Fatalf("intents = %+v, %v", intents, err)
	}
	var days, sides []string
	for _, in := range intents {
		days, sides = append(days, in.CreatedAt.In(shared.Seoul).Format(shared.DateLayout)), append(sides, in.Side)
	}
	if strings.Join(days, " ") != "2023-01-02 2023-01-04 2023-01-09 2023-01-10" || strings.Join(sides, " ") != "buy sell buy sell" {
		t.Fatalf("orders on %v: %v", days, sides)
	}

	// A bar without a low is judged by the lower of its open and close; no re-entry wait buys back at once.
	for i := range data.Prices["9S0001"].Bars {
		data.Prices["9S0001"].Bars[i].Low = 0
	}
	cfg.Stop = StopRule{Width: 0.08}
	if res, err = Backtest(ctx, backtestLedger(t), cfg, data); err != nil {
		t.Fatal(err)
	}
	// 9,100 on 01-04 is under 10,010 less 8%; bought back on 01-05 at 9,209.2 and sold at the open of 01-10.
	want = []StopOut{{Date: "2023-01-04", Sleeve: "core", Symbol: "9S0001"}, {Date: "2023-01-10", Sleeve: "core", Symbol: "9S0001", Gap: true}}
	if !reflect.DeepEqual(res.Stops[:2], want) || res.Orders < 5 {
		t.Fatalf("without lows: stops %+v, %d orders", res.Stops, res.Orders)
	}
	for _, bad := range []StopRule{{Width: 1}, {Width: -0.1}, {Width: 0.1, Reentry: -1}} {
		cfg.Stop = bad
		if _, err := Backtest(ctx, backtestLedger(t), cfg, data); !errors.Is(err, ErrBacktest) {
			t.Errorf("stop %+v: err = %v", bad, err)
		}
	}
}
