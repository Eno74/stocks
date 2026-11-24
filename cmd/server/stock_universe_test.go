package main

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// gradeFactorByID is factor id of g.
func gradeFactorByID(t *testing.T, g StockGrade, id string) GradeFactor {
	t.Helper()
	for _, f := range g.Factors {
		if f.ID == id {
			return f
		}
	}
	t.Fatalf("no factor %s in %+v", id, g)
	return GradeFactor{}
}

// storeTestFundamentals stores a fundamentals snapshot of sym on date with EPS and BPS.
func storeTestFundamentals(t *testing.T, s *server, sym, date string, eps, bps float64) {
	t.Helper()
	f := &FundamentalsSnapshot{Date: date, Currency: stockCurrencyOf(sym), Price: new(70000.0), Shares: new(1000.0), EPS: new(eps),
		BPS: new(bps), DPS: new(0.0), QuoteSource: "kis", Missing: map[string]string{"foreignRate": "no-data"}}
	if err := storeFundamentals(context.Background(), s.db, sym, f); err != nil {
		t.Fatal(err)
	}
}

func TestGradesAmongUniverse(t *testing.T) {
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	ctx := context.Background()
	now := time.Now()
	dates := gradeDays(now.In(seoul).AddDate(0, 0, -1), 400)
	last := dates[len(dates)-1]
	var kr []string
	for k := range 12 {
		kr = append(kr, fmt.Sprintf("%06d", 100000+k))
	}
	s.universe = map[string][]string{"KR": kr}
	// Universe stocks: spread trends; fundamentals only on the newest day, the first day they are
	// collected, with ROE 4.0% to 5.0%. The last stock has none yet.
	for k, sym := range kr {
		insertCandles(t, s, sym, trendCandles(dates, 0.0003*float64(k-6), float64(k)))
		if k < len(kr)-1 {
			storeTestFundamentals(t, s, sym, last, 4000+100*float64(k), 100000)
		}
	}
	// The account: two domestic stocks and a US one. 005930 has the steepest trend, the highest earnings
	// yield and the best ROE, so the best momentum, value and quality; 000660 the worst ROE.
	insertCandles(t, s, "005930", trendCandles(dates, 0.003, 0))
	insertCandles(t, s, "000660", trendCandles(dates, -0.003, 1))
	insertCandles(t, s, "AAPL", trendCandles(dates, 0.001, 2))
	storeTestFundamentals(t, s, "005930", last, 50000, 200000) // ROE 25%
	storeTestFundamentals(t, s, "000660", last, 100, 50000)    // ROE 0.2%
	for k, d := range dates[len(dates)-30:] {
		if _, err := s.db.Exec(`INSERT INTO stock_flows (symbol, date, individual_net, foreign_net, institution_net, traded_value)
			VALUES ('005930', ?, 0, ?, 0, 1e10)`, d, 1e6*float64(k)); err != nil {
			t.Fatal(err)
		}
	}
	expect(t, do(h, http.MethodPut, "/api/stocks/watchlist", `["005930","000660","AAPL"]`), http.StatusNoContent)
	s.updateGrades(ctx, now)

	var list StockGradeList
	getStocksJSON(t, h, "/api/stocks/grades", &list)
	grades := map[string]StockGrade{}
	for _, g := range list.Grades {
		grades[g.Symbol] = g
	}
	top := grades["005930"]
	// Ranked among the 12 domestic universe stocks and the account's two domestic ones.
	if top.Date != last || top.Basis != "universe" || top.Count != 14 || top.Rank == nil || *top.Rank != 1 || top.Preview {
		t.Fatalf("005930 %+v", top)
	}
	for _, id := range []string{"momentum", "value", "quality"} {
		if f := gradeFactorByID(t, top, id); f.Status != "ok" || f.Basis == nil || *f.Basis != "universe" {
			t.Fatalf("%s %+v", id, f)
		}
	}
	// Quality ranks the newest ROE among the 13 domestic stocks with a snapshot that day, on its first day.
	if q := gradeFactorByID(t, top, "quality"); *q.Percentile != 1 || math.Abs(q.Metrics["roe"]-0.25) > 1e-12 {
		t.Fatalf("quality %+v", q)
	}
	if q := gradeFactorByID(t, grades["000660"], "quality"); *q.Percentile != 0 {
		t.Fatalf("000660 quality %+v", q)
	}
	// Flows stay against the symbol's own past: only the account collects them, and 30 days are too few.
	if f := gradeFactorByID(t, top, "flow"); f.Status != "accumulating" || f.Basis != nil || *f.WaitFor != "history" {
		t.Fatalf("flow %+v", f)
	}
	// The US stock has no US universe candles yet: against its own past, as before.
	if us := grades["AAPL"]; us.Basis != "history" || us.Rank != nil {
		t.Fatalf("AAPL %+v", us)
	}
	// The US universe's candles arrive after the grades ran (the first collection does KR, grades, then
	// US): the account is rebuilt and AAPL is ranked among them.
	var us []string
	for k := range 10 {
		sym := fmt.Sprintf("U%d", k)
		us = append(us, sym)
	}
	s.universe["US"] = us
	if _, rebuilt, _ := s.updateUserGrades(ctx, 1, now); rebuilt {
		t.Fatal("rebuilt for universe stocks without any data")
	}
	for k, sym := range us {
		insertCandles(t, s, sym, trendCandles(dates, 0.0002*float64(k-5), float64(k)))
	}
	if _, rebuilt, err := s.updateUserGrades(ctx, 1, now); err != nil || !rebuilt {
		t.Fatalf("universe candles: rebuilt %v, %v", rebuilt, err)
	}
	getStocksJSON(t, h, "/api/stocks/grades", &list)
	for _, g := range list.Grades {
		if g.Symbol == "AAPL" && (g.Basis != "universe" || g.Count != 11) {
			t.Fatalf("AAPL after the US universe %+v", g)
		}
	}

	// The last universe stock gains its first fundamentals snapshot: its quality now moves the ranks,
	// so the account is rebuilt once.
	storeTestFundamentals(t, s, kr[len(kr)-1], last, 9000, 1000)
	if _, rebuilt, err := s.updateUserGrades(ctx, 1, now); err != nil || !rebuilt {
		t.Fatalf("rebuilt %v, %v", rebuilt, err)
	}
	if _, rebuilt, _ := s.updateUserGrades(ctx, 1, now); rebuilt {
		t.Fatal("rebuilt again")
	}
	getStocksJSON(t, h, "/api/stocks/grades", &list)
	for _, g := range list.Grades {
		if g.Symbol == "005930" {
			if q := gradeFactorByID(t, g, "quality"); *q.Percentile == 1 {
				t.Fatalf("quality %+v still first after a stock with ROE 900%%", q)
			}
		}
	}

	// A universe stock the account does not track is previewed among the same set: the 12 universe
	// stocks (itself included) and the account's two domestic ones.
	var one StockGradeOne
	getStocksJSON(t, h, "/api/stocks/grades/symbol?symbol="+kr[3], &one)
	if g := one.Grade; g == nil || !g.Preview || g.Basis != "universe" || g.Count != 14 || g.Date != last {
		t.Fatalf("preview %+v", one.Grade)
	}
	if v := gradeFactorByID(t, *one.Grade, "value"); v.Status != "ok" || *v.Basis != "universe" {
		t.Fatalf("preview value %+v", v)
	}
}

func TestConsensusRebuiltMonthBack(t *testing.T) {
	s, h, _, _ := stocksTestServer(t, false, false)
	expect(t, do(h, http.MethodPut, "/api/stocks/watchlist", `["005930"]`), http.StatusNoContent)
	p := &fakeConsensus{source: "kis",
		data: map[string]*ConsensusSnapshot{
			"005930": {TargetPrice: new(88000.0), EPS12M: new(5200.0), Brokers: []BrokerConsensus{broker("A증권", "buy", 88000)}},
			"000660": {TargetPrice: new(200000.0), Brokers: []BrokerConsensus{broker("A증권", "buy", 200000)}},
		},
		past: map[string]*ConsensusSnapshot{
			"005930": {TargetPrice: new(80000.0), Brokers: []BrokerConsensus{broker("A증권", "buy", 80000)}},
		}}
	s.stocks.consensus = p
	s.universe = map[string][]string{"KR": {"000660"}}
	c := &consensusCollector{s: s, p: p}
	ctx := context.Background()
	day := time.Date(2026, 11, 24, 9, 0, 0, 0, seoul)
	c.collect(ctx, day)
	// Both the tracked stock and the universe one get today's snapshot and one rebuilt 30 days back.
	if got := strings.Join(p.asOf, ","); got != "000660@2026-10-25,005930@2026-10-25" || p.calls != 2 {
		t.Fatalf("asOf calls %s, current calls %d", got, p.calls)
	}
	// The next days find the month-old snapshot within revisionDays..revisionMaxDays and ask no more.
	c.collect(ctx, day.AddDate(0, 0, 1))
	c.collect(ctx, day.AddDate(0, 0, 29))
	if len(p.asOf) != 2 {
		t.Fatalf("asOf calls %v", p.asOf)
	}
	// The revision factor compares today's target with the rebuilt one; that snapshot has no EPS.
	cons, err := loadGradeConsensus(ctx, s.db, "005930", "2026-01-01")
	if err != nil {
		t.Fatal(err)
	}
	se, err := newGradeSeries("005930", []gradeCandle{{date: "2026-11-24", high: 71000, close: 70000}}, cons, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	m, ok := se.metrics(factorRevision, 0)
	if !ok || math.Abs(m.asMap()["targetRevision"]-0.1) > 1e-12 || len(m.asMap()) != 1 {
		t.Fatalf("revision %+v %v", m.asMap(), ok)
	}
	// The rebuilt snapshot is not the latest and adds no EPS point or change to the consensus card.
	if got := getConsensus(t, h, "005930"); got.Latest == nil || got.Latest.Date != "2026-12-23" || len(got.EPSHistory) != 3 {
		t.Fatalf("consensus %+v", got)
	}
}

func TestWidenGradeBasisDropsOldTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "d.db")
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	// The table as created before 'universe', with a row and its build record.
	for _, stmt := range []string{
		`INSERT INTO users (id, google_sub, email, created_at) VALUES (1, 's', 'a@example.com', 0)`,
		`DROP TABLE stock_grades`,
		`CREATE TABLE stock_grades (user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE, symbol TEXT NOT NULL,
			date TEXT NOT NULL, grade INTEGER NOT NULL CHECK (grade BETWEEN -3 AND 3), score REAL NOT NULL CHECK (score BETWEEN 0 AND 1),
			basis TEXT NOT NULL CHECK (basis IN ('peers', 'history')), rank INTEGER, count INTEGER NOT NULL, factors TEXT NOT NULL,
			PRIMARY KEY (user_id, symbol, date)) STRICT, WITHOUT ROWID`,
		`INSERT INTO stock_grades VALUES (1, '005930', '2026-11-20', 1, 0.7, 'history', NULL, 200, '[]')`,
		`INSERT INTO stock_grade_builds (user_id, model, sources) VALUES (1, 3, '{}')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	db.Close()
	if db, err = openDB(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var rows, builds int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM stock_grades), (SELECT count(*) FROM stock_grade_builds)`).Scan(&rows, &builds); err != nil {
		t.Fatal(err)
	}
	if rows != 0 || builds != 0 {
		t.Fatalf("%d rows, %d builds kept", rows, builds)
	}
	if _, err := db.Exec(`INSERT INTO stock_grades VALUES (1, '005930', '2026-11-20', 1, 0.7, 'universe', 3, 125, '[]')`); err != nil {
		t.Fatal(err)
	}
	// A current table is left alone.
	db.Close()
	if db, err = openDB(path); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM stock_grades`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("%d rows after reopening, %v", rows, err)
	}
}
