//go:build dev

package stocks

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	kisapi "stocks/internal/brokerapi/kis"
	tossapi "stocks/internal/brokerapi/toss"
	"stocks/internal/shared"
)

// Demo mode of a dev build (STOCKS_DEMO=1): the whole service over made-up data, for working on the
// page and for screenshots. Prices, candles, indices and FX come from the demo upstream through the
// real Toss and KIS clients; the tables the other collectors would fill (events, filings, consensus,
// fundamentals, valuation quarters, flows, news, option metrics, market weather, sentiment) are seeded once,
// and those collectors are not started. No real provider is called and no real company, broker or account appears.

// DemoAccount is the only account of the demo; the dev login signs in as it.
const DemoAccount = "demo@example.com"

// NewDemo points every provider at the demo upstream, builds the server as New does and seeds db
// when it holds no account yet.
func NewDemo(db *sql.DB) (*Server, error) {
	up, err := startDemoUpstream()
	if err != nil {
		return nil, err
	}
	// Keys only switch the sources on; the demo upstream checks none of them.
	for key, value := range map[string]string{
		"STOCKS_OWNER_EMAIL": DemoAccount,
		"ECOS_API_KEY":       "demo", "ECOS_BASE_URL": up.url + "/ecos",
		"FRED_API_KEY": "demo", "FRED_BASE_URL": up.url + "/none",
		"DART_API_KEY": "demo", "DART_BASE_URL": up.url + "/none",
		"DATA_GO_KR_API_KEY": "demo", "DATA_GO_KR_BASE_URL": up.url + "/none",
		"ALPHAVANTAGE_API_KEY": "demo", "ALPHAVANTAGE_BASE_URL": up.url + "/none",
		"SEC_BASE_URL": up.url + "/none", "SEC_DATA_BASE_URL": up.url + "/none",
		"FINRA_SHORT_VOLUME_BASE_URL": up.url + "/none", "YAHOO_BASE_URL": up.url + "/none", "KRX_DATA_BASE_URL": up.url + "/none",
		"STOCKS_DEEPSEEK_API_KEY": "demo", "DEEPSEEK_BASE_URL": up.url + "/deepseek",
		institutionEnv: demoManagerCIKs(),
	} {
		if err := os.Setenv(key, value); err != nil {
			return nil, err
		}
	}
	// The demo upstream is in this process: no pacing, and nothing reaches out on its own.
	kis := kisapi.New("demo", "demo", up.url+"/kis")
	kis.Gap, kis.ThrottleWait = 0, 0
	s := New(db, Brokers{Toss: tossapi.New("demo", "demo", up.url+"/toss").Market(), KIS: kis.Market()})
	s.stocks.toss.universeGap = 0
	// Set here rather than through TOSS_WS_URL, which takes only an HTTPS URL and would fall back to Toss.
	s.stocks.live.wsURL = up.url + "/toss/ws"
	s.shortVolume = nil
	s.yahoo, s.options = nil, nil
	s.events.autoKick = false
	s.disclosures.autoRefresh = false
	s.insiders.autoRefresh = false
	s.institutions.autoRefresh = false
	s.institutions.titles, s.institutions.titlesAt = demoTitles(), time.Now()
	s.surprises.autoRefresh = false
	s.valuations.autoRefresh = false
	s.news.autoKick = false
	s.marketFlows.autoKick = false
	// The two made-up US large-cap ETFs stand in for the strategies' overseas ETFs.
	s.WatchETFFlows([]string{demoETFs[0].symbol, demoETFs[3].symbol})
	// No Discord: the morning summary card reads the default time and the summary seedDemoMorning records.
	morning, _ := ParseMorningTime("")
	s.morningAt.Store(&morning)

	var seeded bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM users)`).Scan(&seeded); err != nil {
		return nil, err
	}
	if !seeded {
		if err := s.seedDemo(context.Background(), up, time.Now()); err != nil {
			return nil, fmt.Errorf("seed: %w", err)
		}
	}
	return s, nil
}

// StartDemo runs what the demo keeps: daily candles from the demo upstream with the grades computed
// from them, and the trade stream relaying the demo upstream's made-up trades.
func (s *Server) StartDemo(ctx context.Context) {
	go func() {
		c := &candleCollector{s: s}
		s.collectDemo(ctx, c, time.Now())
		c.run(ctx)
	}()
	go s.stocks.live.run(ctx)
}

// collectDemo fills the candles of both markets and grades the watchlist over them.
func (s *Server) collectDemo(ctx context.Context, c *candleCollector, now time.Time) {
	for _, m := range candleMarkets {
		c.collect(ctx, m.market, now)
	}
	// The first market was graded before the other had candles, so its symbols had too few
	// peers. Grade once more over both; stored grades are otherwise never rewritten.
	if _, err := s.db.ExecContext(ctx, `DELETE FROM stock_grade_builds; DELETE FROM stock_grades`); err != nil {
		log.Printf("demo: reset grades: %v", err)
	}
	s.updateGrades(ctx, now)
}

// weekdays lists the n newest weekdays up to day, oldest first, as YYYY-MM-DD.
func weekdays(day time.Time, n int) []string {
	out := make([]string, n)
	for i := n - 1; i >= 0; day = day.AddDate(0, 0, -1) {
		if day.Weekday() != time.Saturday && day.Weekday() != time.Sunday {
			out[i] = day.Format(shared.DateLayout)
			i--
		}
	}
	return out
}

// seedDemo stores the demo account, its watchlist, its theses and everything the collectors that are
// not started would have stored, dated relative to now.
func (s *Server) seedDemo(ctx context.Context, up *demoUpstream, now time.Time) error {
	var uid int64
	// The subject the dev login signs in with, so that login finds this account.
	if err := s.db.QueryRowContext(ctx, `INSERT INTO users (google_sub, email, created_at) VALUES (?, ?, ?) RETURNING id`,
		"dev:"+DemoAccount, DemoAccount, now.UnixMilli()).Scan(&uid); err != nil {
		return err
	}
	for i, l := range demoListings {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO stock_watchlist (user_id, position, symbol) VALUES (?, ?, ?)`, uid, i, l.symbol); err != nil {
			return err
		}
	}
	seoul := now.In(shared.Seoul)
	for _, seed := range []func(context.Context, time.Time) error{
		s.seedDemoWeather, s.seedDemoSentiment, s.seedDemoEvents, s.seedDemoDisclosures, s.seedDemoDigests, s.seedDemoInsiders,
		s.seedDemoSurprises, s.seedDemoInstitutions, s.seedDemoValuations,
		s.seedDemoConsensus, s.seedDemoFundamentals, s.seedDemoFlows, s.seedDemoNews, s.seedDemoMorning, s.seedDemoMarketEvents,
		s.seedDemoMarketFlows, s.seedDemoLevels,
	} {
		if err := seed(ctx, seoul); err != nil {
			return err
		}
	}
	if err := s.seedDemoTheses(ctx, uid, up, now); err != nil {
		return err
	}
	if err := s.seedDemoAlerts(ctx, uid, up, now); err != nil {
		return err
	}
	if err := s.seedDemoWeekly(ctx, now); err != nil {
		return err
	}
	return s.seedDemoOptions(ctx, up, now)
}

// seedDemoMarketEvents stores the projected distribution ex-dates of two demo ETFs as the market events
// refresh would (market_events.go), from made-up quarterly distributions of the past year: one that
// distributes in this month's quarter cycle, one in the next month's.
func (s *Server) seedDemoMarketEvents(ctx context.Context, now time.Time) error {
	today := now.Format(shared.DateLayout)
	var events []MarketEvent
	for i, etf := range []demoListing{demoETFs[2], demoETFs[0]} {
		var past []string
		for back := 12 - i; back > 0; back -= 3 {
			past = append(past, now.AddDate(0, -back, 0).Format("2006-01")+"-27")
		}
		events = append(events, distributionEvents(etf.symbol, etf.name, past, today)...)
	}
	return s.replaceMarketEvents(ctx, "demo", events, now)
}

// demoWeeks are the made-up trading weeks of the two reviews before the latest one due, newest first.
var demoWeeks = []WeeklyTrading{
	{Running: true, Mode: "paper", Account: WeeklyBook{Return: new(0.0041), Drawdown: new(0.0032)}, Benchmark: new(0.0068), SP500: new(0.512),
		Sleeves: []WeeklyBook{{ID: "dca", Return: new(0.0063), Drawdown: new(0.0041)}, {ID: "cash", Return: new(0.0006), Drawdown: new(0.0)},
			{ID: "momentum", Return: new(0.0021), Drawdown: new(0.0087)}, {ID: "drift", Return: new(-0.0114), Drawdown: new(0.0162)}},
		Orders: []WeeklyCount{{"체결", 4}, {"취소", 1}}, Held: []WeeklyCount{{"호가 간격", 1}},
		Rejected: []WeeklyCount{{"가격 범위", 2}, {"재주문 간격", 1}}, Halts: []WeeklyCount{},
		AB: &WeeklyAB{From: "2026-12-07", To: "2026-12-18", Days: 10, MinDays: 60,
			A: WeeklyABBook{Return: 0.0112, CAGR: 0.34, MaxDrawdown: 0.0091, Volatility: 0.071, Sharpe: 4.2, Sortino: 6.8, Calmar: 37.4,
				Turnover: 0.42},
			B: WeeklyABBook{Return: 0.0098, CAGR: 0.29, MaxDrawdown: 0.0064, Volatility: 0.058, Sharpe: 4.5, Sortino: 7.1, Calmar: 45.3,
				Turnover: 0.38},
			ReturnGain: -0.05, SharpeGain: 0.3, DrawdownRise: -0.0027, DrawdownLimit: 0.05, Decision: "early"}},
	{Running: true, Mode: "paper", Account: WeeklyBook{Return: new(-0.0027), Drawdown: new(0.0058)}, Benchmark: new(-0.0091), SP500: new(0.498),
		Sleeves: []WeeklyBook{{ID: "dca", Return: new(-0.0049), Drawdown: new(0.0072)}, {ID: "cash", Return: new(0.0005), Drawdown: new(0.0)},
			{ID: "momentum", Return: new(-0.0012), Drawdown: new(0.0064)}, {ID: "drift", Return: new(0.0035), Drawdown: new(0.0021)}},
		Orders: []WeeklyCount{{"체결", 3}}, Held: []WeeklyCount{},
		Rejected: []WeeklyCount{{"운용 자금 한도", 1}}, Halts: []WeeklyCount{{"시세 멈춤", 1}}},
}

// demoWeekLines are what the demo's AI would have written of demoWeeks.
var demoWeekLines = [][]string{
	{"계좌는 이번 주 올랐지만 S&P 500 단순 보유보다는 조금 뒤졌습니다.",
		"실적 드리프트 묶음의 하락과 낙폭이 가장 컸으니 그 묶음의 체결과 보유를 먼저 확인하면 됩니다.",
		"거절은 가격 범위 검사에 몰려 있어 주문 시점의 시세 움직임을 보면 원인을 좁힐 수 있습니다."},
	{"계좌는 소폭 내렸지만 S&P 500 단순 보유보다는 덜 내렸습니다.",
		"시세 멈춤으로 한 번 자동 정지가 있었으니 그날의 시세 수집 기록을 확인할 만합니다."},
}

// seedDemoWeekly stores the reviews of the two weeks before the latest one due as made and posted on
// time, with made-up trading weeks and AI sentences (and made-up misses when no demo thesis was decided
// then); the review loop makes the latest one itself. Nothing is posted anywhere.
func (s *Server) seedDemoWeekly(ctx context.Context, now time.Time) error {
	at, _ := ParseWeeklyTime("")
	week, sunday, due := weeklyDue(now, at)
	for i := range demoWeeks {
		back := -7 * (i + 1)
		made := due.AddDate(0, 0, back)
		rep, err := s.weeklyReport(ctx, addDate(week, back), addDate(sunday, back), made, nil)
		if err != nil {
			return err
		}
		rep.Trading = &demoWeeks[i]
		if rep.Theses.Achieved+rep.Theses.Missed == 0 {
			l := demoListings[2+i]
			rep.Theses.Achieved, rep.Theses.Missed = 1, 1
			rep.Theses.Misses = []WeeklyMiss{{Symbol: l.symbol, Name: l.name, Currency: "KRW", Direction: "up", Start: 41_200, Target: 46_000,
				Deadline: addDate(rep.To, -2), Date: new(addDate(rep.To, -2)), Close: new(42_850.0)}}
		}
		if _, err := s.claimWeekly(ctx, rep, made, false); err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE weekly_reviews SET ai_status = 'ok', ai_model = 'demo', ai_lines = ?,
			ai_input_tokens = 620, ai_output_tokens = 140, ai_cost_krw = ?, sent_at = ? WHERE week = ?`,
			strings.Join(demoWeekLines[i], "\n"), weeklyCost(620, 140), made.Add(time.Minute).UnixMilli(), rep.Week); err != nil {
			return err
		}
	}
	return nil
}

// seedDemoOptions stores a year of made-up option metrics per US company on the settled demo closes:
// a volatility that wanders around the walk's own and climbs into each quarterly earnings date (the
// one seedDemoEvents announces, then every 13 weeks before it), a put skew, and the straddle of the
// first Friday after the earnings date.
func (s *Server) seedDemoOptions(ctx context.Context, up *demoUpstream, now time.Time) error {
	settled := settledDate(newYork, now)
	for i, l := range demoListings {
		if stockMarketOf(l.symbol) != "US" {
			continue
		}
		_, _, vol := demoStart(l.symbol, false)
		base := vol * math.Sqrt(252)
		r := demoSeed("options:" + l.symbol)
		next := addDate(marketToday(l.symbol, now), 9+i*5)
		level, skew := 0.0, 0.03+r.Float64()*0.03
		bars := up.bars(l.symbol, false, newYork, now)
		for _, b := range bars[max(0, len(bars)-260):] {
			day := b.day.Format(shared.DateLayout)
			if day > settled {
				break
			}
			earnings := next
			for addDate(earnings, -91) >= day {
				earnings = addDate(earnings, -91)
			}
			level = 0.9*level + r.NormFloat64()*0.04
			days := dayDiff(day, earnings)
			skew = math.Max(0.005, skew+r.NormFloat64()*0.003)
			o := OptionSnapshot{Date: day, Price: b.close, IV: base * (1 + level + 0.35*math.Exp(-float64(days)/12)), Skew: new(skew)}
			if days <= optionEarningsDays {
				t, _ := time.Parse(shared.DateLayout, addDate(earnings, 1))
				for t.Weekday() != time.Friday {
					t = t.AddDate(0, 0, 1)
				}
				expiry := t.Format(shared.DateLayout)
				move := base*math.Sqrt(float64(dayDiff(day, expiry))/365)*0.8 + 0.03 + 0.03*r.Float64()
				o.EarningsDate, o.EarningsEstimated, o.Move, o.MoveExpiry = &earnings, days > 30, &move, &expiry
			}
			if err := storeOptionSnapshot(ctx, s, l.symbol, o); err != nil {
				return err
			}
		}
	}
	return nil
}

// seedDemoAlerts sets price alerts around the newest demo bars of three companies: one waiting for a
// rise, one for a fall, and one that fired two days ago and waits for the price to move back.
func (s *Server) seedDemoAlerts(ctx context.Context, uid int64, up *demoUpstream, now time.Time) error {
	for i, a := range []struct {
		listing   int
		direction string
		move      float64
		fired     bool
	}{{0, "above", 0.05, false}, {1, "below", -0.04, false}, {6, "above", -0.02, true}} {
		l := demoListings[a.listing]
		bars := up.bars(l.symbol, false, stockLocation(l.symbol), now)
		if len(bars) == 0 {
			return fmt.Errorf("no demo bars of listing %d", a.listing)
		}
		last := bars[len(bars)-1].close
		krw := krSymbolRe.MatchString(l.symbol)
		level := roundPrice(last*(1+a.move), krw)
		armed, firedAt, firedPrice := 1, sql.NullInt64{}, sql.NullFloat64{}
		if a.fired {
			armed = 0
			firedAt = sql.NullInt64{Int64: now.Add(-48 * time.Hour).UnixMilli(), Valid: true}
			firedPrice = sql.NullFloat64{Float64: level, Valid: true}
		}
		if _, err := s.db.ExecContext(ctx, `INSERT INTO stock_price_alerts (user_id, symbol, name, currency, direction, price,
			created_at, armed, fired_at, fired_price) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			uid, l.symbol, l.name, stockCurrencyOf(l.symbol), a.direction, level,
			now.Add(-time.Duration(10-i)*24*time.Hour).UnixMilli(), armed, firedAt, firedPrice); err != nil {
			return err
		}
	}
	return nil
}

// demoTheses are the account's theses: two that the stored closes achieve, one that expired, four still
// open and one canceled. ago is the start in trading days before the newest settled one, days the
// deadline in calendar days after the start. near puts an open thesis' target that fraction beyond the
// newest settled close, so the home's 가설 근접 card has something to show.
var demoTheses = []struct {
	direction      string
	ago, days      int
	achieve, quits bool
	near           float64
	note           string
}{
	{"up", 70, 60, true, false, 0, "신규 공장 가동으로 하반기 출하가 늘 것으로 봄"},
	{"down", 50, 45, true, false, 0, "재고 부담이 커서 한 차례 조정이 올 것"},
	{"up", 130, 40, false, false, 0, "수주 공시가 이어지면 재평가될 것"},
	{"up", 12, 120, false, false, 0, "신제품 반응이 좋아 다음 분기 실적 상향 기대"},
	{"down", 20, 90, false, false, 0, "금리 부담으로 밸류에이션이 눌릴 것"},
	{"up", 35, 80, false, true, 0, "실적 발표 전 기대가 과하다고 판단해 실적 확인 뒤 다시 보기로 함"},
	{"up", 8, 150, false, false, 0.021, "증설 효과가 숫자로 확인되면 목표가까지 갈 것"},
	{"down", 6, 150, false, false, 0.038, "재고가 쌓이며 한 번 더 내려갈 것"},
}

// seedDemoTheses writes demoTheses on the demo walks at their start days' closes. A thesis to achieve
// takes the first unused company whose closes went at least 3% its way before the deadline, and its
// target lies within that move; the others aim 6% beyond every close so far. The candle collection
// that follows judges them as it would any thesis.
func (s *Server) seedDemoTheses(ctx context.Context, uid int64, up *demoUpstream, now time.Time) error {
	used := map[string]bool{}
	for _, th := range demoTheses {
		picked := false
		for _, l := range demoListings {
			if used[l.symbol] {
				continue
			}
			loc := stockLocation(l.symbol)
			settled := settledDate(loc, now)
			var bars []demoBar
			for _, b := range up.bars(l.symbol, false, loc, now) {
				if b.day.Format(shared.DateLayout) <= settled {
					bars = append(bars, b)
				}
			}
			if len(bars) <= th.ago {
				continue
			}
			start := bars[len(bars)-1-th.ago]
			deadline := start.day.AddDate(0, 0, th.days).Format(shared.DateLayout)
			sign := 1.0
			if th.direction == "down" {
				sign = -1
			}
			// The furthest close the thesis' way: within the deadline, or over everything stored so far.
			furthest := start.close
			for _, b := range bars[len(bars)-th.ago:] {
				if th.achieve && b.day.Format(shared.DateLayout) > deadline {
					break
				}
				if sign*(b.close-furthest) > 0 {
					furthest = b.close
				}
			}
			krw := krSymbolRe.MatchString(l.symbol)
			target := roundPrice(furthest*(1+sign*0.06), krw)
			switch {
			case th.achieve:
				if sign*(furthest/start.close-1) < 0.03 {
					continue
				}
				target = roundPrice(start.close+(furthest-start.close)*0.7, krw)
			case th.near > 0:
				// The target lies beyond every close so far (or the next judging would achieve it) and past the start.
				near := roundPrice(bars[len(bars)-1].close*(1+sign*th.near), krw)
				if sign*(near-furthest) <= 0 || sign*(near-start.close) <= 0 {
					continue
				}
				target = near
			}
			used[l.symbol], picked = true, true
			at := start.day.Add(15*time.Hour + 30*time.Minute).UnixMilli()
			status, updated, canceled := thesisOpen, at, sql.NullInt64{}
			if th.quits {
				updated = at + 10*24*time.Hour.Milliseconds()
				status, canceled = thesisCanceled, sql.NullInt64{Int64: updated, Valid: true}
			}
			if _, err := s.db.ExecContext(ctx, `INSERT INTO stock_theses (user_id, symbol, name, currency, direction, start_price,
				start_date, start_at, target_price, deadline, note, created_at, updated_at, status, canceled_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				uid, l.symbol, l.name, stockCurrencyOf(l.symbol), th.direction, start.close, start.day.Format(shared.DateLayout), at,
				target, deadline, th.note, at, updated, status, canceled); err != nil {
				return err
			}
			break
		}
		// A near-target thesis is decoration: the walks may leave no company where it fits.
		if !picked && th.near == 0 {
			return fmt.Errorf("no demo company fits the %s thesis %d days back", th.direction, th.ago)
		}
	}
	return nil
}

// demoSeries is a mean-reverting series of n weekdays ending at day.
func demoSeries(key string, day time.Time, n int, mean, swing float64) []MarketPoint {
	r := demoSeed(key)
	out := make([]MarketPoint, 0, n)
	v := mean
	for _, d := range weekdays(day, n) {
		v += (mean-v)*0.05 + r.NormFloat64()*swing
		out = append(out, MarketPoint{d, math.Round(v*100) / 100})
	}
	return out
}

func (s *Server) seedDemoWeather(ctx context.Context, now time.Time) error {
	for series, shape := range map[string][2]float64{"T10Y2Y": {0.45, 0.02}, "BAMLH0A0HYM2": {3.4, 0.04}, "VIXCLS": {17.5, 0.7}, "DGS10": {4.2, 0.03}} {
		if err := s.weather.save(ctx, series, demoSeries(series, now.AddDate(0, 0, -1), 270, shape[0], shape[1]), now); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) seedDemoSentiment(ctx context.Context, now time.Time) error {
	var points []sentimentPoint
	daily := map[string][2]float64{
		seriesCallVolume: {1450000, 60000}, seriesPutVolume: {1250000, 60000}, seriesCallOI: {2100000, 30000}, seriesPutOI: {2300000, 30000},
		seriesVKOSPI: {19, 0.5}, seriesATMIV: {18, 0.5},
	}
	for _, series := range fredSentimentSeries {
		daily[series] = [2]float64{24, 0.8}
	}
	for series, shape := range daily {
		for _, p := range demoSeries(series, now.AddDate(0, 0, -1), 260, shape[0], shape[1]) {
			points = append(points, sentimentPoint{series, p.Date, p.Value})
		}
	}
	for series, start := range map[string]float64{seriesDRAM: 78, seriesFlash: 64} {
		r := demoSeed(series)
		v := start
		for back := 26; back >= 1; back-- {
			v *= 1 + 0.012 + r.NormFloat64()*0.02
			month := time.Date(now.Year(), now.Month()-time.Month(back), 1, 0, 0, 0, 0, shared.Seoul)
			points = append(points, sentimentPoint{series, month.Format(shared.DateLayout), math.Round(v*100) / 100})
		}
	}
	return s.sentiment.store(ctx, points, now)
}

func (s *Server) seedDemoEvents(ctx context.Context, now time.Time) error {
	var announced []StockEvent
	for i, l := range demoListings {
		today := marketToday(l.symbol, now)
		earnings := addDate(today, 9+i*5)
		if stockMarketOf(l.symbol) == "KR" {
			if err := s.events.save(ctx, "dart", l.symbol, []StockEvent{
				{Symbol: l.symbol, Kind: "earnings", Date: earnings, Estimated: true, Source: "dart"},
			}, now); err != nil {
				return err
			}
			if err := s.events.save(ctx, "datagokr", l.symbol, []StockEvent{
				{Symbol: l.symbol, Kind: "dividend", Date: addDate(today, 31), Amount: new(float64(300 + i*150)), Source: "datagokr"},
			}, now); err != nil {
				return err
			}
			continue
		}
		timing := []string{"post", "pre"}[i%2]
		announced = append(announced, StockEvent{Symbol: l.symbol, Kind: "earnings", Date: earnings, Timing: &timing, Source: "alphavantage"})
		if err := s.events.save(ctx, "edgar", l.symbol, []StockEvent{
			{Symbol: l.symbol, Kind: "earnings", Date: addDate(earnings, 2), Estimated: true, Source: "edgar"},
			{Symbol: l.symbol, Kind: "dividend", Date: addDate(today, 24+i), ExDate: new(addDate(today, 23+i)), Amount: new(0.12 + float64(i)*0.03), Source: "edgar"},
		}, now); err != nil {
			return err
		}
	}
	return s.events.save(ctx, "alphavantage", "*", announced, now)
}

// seedDemoDisclosures stores about three years of made-up filings per company: a results release
// and a periodic report each quarter, with current and ownership reports between them.
func (s *Server) seedDemoDisclosures(ctx context.Context, now time.Time) error {
	for i, l := range demoListings {
		kr := stockMarketOf(l.symbol) == "KR"
		today := marketToday(l.symbol, now)
		r := demoSeed("filings:" + l.symbol)
		source := "edgar"
		if kr {
			source = "dart"
		}
		var items []StockDisclosure
		add := func(back int, kind, title, form string) {
			date := addDate(today, -back)
			it := StockDisclosure{ID: fmt.Sprintf("%s-%s-%04d", source, l.symbol, back), Date: date, Kind: kind, Title: title, Form: form, Source: source}
			// As the sources mark them: results, periodic reports and the domestic capital and contract notices.
			it.Important = kind == disclosureEarnings || kind == disclosurePeriodic || (kr && kind == disclosureCurrent && dartImportant("I", title))
			if !kr {
				at := date + "T21:" + strconv.Itoa(10+r.IntN(49)) + ":00Z"
				it.At = &at
			}
			items = append(items, it)
		}
		for q := range 12 {
			back := 20 + i*3 + q*91
			if kr {
				add(back, disclosureEarnings, "연결재무제표 기준 영업(잠정)실적(공정공시)", "")
				add(back-14, disclosurePeriodic, []string{"분기보고서", "반기보고서", "분기보고서", "사업보고서"}[q%4], "")
				add(back+30+r.IntN(20), disclosureCurrent, []string{"단일판매ㆍ공급계약체결", "현금ㆍ현물배당결정", "주요사항보고서(자기주식취득결정)", "기업설명회(IR)개최"}[r.IntN(4)], "")
				add(back+50+r.IntN(20), disclosureOwnership, "임원ㆍ주요주주특정증권등소유상황보고서", "")
			} else {
				add(back, disclosureEarnings, "Results of Operations and Financial Condition", "8-K")
				add(back-10, disclosurePeriodic, []string{"Quarterly report", "Quarterly report", "Quarterly report", "Annual report"}[q%4], []string{"10-Q", "10-Q", "10-Q", "10-K"}[q%4])
				add(back+30+r.IntN(20), disclosureCurrent, "Current report", "8-K")
				add(back+50+r.IntN(20), disclosureOwnership, "Statement of changes in beneficial ownership", "4")
			}
		}
		// The next release, projected a quarter after the newest one.
		next := addDate(today, 91-(20+i*3))
		items = append(items, StockDisclosure{ID: source + ":" + next, Date: next, Kind: disclosureEarnings, Title: "실적 발표 예상", Estimated: true, Source: source})
		if err := s.disclosures.save(ctx, l.symbol, true, items, now); err != nil {
			return err
		}
	}
	return nil
}

// demoDigestLines are made-up AI summary lines for the demo filing titles.
var demoDigestLines = map[string]string{
	"연결재무제표 기준 영업(잠정)실적(공정공시)": "분기 연결 기준 잠정 실적을 공정공시로 냈습니다.",
	"분기보고서":                                         "분기보고서를 제출했습니다.",
	"반기보고서":                                         "반기보고서를 제출했습니다.",
	"사업보고서":                                         "연간 사업보고서를 제출했습니다.",
	"단일판매ㆍ공급계약체결":                                   "단일 판매·공급 계약 체결을 알렸습니다. 금액은 제목에 없습니다.",
	"현금ㆍ현물배당결정":                                     "현금·현물 배당을 결정했다고 공시했습니다.",
	"주요사항보고서(자기주식취득결정)":                             "자기주식 취득을 결정한 주요사항보고서를 냈습니다.",
	"기업설명회(IR)개최":                                   "기업설명회(IR) 개최를 안내했습니다.",
	"임원ㆍ주요주주특정증권등소유상황보고서":                           "임원·주요주주의 주식 보유 변동 보고가 있었습니다.",
	"Results of Operations and Financial Condition": "8-K로 분기 실적을 발표했습니다.",
	"Quarterly report":                              "분기 보고서(10-Q)를 제출했습니다.",
	"Annual report":                                 "연간 보고서(10-K)를 제출했습니다.",
	"Current report":                                "8-K 수시 보고서를 냈습니다. 제목만으로는 내용을 알 수 없습니다.",
	"Statement of changes in beneficial ownership":  "내부자 지분 변동 보고(Form 4)가 있었습니다.",
}

// seedDemoDigests stores a made-up AI summary of the two newest filings of the first four companies,
// written yesterday morning.
func (s *Server) seedDemoDigests(ctx context.Context, now time.Time) error {
	at := time.Date(now.Year(), now.Month(), now.Day()-1, digestHour, 0, 0, 0, shared.Seoul)
	for _, l := range demoListings[:4] {
		st, err := s.disclosures.load(ctx, l.symbol)
		if err != nil || st == nil {
			return err
		}
		var filings []StockDisclosure
		for _, x := range st.items {
			if !x.Estimated {
				filings = append(filings, x)
			}
		}
		sortDisclosures(filings)
		filings = filings[:2]
		var lines []string
		for _, x := range filings {
			lines = append(lines, nameOr(demoDigestLines[x.Title], x.Title+" 공시를 냈습니다."))
		}
		lines = append(lines, "제목만 보고 쓴 요약이라 세부 내용은 원문에서 확인해야 합니다.")
		if err := s.saveDigest(ctx, l.symbol, at, "demo", lines, filings); err != nil {
			return err
		}
	}
	return nil
}

// demoInsiders are made-up officers and holders, with the role their filings would give.
var demoInsiders = map[string][]struct{ name, role string }{
	"KR": {{"한가람", "대표이사"}, {"서누리", "사내이사"}, {"오다온", "전무"}, {"가람홀딩스", "5% 이상 보유"}},
	"US": {{"Alex Sample", "Chief Executive Officer · 이사"}, {"Jordan Demo", "Chief Financial Officer"},
		{"Casey Example", "이사"}, {"Sample Capital LP", "10% 주주"}},
}

// seedDemoInsiders stores a year of made-up insider trades per company: open-market buys and sales
// around the walk's starting price, with grants, exercises and tax sales between them.
func (s *Server) seedDemoInsiders(ctx context.Context, now time.Time) error {
	for _, l := range demoListings {
		kr := stockMarketOf(l.symbol) == "KR"
		r := demoSeed("insiders:" + l.symbol)
		people := demoInsiders[stockMarketOf(l.symbol)]
		price, _, _ := demoStart(l.symbol, false)
		today := marketToday(l.symbol, now)
		codes := []string{"P", "S", "S", "A", "M", "F"}
		if kr {
			codes = []string{"장내매수", "장내매도", "장내매도", "주식매수선택권행사", "수증", "장내매수"}
		}
		var filings []insiderFiling
		var trades [][]StockInsiderTrade
		for n := range 10 + r.IntN(8) {
			who := people[r.IntN(len(people))]
			code := codes[r.IntN(len(codes))]
			date := addDate(today, -(n*20 + r.IntN(18)))
			f := insiderFiling{id: fmt.Sprintf("demo-%s-%02d", l.symbol, n), form: "4", filed: min(addDate(date, 2), today)}
			if kr {
				f.form = "elestock"
				if who.role == "5% 이상 보유" {
					f.form = "majorstock"
				}
			}
			side := "buy"
			if code == "S" || code == "F" || code == "장내매도" {
				side = "sell"
			}
			shares := float64(100 * (1 + r.IntN(80)))
			t := StockInsiderTrade{
				FilingID: f.id, Form: f.form, Filed: f.filed, Date: date, Name: who.name, Role: who.role, Side: side, Code: code,
				OpenMarket: code == "P" || code == "S" || code == "장내매수" || code == "장내매도", Shares: shares,
				Price: new(roundPrice(price*(0.85+r.Float64()*0.3), kr)), OwnedAfter: new(shares * float64(5+r.IntN(40))),
				Plan: !kr && code == "S" && r.IntN(2) == 0,
			}
			if code == "A" || code == "수증" {
				t.Price = new(0.0)
			}
			filings, trades = append(filings, f), append(trades, []StockInsiderTrade{t})
		}
		if err := s.insiders.saveFetch(ctx, l.symbol, true, 0, now); err != nil {
			return err
		}
		if err := s.insiders.saveBatch(ctx, l.symbol, filings, trades, 0, now); err != nil {
			return err
		}
	}
	return nil
}

// seedDemoSurprises stores three years of made-up quarterly EPS per US company, reported on the demo
// timeline's release dates: an estimate, an adjusted figure a few percent around it, and a GAAP figure
// below that, filed ten days after the release (the fourth quarters derived).
func (s *Server) seedDemoSurprises(ctx context.Context, now time.Time) error {
	cents := func(v float64) *float64 { return new(math.Round(v*100) / 100) }
	for i, l := range demoListings {
		if stockMarketOf(l.symbol) != "US" {
			continue
		}
		r := demoSeed("surprise:" + l.symbol)
		today := marketToday(l.symbol, now)
		price, _, _ := demoStart(l.symbol, false)
		eps := price / (25 + r.Float64()*15) / 4 // a quarter at a P/E of 25 to 40
		var estimates, actuals []quarterlyEPS
		for q := range surpriseQuarters {
			date := addDate(today, -(20 + i*3 + q*91))
			// The quarter ends on the last day of the month before the release's previous three weeks.
			back, _ := time.Parse(shared.DateLayout, addDate(date, -20))
			end := time.Date(back.Year(), back.Month(), 0, 0, 0, 0, 0, time.UTC)
			estimate := eps * (1 - 0.02*float64(q))
			adjusted := estimate * (0.97 + r.Float64()*0.12)
			estimates = append(estimates, quarterlyEPS{periodEnd: end.Format(shared.DateLayout), date: new(date), timing: new("post"),
				estimate: cents(estimate), eps: cents(adjusted)})
			actuals = append(actuals, quarterlyEPS{periodEnd: end.Format(shared.DateLayout), date: new(addDate(date, 10)),
				eps: cents(adjusted * (0.82 + r.Float64()*0.15)), derived: end.Month() == time.December})
		}
		if err := s.surprises.save(ctx, l.symbol, "alphavantage", estimates, now); err != nil {
			return err
		}
		if err := s.surprises.save(ctx, l.symbol, "edgar", actuals, now); err != nil {
			return err
		}
	}
	return nil
}

// demoManagers are made-up investment managers; no SEC filer has a CIK this high yet.
var demoManagers = []struct {
	cik  int
	name string
}{{9_000_001, "SAMPLE CAPITAL MANAGEMENT LLC"}, {9_000_002, "EXAMPLE VALUE PARTNERS LP"}}

// demoIssuers are made-up companies the demo managers hold besides the demo listings.
var demoIssuers = []string{"DEMO HARBOR HOLDINGS INC", "DEMO ORCHARD FOODS CO", "DEMO KESTREL LOGISTICS CORP",
	"DEMO QUILL PAYMENTS INC", "DEMO BIRCH INSURANCE GROUP", "DEMO SUMMIT RAIL CORP", "DEMO LANTERN MEDIA INC", "DEMO MERIDIAN BANCORP"}

func demoManagerCIKs() string {
	ciks := make([]string, len(demoManagers))
	for i, m := range demoManagers {
		ciks[i] = strconv.Itoa(m.cik)
	}
	return strings.Join(ciks, ",")
}

// demoTitles are the company names SEC would list under the demo's US tickers.
func demoTitles() map[string]string {
	out := map[string]string{}
	for _, l := range demoListings {
		if stockMarketOf(l.symbol) == "US" {
			out[l.symbol] = l.name
		}
	}
	return out
}

// seedDemoInstitutions stores four quarterly 13F reports per demo manager: the latest quarter whose
// report is due by today and the three before it, with positions bought, trimmed and sold between them.
func (s *Server) seedDemoInstitutions(ctx context.Context, now time.Time) error {
	today := now.Format(shared.DateLayout)
	var periods []string // oldest first
	end := time.Date(now.Year(), (now.Month()-1)/3*3+1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
	for ; len(periods) < institutionQuarters; end = time.Date(end.Year(), end.Month()-2, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1) {
		if p := end.Format(shared.DateLayout); addDate(p, 40) <= today {
			periods = append([]string{p}, periods...)
		}
	}
	var issuers []string
	for _, l := range demoListings {
		if stockMarketOf(l.symbol) == "US" {
			issuers = append(issuers, strings.ToUpper(l.name)+" INC")
		}
	}
	issuers = append(issuers, demoIssuers...)
	for _, m := range demoManagers {
		r := demoSeed("13f:" + m.name)
		shares := make([]float64, len(issuers))
		prices := make([]float64, len(issuers))
		for i := range issuers {
			shares[i] = float64(1000 * (50 + r.IntN(2000)))
			prices[i] = 20 + r.Float64()*300
		}
		if err := s.institutions.saveManager(ctx, m.cik, m.name, 0, now); err != nil {
			return err
		}
		for _, period := range periods {
			var holdings []thirteenFHolding
			for i, issuer := range issuers {
				if r.IntN(5) == 0 { // not held this quarter
					continue
				}
				shares[i] = math.Round(shares[i] * (0.7 + 0.6*r.Float64()))
				prices[i] *= 0.85 + 0.3*r.Float64()
				holdings = append(holdings, thirteenFHolding{cusip: fmt.Sprintf("DEMO%05d", i), issuer: issuer, class: "COM",
					shareType: "SH", shares: shares[i], value: math.Round(shares[i] * prices[i])})
			}
			f := thirteenFFiling{accession: fmt.Sprintf("demo-%d-%s", m.cik, period), form: "13F-HR", period: period,
				filed: min(addDate(period, 40+r.IntN(5)), today)}
			if err := s.institutions.saveFiling(ctx, m.cik, f, "original", holdings, 0, now); err != nil {
				return err
			}
		}
	}
	return nil
}

// seedDemoValuations stores made-up quarters from 2022 on per company, public 40 days after each quarter
// (75 after the fourth): earnings that grow a few percent a quarter at a starting PER of 12 to 30, with
// revenue, operating income, depreciation, equity, cash, debt and a share count around them. One
// domestic company runs a loss through 2023.
func (s *Server) seedDemoValuations(ctx context.Context, now time.Time) error {
	for i, l := range demoListings {
		r := demoSeed("valuation:" + l.symbol)
		today := marketToday(l.symbol, now)
		price, _, _ := demoStart(l.symbol, false)
		shares := math.Round(5e7 + r.Float64()*5e8)
		eps := price / (12 + r.Float64()*18)
		margin, book := 0.06+r.Float64()*0.14, 3+r.Float64()*5
		var periods []valuationPeriod
	quarters:
		for y := 2022; ; y++ {
			for _, md := range []string{"03-31", "06-30", "09-30", "12-31"} {
				end := fmt.Sprintf("%d-%s", y, md)
				lag := 40
				if md == "12-31" {
					lag = 75
				}
				if addDate(end, lag) >= today {
					break quarters
				}
				eps *= 1 + 0.01 + r.NormFloat64()*0.04
				e := eps
				if i == 2 && y == 2023 {
					e = -eps / 3
				}
				income := e * shares
				revenue := math.Abs(eps*shares) / margin
				operating := income*1.25 + revenue*0.01
				periods = append(periods, valuationPeriod{end: end, filed: addDate(end, lag), basis: today,
					flows: flowSet{flowRevenue: new(revenue), flowOperating: new(operating), flowDepreciation: new(revenue * 0.04),
						flowNetIncome: new(income), flowEPS: new(e)},
					equity: new(math.Abs(eps*shares) * book), cash: new(revenue * (0.05 + r.Float64()*0.1)),
					debt: new(revenue * (0.1 + r.Float64()*0.2)), shares: new(shares)})
			}
		}
		if err := s.valuations.save(ctx, l.symbol, periods, now); err != nil {
			return err
		}
	}
	return nil
}

// demoBrokers are made-up research houses.
var demoBrokers = []string{"한빛리서치", "새벽증권", "두레투자", "온누리증권", "바다리서치"}

// seedDemoConsensus stores two snapshots per domestic company, 35 days apart, so the newer one
// carries changes.
func (s *Server) seedDemoConsensus(ctx context.Context, now time.Time) error {
	date := consensusDate(now)
	for _, symbol := range demoSymbols("KR") {
		price, _, _ := demoStart(symbol, false)
		r := demoSeed("consensus:" + symbol)
		target, eps := price*(1.05+r.Float64()*0.3), price/(8+r.Float64()*14)
		for _, step := range []struct {
			date string
			lift float64
		}{{shiftDate(date, -35), 1}, {date, 1.04 + r.Float64()*0.05}} {
			snap := &ConsensusSnapshot{Date: step.date, Source: "kis", Opinion: new("buy"),
				TargetPrice: new(math.Round(target*step.lift/100) * 100), EPS12M: new(math.Round(eps * step.lift))}
			for j, broker := range demoBrokers {
				opinion := "buy"
				if (j+len(symbol)+int(price))%4 == 0 {
					opinion = "hold"
				}
				snap.Brokers = append(snap.Brokers, BrokerConsensus{Broker: broker, Opinion: &opinion,
					TargetPrice: new(math.Round(target*step.lift*(0.92+float64(j)*0.04)/100) * 100), ReportDate: new(shiftDate(step.date, -3*j-1))})
			}
			if err := s.storeConsensus(ctx, symbol, snap); err != nil {
				return err
			}
		}
	}
	return nil
}

// seedDemoFundamentals stores a snapshot every week for seven months: the grades read the newest one
// before each graded day.
func (s *Server) seedDemoFundamentals(ctx context.Context, now time.Time) error {
	day, err := time.ParseInLocation(shared.DateLayout, fundamentalsDate(now), shared.Seoul)
	if err != nil {
		return err
	}
	fetched := now.Unix()
	for _, l := range demoListings {
		kr := stockMarketOf(l.symbol) == "KR"
		price, _, _ := demoStart(l.symbol, false)
		r := demoSeed("fundamentals:" + l.symbol)
		per, pbr := 7+r.Float64()*22, 0.7+r.Float64()*3.5
		snap := FundamentalsSnapshot{
			Currency: stockCurrencyOf(l.symbol), Price: &price, Shares: new(math.Round(4e7 + r.Float64()*6e8)),
			EPS: new(math.Round(price/per*100) / 100), BPS: new(math.Round(price/pbr*100) / 100), DPS: new(math.Round(price*0.015*100) / 100),
			QuoteSource: "kis", Missing: map[string]string{}, statementsAt: &fetched,
		}
		foreign, drift := 8+r.Float64()*40, r.NormFloat64()*0.25
		if kr {
			snap.Period, snap.StatementSource = new(strconv.Itoa(now.Year()-1)), new("dart")
		} else {
			snap.StatementSource = new("kis")
			snap.IncomeEnd, snap.incomeAt = new(day.AddDate(0, -1, -day.Day()).Format(shared.DateLayout)), &fetched
			snap.Missing["foreignRate"] = missingNotApplicable
		}
		for back := 30; back >= 0; back-- {
			snap.Date = day.AddDate(0, 0, -7*back).Format(shared.DateLayout)
			if kr {
				// Foreign ownership wanders a little week to week, so the ownership card has a trend.
				snap.ForeignRate = new(math.Round((foreign+drift*float64(30-back)+r.NormFloat64()*0.1)*100) / 100)
			}
			if err := storeFundamentals(ctx, s.db, l.symbol, &snap); err != nil {
				return err
			}
		}
	}
	return nil
}

// seedDemoMorning records a morning summary as sent at its default time on the newest KRX trading day
// that has reached it, so the home's 아침 요약 card reads as it does on a server with Discord set up.
// Nothing is posted anywhere.
func (s *Server) seedDemoMorning(ctx context.Context, now time.Time) error {
	at, _ := ParseMorningTime("")
	for day := now; ; day = day.AddDate(0, 0, -1) {
		sent := time.Date(day.Year(), day.Month(), day.Day(), at.hour, at.minute, 0, 0, shared.Seoul)
		if krxTradingDay(day) && !sent.After(now) {
			_, err := s.db.ExecContext(ctx, `INSERT INTO discord_summaries (date, sent_at) VALUES (?, ?)`,
				sent.Format(shared.DateLayout), sent.UnixMilli())
			return err
		}
	}
}

func (s *Server) seedDemoFlows(ctx context.Context, now time.Time) error {
	end, err := time.ParseInLocation(shared.DateLayout, flowEnd(now), shared.Seoul)
	if err != nil {
		return err
	}
	for _, symbol := range demoSymbols("KR") {
		price, _, _ := demoStart(symbol, false)
		r := demoSeed("flows:" + symbol)
		lending := 1.5e6 + r.Float64()*3e6
		credit := 2e5 + r.Float64()*8e5
		listed := 5e7 + r.Float64()*4e8
		short := listed * (0.0005 + r.Float64()*0.003)
		days := weekdays(end, 150)
		for i, date := range days {
			volume := math.Round(3e5 + r.Float64()*2e6)
			foreign := math.Round(r.NormFloat64()*volume*0.08) * price
			// Seven made-up kinds of institutions; their sum is the institutions' net buying.
			var kinds [7]float64
			institution := 0.0
			for k, scale := range []float64{0.02, 0.025, 0.012, 0.008, 0.006, 0.004, 0.003} {
				kinds[k] = math.Round(r.NormFloat64()*volume*scale) * price
				institution += kinds[k]
			}
			lending = math.Max(1e5, lending+r.NormFloat64()*4e4)
			credit = math.Max(1e4, credit+r.NormFloat64()*1.5e4)
			short = math.Max(0, short+r.NormFloat64()*listed*0.00004)
			// The reported short position lags two trading days.
			var shortBalance, shortValue, shortRate any
			if i < len(days)-2 {
				shortBalance, shortValue, shortRate = math.Round(short), math.Round(short)*price, math.Round(short/listed*1e4)/100
			}
			if _, err := s.db.ExecContext(ctx, `INSERT INTO stock_flows
				(symbol, date, individual_net, foreign_net, institution_net, traded_value, volume, short_volume, lending_balance, lending_value,
				pension_net, fin_invest_net, trust_net, private_equity_net, insurance_net, bank_net, other_finance_net,
				credit_balance, credit_rate, short_balance, short_balance_value, short_balance_rate)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, symbol, date, -(foreign + institution), foreign,
				institution, volume*price, volume, math.Round(volume*(0.02+r.Float64()*0.06)), math.Round(lending), math.Round(lending)*price,
				kinds[0], kinds[1], kinds[2], kinds[3], kinds[4], kinds[5], kinds[6],
				math.Round(credit), math.Round(credit/listed*1e4)/100, shortBalance, shortValue, shortRate); err != nil {
				return err
			}
		}
	}
	return nil
}

// seedDemoMarketFlows stores made-up market flows as the market flows collector would (market_flows.go):
// investor trading and program trading of both markets, the futures, credit and forced sales, the dollar
// indices and the listed shares of the watched demo ETFs.
func (s *Server) seedDemoMarketFlows(ctx context.Context, now time.Time) error {
	r := demoSeed("market-flows")
	days := weekdays(now.AddDate(0, 0, -1), 120)
	var points []sentimentPoint
	add := func(series, date string, v float64) {
		points = append(points, sentimentPoint{series, date, math.Round(v)})
	}
	for _, m := range flowMarkets {
		scale := map[string]float64{"KOSPI": 1, "KOSDAQ": 0.4}[m.name]
		for _, d := range days {
			foreign := r.NormFloat64() * 3.5e11 * scale
			other := r.NormFloat64() * 4e10 * scale
			institution := 0.0
			for k, kind := range investorKinds[4:] {
				v := r.NormFloat64() * []float64{8e10, 1.2e11, 5e10, 3e10, 2e10, 1.2e10, 8e9}[k] * scale
				institution += v
				add(investorSeries(kind, m.name), d, v)
			}
			add(investorSeries("foreigner", m.name), d, foreign)
			add(investorSeries("institution", m.name), d, institution)
			add(investorSeries("otherCorporation", m.name), d, other)
			add(investorSeries("individual", m.name), d, -(foreign + institution + other))
			add(programSeries("ARB", m.name), d, r.NormFloat64()*6e10*scale)
			add(programSeries("NONARB", m.name), d, r.NormFloat64()*2.5e11*scale)
		}
	}
	oi, kospi, kosdaq, deposit, unsettled, dxy, broad := 2.9e5, 1.34e13, 8.6e12, 5.6e13, 9.2e11, 103.5, 121.0
	for i, d := range days {
		oi = math.Max(2e5, oi+r.NormFloat64()*4e3)
		basis := 1.4 + r.NormFloat64()*0.6
		theory := 1.1 + r.NormFloat64()*0.05
		points = append(points, sentimentPoint{seriesFuturesOI, d, math.Round(oi)},
			sentimentPoint{seriesFuturesFrontOI, d, math.Round(oi * 0.88)},
			sentimentPoint{seriesFuturesBasis, d, math.Round(basis*100) / 100},
			sentimentPoint{seriesFuturesTheoryBasis, d, math.Round(theory*100) / 100},
			sentimentPoint{seriesFuturesGap, d, math.Round((basis-theory)/3.6*1000) / 1000})
		dxy += r.NormFloat64() * 0.35
		broad += r.NormFloat64() * 0.3
		points = append(points, sentimentPoint{seriesDXY, d, math.Round(dxy*100) / 100}, sentimentPoint{seriesBroadDollar, d, math.Round(broad*100) / 100})
		// KOFIA publishes a business day later.
		if i == len(days)-1 {
			continue
		}
		kospi += r.NormFloat64() * 6e10
		kosdaq += r.NormFloat64() * 4e10
		deposit += r.NormFloat64() * 6e11
		unsettled = math.Max(3e11, unsettled+r.NormFloat64()*4e10)
		forced := math.Max(1e9, 5e9+r.NormFloat64()*2e9)
		add(seriesCreditLoan, d, kospi+kosdaq)
		add(seriesCreditLoanKOSPI, d, kospi)
		add(seriesCreditLoanKOSDAQ, d, kosdaq)
		add(seriesDeposit, d, deposit)
		add(seriesUnsettled, d, unsettled)
		add(seriesForcedSale, d, forced)
		points = append(points, sentimentPoint{seriesForcedSaleShare, d, math.Round(forced/unsettled*1000) / 10})
	}
	for _, sym := range s.etfFlows {
		price, _, _ := demoStart(sym, false)
		shares := 4e7 + r.Float64()*6e7
		for _, d := range days {
			shares = math.Max(1e6, shares+math.Round(r.NormFloat64()*3e5/1e4)*1e4)
			add(etfSeries("SHARES", sym), d, shares)
			points = append(points, sentimentPoint{etfSeries("NAV", sym), d, math.Round(price*(1+r.NormFloat64()*0.002)*100) / 100})
		}
	}
	return s.marketFlows.store(ctx, points, now)
}

// seedDemoLevels stores made-up long index histories as the Yahoo collector would (market_level.go): thirty
// years of one walk per index, and for the S&P 500 the same walk with a steady dividend on top.
func (s *Server) seedDemoLevels(ctx context.Context, now time.Time) error {
	c := newYahooCollector(s)
	days := weekdays(now.AddDate(0, 0, -1), 30*261)
	for _, x := range levelIndexes {
		r := demoSeed("level:" + x.code)
		price, total := 500.0, 500.0
		bars := map[string][]yahooBar{}
		for _, d := range days {
			growth := math.Exp(0.05/261 + r.NormFloat64()*0.011)
			price *= growth
			total *= growth * (1 + 0.02/261)
			for symbol, v := range map[string]float64{x.value: total, x.state: price} {
				bars[symbol] = append(bars[symbol], yahooBar{date: d, open: v, high: v, low: v, close: v, adjClose: v})
			}
		}
		for _, symbol := range x.symbols() {
			if err := c.store(ctx, symbol, yahooHistory{bars: bars[symbol]}, true); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Server) seedDemoNews(ctx context.Context, now time.Time) error {
	headlines := []string{
		"%s, 분기 영업이익 시장 예상치 웃돌아", "%s 신규 공급 계약 체결 소식", "%s, 설비 투자 계획 발표",
		"증권가 \"%s 목표주가 상향\"", "%s 주주환원 정책 확대 검토",
	}
	press := []string{"가람경제", "누리일보", "한빛뉴스"}
	for i, l := range demoListings {
		var items []StockNewsItem
		for j, format := range headlines {
			at := now.Add(-time.Duration(3+i*5+j*19) * time.Hour).UTC().Format(time.RFC3339)
			items = append(items, StockNewsItem{ID: fmt.Sprintf("demo-%s-%d", l.symbol, j), Symbol: l.symbol, Title: fmt.Sprintf(format, l.name), Press: press[(i+j)%len(press)], At: at})
		}
		if err := storeNews(ctx, s.db, l.symbol, items); err != nil {
			return err
		}
		s.news.mu.Lock()
		s.news.fetched[l.symbol] = now
		s.news.mu.Unlock()
	}
	return nil
}
