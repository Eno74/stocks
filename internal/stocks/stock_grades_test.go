package stocks

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"stocks/internal/shared"
	"stocks/internal/testutil"
)

func TestGradeBandsAndHysteresis(t *testing.T) {
	for score, want := range map[float64]int{0: -2, 0.199: -2, 0.2: -1, 0.39: -1, 0.4: 0, 0.6: 1, 0.8: 2, 0.96: 2, 1: 2} {
		if got := bandGrade(score); got != want {
			t.Errorf("bandGrade(%v) = %d, want %d", score, got, want)
		}
	}
	grade := func(g int) *int { return &g }
	for _, c := range []struct {
		score float64
		prev  *int
		want  int
	}{
		{0.59, grade(0), 0},
		{0.60, grade(0), 1},  // up at the band bound
		{0.56, grade(1), 1},  // kept above 0.55
		{0.549, grade(1), 0}, // down below 0.55
		{0.97, grade(-1), 2}, // up jumps straight to the band
		{0.30, grade(2), -1}, // down walks every fall-below bound
		{0.77, grade(2), 2},  // kept above 0.75
		{0.16, grade(-1), -1},
		{0.149, grade(-1), -2}, // the worst grade is below 0.15
		{0.5, nil, 0},
	} {
		if got := applyHysteresis(c.score, c.prev); got != c.want {
			t.Errorf("applyHysteresis(%v, %v) = %d, want %d", c.score, *orZero(c.prev), got, c.want)
		}
	}
}

func orZero(p *int) *int {
	if p == nil {
		return new(int)
	}
	return p
}

// gradeDays is n weekdays ending on end, oldest first.
func gradeDays(end time.Time, n int) []string {
	out := make([]string, n)
	d := end
	for i := n - 1; i >= 0; {
		if d.Weekday() != time.Saturday && d.Weekday() != time.Sunday {
			out[i] = d.Format(shared.DateLayout)
			i--
		}
		d = d.AddDate(0, 0, -1)
	}
	return out
}

// trendCandles grows at slope per day with a wiggle so own-past percentiles are not all ties.
func trendCandles(dates []string, slope, phase float64) []gradeCandle {
	out := make([]gradeCandle, len(dates))
	for i, d := range dates {
		c := 100 * math.Exp(slope*float64(i)) * (1 + 0.03*math.Sin(float64(i)/9+phase))
		out[i] = gradeCandle{date: d, high: c * 1.01, close: c}
	}
	return out
}

func factorOf(t *testing.T, r gradeResult, id string) GradeFactor {
	t.Helper()
	for _, f := range r.factors {
		if f.ID == id {
			return f
		}
	}
	t.Fatalf("no factor %s in %+v", id, r.factors)
	return GradeFactor{}
}

func TestScoreDayPeersAndOwnHistory(t *testing.T) {
	end := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	dates := gradeDays(end, 700)
	day, _ := dayNumber(dates[len(dates)-1])
	eps := func(v float64) *float64 { return &v }
	// build makes n series; the first withEPS have a consensus EPS, the first withFund a fundamentals
	// snapshot fundAge days old with trailing EPS 8 and ROE k%.
	losing := -1 // the stock with a trailing loss
	build := func(n, withEPS, withFund, fundAge int) []*gradeSeries {
		var all []*gradeSeries
		for k := range n {
			var cons []gradeConsensus
			if k < withEPS {
				// Same EPS everywhere: the cheaper (lower) price has the higher earnings yield.
				cons = []gradeConsensus{{day: day - 3, source: "kis", eps: eps(10)}}
			}
			var fund []gradeFundamentals
			if k < withFund {
				fund = []gradeFundamentals{{day: day - fundAge, eps: eps(8), roe: eps(float64(k))}}
				if k == losing {
					fund[0].eps = eps(-8)
				}
			}
			se, err := newGradeSeries(fmt.Sprintf("%06d", 100000+k), trendCandles(dates, 0.0004*float64(k-n/2), float64(k)), cons, fund, nil)
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, se)
		}
		return all
	}

	all := build(12, 12, 12, 2)
	got := scoreDay(all, day)
	if len(got) != 12 {
		t.Fatalf("%d results", len(got))
	}
	best, worst := got[all[11]], got[all[0]]
	if best.basis != "peers" || best.count != 12 || best.rank != 1 || best.score <= worst.score {
		t.Fatalf("best %+v, worst %+v", best, worst)
	}
	if m := factorOf(t, best, "momentum"); m.Status != "ok" || *m.Basis != "peers" || *m.Percentile != 1 || m.Metrics["return12m1m"] <= 0 {
		t.Fatalf("momentum %+v", m)
	}
	// The strongest trend has the highest price, so the lowest earnings yield.
	if v := factorOf(t, best, "value"); v.Status != "ok" || *v.Percentile != 0 || v.Metrics["eps12m"] != 10 {
		t.Fatalf("value %+v", v)
	}
	if f := factorOf(t, best, "flow"); f.Status != "no-data" || f.Percentile != nil {
		t.Errorf("flow %+v, want no-data", f)
	}
	// One consensus snapshot 3 days old: revision waits until it is revisionDays old.
	if f := factorOf(t, best, "revision"); f.Status != "accumulating" || *f.Remaining != revisionDays-3 || *f.WaitFor != "input" {
		t.Errorf("revision %+v", f)
	}

	// Without consensus the value factor falls back to the trailing EPS of the fundamentals.
	all = build(12, 0, 12, 2)
	if v := factorOf(t, scoreDay(all, day)[all[11]], "value"); v.Status != "ok" || v.Metrics["epsTrailing"] != 8 || v.Metrics["eps12m"] != 0 {
		t.Fatalf("trailing value %+v", v)
	}
	// The cheapest stock on its forecast ranks last once its last results are a loss; no grade moves.
	cheap := scoreDay(build(12, 12, 12, 2), day)
	losing = 0
	lossy := build(12, 12, 12, 2)
	for se, r := range scoreDay(lossy, day) {
		if se == lossy[0] {
			if v := factorOf(t, r, "value"); *v.Percentile != 0 || v.Metrics["epsTrailing"] != -8 || v.Metrics["earningsYield"] >= 0 {
				t.Errorf("value of a loss %+v", v)
			}
		}
		for old, was := range cheap {
			if old.symbol != se.symbol {
				continue
			}
			if v := factorOf(t, was, "value"); se == lossy[0] && *v.Percentile != 1 {
				t.Errorf("value on the forecast %+v", v)
			}
			if r.score != was.score {
				t.Errorf("%s scores %v with a loss among the peers, %v without", se.symbol, r.score, was.score)
			}
		}
	}
	losing = -1
	// A snapshot older than fundamentalsFreshDays is not used (the consensus keeps a second factor).
	all = build(12, 12, 12, fundamentalsFreshDays+1)
	if q := factorOf(t, scoreDay(all, day)[all[11]], "quality"); q.Status != "no-data" {
		t.Fatalf("stale quality %+v", q)
	}

	// Estimates for two symbols only: too few peers, and an own past of 4 trading days (the snapshot is 3
	// days old on a Friday), so the value factor is accumulating. With momentum alone these symbols get
	// no grade, so the statuses come from factorsOf on their own-past percentiles.
	all = build(12, 2, 0, 0)
	valueOf := func(se *gradeSeries) GradeFactor {
		i := se.indexAt(day)
		var pcts [gradeFactorCount]float64
		var basis [gradeFactorCount]string
		for f := range gradeFactorCount {
			pcts[f], basis[f] = se.ownPercentile(f, i), "history"
		}
		return se.factorsOf(i, pcts, basis)[factorValue]
	}
	if v := valueOf(all[0]); v.Status != "accumulating" || *v.Remaining != gradeMinOwn-4 || *v.WaitFor != "history" {
		t.Fatalf("sparse value %+v", v)
	}
	// Without any estimate or fundamentals the value factor has no data, not a wait.
	if v := valueOf(all[5]); v.Status != "no-data" || v.Remaining != nil {
		t.Fatalf("missing value %+v", v)
	}

	// Momentum alone is enough for a grade: three symbols without other inputs are graded against their
	// own past on it, with one of five factors used.
	only := build(3, 0, 0, 0)
	if got := scoreDay(only, day); len(got) != 3 || got[only[0]].basis != "history" ||
		factorOf(t, got[only[0]], "momentum").Status != "ok" || factorOf(t, got[only[0]], "value").Status != "no-data" {
		t.Fatalf("momentum only %+v", got)
	}
	// Three symbols with a fundamentals snapshot every day: each is ranked against its own past year.
	all = nil
	for k := range 3 {
		var fund []gradeFundamentals
		for _, d := range dates {
			n, _ := dayNumber(d)
			fund = append(fund, gradeFundamentals{day: n, eps: eps(8), roe: eps(float64(k))})
		}
		se, err := newGradeSeries(fmt.Sprintf("%06d", 100000+k), trendCandles(dates, 0.0004*float64(k-1), float64(k)), nil, fund, nil)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, se)
	}
	got = scoreDay(all, day)
	r := got[all[0]]
	if len(got) != 3 || r.basis != "history" || r.rank != 0 || r.count < gradeMinOwn || r.score < 0 || r.score > 1 {
		t.Fatalf("own history %+v", r)
	}
	if m := factorOf(t, r, "momentum"); *m.Basis != "history" {
		t.Fatalf("momentum basis %+v", m)
	}
	// A day without a candle of its own grades nothing.
	if got := scoreDay(all, day+1); len(got) != 0 {
		t.Fatalf("weekend %v", got)
	}
}

func insertCandles(t *testing.T, s *Server, symbol string, candles []gradeCandle) {
	t.Helper()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, c := range candles {
		if _, err := tx.Exec(`INSERT INTO stock_daily_candles (kind, symbol, date, open, high, low, close, volume)
			VALUES ('stock', ?, ?, ?, ?, ?, ?, 1000)`, symbol, c.date, c.close, c.high, c.close, c.close); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// TestGradedFactorsByMarket: a grade is momentum alone in both markets; the other factors are ranked
// beside it without moving the score.
func TestGradedFactorsByMarket(t *testing.T) {
	dates := gradeDays(time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), 400)
	day, _ := dayNumber(dates[len(dates)-1])
	num := func(v float64) *float64 { return &v }
	// Twelve stocks, k of 12: the trend and so the momentum rise with k; the same EPS on a price that
	// rises with k, so value falls with k; the flows fall with k.
	build := func(symbol func(k int) string) []*gradeSeries {
		var all []*gradeSeries
		for k := range 12 {
			var flows []gradeFlow
			for _, d := range dates[len(dates)-40 : len(dates)-1] {
				n, _ := dayNumber(d)
				flows = append(flows, gradeFlow{day: n, net: -0.01 * float64(k+1), traded: 1})
			}
			fund := []gradeFundamentals{{day: day - 2, eps: num(8), roe: num(float64(11 - k))}}
			se, err := newGradeSeries(symbol(k), trendCandles(dates, 0.0004*float64(k-6), 0), nil, fund, flows)
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, se)
		}
		return all
	}
	for _, c := range []struct {
		market string
		symbol func(k int) string
	}{
		// Value, quality and the flows (the short share) all fall with k: averaged with momentum, as
		// the domestic grade averaged value and quality up to model 6, they ranked these stocks
		// backwards.
		{"KR", func(k int) string { return fmt.Sprintf("%06d", 100000+k) }},
		{"US", func(k int) string { return fmt.Sprintf("U%02d", k) }},
	} {
		all := build(c.symbol)
		got := scoreDay(all, day)
		for k, se := range all {
			r, want := got[se], float64(k)/11
			if math.Abs(r.score-want) > 1e-9 || r.rank != 12-k || r.basis != "peers" {
				t.Fatalf("%s stock %d: score %v rank %d, want %v and %d", c.market, k, r.score, r.rank, want, 12-k)
			}
			for f, gf := range r.factors {
				if gf.Graded != (f == factorMomentum) {
					t.Fatalf("%s %s graded %v", c.market, gf.ID, gf.Graded)
				}
			}
			// A factor outside the grade is still ranked: the flows the other way round.
			if fl := r.factors[factorFlow]; fl.Status != "ok" || math.Abs(*fl.Percentile-(1-want)) > 1e-9 {
				t.Fatalf("%s stock %d: flow %+v", c.market, k, fl)
			}
			if q := r.factors[factorQuality]; q.Status != "ok" || q.Percentile == nil {
				t.Fatalf("%s stock %d: quality %+v", c.market, k, q)
			}
		}
	}
}

func TestUpdateGradesAndAPI(t *testing.T) {
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	other := testutil.AddUser(t, s.db, "sub-b", "b@example.com") // not the owner: never graded
	ctx := context.Background()
	now := time.Now()
	dates := gradeDays(now.In(shared.Seoul).AddDate(0, 0, -1), 900)
	for k, sym := range []string{"005930", "000660", "AAPL"} {
		insertCandles(t, s, sym, trendCandles(dates, 0.0003*float64(k-1), float64(k)))
	}
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["005930","000660","AAPL"]`), http.StatusNoContent)
	// Every symbol has a fundamentals snapshot each day with a trailing EPS, so value joins momentum;
	// only 005930 has a BPS, on its last 120 trading days, ROE drifting down.
	var lastBPS float64
	for _, sym := range []string{"005930", "000660", "AAPL"} {
		for k, d := range dates {
			f := &FundamentalsSnapshot{Date: d, Currency: "KRW", Price: new(70000.0), Shares: new(1000.0), EPS: new(5000.0),
				DPS: new(0.0), QuoteSource: "kis", Missing: map[string]string{"foreignRate": "no-data", "bps": "no-data"}}
			if sym == "005930" && k >= len(dates)-120 {
				lastBPS = 50000 + 100*float64(k-len(dates)+120)
				f.BPS, f.Missing = new(lastBPS), map[string]string{"foreignRate": "no-data"}
			}
			if err := storeFundamentals(ctx, s.db, sym, f); err != nil {
				t.Fatal(err)
			}
		}
	}
	// 005930 also has flows on those days: foreigners buy k million KRW of 10 billion traded on day k.
	flowDates := dates[len(dates)-120:]
	for k, d := range flowDates {
		if _, err := s.db.Exec(`INSERT INTO stock_flows (symbol, date, individual_net, foreign_net, institution_net, traded_value)
			VALUES ('005930', ?, ?, ?, 0, 1e10)`, d, -1e6*float64(k), 1e6*float64(k)); err != nil {
			t.Fatal(err)
		}
	}
	wantFlow := 0.0 // the 20 days before the newest graded day
	for k := len(flowDates) - 1 - flowLongDays; k < len(flowDates)-1; k++ {
		wantFlow += 1e6 * float64(k) / (flowLongDays * 1e10)
	}

	count := func(uid int64) (n int) {
		t.Helper()
		if err := s.db.QueryRow(`SELECT count(*) FROM stock_grades WHERE user_id = ?`, uid).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	s.updateGrades(ctx, now)
	// Backfill: every trading day of the last six months, for each symbol.
	windowFrom := now.In(shared.Seoul).AddDate(0, 0, -gradeHistoryDays).Format(shared.DateLayout)
	days := 0
	for _, d := range dates {
		if d >= windowFrom {
			days++
		}
	}
	if n := count(1); n != 3*days {
		t.Fatalf("%d rows, want %d", n, 3*days)
	}
	if n, _, _ := s.updateUserGrades(ctx, 1, now); n != 0 {
		t.Fatalf("second run wrote %d rows", n)
	}

	var list StockGradeList
	getStocksJSON(t, h, "/api/stocks/grades", &list)
	if len(list.Grades) != 3 {
		t.Fatalf("grades %+v", list)
	}
	for k, g := range list.Grades {
		if g.Date != dates[len(dates)-1] || g.Basis != "history" || g.Rank != nil || len(g.Factors) != gradeFactorCount ||
			g.MonthAgo == nil || g.Direction == nil || (g.NextUp == nil) != (g.Grade == gradeTop) ||
			(g.FallBelow == nil) != (g.Grade == -gradeTop) {
			t.Fatalf("grade %+v", g)
		}
		if k > 0 && g.Grade > list.Grades[k-1].Grade {
			t.Fatalf("not sorted by grade: %+v", list.Grades)
		}
	}
	for _, g := range list.Grades {
		var q, fl GradeFactor
		for _, f := range g.Factors {
			switch f.ID {
			case "quality":
				q = f
			case "flow":
				fl = f
			}
		}
		// Only 005930 has a BPS; its quality is the ROE of the newest snapshot.
		if want := g.Symbol == "005930"; (q.Status == "ok") != want ||
			want && math.Abs(q.Metrics["roe"]-5000/lastBPS) > 1e-12 {
			t.Fatalf("%s quality %+v", g.Symbol, q)
		}
		// Flows: 005930 from the days before the graded one, 000660 has none, AAPL no FINRA rows.
		if want := map[string]string{"005930": "ok", "000660": "no-data", "AAPL": "no-data"}[g.Symbol]; fl.Status != want ||
			want == "ok" && math.Abs(fl.Metrics["netBuy20d"]-wantFlow) > 1e-12 {
			t.Fatalf("%s flow %+v, want %s %v", g.Symbol, fl, want, wantFlow)
		}
		// No stored consensus: domestic revision has no data, US revision has no source.
		if want := map[bool]string{true: "no-data", false: "no-source"}[g.Symbol != "AAPL"]; g.Factors[factorRevision].Status != want {
			t.Fatalf("%s revision %+v, want %s", g.Symbol, g.Factors[factorRevision], want)
		}
	}

	var hist StockGradeHistory
	getStocksJSON(t, h, "/api/stocks/grades/history?symbol=AAPL", &hist)
	if len(hist.Points) != days || hist.Points[0].Date < windowFrom || hist.Points[len(hist.Points)-1].Date != dates[len(dates)-1] {
		t.Fatalf("history %d points, %v..", len(hist.Points), hist.Points[:1])
	}
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/grades/history?symbol=bad!", ""), http.StatusBadRequest)

	// Another account tracks nothing: once it is the owner (a changed STOCKS_OWNER_EMAIL) it has no
	// grades and no history of the first account's symbols.
	s.stocks.owner = "b@example.com"
	asOther := testutil.AsUser(s.routes(), other)
	getStocksJSON(t, asOther, "/api/stocks/grades", &list)
	getStocksJSON(t, asOther, "/api/stocks/grades/history?symbol=AAPL", &hist)
	if len(list.Grades) != 0 || len(hist.Points) != 0 || count(other) != 0 {
		t.Fatalf("other account: %+v %+v", list, hist)
	}
	s.stocks.owner = "a@example.com"

	// 000660 gains flows over the whole window: the account's rows are rebuilt once, from the flows as of
	// each day, and the next run leaves them alone.
	for _, d := range flowDates {
		if _, err := s.db.Exec(`INSERT INTO stock_flows (symbol, date, individual_net, foreign_net, institution_net, traded_value)
			VALUES ('000660', ?, 0, 5e7, 0, 1e10)`, d); err != nil {
			t.Fatal(err)
		}
	}
	flowOf := func(symbol, date string) GradeFactor {
		t.Helper()
		var raw string
		if err := s.db.QueryRow(`SELECT factors FROM stock_grades WHERE user_id = 1 AND symbol = ? AND date = ?`, symbol, date).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var fs []GradeFactor
		if err := json.Unmarshal([]byte(raw), &fs); err != nil {
			t.Fatal(err)
		}
		return fs[factorFlow]
	}
	if n, rebuilt, err := s.updateUserGrades(ctx, 1, now); err != nil || !rebuilt || n != 3*days {
		t.Fatalf("rebuild wrote %d rows, rebuilt %v, %v", n, rebuilt, err)
	}
	// The first flow day is before any graded day's 20-day window, so the newest day ranks it against its
	// own past; the first days after the flows start still wait for them.
	if f := flowOf("000660", dates[len(dates)-1]); f.Status != "ok" || math.Abs(f.Metrics["netBuy20d"]-0.005) > 1e-12 {
		t.Fatalf("rebuilt flow %+v", f)
	}
	if f := flowOf("000660", flowDates[5]); f.Status != "accumulating" || *f.Remaining != flowLongDays-5 {
		t.Fatalf("early flow %+v", f)
	}
	if n, rebuilt, _ := s.updateUserGrades(ctx, 1, now); n != 0 || rebuilt {
		t.Fatalf("run after rebuild wrote %d rows, rebuilt %v", n, rebuilt)
	}
	// Rows without a build record are from model 1 and are rebuilt.
	if _, err := s.db.Exec(`DELETE FROM stock_grade_builds`); err != nil {
		t.Fatal(err)
	}
	if _, rebuilt, _ := s.updateUserGrades(ctx, 1, now); !rebuilt || count(1) != 3*days {
		t.Fatalf("legacy rows not rebuilt: %v, %d rows", rebuilt, count(1))
	}
	// The replaced rows went to the archive under the model that wrote them; the rebuild for the new
	// flows, of the same model, archived nothing.
	archived := func(model int) (n int) {
		t.Helper()
		if err := s.db.QueryRow(`SELECT count(*) FROM stock_grade_archive WHERE user_id = 1 AND model = ?`, model).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if archived(1) != 3*days || archived(gradeModel) != 0 {
		t.Fatalf("archive: %d rows of model 1, %d of the current one", archived(1), archived(gradeModel))
	}
	// Rows of model 5, on its seven-step scale: archived as they were and rebuilt on five steps.
	last := dates[len(dates)-1]
	if _, err := s.db.Exec(`UPDATE stock_grade_builds SET model = 5`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE stock_grades SET grade = 3 WHERE user_id = 1 AND symbol = 'AAPL' AND date = ?`, last); err != nil {
		t.Fatal(err)
	}
	if _, rebuilt, err := s.updateUserGrades(ctx, 1, now); err != nil || !rebuilt || count(1) != 3*days {
		t.Fatalf("model 5 rows not rebuilt: %v, %v, %d rows", rebuilt, err, count(1))
	}
	var kept, wide int
	if err := s.db.QueryRow(`SELECT (SELECT grade FROM stock_grade_archive WHERE user_id = 1 AND model = 5 AND symbol = 'AAPL' AND date = ?),
		(SELECT count(*) FROM stock_grades WHERE abs(grade) > 2)`, last).Scan(&kept, &wide); err != nil {
		t.Fatal(err)
	}
	if archived(5) != 3*days || kept != 3 || wide != 0 {
		t.Fatalf("archive: %d rows of model 5, AAPL kept as %d, %d rows off the five-step scale", archived(5), kept, wide)
	}

	// A symbol dropped from the watchlist loses its rows on the next run.
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["005930","000660"]`), http.StatusNoContent)
	s.updateGrades(ctx, now)
	if n := count(1); n != 2*days {
		t.Fatalf("%d rows after removal, want %d", n, 2*days)
	}

	// An account that tracks nothing any more keeps no rows.
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `[]`), http.StatusNoContent)
	s.updateGrades(ctx, now)
	if n := count(1); n != 0 {
		t.Fatalf("%d rows with nothing tracked", n)
	}
}
