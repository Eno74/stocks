//go:build dev

package stocks

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"stocks/internal/store"
	"stocks/internal/testutil"
)

// The demo is what the README tells a newcomer to start, and what the screenshots come from: every
// card of the home and stock tabs must have data right after it starts, with no provider configured.
func TestDemoFillsEveryCard(t *testing.T) {
	// NewDemo sets these for the process; restore them for the other tests.
	for _, key := range []string{
		"STOCKS_OWNER_EMAIL", "ECOS_API_KEY", "ECOS_BASE_URL", "FRED_API_KEY", "FRED_BASE_URL", "DART_API_KEY", "DART_BASE_URL", "DATA_GO_KR_API_KEY",
		"DATA_GO_KR_BASE_URL", "ALPHAVANTAGE_API_KEY", "ALPHAVANTAGE_BASE_URL", "SEC_BASE_URL", "SEC_DATA_BASE_URL", "FINRA_SHORT_VOLUME_BASE_URL",
		"STOCKS_DEEPSEEK_API_KEY", "DEEPSEEK_BASE_URL", institutionEnv,
	} {
		t.Setenv(key, "")
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "demo.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s, err := NewDemo(db)
	if err != nil {
		t.Fatal(err)
	}
	s.collectDemo(context.Background(), &candleCollector{s: s}, time.Now())

	var uid int64
	if err := db.QueryRow(`SELECT id FROM users WHERE email = ?`, DemoAccount).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	h := testutil.AsUser(s.routes(), uid)
	get := func(path string, out any) {
		t.Helper()
		rec := testutil.Do(h, http.MethodGet, path, "")
		testutil.Expect(t, rec, http.StatusOK)
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	kr, us := demoSymbols("KR")[0], demoSymbols("US")[0]

	var watchlist []string
	if get("/api/stocks/watchlist", &watchlist); len(watchlist) != len(demoListings) {
		t.Fatalf("watchlist = %v", watchlist)
	}
	var quotes []StockQuote
	if get("/api/stocks/quotes?symbols="+kr+","+us, &quotes); len(quotes) != 2 || quotes[0].Price <= 0 || quotes[0].Change == nil {
		t.Fatalf("quotes = %+v", quotes)
	}
	var indices []MarketIndex
	get("/api/stocks/indices", &indices)
	for _, it := range indices {
		if it.Error != nil || it.Value == nil || len(it.History) < 30 {
			t.Errorf("index %s: error %v, %d history points", it.Code, it.Error, len(it.History))
		}
	}
	var grades struct{ Grades []StockGrade }
	if get("/api/stocks/grades", &grades); len(grades.Grades) != len(demoListings) {
		t.Fatalf("graded %d of %d symbols", len(grades.Grades), len(demoListings))
	}
	for _, g := range grades.Grades {
		if g.Basis != "peers" {
			t.Errorf("%s graded on %q, want its %d watchlist peers", g.Symbol, g.Basis, len(demoListings))
		}
	}
	var returns []map[string]any
	if get("/api/stocks/returns", &returns); len(returns) != len(demoListings) || returns[0]["returns"] == nil {
		t.Fatalf("returns = %v", returns)
	}
	var correlation StockCorrelation
	if get("/api/stocks/correlation?window=6m", &correlation); len(correlation.Included) != len(demoListings) ||
		correlation.EffectiveBets == nil || correlation.MeanCorrelation == nil || *correlation.MeanCorrelation <= 0 {
		t.Errorf("correlation: included %v, bets %v, mean %v", correlation.Included, correlation.EffectiveBets, correlation.MeanCorrelation)
	}
	var theses []StockThesis
	get("/api/stocks/theses", &theses)
	statuses := map[string]int{}
	for _, th := range theses {
		statuses[th.Status]++
		if th.Latest == nil || (th.Status != thesisOpen && th.Status != thesisCanceled && th.ResolvedPrice == nil) {
			t.Errorf("thesis %d on %s: %+v", th.ID, th.Symbol, th)
		}
	}
	// Two open theses always; the near-target ones only when a walk fits them (seedDemoTheses).
	if statuses[thesisAchieved] != 2 || statuses[thesisExpired] != 1 || statuses[thesisOpen] < 2 || statuses[thesisOpen] > 4 ||
		statuses[thesisCanceled] != 1 {
		t.Errorf("thesis statuses = %v", statuses)
	}
	var scorecard ThesisScorecard
	if get("/api/stocks/theses/scorecard", &scorecard); scorecard.Total.Judged != 3 || scorecard.Total.Achieved != 2 ||
		scorecard.Total.Measured != 3 || scorecard.Total.Indexed != 3 || scorecard.Open != statuses[thesisOpen] || scorecard.Canceled != 1 {
		t.Errorf("thesis scorecard = %+v", scorecard)
	}
	var backtest struct{ Rebalances int }
	if get("/api/stocks/grades/backtest", &backtest); backtest.Rebalances < 12 {
		t.Errorf("backtest rebalances = %d", backtest.Rebalances)
	}
	var events StockEventList
	if get("/api/stocks/events", &events); len(events.Events) < len(demoListings) {
		t.Errorf("events = %d", len(events.Events))
	}
	var weather struct {
		Status  string
		Signals []struct{ Value *float64 }
	}
	if get("/api/stocks/market-weather", &weather); weather.Status != "ok" || len(weather.Signals) != 4 || weather.Signals[0].Value == nil {
		t.Errorf("weather = %+v", weather)
	}
	var levels MarketLevels
	get("/api/stocks/market-level", &levels)
	for _, l := range levels.Indices {
		if l.State == nil || l.PastStatus != "ok" || l.Past == nil || l.Past.Same.Months == 0 {
			t.Errorf("market level %+v", l)
		}
	}
	var sentiment MarketSentiment
	if get("/api/stocks/sentiment", &sentiment); len(sentiment.Indicators) < 7 {
		t.Errorf("sentiment indicators = %d", len(sentiment.Indicators))
	}
	for _, it := range sentiment.Indicators {
		if len(it.History) == 0 {
			t.Errorf("sentiment indicator %s has no history", it.ID)
		}
	}
	// Every market flow series has made-up points, the ETFs' flows too.
	var marketFlows MarketFlows
	if get("/api/stocks/market-flows", &marketFlows); len(marketFlows.Series) != len(marketFlowSpecs)+4 {
		t.Errorf("market flow series = %d", len(marketFlows.Series))
	}
	for _, s := range marketFlows.Series {
		if len(s.History) == 0 || s.Symbol != nil && s.Name == nil {
			t.Errorf("market flow %s %s: %d points, name %v", s.ID, s.Market, len(s.History), s.Name)
		}
	}
	var news StockNewsList
	if get("/api/stocks/news", &news); !news.Configured || len(news.Items) == 0 {
		t.Errorf("news = %+v", news)
	}
	for _, symbol := range []string{kr, us} {
		var disclosures StockDisclosureList
		if get("/api/stocks/disclosures?symbol="+symbol, &disclosures); disclosures.Status != "ok" || len(disclosures.Items) < 40 {
			t.Errorf("%s disclosures: status %q, %d items", symbol, disclosures.Status, len(disclosures.Items))
		}
		var insiders StockInsiderTrades
		if get("/api/stocks/insiders?symbol="+symbol, &insiders); insiders.Status != "ok" || !insiders.Tracked || len(insiders.Trades) < 10 ||
			len(insiders.Summaries) != 2 || insiders.Summaries[1].Buys+insiders.Summaries[1].Sells == 0 {
			t.Errorf("%s insiders: %+v", symbol, insiders)
		}
		var surprise StockEarningsSurprise
		get("/api/stocks/earnings-surprise?symbol="+symbol, &surprise)
		if covered := symbol == us; surprise.Covered != covered || covered && (surprise.Status != "ok" ||
			len(surprise.Quarters) != surpriseQuarters || surprise.Stats[0].Count != surpriseStatQuarters ||
			surprise.Quarters[0].ActualSurprise == nil) {
			t.Errorf("%s earnings surprise: %+v", symbol, surprise)
		}
		var valuation StockValuation
		get("/api/stocks/valuation?symbol="+symbol, &valuation)
		if valuation.Status != "ok" || valuation.Quarters < 12 || len(valuation.Series) < 24 || valuation.Quarter == nil {
			t.Errorf("%s valuation: %+v", symbol, valuation)
		}
		for _, m := range valuation.Metrics {
			if m.Current == nil || m.Bands[0].P50 == nil || m.Bands[0].Rank == nil {
				t.Errorf("%s valuation %s: %+v", symbol, m.ID, m)
			}
		}
		var fundamentals StockFundamentals
		if get("/api/stocks/fundamentals?symbol="+symbol, &fundamentals); fundamentals.Latest == nil || fundamentals.Latest.PER == nil {
			t.Errorf("%s fundamentals = %+v", symbol, fundamentals)
		}
		var candles []StockCandle
		if get("/api/stocks/candles?symbol="+symbol+"&interval=day", &candles); len(candles) < 200 {
			t.Errorf("%s daily candles = %d", symbol, len(candles))
		}
	}
	var options StockOptions
	if get("/api/stocks/options?symbol="+us, &options); !options.Covered || !options.Tracked || len(options.Snapshots) < 200 ||
		options.Snapshots[len(options.Snapshots)-1].Move == nil {
		t.Errorf("options: covered %v, tracked %v, %d snapshots", options.Covered, options.Tracked, len(options.Snapshots))
	}
	var consensus StockConsensus
	if get("/api/stocks/consensus?symbol="+kr, &consensus); consensus.Latest == nil || len(consensus.Latest.Brokers) == 0 || len(consensus.Changes) == 0 {
		t.Errorf("consensus = %+v", consensus)
	}
	var flows StockFlows
	if get("/api/stocks/flows?symbol="+kr, &flows); len(flows.Investors) == 0 || len(flows.ShortSales) == 0 ||
		flows.Investors[0].Institutions == nil || flows.Margin == nil || flows.ShortPosition == nil {
		t.Errorf("flows = %+v", flows)
	}
	var institutions StockInstitutions
	get("/api/stocks/institutions", &institutions)
	matched := 0
	for _, m := range institutions.Managers {
		if m.Status != "ok" || len(m.Quarters) != institutionQuarters || len(m.Holdings) < 5 || m.NextDue == nil {
			t.Errorf("13f manager %+v", m)
		}
		for _, h := range m.Holdings {
			matched += len(h.Symbols)
		}
	}
	if !institutions.Configured || !institutions.Matched || len(institutions.Managers) != len(demoManagers) || matched == 0 {
		t.Errorf("13f institutions: configured %v, matched %v, %d managers, %d watchlist positions", institutions.Configured,
			institutions.Matched, len(institutions.Managers), matched)
	}
	var digests StockFilingDigests
	if get("/api/stocks/filing-digests?symbol="+demoListings[0].symbol, &digests); digests.Status != "ok" || !digests.Covered ||
		len(digests.Items) != 1 || len(digests.Items[0].Lines) != 3 || len(digests.Items[0].Filings) != 2 {
		t.Errorf("filing digests = %+v", digests)
	}
}
