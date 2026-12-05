package stocks

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"stocks/internal/testutil"
)

func fv(v *float64) string {
	if v == nil {
		return "-"
	}
	return fmt.Sprintf("%.4g", *v)
}

func periodLines(ps []valuationPeriod) string {
	var out []string
	for _, p := range ps {
		f := p.flows
		out = append(out, fmt.Sprintf("%s filed %s rev %s op %s da %s ni %s eps %s eq %s cash %s debt %s sh %s",
			p.end, p.filed, fv(f[flowRevenue]), fv(f[flowOperating]), fv(f[flowDepreciation]), fv(f[flowNetIncome]),
			fv(f[flowEPS]), fv(p.equity), fv(p.cash), fv(p.debt), fv(p.shares)))
	}
	return strings.Join(out, "\n")
}

func fact(start, end string, val float64, form, filed string) edgarFact {
	return edgarFact{Start: start, End: end, Val: val, Form: form, Filed: filed}
}

// valuationFacts are made-up XBRL facts of a calendar-year company that split 2:1 on 2025-05-15: revenue
// tagged SalesRevenueNet for 2024 and RevenueFromContractWithCustomer… from 2025 (which restated 2024 in
// 2026), year-to-date 10-Q spans with their comparatives, and an 8-K figure to ignore.
func valuationFacts() map[string]map[string][]edgarFact {
	q1, h1, fy := "2025-04-30", "2025-07-30", "2025-02-10"
	return map[string]map[string][]edgarFact{
		"revenue": {
			"SalesRevenueNet": {fact("2024-01-01", "2024-12-31", 400, "10-K", fy)},
			"RevenueFromContractWithCustomerExcludingAssessedTax": {
				fact("2024-01-01", "2024-03-31", 90, "10-Q", "2024-04-30"),
				fact("2025-01-01", "2025-03-31", 110, "10-Q", q1), fact("2024-01-01", "2024-03-31", 90, "10-Q", q1),
				fact("2025-01-01", "2025-06-30", 230, "10-Q", h1), fact("2024-01-01", "2024-06-30", 190, "10-Q", h1),
				fact("2024-01-01", "2024-12-31", 380, "10-K", "2026-02-10"),
			},
			"Revenues": {fact("2025-04-01", "2025-06-30", 999, "8-K", "2025-07-20")},
		},
		"netIncome": {"NetIncomeLoss": {
			fact("2024-01-01", "2024-03-31", 8, "10-Q", "2024-04-30"), fact("2024-01-01", "2024-12-31", 40, "10-K", fy),
			fact("2025-01-01", "2025-03-31", 12, "10-Q", q1), fact("2024-01-01", "2024-03-31", 8, "10-Q", q1),
			fact("2025-01-01", "2025-06-30", 25, "10-Q", h1), fact("2024-01-01", "2024-06-30", 18, "10-Q", h1),
		}},
		"operating": {"OperatingIncomeLoss": {
			fact("2024-01-01", "2024-12-31", 50, "10-K", fy),
			fact("2025-01-01", "2025-06-30", 30, "10-Q", h1), fact("2024-01-01", "2024-06-30", 26, "10-Q", h1),
		}},
		"depreciation": {"Depreciation": {
			fact("2024-01-01", "2024-12-31", 20, "10-K", fy),
			fact("2025-01-01", "2025-06-30", 11, "10-Q", h1), fact("2024-01-01", "2024-06-30", 9, "10-Q", h1),
		}},
		"amortization": {"AmortizationOfIntangibleAssets": {fact("2024-01-01", "2024-12-31", 2, "10-K", fy)}},
		// Before the split until the H1 10-Q, which restates H1 2024.
		"eps": {"EarningsPerShareDiluted": {
			fact("2024-01-01", "2024-03-31", 0.80, "10-Q", "2024-04-30"), fact("2024-01-01", "2024-12-31", 4.00, "10-K", fy),
			fact("2025-01-01", "2025-03-31", 1.20, "10-Q", q1), fact("2024-01-01", "2024-03-31", 0.80, "10-Q", q1),
			fact("2025-01-01", "2025-06-30", 1.25, "10-Q", h1), fact("2024-01-01", "2024-06-30", 0.90, "10-Q", h1),
		}},
		"shares": {"WeightedAverageNumberOfDilutedSharesOutstanding": {
			fact("2024-01-01", "2024-12-31", 10.2, "10-K", fy), fact("2025-01-01", "2025-03-31", 10, "10-Q", q1),
			fact("2025-01-01", "2025-06-30", 20.1, "10-Q", h1), fact("2025-04-01", "2025-06-30", 20.2, "10-Q", h1),
		}},
		"equity": {"StockholdersEquity": {
			fact("", "2024-12-31", 100, "10-K", fy), fact("", "2025-03-31", 105, "10-Q", q1), fact("", "2025-06-30", 110, "10-Q", h1),
		}},
		"cash":           {"CashAndCashEquivalentsAtCarryingValue": {fact("", "2025-06-30", 30, "10-Q", h1)}},
		"debtTotal":      {"LongTermDebt": {fact("", "2024-12-31", 60, "10-K", fy)}},
		"debtShort":      {"ShortTermBorrowings": {fact("", "2024-12-31", 2, "10-K", fy)}},
		"debtNoncurrent": {"LongTermDebtNoncurrent": {fact("", "2025-06-30", 50, "10-Q", h1)}},
		"debtCurrent":    {"LongTermDebtCurrent": {fact("", "2025-06-30", 5, "10-Q", h1)}},
		"paper":          {"CommercialPaper": {fact("", "2025-06-30", 3, "10-Q", h1)}},
		"currentDebt":    {"DebtCurrent": {fact("", "2025-03-31", 7, "10-Q", q1)}},
	}
}

var valuationSplits = []stockSplit{{date: "2025-05-15", numerator: 2, denominator: 1}}

// TestEdgarValuationPeriods: trailing twelve months from year-to-date spans as first reported (the 2026
// restatement does not reach back), the concept that reported a period first, split-adjusted EPS and
// shares, the debt parts, and no quarter without anything to value with.
func TestEdgarValuationPeriods(t *testing.T) {
	got := periodLines(edgarValuationPeriods(valuationFacts(), valuationSplits, "2026-12-04", "2024-01-01"))
	want := strings.Join([]string{
		"2024-12-31 filed 2025-02-10 rev 400 op 50 da 22 ni 40 eps 2 eq 100 cash - debt 62 sh 20.4",
		"2025-03-31 filed 2025-04-30 rev 420 op - da - ni 44 eps 2.2 eq 105 cash - debt 7 sh 20",
		"2025-06-30 filed 2025-07-30 rev 440 op 54 da 22 ni 47 eps 2.35 eq 110 cash 30 debt 58 sh 20.2",
	}, "\n")
	if got != want {
		t.Errorf("periods\n%s\nwant\n%s", got, want)
	}
}

func dartLine(statement, id, name, current, currentYTD, prior, priorQuarter, priorYTD string) dartAccount {
	return dartAccount{Statement: statement, ID: id, Name: name, Current: current, CurrentYTD: currentYTD, Prior: prior,
		PriorQuarter: priorQuarter, PriorYTD: priorYTD}
}

const dartNonstandard = "-표준계정코드 미사용-"

func dartAnnualRows() []dartAccount {
	rows := []dartAccount{
		dartLine("IS", "ifrs-full_Revenue", "매출액", "1,000", "", "", "", ""),
		dartLine("IS", "dart_OperatingIncomeLoss", "영업이익", "100", "", "", "", ""),
		dartLine("IS", "ifrs-full_ProfitLoss", "당기순이익", "70", "", "", "", ""),
		dartLine("IS", "ifrs-full_ProfitLossAttributableToOwnersOfParent", "지배기업 소유주지분", "60", "", "", "", ""),
		dartLine("IS", "ifrs-full_BasicEarningsLossPerShare", "기본주당이익", "600", "", "", "", ""),
		dartLine("CF", "ifrs-full_AdjustmentsForDepreciationExpense", "감가상각비", "40", "", "", "", ""),
		dartLine("CF", dartNonstandard, "무형자산 상각비", "5", "", "", "", ""),
		dartLine("CF", dartNonstandard, "유형자산처분이익", "-3", "", "", "", ""),
		dartLine("BS", "ifrs-full_EquityAttributableToOwnersOfParent", "지배기업 소유주지분", "800", "", "", "", ""),
		dartLine("BS", "ifrs-full_Equity", "자본총계", "900", "", "", "", ""),
		dartLine("BS", "ifrs-full_CashAndCashEquivalents", "현금및현금성자산", "150", "", "", "", ""),
		dartLine("BS", "ifrs-full_ShortTermBorrowings", "단기차입금", "30", "", "", "", ""),
		dartLine("BS", dartNonstandard, "사채", "70", "", "", "", ""),
		dartLine("BS", dartNonstandard, "사채할인발행차금", "-1", "", "", "", ""),
		dartLine("BS", dartNonstandard, "장기 차입금", "20", "", "", "", ""),
	}
	rows[0].Receipt = "20250311000123"
	return rows
}

func dartQ1Rows() []dartAccount {
	rows := []dartAccount{
		// A first quarter may leave the year to date blank: it is the quarter.
		dartLine("CIS", "ifrs-full_Revenue", "매출액", "300", "", "", "250", ""),
		dartLine("CIS", "dart_OperatingIncomeLoss", "영업이익", "30", "30", "", "20", "20"),
		dartLine("CIS", "ifrs-full_ProfitLossAttributableToOwnersOfParent", "지배기업 소유주지분", "18", "18", "", "15", "15"),
		dartLine("CIS", "ifrs-full_BasicEarningsLossPerShare", "기본주당이익", "180", "180", "", "150", "150"),
		dartLine("CF", "ifrs-full_AdjustmentsForDepreciationExpense", "감가상각비", "12", "", "10", "", ""),
		dartLine("CF", dartNonstandard, "무형자산상각비", "2", "", "1", "", ""),
		dartLine("BS", "ifrs-full_EquityAttributableToOwnersOfParent", "지배기업 소유주지분", "820", "", "800", "", ""),
		dartLine("BS", "ifrs-full_CashAndCashEquivalents", "현금및현금성자산", "140", "", "150", "", ""),
		dartLine("BS", "ifrs-full_ShortTermBorrowings", "단기차입금", "25", "", "30", "", ""),
	}
	rows[0].Receipt = "20250515000077"
	return rows
}

// TestDartValuationPeriods: a business report's year, a first quarter's year to date plus that year less
// the first quarter before, lines without a standard id matched by name, and a 5:1 split between the
// quarter end and its report (EPS restated in the report, the share count not).
func TestDartValuationPeriods(t *testing.T) {
	splits := []stockSplit{{date: "2025-04-10", numerator: 5, denominator: 1}}
	annual, err := dartReportOf(dartAnnualRows(), dartAnnualReport, "2024-12-31")
	if err != nil {
		t.Fatal(err)
	}
	fy := dartPeriod(annual, dartAnnualReport, flowSet{}, new(10.0), splits, "2026-12-04")
	q1, err := dartReportOf(dartQ1Rows(), dartReports[0].code, "2025-03-31")
	if err != nil {
		t.Fatal(err)
	}
	first := dartPeriod(q1, dartReports[0].code, fy.flows, new(10.0), splits, "2026-12-04")
	got := periodLines([]valuationPeriod{fy, first})
	want := strings.Join([]string{
		"2024-12-31 filed 2025-03-11 rev 1000 op 100 da 45 ni 60 eps 120 eq 800 cash 150 debt 120 sh 50",
		"2025-03-31 filed 2025-05-15 rev 1050 op 110 da 48 ni 63 eps 150 eq 820 cash 140 debt 25 sh 50",
	}, "\n")
	if got != want {
		t.Errorf("periods\n%s\nwant\n%s", got, want)
	}
	if _, err := dartReportOf([]dartAccount{{Receipt: "2025"}}, dartAnnualReport, "2024-12-31"); err == nil {
		t.Error("a malformed receipt number was accepted")
	}
}

func weekdayCloses(from, to string, price func(day string) float64) []dailyClose {
	var out []dailyClose
	for d := from; d <= to; d = addDate(d, 1) {
		t, _ := time.Parse("2006-01-02", d)
		if t.Weekday() == time.Saturday || t.Weekday() == time.Sunday {
			continue
		}
		out = append(out, dailyClose{d, price(d)})
	}
	return out
}

// TestValuationDays: a day uses the newest quarter filed before it, never on its filing day; a figure the
// newest quarter lacks comes from an older one, a loss does not; quarters go stale; per-share figures
// follow the splits after their basis; EV/EBITDA needs positive EBITDA and EV.
func TestValuationDays(t *testing.T) {
	q := func(end, filed string, eps, revenue, equity *float64) valuationPeriod {
		return valuationPeriod{end: end, filed: filed, basis: "2024-01-02", equity: equity, shares: new(10.0), cash: new(100.0),
			flows: flowSet{flowRevenue: revenue, flowOperating: new(30.0), flowDepreciation: new(10.0), flowNetIncome: new(50.0), flowEPS: eps}}
	}
	periods := []valuationPeriod{
		q("2024-06-30", "2024-08-01", new(4.0), nil, new(500.0)), // no revenue tagged
		q("2024-03-31", "2024-05-01", new(5.0), new(200.0), new(400.0)),
		q("2024-09-30", "2024-11-01", new(-1.0), nil, new(-5.0)), // a loss and negative equity
	}
	splits := []stockSplit{{date: "2024-07-01", numerator: 2, denominator: 1}}
	closes := []dailyClose{
		{"2024-05-01", 50}, {"2024-05-02", 50}, {"2024-08-01", 60}, {"2024-08-02", 60},
		{"2024-11-04", 70}, {"2025-06-30", 80},
	}
	vals, why, used := valuationDays(periods, closes, splits, "2026-12-04")
	var lines []string
	for k, c := range closes {
		line := c.date
		for m := range valuationMetrics {
			if vals[k][m] != nil {
				line += " " + fv(vals[k][m])
			} else {
				line += " " + why[k][m]
			}
		}
		lines = append(lines, fmt.Sprintf("%s q%d", line, used[k]))
	}
	// 20 shares (10 before the 2:1 split), EPS halved. EV = cap − 100 cash; EBITDA 40.
	want := strings.Join([]string{
		"2024-05-01 no-data no-data no-data no-data q-1",
		"2024-05-02 20 2.5 5 22.5 q1",
		"2024-08-01 24 3 6 27.5 q1",
		"2024-08-02 30 2.4 6 27.5 q0",
		"2024-11-04 deficit impaired no-data 32.5 q2", // the quarter with revenue is stale by then
		"2025-06-30 no-data no-data no-data no-data q-1",
	}, "\n")
	if got := strings.Join(lines, "\n"); got != want {
		t.Errorf("days\n%s\nwant\n%s", got, want)
	}

	deficit := valuationPeriod{end: "2024-03-31", filed: "2024-04-01", basis: "2024-04-01", shares: new(1.0), cash: new(500.0),
		flows: flowSet{flowOperating: new(-5.0), flowDepreciation: new(1.0)}}
	cashRich := deficit
	cashRich.flows = flowSet{flowOperating: new(5.0), flowDepreciation: new(1.0)}
	for _, c := range []struct {
		p    valuationPeriod
		want string
	}{{deficit, missingDeficit}, {cashRich, missingNegativeEV}} {
		if _, why := c.p.multiples(100, 1); why[3] != c.want {
			t.Errorf("EV/EBITDA %v, want %s", why[3], c.want)
		}
	}
}

// TestValuationBand: percentiles of the days in the window with a value, where the newest lies among
// them, and nothing below valuationMinDays days.
func TestValuationBand(t *testing.T) {
	closes := weekdayCloses("2025-01-01", "2026-12-04", func(string) float64 { return 1 })
	vals := make([][4]*float64, len(closes))
	for k := range closes {
		if k%5 != 4 { // every fifth day a loss: no value
			vals[k][0] = new(float64(k))
		}
	}
	last := len(vals) - 1
	vals[last][0] = new(float64(last) / 2)
	var xs []float64
	for k := range closes {
		if vals[k][0] != nil {
			xs = append(xs, *vals[k][0])
		}
	}
	slices.Sort(xs)
	b := valuationBand(5, closes, vals, 0)
	if b.Days != len(xs) || b.From == nil || *b.From != "2025-01-01" || b.P50 == nil || b.Rank == nil {
		t.Fatalf("band %+v, %d days", b, len(xs))
	}
	if math.Abs(*b.P50-quantile(xs, 0.5)) > 1e-9 || math.Abs(*b.P10-quantile(xs, 0.1)) > 1e-9 ||
		math.Abs(*b.P90-quantile(xs, 0.9)) > 1e-9 || math.Abs(*b.Rank-0.5) > 0.01 || *b.P25 >= *b.P75 {
		t.Errorf("band %+v", b)
	}
	short := valuationBand(5, closes[len(closes)-100:], vals[len(vals)-100:], 0)
	if short.Days < 80 || short.P50 != nil || short.Rank != nil {
		t.Errorf("short band %+v", short)
	}
	// One year back from the last day keeps the days after it.
	if one := valuationBand(1, closes, vals, 0); one.From == nil || *one.From <= "2025-12-04" {
		t.Errorf("one-year band from %v", one.From)
	}
}

// valuationUpstream serves the EDGAR company facts of valuationFacts as AAPL's and DART reports of 005930:
// the 2024 business report and the 2025 first quarter (consolidated), nothing else.
type valuationUpstream struct {
	mu    sync.Mutex
	calls map[string]int
}

func (u *valuationUpstream) count(key string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls[key]
}

func newValuationUpstream(t *testing.T) (*valuationUpstream, *httptest.Server) {
	u := &valuationUpstream{calls: map[string]int{}}
	var usgaap = map[string]map[string]map[string][]edgarFact{}
	for figure, concepts := range valuationFacts() {
		for name, facts := range concepts {
			usgaap[name] = map[string]map[string][]edgarFact{"units": {edgarValuationConcepts[figure].unit: facts}}
		}
	}
	facts, err := json.Marshal(map[string]any{"facts": map[string]any{"us-gaap": usgaap}})
	if err != nil {
		t.Fatal(err)
	}
	corpZip := dartCorpZip(t)
	report := func(rows []dartAccount) string {
		for i := range rows {
			rows[i].Receipt = rows[0].Receipt
		}
		data, _ := json.Marshal(map[string]any{"status": "000", "list": rows})
		return string(data)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		key := r.URL.Path
		if strings.HasPrefix(key, "/api/") && !strings.HasPrefix(key, "/api/xbrl/") && key != "/api/corpCode.xml" {
			key += ":" + q.Get("bsns_year") + ":" + q.Get("reprt_code") + ":" + q.Get("fs_div")
		}
		u.mu.Lock()
		u.calls[r.URL.Path]++
		u.calls[key]++
		u.mu.Unlock()
		switch key {
		case "/files/company_tickers.json":
			fmt.Fprint(w, `{"0":{"cik_str":320193,"ticker":"AAPL"}}`)
		case "/api/xbrl/companyfacts/CIK0000320193.json":
			w.Write(facts)
		case "/api/corpCode.xml":
			w.Write(corpZip)
		case "/api/fnlttSinglAcntAll.json:2024:11011:CFS":
			fmt.Fprint(w, report(dartAnnualRows()))
		case "/api/fnlttSinglAcntAll.json:2025:11013:CFS":
			fmt.Fprint(w, report(dartQ1Rows()))
		case "/api/stockTotqySttus.json:2024:11011:", "/api/stockTotqySttus.json:2025:11013:":
			fmt.Fprint(w, `{"status":"000","list":[{"se":"보통주","distb_stock_co":"9"},{"se":"합계","distb_stock_co":"10"}]}`)
		default:
			if strings.HasPrefix(key, "/api/") {
				fmt.Fprint(w, `{"status":"013","message":"조회된 데이타가 없습니다."}`)
				return
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return u, srv
}

// TestStockValuation: a watchlist symbol fetches its statements in the background and answers its bands
// over the stored closes; other symbols fetch nothing; a domestic symbol reads DART, asking only for
// recent reports once it has been fetched; without the DART key domestic symbols are unconfigured.
func TestStockValuation(t *testing.T) {
	u, srv := newValuationUpstream(t)
	t.Setenv("SEC_BASE_URL", srv.URL)
	t.Setenv("SEC_DATA_BASE_URL", srv.URL)
	t.Setenv("DART_API_KEY", "dartkey")
	t.Setenv("DART_BASE_URL", srv.URL)
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	s.valuations.edgar.gap, s.stocks.dart.gap = 0, 0
	ctx := context.Background()
	now := time.Date(2025, 12, 1, 3, 0, 0, 0, time.UTC)
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["AAPL","005930"]`), http.StatusNoContent)
	if _, err := s.db.Exec(`INSERT INTO stock_splits (symbol, date, numerator, denominator) VALUES ('AAPL', '2025-05-15', 2, 1)`); err != nil {
		t.Fatal(err)
	}
	// Yahoo closes for AAPL, Toss closes for 005930: 11 a day, 100 after the split. The domestic ones end
	// in August, while the first quarter of 2025 still values them.
	for _, c := range weekdayCloses("2024-01-01", "2025-11-28", func(d string) float64 {
		if d > "2025-05-15" {
			return 100
		}
		return 11
	}) {
		if _, err := s.db.Exec(`INSERT INTO stock_yahoo_candles (symbol, date, open, high, low, close, adj_close, volume)
			VALUES ('AAPL', ?, ?, ?, ?, ?, ?, 1)`, c.date, c.close, c.close, c.close, c.close, c.close*0.9); err != nil {
			t.Fatal(err)
		}
		if c.date > "2025-08-29" {
			continue
		}
		if _, err := s.db.Exec(`INSERT INTO stock_daily_candles (kind, symbol, date, open, high, low, close, volume)
			VALUES ('stock', '005930', ?, ?, ?, ?, ?, 1)`, c.date, c.close, c.close, c.close, c.close); err != nil {
			t.Fatal(err)
		}
	}
	get := func(symbol string) StockValuation {
		t.Helper()
		var out StockValuation
		if err := json.Unmarshal([]byte(testutil.Body(t, h, http.MethodGet, "/api/stocks/valuation?symbol="+symbol, "", http.StatusOK)), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/valuation?symbol=x!", ""), http.StatusBadRequest)
	if other := get("MSFT"); other.Tracked || other.Status != "ok" || other.FetchedAt != nil || len(other.Metrics) != 4 ||
		len(other.Metrics[0].Bands) != 2 || other.Metrics[0].Current != nil || other.Statements == nil || len(other.Statements) != 0 {
		t.Fatalf("untracked %+v", other)
	}
	if first := get("AAPL"); first.Status != "pending" || !first.Tracked || first.Source != "edgar" || first.Quarters != 0 {
		t.Fatalf("before the first fetch %+v", first)
	}

	if err := s.valuations.fetch(ctx, "AAPL", now); err != nil {
		t.Fatal(err)
	}
	us := get("AAPL")
	if us.Status != "ok" || us.FetchedAt == nil || us.Quarters != 3 || us.Date == nil || *us.Date != "2025-11-28" ||
		us.PriceSource == nil || *us.PriceSource != "yahoo" || us.Quarter == nil || us.Quarter.End != "2025-06-30" {
		t.Fatalf("after the fetch %+v", us)
	}
	// The stored quarters as filed, oldest first: TTM flows and the quarter-end equity of the newest.
	if n := len(us.Statements); n != 3 || us.Statements[n-1].End != "2025-06-30" || fv(us.Statements[n-1].Revenue) != "440" ||
		fv(us.Statements[n-1].OperatingIncome) != "54" || fv(us.Statements[n-1].Equity) != "110" || us.Statements[0].End >= us.Statements[1].End {
		t.Errorf("statements %+v", us.Statements)
	}
	// 100 / 2.35 TTM EPS; 100 × 20.2 shares / 110 equity; / 440 revenue; (2020 + 58 debt − 30 cash) / (54 + 22).
	for i, want := range []float64{100 / 2.35, 2020.0 / 110, 2020.0 / 440, 2048.0 / 76} {
		if m := us.Metrics[i]; m.Current == nil || math.Abs(*m.Current-want) > 1e-9 || m.Missing != nil {
			t.Errorf("%s = %v, want %v", m.ID, fv(m.Current), want)
		}
	}
	// The first quarter is public from 2025-02-11: under a year of days, too few for a band.
	if b := us.Metrics[0].Bands[0]; b.Years != 5 || b.From == nil || *b.From != "2025-02-11" || b.Days < 150 || b.P50 != nil || b.Rank != nil {
		t.Errorf("PER band %+v", b)
	}
	if n := len(us.Series); n != 10 || us.Series[0].Date != "2025-02-28" || us.Series[n-1].Date != "2025-11-28" || us.Series[0].PER == nil {
		t.Errorf("series %+v", us.Series)
	}

	if kr := get("005930"); kr.Status != "pending" || kr.Source != "dart" {
		t.Fatalf("domestic before the fetch %+v", kr)
	}
	if err := s.valuations.fetch(ctx, "005930", now); err != nil {
		t.Fatal(err)
	}
	// Every report of 2014 to 2025 whose quarter ended: 47, each consolidated then separate unless found.
	if n := u.count("/api/fnlttSinglAcntAll.json"); n != 2*47-2 {
		t.Errorf("first DART fetch: %d statement calls", n)
	}
	kr := get("005930")
	if kr.Status != "ok" || kr.Quarters != 2 || kr.PriceSource == nil || *kr.PriceSource != "toss" || kr.Quarter == nil ||
		kr.Quarter.End != "2025-03-31" || kr.Metrics[0].Current == nil || math.Abs(*kr.Metrics[0].Current-100.0/630) > 1e-9 {
		t.Fatalf("domestic %+v", kr)
	}
	// A week on, only the reports of the last 400 days are asked again; the older quarter stays stored.
	if err := s.valuations.fetch(ctx, "005930", now.Add(8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := u.count("/api/fnlttSinglAcntAll.json") - (2*47 - 2); n != 2*4-2 {
		t.Errorf("second DART fetch: %d statement calls", n)
	}
	if kr := get("005930"); kr.Quarters != 2 {
		t.Errorf("after the second fetch %d quarters", kr.Quarters)
	}

	s.valuations.dart.key = ""
	if kr := get("005930"); kr.Status != "unconfigured" || kr.Quarters != 0 {
		t.Errorf("without a DART key %+v", kr)
	}
}
