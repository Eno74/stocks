package stocks

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	kisapi "stocks/internal/brokerapi/kis"
	"stocks/internal/shared"
)

// Market flows (docs/architecture.md 2 '시장 수급'): the market-wide supply and demand the home page shows
// in its 수급 section. They are display only: neither the grades nor the trading engine read them. A
// collector stores daily observations in market_flows at startup and at 16:00 and 18:40 Seoul;
// GET /api/stocks/market-flows reads only the stored rows, and during the KRX regular session a request
// refreshes the day's provisional program trading and investor figures at most every
// marketFlowIntradayGap.
//
// Sources, all read-only market data; each fails or waits for its key on its own and a failure is only
// logged (no alert), its stored rows still served:
//   - KIS (KIS_APP_KEY): 프로그램매매 종합현황(일별) (comp-program-trade-daily) of KOSPI and KOSDAQ, the
//     arbitrage and non-arbitrage net buy value (million KRW, sent as KRW); the KOSPI200 futures board
//     (display-board-futures) for the open interest of every listed month and the front month's quote
//     (선물옵션 시세, inquire-price) for its market and theoretical basis and the gap to the theoretical
//     price; and the listed shares and NAV of the overseas ETFs the strategies hold (ETF/ETN 현재가). The
//     futures and the ETFs are a snapshot of the closed session: taken on a KRX trading day between
//     15:50 and 18:00, before the night derivatives session moves the quote.
//   - Toss (TOSS_CLIENT_ID): the KOSPI and KOSDAQ trading value by investor type with the seven kinds of
//     institutions (market-indicators investor-trading), as buy minus sell. The day's figures are
//     provisional until about 18:00.
//   - 금융위원회_금융투자협회종합통계정보 (data.go.kr GetKofiaStatisticsInfoService, DATA_GO_KR_API_KEY +
//     its own 활용신청): the margin loan balance (신용거래융자, whole market, KOSPI, KOSDAQ) and the
//     investor deposits, uncollected margin money (위탁매매 미수금), the forced sales against it
//     (반대매매) and their share, in KRW. Published a business day later after 13:00.
//   - FRED (FRED_API_KEY): the Fed's nominal broad dollar index (DTWEXBGS), weekly-updated daily values.
//   - Yahoo Finance's chart API (no key, unofficial like stock_history_yahoo.go): the ICE dollar index
//     (DX-Y.NYB) closes, the series FRED does not carry.
//
// The stock-level short position, margin loan balance and institution kinds are in stock_flows.go.

const (
	marketFlowRetry = time.Hour
	// marketFlowKeepDays is the span kept, marketFlowBackfillDays the span a first run fetches and
	// marketFlowHistoryDays the span served.
	marketFlowKeepDays     = 200
	marketFlowBackfillDays = 100
	marketFlowHistoryDays  = 92
	// marketFlowOverlapDays before the newest stored day are asked again, so a late correction lands.
	marketFlowOverlapDays = 7
	marketFlowMaxPages    = 12
	// marketFlowIntradayGap spaces the session refreshes a request starts.
	marketFlowIntradayGap = 5 * time.Minute
	// marketFlowSnapshotFrom and marketFlowSnapshotUntil bound the closed-session snapshot, minutes after
	// a KRX trading day's close and Seoul midnight.
	marketFlowSnapshotFrom  = 20
	marketFlowSnapshotUntil = 18 * 60

	kisProgramTradeTR = "FHPPG04600001"
	kisFuturesBoardTR = "FHPIF05030200"
	tossInvestorPage  = 100
	kofiaCreditPath   = "service/GetKofiaStatisticsInfoService/getGrantingOfCreditBalanceInfo"
	kofiaCapitalPath  = "service/GetKofiaStatisticsInfoService/getSecuritiesMarketTotalCapitalInfo"
	kofiaPageSize     = 200
	yahooDollarIndex  = "DX-Y.NYB"
)

// marketFlowSlots (Seoul hour, minute) run the collector: after the KRX close for the futures and the
// ETF snapshot, and after Toss's final investor figures.
var marketFlowSlots = [][2]int{{16, 0}, {18, 40}}

// Source ids of MarketFlows.Sources besides sourceKis and sourceFred.
const (
	sourceToss  = "toss"
	sourceKofia = "kofia"
	sourceYahoo = "yahoo"
)

var marketFlowSources = []string{sourceKis, sourceToss, sourceKofia, sourceFred, sourceYahoo}

// Stored series without a market or symbol.
const (
	seriesFuturesOI          = "K200F_OI"
	seriesFuturesFrontOI     = "K200F_FRONT_OI"
	seriesFuturesBasis       = "K200F_BASIS"
	seriesFuturesTheoryBasis = "K200F_THEORY_BASIS"
	seriesFuturesGap         = "K200F_GAP"
	seriesCreditLoan         = "CREDIT_LOAN"
	seriesCreditLoanKOSPI    = "CREDIT_LOAN_KOSPI"
	seriesCreditLoanKOSDAQ   = "CREDIT_LOAN_KOSDAQ"
	seriesDeposit            = "INVESTOR_DEPOSIT"
	seriesUnsettled          = "UNSETTLED"
	seriesForcedSale         = "FORCED_SALE"
	seriesForcedSaleShare    = "FORCED_SALE_SHARE"
	seriesDXY                = "DXY"
	seriesBroadDollar        = "DTWEXBGS"
)

// flowMarkets are the KRX markets of the program trading and investor series, with KIS's market code.
var flowMarkets = []struct{ name, kis string }{{"KOSPI", "K"}, {"KOSDAQ", "Q"}}

// investorKinds are Toss's investor types and, after the first four, its kinds of institutions; each is
// a served id.
var investorKinds = []string{"individual", "foreigner", "institution", "otherCorporation",
	"pensionFund", "financialInvestment", "trust", "privateEquityFund", "insurance", "bank", "otherFinancialInstitution"}

func programSeries(kind, market string) string { return "PROGRAM_" + kind + "_" + market }
func investorSeries(kind, market string) string {
	return "INVESTOR_" + kind + "_" + market
}
func etfSeries(kind, symbol string) string { return "ETF_" + kind + ":" + symbol }

// kofiaFields maps the KOFIA statistics' fields to stored series, by operation.
var kofiaFields = []struct {
	path   string
	fields [][2]string
}{
	{kofiaCreditPath, [][2]string{{"crdTrFingWhl", seriesCreditLoan}, {"crdTrFingScrs", seriesCreditLoanKOSPI}, {"crdTrFingKosdaq", seriesCreditLoanKOSDAQ}}},
	{kofiaCapitalPath, [][2]string{{"invrDpsgAmt", seriesDeposit}, {"brkTrdUcolMny", seriesUnsettled},
		{"brkTrdUcolMnyVsOppsTrdAmt", seriesForcedSale}, {"ucolMnyVsOppsTrdRlImpt", seriesForcedSaleShare}}},
}

// MarketFlowSeries is one served series, oldest first over marketFlowHistoryDays. Market is "KOSPI",
// "KOSDAQ" or "" for one of the whole market (credit: also "KOSPI" and "KOSDAQ"); Symbol and Name are set
// for an ETF's series. UpdatedAt is when the newest point was stored (RFC 3339), null without points:
// a point of today stored during the session is provisional.
type MarketFlowSeries struct {
	// ID: an investor kind (investorKinds), "programArbitrage", "programNonArbitrage",
	// "futuresOpenInterest", "futuresFrontOpenInterest", "futuresBasis", "futuresTheoreticalBasis",
	// "futuresGap", "creditLoan", "investorDeposit", "unsettled", "forcedSale", "forcedSaleShare", "dxy",
	// "dollarBroad", "etfShares" or "etfFlow".
	ID        string        `json:"id"`
	Market    string        `json:"market"`
	Symbol    *string       `json:"symbol"`
	Name      *string       `json:"name"`
	Source    string        `json:"source"`
	UpdatedAt *string       `json:"updatedAt"`
	History   []MarketPoint `json:"history"`
}

// MarketFlows answers GET /api/stocks/market-flows.
type MarketFlows struct {
	Sources []SentimentSource  `json:"sources"`
	Series  []MarketFlowSeries `json:"series"`
}

type marketFlowSpec struct{ id, market, source, series string }

// marketFlowSpecs are the served series but the ETFs', in order.
var marketFlowSpecs = func() []marketFlowSpec {
	var out []marketFlowSpec
	for _, m := range flowMarkets {
		for _, kind := range investorKinds {
			out = append(out, marketFlowSpec{kind, m.name, sourceToss, investorSeries(kind, m.name)})
		}
		out = append(out, marketFlowSpec{"programArbitrage", m.name, sourceKis, programSeries("ARB", m.name)},
			marketFlowSpec{"programNonArbitrage", m.name, sourceKis, programSeries("NONARB", m.name)})
	}
	return append(out,
		marketFlowSpec{"futuresOpenInterest", "", sourceKis, seriesFuturesOI},
		marketFlowSpec{"futuresFrontOpenInterest", "", sourceKis, seriesFuturesFrontOI},
		marketFlowSpec{"futuresBasis", "", sourceKis, seriesFuturesBasis},
		marketFlowSpec{"futuresTheoreticalBasis", "", sourceKis, seriesFuturesTheoryBasis},
		marketFlowSpec{"futuresGap", "", sourceKis, seriesFuturesGap},
		marketFlowSpec{"creditLoan", "", sourceKofia, seriesCreditLoan},
		marketFlowSpec{"creditLoan", "KOSPI", sourceKofia, seriesCreditLoanKOSPI},
		marketFlowSpec{"creditLoan", "KOSDAQ", sourceKofia, seriesCreditLoanKOSDAQ},
		marketFlowSpec{"investorDeposit", "", sourceKofia, seriesDeposit},
		marketFlowSpec{"unsettled", "", sourceKofia, seriesUnsettled},
		marketFlowSpec{"forcedSale", "", sourceKofia, seriesForcedSale},
		marketFlowSpec{"forcedSaleShare", "", sourceKofia, seriesForcedSaleShare},
		marketFlowSpec{"dxy", "", sourceYahoo, seriesDXY},
		marketFlowSpec{"dollarBroad", "", sourceFred, seriesBroadDollar},
	)
}()

type marketFlowCollector struct {
	s        *Server
	kis      *kisClient  // nil: KIS not configured
	toss     *tossClient // nil: Toss not configured
	dataGoKr *dataGoKrSource
	fredKey  string
	fredBase string
	yahoo    *yahooCollector // its own pacing; only fetch is used
	// autoKick lets a request during the session start the intraday refresh (off in the demo).
	autoKick bool

	runMu sync.Mutex // one run or intraday refresh at a time

	mu         sync.Mutex
	status     map[string]string
	updated    map[string]time.Time
	intradayAt time.Time
}

func newMarketFlowCollector(s *Server) *marketFlowCollector {
	c := &marketFlowCollector{
		s:        s,
		dataGoKr: newDataGoKrSource(nil),
		fredKey:  strings.TrimSpace(os.Getenv("FRED_API_KEY")),
		fredBase: shared.EnvOr("FRED_BASE_URL", fredDefaultBase),
		yahoo:    newYahooCollector(s),
		autoKick: true,
		status:   map[string]string{},
		updated:  map[string]time.Time{},
	}
	if s.stocks != nil {
		c.kis, c.toss = s.stocks.kis, s.stocks.toss
	}
	for _, id := range marketFlowSources {
		c.status[id] = sentimentPending
		if !c.configured(id) {
			c.status[id] = sentimentUnconfigured
		}
	}
	return c
}

func (c *marketFlowCollector) configured(source string) bool {
	switch source {
	case sourceKis:
		return c.kis != nil
	case sourceToss:
		return c.toss != nil
	case sourceKofia:
		return c.dataGoKr.configured()
	case sourceFred:
		return c.fredKey != ""
	case sourceYahoo:
		return true
	}
	return false
}

// nextMarketFlowRun is the first slot after now.
func nextMarketFlowRun(now time.Time) time.Time {
	y, m, d := now.In(shared.Seoul).Date()
	for day := d; ; day++ {
		for _, slot := range marketFlowSlots {
			if t := time.Date(y, m, day, slot[0], slot[1], 0, 0, shared.Seoul); t.After(now) {
				return t
			}
		}
	}
}

func (c *marketFlowCollector) run(ctx context.Context) {
	for {
		next := nextMarketFlowRun(time.Now())
		if !c.collect(ctx, time.Now()) {
			next = minTime(next, time.Now().Add(marketFlowRetry))
		}
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// collect asks every configured source, stores what it answers, prunes old rows and reports whether
// every source succeeded. A day with nothing new (a holiday, not yet published) succeeds.
func (c *marketFlowCollector) collect(ctx context.Context, now time.Time) bool {
	if !c.runMu.TryLock() {
		return true
	}
	defer c.runMu.Unlock()
	fetchers := map[string]func(context.Context, time.Time) ([]sentimentPoint, error){
		sourceKis:   c.fetchKis,
		sourceToss:  c.fetchInvestors,
		sourceKofia: c.fetchKofia,
		sourceFred:  c.fetchBroadDollar,
		sourceYahoo: c.fetchDXY,
	}
	ok := true
	for _, id := range marketFlowSources {
		if !c.configured(id) {
			continue
		}
		points, err := fetchers[id](ctx, now)
		// What a source answered before failing is kept.
		if serr := c.store(ctx, points, now); serr != nil {
			err = cmp.Or(err, serr)
		}
		c.report(id, err, now)
		if err != nil {
			ok = false
		}
		if ctx.Err() != nil {
			return false
		}
	}
	keepFrom := now.In(shared.Seoul).AddDate(0, 0, -marketFlowKeepDays).Format(shared.DateLayout)
	if _, err := c.s.db.ExecContext(ctx, `DELETE FROM market_flows WHERE date < ?`, keepFrom); err != nil {
		log.Printf("market flows: prune: %v", err)
		ok = false
	}
	return ok
}

// report records the outcome of one source's fetch; a failure is logged and nothing else.
func (c *marketFlowCollector) report(id string, err error, now time.Time) {
	status := sentimentOK
	switch {
	case errors.Is(err, errDataGoKrUnregistered):
		status = sentimentUnregistered
	case err != nil:
		status = sentimentFailed
	}
	if err != nil {
		log.Printf("market flows %s: %v", id, err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status[id] = status
	if err == nil {
		c.updated[id] = now
	}
}

func (c *marketFlowCollector) store(ctx context.Context, points []sentimentPoint, now time.Time) error {
	if len(points) == 0 {
		return nil
	}
	tx, err := c.s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, p := range points {
		if math.IsNaN(p.value) || math.IsInf(p.value, 0) {
			return errors.New("invalid market flow value")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO market_flows (series, date, value, fetched_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (series, date) DO UPDATE SET value = excluded.value, fetched_at = excluded.fetched_at`,
			p.series, p.date, p.value, now.Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// fromDate is the first date a fetch of series asks for: marketFlowOverlapDays before its newest stored
// day, at most marketFlowBackfillDays back.
func (c *marketFlowCollector) fromDate(ctx context.Context, series string, now time.Time) (string, error) {
	from := now.In(shared.Seoul).AddDate(0, 0, -marketFlowBackfillDays).Format(shared.DateLayout)
	var newest sql.NullString
	if err := c.s.db.QueryRowContext(ctx, `SELECT max(date) FROM market_flows WHERE series = ?`, series).Scan(&newest); err != nil {
		return "", err
	}
	if newest.Valid {
		from = max(from, shiftDate(newest.String, -marketFlowOverlapDays))
	}
	return from, nil
}

// snapshotTime reports whether now is after a KRX trading day's close and before the night session,
// when a quote is the closed session's.
func snapshotTime(now time.Time) bool {
	day, local := exchangeDay("KR", &krxHolidayUnknown, now)
	minute := local.Hour()*60 + local.Minute()
	return day.Open && minute >= day.Hours.Close+marketFlowSnapshotFrom && minute < marketFlowSnapshotUntil
}

// fetchKis reads the program trading, and after the close the futures and the ETFs; a failing part does
// not stop the others and the first error is returned with every point read.
func (c *marketFlowCollector) fetchKis(ctx context.Context, now time.Time) ([]sentimentPoint, error) {
	out, err := c.fetchProgram(ctx, now, "")
	if snapshotTime(now) {
		futures, ferr := c.fetchFutures(ctx, now)
		out = append(out, futures...)
		etfs, eerr := c.fetchETFs(ctx, now)
		out = append(out, etfs...)
		err = cmp.Or(err, ferr, eerr)
	}
	return out, err
}

// fetchProgram reads the daily program trading of both markets from each one's fromDate through today
// (from day on when day is set), paging back.
func (c *marketFlowCollector) fetchProgram(ctx context.Context, now time.Time, day string) ([]sentimentPoint, error) {
	today := now.In(shared.Seoul).Format(shared.DateLayout)
	var out []sentimentPoint
	for _, m := range flowMarkets {
		from := day
		if from == "" {
			var err error
			if from, err = c.fromDate(ctx, programSeries("NONARB", m.name), now); err != nil {
				return out, err
			}
		}
		to := today
		for range marketFlowMaxPages {
			rows, err := c.kis.programTrades(ctx, m.kis, from, to)
			if err != nil {
				return out, err
			}
			oldest := to
			for _, r := range rows {
				oldest = min(oldest, r.date)
				if r.date >= from && r.date <= today {
					out = append(out, sentimentPoint{programSeries("ARB", m.name), r.date, r.arbitrage},
						sentimentPoint{programSeries("NONARB", m.name), r.date, r.nonArbitrage})
				}
			}
			if len(rows) == 0 || oldest <= from {
				break
			}
			to = shiftDate(oldest, -1)
		}
	}
	return out, nil
}

// fetchFutures stores, under today's date, the open interest of every KOSPI200 futures month and the
// front month's open interest, basis and gap to its theoretical price.
func (c *marketFlowCollector) fetchFutures(ctx context.Context, now time.Time) ([]sentimentPoint, error) {
	board, err := c.kis.futuresBoard(ctx)
	if err != nil {
		return nil, err
	}
	var total float64
	front := board[0]
	for _, f := range board {
		total += f.openInterest
		if f.daysLeft < front.daysLeft {
			front = f
		}
	}
	q, err := c.kis.futuresQuote(ctx, front.code)
	if err != nil {
		return nil, err
	}
	date := now.In(shared.Seoul).Format(shared.DateLayout)
	return []sentimentPoint{{seriesFuturesOI, date, total}, {seriesFuturesFrontOI, date, front.openInterest},
		{seriesFuturesBasis, date, q.basis}, {seriesFuturesTheoryBasis, date, q.theoryBasis}, {seriesFuturesGap, date, q.gap}}, nil
}

// fetchETFs stores, under today's date, the listed shares and NAV of each watched ETF; a symbol KIS
// gives none for is skipped.
func (c *marketFlowCollector) fetchETFs(ctx context.Context, now time.Time) ([]sentimentPoint, error) {
	date := now.In(shared.Seoul).Format(shared.DateLayout)
	var out []sentimentPoint
	for _, sym := range c.s.etfFlows {
		shares, nav, err := c.kis.etfListing(ctx, sym)
		if errors.Is(err, errStockNotFound) {
			continue
		}
		if err != nil {
			return out, err
		}
		out = append(out, sentimentPoint{etfSeries("SHARES", sym), date, shares}, sentimentPoint{etfSeries("NAV", sym), date, nav})
	}
	return out, nil
}

// fetchInvestors reads the daily investor trading of both markets from each one's fromDate on (from day
// on when day is set), paging back.
func (c *marketFlowCollector) fetchInvestors(ctx context.Context, now time.Time) ([]sentimentPoint, error) {
	return c.investorsFrom(ctx, now, "")
}

func (c *marketFlowCollector) investorsFrom(ctx context.Context, now time.Time, day string) ([]sentimentPoint, error) {
	var out []sentimentPoint
	for _, m := range flowMarkets {
		from := day
		if from == "" {
			var err error
			if from, err = c.fromDate(ctx, investorSeries("foreigner", m.name), now); err != nil {
				return out, err
			}
		}
		// A refresh of one day asks for a few records; a run for full pages.
		count := tossInvestorPage
		if day != "" {
			count = 2
		}
		until := ""
		for range marketFlowMaxPages {
			page, err := c.toss.marketInvestors(ctx, m.name, until, count)
			if err != nil {
				return out, err
			}
			oldest := ""
			for _, r := range page.records {
				oldest = r.date
				if r.date < from {
					continue
				}
				for kind, v := range r.net {
					out = append(out, sentimentPoint{investorSeries(kind, m.name), r.date, v})
				}
			}
			if page.next == "" || oldest == "" || oldest <= from {
				break
			}
			until = page.next
		}
	}
	return out, nil
}

// fetchKofia reads the credit and market capital statistics from each operation's fromDate on. A field
// the answer leaves out is skipped.
func (c *marketFlowCollector) fetchKofia(ctx context.Context, now time.Time) ([]sentimentPoint, error) {
	var out []sentimentPoint
	for _, op := range kofiaFields {
		from, err := c.fromDate(ctx, op.fields[0][1], now)
		if err != nil {
			return out, err
		}
		q := url.Values{"numOfRows": {strconv.Itoa(kofiaPageSize)}, "beginBasDt": {strings.ReplaceAll(from, "-", "")}}
		rows, err := c.dataGoKr.rows(ctx, op.path, q, 2)
		if err != nil {
			return out, err
		}
		for _, r := range rows {
			date, ok := dataGoKrDate(r["basDt"])
			if !ok {
				return out, fmt.Errorf("%w: KOFIA date %q", errStockEventUpstream, r["basDt"])
			}
			for _, f := range op.fields {
				raw := strings.TrimSpace(r[f[0]])
				if raw == "" || raw == "<nil>" {
					continue
				}
				v, err := sentimentNumber(raw)
				if err != nil || v < 0 {
					return out, fmt.Errorf("%w: KOFIA %s", errStockEventUpstream, f[0])
				}
				out = append(out, sentimentPoint{f[1], date, v})
			}
		}
	}
	return out, nil
}

func (c *marketFlowCollector) fetchBroadDollar(ctx context.Context, now time.Time) ([]sentimentPoint, error) {
	points, err := fetchFred(ctx, c.fredBase, c.fredKey, seriesBroadDollar, now)
	if err != nil {
		return nil, err
	}
	keepFrom := now.In(shared.Seoul).AddDate(0, 0, -marketFlowKeepDays).Format(shared.DateLayout)
	var out []sentimentPoint
	for _, p := range points {
		if p.Date >= keepFrom {
			out = append(out, sentimentPoint{seriesBroadDollar, p.Date, p.Value})
		}
	}
	return out, nil
}

// fetchDXY reads the dollar index closes before today's New York date.
func (c *marketFlowCollector) fetchDXY(ctx context.Context, now time.Time) ([]sentimentPoint, error) {
	from, err := c.fromDate(ctx, seriesDXY, now)
	if err != nil {
		return nil, err
	}
	start, err := time.ParseInLocation(shared.DateLayout, from, shared.NewYork)
	if err != nil {
		return nil, err
	}
	h, err := c.yahoo.fetch(ctx, yahooDollarIndex, start, now, shared.NewYork)
	if err != nil {
		return nil, err
	}
	today := now.In(shared.NewYork).Format(shared.DateLayout)
	var out []sentimentPoint
	for _, b := range h.bars {
		if b.date >= from && b.date < today {
			out = append(out, sentimentPoint{seriesDXY, b.date, b.close})
		}
	}
	return out, nil
}

// kickIntraday starts the session refresh of today's program trading and investor figures, at most
// every marketFlowIntradayGap and only during the KRX regular session.
func (c *marketFlowCollector) kickIntraday(now time.Time) {
	if !c.autoKick || !regularSession("KR", now) {
		return
	}
	c.mu.Lock()
	due := now.Sub(c.intradayAt) >= marketFlowIntradayGap
	if due {
		c.intradayAt = now
	}
	c.mu.Unlock()
	if due {
		go c.intraday(context.Background(), now)
	}
}

// intraday stores today's provisional program trading and investor figures; failures are logged only.
func (c *marketFlowCollector) intraday(ctx context.Context, now time.Time) {
	if !c.runMu.TryLock() {
		return
	}
	defer c.runMu.Unlock()
	today := now.In(shared.Seoul).Format(shared.DateLayout)
	var points []sentimentPoint
	if c.kis != nil {
		p, err := c.fetchProgram(ctx, now, today)
		if err != nil {
			log.Printf("market flows intraday kis: %v", err)
		}
		points = append(points, p...)
	}
	if c.toss != nil {
		p, err := c.investorsFrom(ctx, now, today)
		if err != nil {
			log.Printf("market flows intraday toss: %v", err)
		}
		points = append(points, p...)
	}
	if err := c.store(ctx, points, now); err != nil {
		log.Printf("market flows intraday: %v", err)
	}
}

// kisProgramRow is one day of program trading: net buy value in KRW.
type kisProgramRow struct {
	date                    string
	arbitrage, nonArbitrage float64
}

// programTrades is the daily program trading of one market (KIS code K or Q) between the Seoul dates
// from and to, newest first, as many days as one answer holds.
func (c *kisClient) programTrades(ctx context.Context, market, from, to string) ([]kisProgramRow, error) {
	data, err := c.call(ctx, kisapi.ProgramTradePath, kisProgramTradeTR, url.Values{
		"FID_COND_MRKT_DIV_CODE": {"J"}, "FID_MRKT_CLS_CODE": {market},
		"FID_INPUT_DATE_1": {strings.ReplaceAll(from, "-", "")}, "FID_INPUT_DATE_2": {strings.ReplaceAll(to, "-", "")},
	})
	if err != nil {
		return nil, err
	}
	type row struct {
		Date         string `json:"stck_bsop_date"`
		Arbitrage    string `json:"arbt_smtn_ntby_tr_pbmn"`
		NonArbitrage string `json:"nabt_smtn_ntby_tr_pbmn"`
	}
	// The sample answers name the list output; output1 is read as well in case it moves.
	var body struct {
		Output  []row `json:"output"`
		Output1 []row `json:"output1"`
	}
	if json.Unmarshal(data, &body) != nil {
		return nil, badKis(kisapi.ProgramTradePath)
	}
	rows := append(body.Output, body.Output1...)
	out := make([]kisProgramRow, 0, len(rows))
	for _, o := range rows {
		date, ok := kisFlowDate(o.Date)
		if !ok {
			continue
		}
		arb, err1 := kisNumber(o.Arbitrage)
		non, err2 := kisNumber(o.NonArbitrage)
		if err1 != nil || err2 != nil || arb == nil || non == nil {
			return nil, badKis(kisapi.ProgramTradePath)
		}
		out = append(out, kisProgramRow{date, *arb * kisMillion, *non * kisMillion})
	}
	return out, nil
}

// kisFuturesMonth is one listed KOSPI200 futures month of the board.
type kisFuturesMonth struct {
	code         string
	openInterest float64
	daysLeft     int
}

// futuresBoard lists the KOSPI200 futures months (codes 101… or A01…), at least one.
func (c *kisClient) futuresBoard(ctx context.Context) ([]kisFuturesMonth, error) {
	data, err := c.call(ctx, kisapi.FuturesBoardPath, kisFuturesBoardTR, url.Values{
		"FID_COND_MRKT_DIV_CODE": {"F"}, "FID_COND_SCR_DIV_CODE": {"20503"}, "FID_COND_MRKT_CLS_CODE": {""},
	})
	if err != nil {
		return nil, err
	}
	type row struct {
		Code         string `json:"futs_shrn_iscd"`
		OpenInterest string `json:"hts_otst_stpl_qty"`
		DaysLeft     string `json:"hts_rmnn_dynu"`
	}
	var body struct {
		Output  []row `json:"output"`
		Output1 []row `json:"output1"`
	}
	if json.Unmarshal(data, &body) != nil {
		return nil, badKis(kisapi.FuturesBoardPath)
	}
	var out []kisFuturesMonth
	for _, o := range append(body.Output, body.Output1...) {
		code := strings.TrimSpace(o.Code)
		if !strings.HasPrefix(code, "101") && !strings.HasPrefix(code, "A01") {
			continue
		}
		oi, err1 := kisNumber(o.OpenInterest)
		days, err2 := strconv.Atoi(strings.TrimSpace(o.DaysLeft))
		if err1 != nil || err2 != nil || oi == nil || *oi < 0 || days < 0 {
			return nil, badKis(kisapi.FuturesBoardPath)
		}
		out = append(out, kisFuturesMonth{code, *oi, days})
	}
	if len(out) == 0 {
		return nil, badKis(kisapi.FuturesBoardPath)
	}
	return out, nil
}

// kisFuturesQuote is the part of a futures quote the market flows keep: the market basis (futures less
// KOSPI200), KIS's theoretical basis and the gap of the price to the theoretical one in percent.
type kisFuturesQuote struct{ basis, theoryBasis, gap float64 }

func (c *kisClient) futuresQuote(ctx context.Context, code string) (kisFuturesQuote, error) {
	data, err := c.call(ctx, kisapi.OptionPricePath, kisOptionPriceTR, url.Values{"FID_COND_MRKT_DIV_CODE": {"F"}, "FID_INPUT_ISCD": {code}})
	if err != nil {
		return kisFuturesQuote{}, err
	}
	var body struct {
		Output1 struct {
			Price       string `json:"futs_prpr"`
			Basis       string `json:"mrkt_basis"`
			TheoryBasis string `json:"basis"`
			Gap         string `json:"dprt"`
		} `json:"output1"`
	}
	if json.Unmarshal(data, &body) != nil {
		return kisFuturesQuote{}, badKis(kisapi.OptionPricePath)
	}
	o := body.Output1
	price, err0 := kisPositive(o.Price)
	basis, err1 := kisNumber(o.Basis)
	theory, err2 := kisNumber(o.TheoryBasis)
	gap, err3 := kisNumber(o.Gap)
	if err0 != nil || err1 != nil || err2 != nil || err3 != nil || price == nil || basis == nil || theory == nil || gap == nil {
		return kisFuturesQuote{}, badKis(kisapi.OptionPricePath)
	}
	return kisFuturesQuote{*basis, *theory, *gap}, nil
}

// etfListing is a domestic ETF's listed shares and NAV per share; errStockNotFound when KIS gives
// neither.
func (c *kisClient) etfListing(ctx context.Context, symbol string) (shares, nav float64, err error) {
	data, err := c.call(ctx, kisapi.ETFPricePath, kisETFPriceTR, url.Values{"FID_COND_MRKT_DIV_CODE": {"J"}, "FID_INPUT_ISCD": {symbol}})
	if err != nil {
		return 0, 0, err
	}
	var body struct {
		Output *struct {
			Shares string `json:"lstn_stcn"`
			NAV    string `json:"nav"`
		} `json:"output"`
	}
	if json.Unmarshal(data, &body) != nil || body.Output == nil {
		return 0, 0, badKis(kisapi.ETFPricePath)
	}
	s, err1 := kisPositive(body.Output.Shares)
	n, err2 := kisPositive(body.Output.NAV)
	if err1 != nil || err2 != nil {
		return 0, 0, badKis(kisapi.ETFPricePath)
	}
	if s == nil || n == nil {
		return 0, 0, errStockNotFound
	}
	return *s, *n, nil
}

// tossInvestorDay is one day of a market's trading by investor type: net buy value (KRW) by kind.
type tossInvestorDay struct {
	date string
	net  map[string]float64
}

type tossInvestorPageOut struct {
	records []tossInvestorDay // newest first
	next    string            // "" on the last page
}

type tossTradeAmount struct {
	Buy  string `json:"buyAmount"`
	Sell string `json:"sellAmount"`
}

// marketInvestors reads one page of count days of a market's daily investor trading ending at until (""
// for the newest). An investor type Toss leaves out of a day is left out of its net.
func (c *tossClient) marketInvestors(ctx context.Context, market, until string, count int) (tossInvestorPageOut, error) {
	path := "/api/v1/market-indicators/" + market + "/investor-trading"
	q := url.Values{"interval": {"1d"}, "count": {strconv.Itoa(count)}}
	if until != "" {
		q.Set("until", until)
	}
	var page struct {
		NextUntil *string `json:"nextUntil"`
		Records   []struct {
			Date             string           `json:"date"`
			Individual       *tossTradeAmount `json:"individual"`
			Foreigner        *tossTradeAmount `json:"foreigner"`
			OtherCorporation *tossTradeAmount `json:"otherCorporation"`
			Institution      *struct {
				tossTradeAmount
				Breakdown map[string]*tossTradeAmount `json:"breakdown"`
			} `json:"institution"`
		} `json:"records"`
	}
	if err := c.call(ctx, path, q, &page); err != nil {
		return tossInvestorPageOut{}, err
	}
	var out tossInvestorPageOut
	if page.NextUntil != nil {
		out.next = *page.NextUntil
	}
	for _, r := range page.Records {
		if _, err := time.Parse(shared.DateLayout, r.Date); err != nil {
			return tossInvestorPageOut{}, badToss(path)
		}
		day := tossInvestorDay{date: r.Date, net: map[string]float64{}}
		add := func(kind string, a *tossTradeAmount) error {
			if a == nil {
				return nil
			}
			buy, err1 := sentimentNumber(a.Buy)
			sell, err2 := sentimentNumber(a.Sell)
			if err1 != nil || err2 != nil || buy < 0 || sell < 0 {
				return badToss(path)
			}
			day.net[kind] = buy - sell
			return nil
		}
		parts := map[string]*tossTradeAmount{"individual": r.Individual, "foreigner": r.Foreigner, "otherCorporation": r.OtherCorporation}
		if r.Institution != nil {
			parts["institution"] = &r.Institution.tossTradeAmount
			for _, kind := range investorKinds[4:] {
				parts[kind] = r.Institution.Breakdown[kind]
			}
		}
		for kind, a := range parts {
			if err := add(kind, a); err != nil {
				return tossInvestorPageOut{}, err
			}
		}
		out.records = append(out.records, day)
	}
	return out, nil
}

// readFlowSeries returns the stored points of series from from on, oldest first, and when the newest
// was stored (zero without points).
func readFlowSeries(ctx context.Context, q queryer, series, from string) ([]MarketPoint, time.Time, error) {
	rows, err := q.QueryContext(ctx, `SELECT date, value, fetched_at FROM market_flows WHERE series = ? AND date >= ? ORDER BY date`, series, from)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer rows.Close()
	out := []MarketPoint{}
	var at int64
	for rows.Next() {
		var p MarketPoint
		if err := rows.Scan(&p.Date, &p.Value, &at); err != nil {
			return nil, time.Time{}, err
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return out, time.Time{}, rows.Err()
	}
	return out, time.Unix(at, 0), rows.Err()
}

func rfc3339Of(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	return new(t.UTC().Format(time.RFC3339))
}

// etfFlows are the served series of one ETF: its listed shares and, for each day with the day before
// stored, the estimated net creation (shares added times the day's NAV, KRW).
func etfFlows(shares, navs []MarketPoint) []MarketPoint {
	nav := make(map[string]float64, len(navs))
	for _, p := range navs {
		nav[p.Date] = p.Value
	}
	out := []MarketPoint{}
	for i := 1; i < len(shares); i++ {
		if v, ok := nav[shares[i].Date]; ok {
			out = append(out, MarketPoint{shares[i].Date, (shares[i].Value - shares[i-1].Value) * v})
		}
	}
	return out
}

// marketFlows assembles the answer from the stored rows; names are the ETFs' names by symbol.
func (c *marketFlowCollector) marketFlows(ctx context.Context, names map[string]string, now time.Time) (MarketFlows, error) {
	out := MarketFlows{Sources: []SentimentSource{}, Series: []MarketFlowSeries{}}
	c.mu.Lock()
	for _, id := range marketFlowSources {
		src := SentimentSource{ID: id, Status: c.status[id]}
		if at, ok := c.updated[id]; ok {
			src.UpdatedAt = rfc3339Of(at)
		}
		out.Sources = append(out.Sources, src)
	}
	c.mu.Unlock()
	from := now.In(shared.Seoul).AddDate(0, 0, -marketFlowHistoryDays).Format(shared.DateLayout)
	for _, spec := range marketFlowSpecs {
		history, at, err := readFlowSeries(ctx, c.s.db, spec.series, from)
		if err != nil {
			return MarketFlows{}, err
		}
		out.Series = append(out.Series, MarketFlowSeries{ID: spec.id, Market: spec.market, Source: spec.source,
			UpdatedAt: rfc3339Of(at), History: history})
	}
	for _, sym := range c.s.etfFlows {
		// The day before the first served one gives that day's flow.
		shares, at, err := readFlowSeries(ctx, c.s.db, etfSeries("SHARES", sym), shiftDate(from, -marketFlowOverlapDays))
		if err != nil {
			return MarketFlows{}, err
		}
		navs, _, err := readFlowSeries(ctx, c.s.db, etfSeries("NAV", sym), from)
		if err != nil {
			return MarketFlows{}, err
		}
		var name *string
		if n, ok := names[sym]; ok {
			name = &n
		}
		served := shares
		for len(served) > 0 && served[0].Date < from {
			served = served[1:]
		}
		out.Series = append(out.Series,
			MarketFlowSeries{ID: "etfShares", Symbol: &sym, Name: name, Source: sourceKis, UpdatedAt: rfc3339Of(at), History: served},
			MarketFlowSeries{ID: "etfFlow", Symbol: &sym, Name: name, Source: sourceKis, UpdatedAt: rfc3339Of(at), History: etfFlows(shares, navs)})
	}
	return out, nil
}

// getMarketFlows serves GET /api/stocks/market-flows from the stored rows; during the KRX regular session
// it starts a background refresh of today's figures (never waited for).
func (s *Server) getMarketFlows(w http.ResponseWriter, r *http.Request, _ int64) {
	c := s.marketFlows
	if c == nil {
		c = newMarketFlowCollector(s)
		c.autoKick = false
	}
	now := time.Now()
	c.kickIntraday(now)
	names := map[string]string{}
	if s.stocks != nil && len(s.etfFlows) > 0 {
		names = s.stocks.stockNames(r.Context(), s.etfFlows)
	}
	out, err := c.marketFlows(r.Context(), names, now)
	if err != nil {
		shared.InternalError(w, "read market flows", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

// WatchETFFlows sets the domestic ETFs whose listed shares the market flows follow (the strategies'
// overseas ETFs); call it before Start.
func (s *Server) WatchETFFlows(symbols []string) {
	s.etfFlows = uniqueSymbols(symbols)
}
