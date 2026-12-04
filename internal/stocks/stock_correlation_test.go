package stocks

import (
	"math"
	"math/rand/v2"
	"net/http"
	"path/filepath"
	"slices"
	"testing"

	"stocks/internal/testutil"
)

// walkCloses turns log returns into closes from 100 on dates[0]; dates has one more entry than returns.
func walkCloses(dates []string, returns []float64) []dailyClose {
	out := make([]dailyClose, len(dates))
	level := 0.0
	for i, d := range dates {
		if i > 0 {
			level += returns[i-1]
		}
		out[i] = dailyClose{date: d, close: 100 * math.Exp(level)}
	}
	return out
}

func randomReturns(seed uint64, n int) []float64 {
	r := rand.New(rand.NewPCG(seed, 1))
	out := make([]float64, n)
	for i := range out {
		out[i] = r.NormFloat64() * 0.02
	}
	return out
}

func scaledReturns(returns []float64, k float64) []float64 {
	out := make([]float64, len(returns))
	for i, x := range returns {
		out[i] = k * x
	}
	return out
}

// Returns are taken between the dates both series have; a date only one side traded (a holiday of the
// other market) folds into the next common return, which keeps a perfect relation perfect.
func TestPairCorrelation(t *testing.T) {
	dates := tradingDays(t, "2026-06-01", "2026-08-31")
	x := randomReturns(1, len(dates)-1)
	a := walkCloses(dates, x)
	holidays := map[string]bool{"2026-06-03": true, "2026-08-14": true, "2026-08-17": true}
	var b, c []dailyClose
	for i, cl := range walkCloses(dates, scaledReturns(x, 2)) {
		if !holidays[cl.date] {
			b = append(b, cl)
		}
		c = append(c, dailyClose{date: cl.date, close: 1e4 / a[i].close})
	}
	if r, n := pairCorrelation(a, b); !near(r, 1) || n != len(b)-1 {
		t.Errorf("same moves twice the size: r %v n %d, want 1 on %d", r, n, len(b)-1)
	}
	if r, n := pairCorrelation(a, c); !near(r, -1) || n != len(dates)-1 {
		t.Errorf("mirrored: r %v n %d", r, n)
	}
	if r, _ := pairCorrelation(a, walkCloses(dates, randomReturns(2, len(dates)-1))); r == nil || math.Abs(*r) > 0.35 {
		t.Errorf("independent: r %v", r)
	}
	if r, n := pairCorrelation(a[:correlationMinReturns], b); r != nil || n >= correlationMinReturns {
		t.Errorf("short overlap: r %v n %d", r, n)
	}
	flat := make([]dailyClose, len(dates))
	for i, d := range dates {
		flat[i] = dailyClose{date: d, close: 50}
	}
	if r, n := pairCorrelation(a, flat); r != nil || n != len(dates)-1 {
		t.Errorf("flat: r %v n %d", r, n)
	}
}

func equicorrelation(n int, rho float64) [][]float64 {
	a := make([][]float64, n)
	for i := range a {
		a[i] = make([]float64, n)
		for j := range a[i] {
			a[i][j] = rho
		}
		a[i][i] = 1
	}
	return a
}

func TestSymmetricEigenvalues(t *testing.T) {
	got := symmetricEigenvalues(equicorrelation(4, 0.5))
	slices.Sort(got)
	for i, want := range []float64{0.5, 0.5, 0.5, 2.5} {
		if !near(&got[i], want) {
			t.Fatalf("equicorrelation eigenvalues = %v", got)
		}
	}
	// Two blocks: perfectly correlated pair {0, 2} and an independent third.
	got = symmetricEigenvalues([][]float64{{1, 0, 1}, {0, 1, 0}, {1, 0, 1}})
	slices.Sort(got)
	for i, want := range []float64{0, 1, 2} {
		if math.Abs(got[i]-want) > 1e-9 {
			t.Fatalf("block eigenvalues = %v", got)
		}
	}
}

func matrixOf(a [][]float64) [][]*float64 {
	out := make([][]*float64, len(a))
	for i := range a {
		out[i] = make([]*float64, len(a))
		for j := range a {
			out[i][j] = &a[i][j]
		}
	}
	return out
}

func TestDiversification(t *testing.T) {
	// Four symbols correlated 0.5: 4 / (1 + 3 × 0.5) = 1.6 uncorrelated symbols; eigenvalue shares
	// 0.625 and three of 0.125.
	out := StockCorrelation{Matrix: matrixOf(equicorrelation(4, 0.5))}
	diversification(&out, []int{0, 1, 2, 3})
	bets := math.Exp(-(0.625*math.Log(0.625) + 3*0.125*math.Log(0.125)))
	if !near(out.MeanCorrelation, 0.5) || !near(out.EffectiveCount, 1.6) || !near(out.EffectiveBets, bets) || !near(out.FirstFactor, 0.625) {
		t.Errorf("equicorrelated: mean %v count %v bets %v first %v", out.MeanCorrelation, out.EffectiveCount, out.EffectiveBets, out.FirstFactor)
	}
	// Uncorrelated symbols are as many bets as symbols, one perfectly correlated pair counts once.
	out = StockCorrelation{Matrix: matrixOf(equicorrelation(5, 0))}
	if diversification(&out, []int{0, 1, 2, 3, 4}); !near(out.EffectiveCount, 5) || !near(out.EffectiveBets, 5) || !near(out.FirstFactor, 0.2) {
		t.Errorf("uncorrelated: count %v bets %v first %v", out.EffectiveCount, out.EffectiveBets, out.FirstFactor)
	}
	out = StockCorrelation{Matrix: matrixOf(equicorrelation(2, 1))}
	if diversification(&out, []int{0, 1}); !near(out.EffectiveCount, 1) || !near(out.EffectiveBets, 1) || !near(out.FirstFactor, 1) {
		t.Errorf("identical pair: count %v bets %v first %v", out.EffectiveCount, out.EffectiveBets, out.FirstFactor)
	}
	out = StockCorrelation{Matrix: matrixOf(equicorrelation(3, 0.2))}
	if diversification(&out, []int{1}); out.MeanCorrelation != nil || out.EffectiveCount != nil || out.EffectiveBets != nil {
		t.Errorf("one symbol: %+v", out)
	}
}

// A symbol without enough returns leaves the measures; of a pair without a correlation, the one
// missing more correlations goes, the later on a tie.
func TestCorrelationSet(t *testing.T) {
	a := matrixOf(equicorrelation(5, 0.3))
	a[4][4] = nil
	a[0][1], a[1][0] = nil, nil
	a[1][2], a[2][1] = nil, nil
	if got := correlationSet(a); !slices.Equal(got, []int{0, 2, 3}) {
		t.Errorf("set = %v, want [0 2 3]", got)
	}
	b := matrixOf(equicorrelation(3, 0.3))
	b[0][2], b[2][0] = nil, nil
	if got := correlationSet(b); !slices.Equal(got, []int{0, 1}) {
		t.Errorf("tie: set = %v, want [0 1]", got)
	}
}

// The window ends at the watchlist's newest close; Yahoo adjusted closes are used unless the Toss
// series has more than a week more of the window; a symbol without closes is listed and left out.
func TestStockCorrelationRoute(t *testing.T) {
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["AAPL","005930","000660","MSFT"]`), http.StatusNoContent)

	const tossInsert = `INSERT INTO stock_daily_candles (kind, symbol, date, open, high, low, close, volume) VALUES ('stock', ?, ?, 0, 0, 0, ?, 0)`
	const yahooInsert = `INSERT INTO stock_yahoo_candles (symbol, date, open, high, low, close, adj_close, volume) VALUES (?, ?, 0, 0, 0, 0, ?, 0)`
	insert := func(query, symbol string, closes []dailyClose) {
		t.Helper()
		tx, err := s.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		for _, c := range closes {
			if _, err := tx.Exec(query, symbol, c.date, c.close); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	us := tradingDays(t, "2025-10-01", "2026-11-27", "2026-11-26")
	x := randomReturns(3, len(us)-1)
	aapl := walkCloses(us, x)
	insert(yahooInsert, "AAPL", aapl)
	// Toss closes of AAPL halve on a split; the adjusted Yahoo series covers the same days and wins.
	for i := range aapl {
		if aapl[i].date >= "2026-10-01" {
			aapl[i].close /= 2
		}
	}
	insert(tossInsert, "AAPL", aapl)
	// 005930 mirrors AAPL on the days its market is open; it has Toss closes only.
	kr := tradingDays(t, "2025-10-01", "2026-11-26", "2026-10-09", "2026-09-24", "2026-09-25")
	var mirrored []dailyClose
	var mirroredDates []string
	for _, c := range walkCloses(us, scaledReturns(x, -1)) {
		if slices.Contains(kr, c.date) {
			mirrored, mirroredDates = append(mirrored, c), append(mirroredDates, c.date)
		}
	}
	insert(tossInsert, "005930", mirrored)
	// 000660 moves on its own; its Yahoo history stopped early, so its Toss closes are used.
	other := walkCloses(kr, randomReturns(4, len(kr)-1))
	insert(tossInsert, "000660", other)
	insert(yahooInsert, "000660", other[:len(other)-30])

	var got StockCorrelation
	getStocksJSON(t, h, "/api/stocks/correlation?window=3m", &got)
	if got.Window != "3m" || got.From == nil || *got.From != "2026-08-27" || got.To == nil || *got.To != "2026-11-27" {
		t.Fatalf("window %s from %v to %v", got.Window, got.From, got.To)
	}
	inWindow := func(dates []string) int {
		return len(dates) - slices.IndexFunc(dates, func(d string) bool { return d >= "2026-08-27" }) - 1
	}
	prices := func(i int) string {
		if p := got.Symbols[i].Prices; p != nil {
			return *p
		}
		return ""
	}
	if prices(0) != "yahoo" || prices(1) != "toss" || prices(2) != "toss" || prices(3) != "" {
		t.Errorf("prices = %s %s %s %s", prices(0), prices(1), prices(2), prices(3))
	}
	if got.Symbols[0].Returns != inWindow(us) || got.Symbols[1].Returns != inWindow(mirroredDates) || got.Symbols[2].Returns != inWindow(kr) {
		t.Errorf("returns = %+v", got.Symbols)
	}
	if !near(got.Matrix[0][1], -1) || got.Counts[0][1] != got.Symbols[1].Returns || !near(got.Matrix[1][0], *got.Matrix[0][1]) {
		t.Errorf("AAPL-005930 = %v on %d", got.Matrix[0][1], got.Counts[0][1])
	}
	if r := got.Matrix[0][2]; r == nil || math.Abs(*r) > 0.4 {
		t.Errorf("AAPL-000660 = %v", r)
	}
	if got.Matrix[3][3] != nil || got.Matrix[0][3] != nil || got.Counts[3][3] != 0 || !near(got.Matrix[2][2], 1) {
		t.Errorf("diagonal / missing: %v %v %v", got.Matrix[3][3], got.Matrix[0][3], got.Matrix[2][2])
	}
	if !slices.Equal(got.Included, []string{"AAPL", "005930", "000660"}) || got.EffectiveBets == nil || got.MeanCorrelation == nil {
		t.Errorf("included %v bets %v mean %v", got.Included, got.EffectiveBets, got.MeanCorrelation)
	}

	getStocksJSON(t, h, "/api/stocks/correlation", &got)
	if got.Window != "6m" || *got.From != "2026-05-27" {
		t.Errorf("default window %s from %v", got.Window, got.From)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/correlation?window=2y", ""), http.StatusBadRequest)

	// An empty watchlist answers empty lists, not nulls.
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `[]`), http.StatusNoContent)
	body := testutil.Body(t, h, http.MethodGet, "/api/stocks/correlation?window=1y", "", http.StatusOK)
	want := `{"window":"1y","from":null,"to":null,"minReturns":20,"symbols":[],"matrix":[],"counts":[],"included":[],` +
		`"meanCorrelation":null,"effectiveCount":null,"effectiveBets":null,"firstFactor":null}`
	if body != want+"\n" && body != want {
		t.Errorf("empty = %s", body)
	}
}
