package stocks

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"dashboard/internal/economy"
	"dashboard/internal/shared"
)

// Auxiliary sentiment indicators (#24). They are cheap, public and most likely priced in already, so the
// web shows them in a small card next to the grades and the grades do not use them. A collector stores
// daily (monthly for ECOS) observations in market_sentiment once at startup and every day at 16:30
// Seoul, after the KRX derivatives close; GET /api/stocks/sentiment reads only the stored rows.
//
// Sources, all read-only market data; each fails or waits for its key on its own:
//   - 금융위원회_파생상품시세정보 (data.go.kr getOptionsPriceInfo_V2, DATA_GO_KR_API_KEY + 활용신청): the
//     official per-series volume and open interest of the KOSPI200 options (regular monthly series,
//     prdCtg "파생 옵션 코스피200"), summed by right into the put/call ratios. Published a business
//     day later after 13:00.
//   - 금융위원회_지수시세정보 (getDerivationProductMarketIndex_V2, same key + its own 활용신청): VKOSPI.
//   - KIS (KIS_APP_KEY): the at-the-money implied volatility of the front KOSPI200 option month, the
//     same day. The 옵션전광판 (display-board-callput) answers only the 100 highest strikes of a month,
//     far from the money when the index has fallen (2026-11-23: strikes 1347.5-1595 with KOSPI200 at
//     730.83), so its volume and open interest sums are not market totals and are not used. The board
//     gives the month's option code prefix; the ATM call and put are then quoted one by one.
//   - FRED (FRED_API_KEY): Cboe volatility indices, the Nasdaq-100 (VXNCLS) and the five single-stock
//     VIXes Cboe still publishes. FRED's terms ask for its notice; the web shows it.
//   - 한국은행 ECOS (ECOS_API_KEY): the producer price indices of DRAM and flash memory (404Y016),
//     monthly, instead of the spot prices TrendForce sells.
//
// A dataset without 활용신청 answers SERVICE_KEY_IS_NOT_REGISTERED_ERROR; its source then reports
// "unregistered" and the others are unaffected.

const (
	sentimentRunHour   = 16
	sentimentRunMinute = 30
	sentimentRetry     = time.Hour
	// sentimentKeepDays is the span kept and served for monthly series: the month a year before the
	// newest ECOS month, which is published about six weeks after it ends, stays stored.
	sentimentKeepDays = 450
	// sentimentHistoryDays is the span served for daily series; monthly ones serve sentimentKeepDays.
	sentimentHistoryDays = 92
	// optionsLookbackDays: business days this far back without stored put/call totals are asked again.
	optionsLookbackDays = 7
	optionsMaxPages     = 20
	// kisOptionsReadyHour and kisOptionsReadyMinute (Seoul) end the derivatives session; the ATM IV is
	// taken only after them, so it is the day's close.
	kisOptionsReadyHour   = 15
	kisOptionsReadyMinute = 50
	// kisFrontMinDays: a month expiring sooner is skipped for the next one.
	kisFrontMinDays = 7

	kisIndexPricePath  = "/uapi/domestic-stock/v1/quotations/inquire-index-price"
	kisIndexPriceTR    = "FHPUP02100000"
	kisOptionListPath  = "/uapi/domestic-futureoption/v1/quotations/display-board-option-list"
	kisOptionListTR    = "FHPIO056104C0"
	kisOptionBoardPath = "/uapi/domestic-futureoption/v1/quotations/display-board-callput"
	kisOptionBoardTR   = "FHPIF05030100"
	kisOptionPricePath = "/uapi/domestic-futureoption/v1/quotations/inquire-price"
	kisOptionPriceTR   = "FHMIF10000000"

	dataGoKrOptionsPath = "GetDerivativeProductInfoService_V2/getOptionsPriceInfo_V2"
	dataGoKrIndexPath   = "GetMarketIndexInfoService_V2/getDerivationProductMarketIndex_V2"
	kospi200Options     = "파생 옵션 코스피200"
	vkospiName          = "코스피 200 변동성지수"
	ecosPPIStat         = "404Y016"
)

// Stored series. The put/call ratios are derived when read.
const (
	seriesCallVolume = "KOSPI200_CALL_VOLUME"
	seriesPutVolume  = "KOSPI200_PUT_VOLUME"
	seriesCallOI     = "KOSPI200_CALL_OI"
	seriesPutOI      = "KOSPI200_PUT_OI"
	seriesVKOSPI     = "VKOSPI"
	seriesATMIV      = "KOSPI200_ATM_IV"
	seriesVXN        = "VXNCLS"
	seriesDRAM       = "PPI_DRAM"
	seriesFlash      = "PPI_FLASH"
)

// Source ids and statuses of MarketSentiment.Sources.
const (
	sourceDataGoKrOptions = "datagokr-options"
	sourceDataGoKrIndex   = "datagokr-index"
	sourceKis             = "kis"
	sourceFred            = "fred"
	sourceEcos            = "ecos"

	sentimentOK           = "ok"
	sentimentUnconfigured = "unconfigured" // the key is not set
	sentimentUnregistered = "unregistered" // data.go.kr 활용신청 not approved (yet)
	sentimentPending      = "pending"      // not fetched yet
	sentimentFailed       = "failed"       // the last run failed; stored rows are still served
)

var sentimentSources = []string{sourceDataGoKrOptions, sourceDataGoKrIndex, sourceKis, sourceFred, sourceEcos}

// stockVolSeries maps a US symbol to the Cboe single-stock VIX FRED carries; the others (MSFT, NVDA,
// TSLA, META) do not exist on FRED and VXFXI, VXSLV, VXXLE ended in 2022.
var stockVolSeries = map[string]string{
	"AAPL": "VXAPLCLS", "AMZN": "VXAZNCLS", "GOOGL": "VXGOGCLS", "GOOG": "VXGOGCLS", "GS": "VXGSCLS", "IBM": "VXIBMCLS",
}

// fredSentimentSeries are fetched in this order.
var fredSentimentSeries = []string{seriesVXN, "VXAPLCLS", "VXAZNCLS", "VXGOGCLS", "VXGSCLS", "VXIBMCLS"}

// ecosSentimentItems maps the stored series to ECOS 404Y016 items (2020=100).
var ecosSentimentItems = []struct{ series, item string }{{seriesDRAM, "30911201AA"}, {seriesFlash, "30911202AA"}}

// SentimentIndicator is one served series: History holds its stored points, oldest first (the last
// sentimentHistoryDays days for daily series, every stored month for monthly ones); the newest point
// is the current value. Symbol is set for a single-stock volatility index.
type SentimentIndicator struct {
	// ID: "putCallVolume", "putCallOpenInterest", "vkospi", "atmIv", "vxn", "dram", "flash" or "stockIv".
	ID      string        `json:"id"`
	Source  string        `json:"source"`
	Series  string        `json:"series"`
	Symbol  *string       `json:"symbol"`
	History []MarketPoint `json:"history"`
}

type SentimentSource struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	// UpdatedAt: the last successful fetch of this run of the server, RFC 3339; null before one.
	UpdatedAt *string `json:"updatedAt"`
}

// MarketSentiment answers GET /api/stocks/sentiment. Indicators lists the fixed ones in order, then the
// single-stock volatility of each US symbol the session account tracks that Cboe covers.
type MarketSentiment struct {
	Sources    []SentimentSource    `json:"sources"`
	Indicators []SentimentIndicator `json:"indicators"`
}

type sentimentPoint struct {
	series, date string
	value        float64
}

type sentimentCollector struct {
	db                *sql.DB
	kis               *kisClient // nil: KIS not configured
	dataGoKr          *dataGoKrSource
	fredKey, fredBase string
	ecosKey, ecosBase string

	runMu sync.Mutex // one run at a time

	mu      sync.Mutex
	status  map[string]string
	updated map[string]time.Time
}

func newSentimentCollector(db *sql.DB, kis *kisClient) *sentimentCollector {
	c := &sentimentCollector{
		db:       db,
		kis:      kis,
		dataGoKr: newDataGoKrSource(nil),
		fredKey:  strings.TrimSpace(os.Getenv("FRED_API_KEY")),
		fredBase: shared.EnvOr("FRED_BASE_URL", fredDefaultBase),
		ecosKey:  strings.TrimSpace(os.Getenv("ECOS_API_KEY")),
		ecosBase: shared.EnvOr("ECOS_BASE_URL", economy.EcosDefaultBase),
		status:   map[string]string{},
		updated:  map[string]time.Time{},
	}
	for _, id := range sentimentSources {
		c.status[id] = sentimentPending
		if !c.configured(id) {
			c.status[id] = sentimentUnconfigured
		}
	}
	return c
}

func (c *sentimentCollector) configured(source string) bool {
	switch source {
	case sourceDataGoKrOptions, sourceDataGoKrIndex:
		return c.dataGoKr.configured()
	case sourceKis:
		return c.kis != nil
	case sourceFred:
		return c.fredKey != ""
	case sourceEcos:
		return c.ecosKey != ""
	}
	return false
}

// nextSentimentRun is the next 16:30 Seoul after now.
func nextSentimentRun(now time.Time) time.Time {
	y, m, d := now.In(shared.Seoul).Date()
	t := time.Date(y, m, d, sentimentRunHour, sentimentRunMinute, 0, 0, shared.Seoul)
	if !t.After(now) {
		t = time.Date(y, m, d+1, sentimentRunHour, sentimentRunMinute, 0, 0, shared.Seoul)
	}
	return t
}

func (c *sentimentCollector) run(ctx context.Context) {
	for {
		next := nextSentimentRun(time.Now())
		if !c.collect(ctx, time.Now()) {
			if retry := time.Now().Add(sentimentRetry); retry.Before(next) {
				next = retry
			}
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

// collect asks every configured source, stores what it answers, prunes old rows and reports whether
// every source succeeded. A source that has nothing new (a holiday, a day not yet published) succeeds.
func (c *sentimentCollector) collect(ctx context.Context, now time.Time) bool {
	if !c.runMu.TryLock() {
		return true
	}
	defer c.runMu.Unlock()
	fetchers := map[string]func(context.Context, time.Time) ([]sentimentPoint, error){
		sourceDataGoKrOptions: c.fetchOptions,
		sourceDataGoKrIndex:   c.fetchVKOSPI,
		sourceKis:             c.fetchATMIV,
		sourceFred:            c.fetchCboe,
		sourceEcos:            c.fetchEcos,
	}
	ok := true
	for _, id := range sentimentSources {
		if !c.configured(id) {
			continue
		}
		points, err := fetchers[id](ctx, now)
		if err == nil {
			err = c.store(ctx, points, now)
		}
		status := sentimentOK
		switch {
		case errors.Is(err, errDataGoKrUnregistered):
			status = sentimentUnregistered
		case err != nil:
			status = sentimentFailed
		}
		if err != nil {
			ok = false
			log.Printf("sentiment %s: %v", id, err)
		}
		c.mu.Lock()
		c.status[id] = status
		if err == nil {
			c.updated[id] = now
		}
		c.mu.Unlock()
		if ctx.Err() != nil {
			return false
		}
	}
	keepFrom := now.In(shared.Seoul).AddDate(0, 0, -sentimentKeepDays).Format(shared.DateLayout)
	if _, err := c.db.ExecContext(ctx, `DELETE FROM market_sentiment WHERE date < ?`, keepFrom); err != nil {
		log.Printf("sentiment: prune: %v", err)
		ok = false
	}
	return ok
}

func (c *sentimentCollector) store(ctx context.Context, points []sentimentPoint, now time.Time) error {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, p := range points {
		if math.IsNaN(p.value) || math.IsInf(p.value, 0) {
			return errors.New("invalid sentiment value")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO market_sentiment (series, date, value, fetched_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (series, date) DO UPDATE SET value = excluded.value, fetched_at = excluded.fetched_at`,
			p.series, p.date, p.value, now.Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// storedDates is the set of dates stored for series from from on.
func (c *sentimentCollector) storedDates(ctx context.Context, series, from string) (map[string]bool, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT date FROM market_sentiment WHERE series = ? AND date >= ?`, series, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		out[d] = true
	}
	return out, rows.Err()
}

// sentimentNumber parses an upstream number ("1,234.5", ".75", "-1.39").
func sentimentNumber(s string) (float64, error) {
	v, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(s), ",", ""), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("bad number %q", s)
	}
	return v, nil
}

// fetchOptions sums the KOSPI200 option volume and open interest by right for every business day of
// the last optionsLookbackDays (before today) that has no stored totals. A day with no rows (holiday,
// or not yet published) stores nothing and is asked again next run.
func (c *sentimentCollector) fetchOptions(ctx context.Context, now time.Time) ([]sentimentPoint, error) {
	today := now.In(shared.Seoul)
	from := today.AddDate(0, 0, -optionsLookbackDays).Format(shared.DateLayout)
	have, err := c.storedDates(ctx, seriesCallVolume, from)
	if err != nil {
		return nil, err
	}
	var out []sentimentPoint
	for back := optionsLookbackDays; back >= 1; back-- {
		day := today.AddDate(0, 0, -back)
		date := day.Format(shared.DateLayout)
		if wd := day.Weekday(); wd == time.Saturday || wd == time.Sunday || have[date] {
			continue
		}
		q := url.Values{"numOfRows": {strconv.Itoa(dataGoKrPageSize)}, "basDt": {day.Format(kisDay)}, "prdCtg": {"코스피200"}}
		rows, err := c.dataGoKr.rows(ctx, dataGoKrOptionsPath, q, optionsMaxPages)
		if err != nil {
			return nil, err
		}
		if len(rows) >= optionsMaxPages*dataGoKrPageSize {
			return nil, fmt.Errorf("%w: more than %d option rows", errStockEventUpstream, len(rows))
		}
		totals, found, err := optionTotals(rows)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		out = append(out,
			sentimentPoint{seriesCallVolume, date, totals[0]}, sentimentPoint{seriesPutVolume, date, totals[1]},
			sentimentPoint{seriesCallOI, date, totals[2]}, sentimentPoint{seriesPutOI, date, totals[3]})
	}
	return out, nil
}

// optionTotals sums trqu and opnint of the regular KOSPI200 option series by right: call volume, put
// volume, call OI, put OI. The right is the second word of itmsNm ("코스피200 C 202612   180.0").
func optionTotals(rows []map[string]string) ([4]float64, bool, error) {
	var t [4]float64
	found := false
	for _, r := range rows {
		if r["prdCtg"] != kospi200Options {
			continue
		}
		words := strings.Fields(r["itmsNm"])
		if len(words) < 2 || words[1] != "C" && words[1] != "P" {
			return t, false, fmt.Errorf("%w: option name %q", errStockEventUpstream, r["itmsNm"])
		}
		vol, err1 := sentimentNumber(r["trqu"])
		oi, err2 := sentimentNumber(r["opnint"])
		if err1 != nil || err2 != nil || vol < 0 || oi < 0 {
			return t, false, fmt.Errorf("%w: option volume", errStockEventUpstream)
		}
		i := 0
		if words[1] == "P" {
			i = 1
		}
		t[i] += vol
		t[i+2] += oi
		found = true
	}
	return t, found, nil
}

// fetchVKOSPI reads the VKOSPI closes from the newest stored one on (sentimentKeepDays on first run).
func (c *sentimentCollector) fetchVKOSPI(ctx context.Context, now time.Time) ([]sentimentPoint, error) {
	from := now.In(shared.Seoul).AddDate(0, 0, -sentimentKeepDays)
	var latest sql.NullString
	if err := c.db.QueryRowContext(ctx, `SELECT max(date) FROM market_sentiment WHERE series = ?`, seriesVKOSPI).Scan(&latest); err != nil {
		return nil, err
	}
	if latest.Valid {
		if t, err := time.ParseInLocation(shared.DateLayout, latest.String, shared.Seoul); err == nil && t.After(from) {
			from = t
		}
	}
	q := url.Values{"numOfRows": {strconv.Itoa(dataGoKrPageSize)}, "idxNm": {vkospiName}, "beginBasDt": {from.Format(kisDay)}}
	rows, err := c.dataGoKr.rows(ctx, dataGoKrIndexPath, q, 2)
	if err != nil {
		return nil, err
	}
	var out []sentimentPoint
	for _, r := range rows {
		if r["idxNm"] != vkospiName {
			continue
		}
		date, ok := dataGoKrDate(r["basDt"])
		v, err := sentimentNumber(r["clpr"])
		if !ok || err != nil || v <= 0 {
			return nil, fmt.Errorf("%w: VKOSPI row", errStockEventUpstream)
		}
		out = append(out, sentimentPoint{seriesVKOSPI, date, v})
	}
	return out, nil
}

// fetchCboe reads the Cboe volatility series from FRED; one failing series fails the source after the
// others.
func (c *sentimentCollector) fetchCboe(ctx context.Context, now time.Time) ([]sentimentPoint, error) {
	var out []sentimentPoint
	var firstErr error
	for _, series := range fredSentimentSeries {
		points, err := fetchFred(ctx, c.fredBase, c.fredKey, series, now)
		if err != nil {
			firstErr = cmp.Or(firstErr, fmt.Errorf("%s: %w", series, err))
			continue
		}
		for _, p := range points {
			out = append(out, sentimentPoint{series, p.Date, p.Value})
		}
	}
	return out, firstErr
}

type ecosSearch struct {
	StatisticSearch *struct {
		Row []struct {
			Time  string `json:"TIME"`
			Value string `json:"DATA_VALUE"`
		} `json:"row"`
	} `json:"StatisticSearch"`
	Result *struct {
		Code string `json:"CODE"`
	} `json:"RESULT"`
}

// fetchEcos reads the last fourteen months of the memory producer price indices; a month is stored as
// its first day.
func (c *sentimentCollector) fetchEcos(ctx context.Context, now time.Time) ([]sentimentPoint, error) {
	end := now.In(shared.Seoul)
	start := end.AddDate(0, -14, 0)
	var out []sentimentPoint
	for _, it := range ecosSentimentItems {
		// The key is part of the path; neither the URL nor the request error may be logged.
		u := c.ecosBase + "/api/StatisticSearch/" + url.PathEscape(c.ecosKey) + "/json/kr/1/100/" + ecosPPIStat + "/M/" +
			start.Format("200601") + "/" + end.Format("200601") + "/" + it.item
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, economy.ErrUpstream
		}
		// stockEventsClient follows no redirect, so the key in the path never reaches another host.
		res, err := stockEventsClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("%w: transport", economy.ErrUpstream)
		}
		var body ecosSearch
		derr := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK || derr != nil {
			return nil, fmt.Errorf("%w: status %d", economy.ErrUpstream, res.StatusCode)
		}
		if body.StatisticSearch == nil {
			code := ""
			if body.Result != nil {
				code = body.Result.Code
			}
			return nil, fmt.Errorf("%w: %s no rows (code %q)", economy.ErrUpstream, it.item, code)
		}
		for _, r := range body.StatisticSearch.Row {
			month, err := time.Parse("200601", r.Time)
			v, verr := sentimentNumber(r.Value)
			if err != nil || verr != nil || v <= 0 {
				return nil, fmt.Errorf("%w: %s row", economy.ErrUpstream, it.item)
			}
			out = append(out, sentimentPoint{it.series, month.Format(shared.DateLayout), v})
		}
	}
	return out, nil
}

// kisStrikeCode is the strike part of a KOSPI200 option code: the whole strike below 1000 ("730"),
// above it a letter and two digits counting 2.5-point steps from A01 = 1000 (B90 = 1470, C41 = 1595),
// as the board's codes show.
func kisStrikeCode(strike float64) (string, bool) {
	if strike < 1000 {
		if strike <= 0 || strike != math.Trunc(strike) {
			return "", false
		}
		return fmt.Sprintf("%03d", int(strike)), true
	}
	steps := (strike - 1000) / 2.5
	if steps != math.Trunc(steps) {
		return "", false
	}
	n := int(steps)
	if n/99 > 25 {
		return "", false
	}
	return fmt.Sprintf("%c%02d", 'A'+n/99, n%99+1), true
}

// kisOptionQuote is the part of 선물옵션 시세 the ATM IV needs.
type kisOptionQuote struct {
	Output1 struct {
		Name      string `json:"hts_kor_isnm"`
		Strike    string `json:"acpr"`
		IV        string `json:"hts_ints_vltl"`
		Remaining string `json:"hts_rmnn_dynu"`
	} `json:"output1"`
}

// fetchATMIV stores the mean implied volatility of the at-the-money call and put of the front month
// that has kisFrontMinDays left, under today's Seoul date. Before the close or on a weekend it stores
// nothing; on a holiday KIS repeats the last session, which is recognised by an unchanged value.
func (c *sentimentCollector) fetchATMIV(ctx context.Context, now time.Time) ([]sentimentPoint, error) {
	local := now.In(shared.Seoul)
	if wd := local.Weekday(); wd == time.Saturday || wd == time.Sunday ||
		local.Hour()*60+local.Minute() < kisOptionsReadyHour*60+kisOptionsReadyMinute {
		return nil, nil
	}
	index, err := c.kospi200(ctx)
	if err != nil {
		return nil, err
	}
	months, err := c.kis.optionMonths(ctx)
	if err != nil {
		return nil, err
	}
	strike := math.Round(index/5) * 5
	for _, month := range months {
		iv, remaining, err := c.kis.atmIV(ctx, month, strike)
		if err != nil {
			return nil, err
		}
		if remaining < kisFrontMinDays {
			continue
		}
		var last sql.NullFloat64
		if err := c.db.QueryRowContext(ctx, `SELECT value FROM market_sentiment WHERE series = ? AND date < ?
			ORDER BY date DESC LIMIT 1`, seriesATMIV, local.Format(shared.DateLayout)).Scan(&last); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if last.Valid && last.Float64 == iv {
			return nil, nil
		}
		return []sentimentPoint{{seriesATMIV, local.Format(shared.DateLayout), iv}}, nil
	}
	return nil, badKis(kisOptionListPath)
}

// kospi200 is the current KOSPI200 value.
func (c *sentimentCollector) kospi200(ctx context.Context) (float64, error) {
	data, err := c.kis.call(ctx, kisIndexPricePath, kisIndexPriceTR, url.Values{"FID_COND_MRKT_DIV_CODE": {"U"}, "FID_INPUT_ISCD": {"2001"}})
	if err != nil {
		return 0, err
	}
	var body struct {
		Output struct {
			Value string `json:"bstp_nmix_prpr"`
		} `json:"output"`
	}
	if json.Unmarshal(data, &body) != nil {
		return 0, badKis(kisIndexPricePath)
	}
	v, err := sentimentNumber(body.Output.Value)
	if err != nil || v <= 0 {
		return 0, badKis(kisIndexPricePath)
	}
	return v, nil
}

// optionMonths lists the KOSPI200 option months (YYYYMM), nearest first.
func (c *kisClient) optionMonths(ctx context.Context) ([]string, error) {
	data, err := c.call(ctx, kisOptionListPath, kisOptionListTR, url.Values{
		"FID_COND_MRKT_DIV_CODE": {""}, "FID_COND_SCR_DIV_CODE": {"509"}, "FID_COND_MRKT_CLS_CODE": {""}, "FID_COND_MRKT_CLS_CODE1": {""},
	})
	if err != nil {
		return nil, err
	}
	var body struct {
		Output []struct {
			Month string `json:"mtrt_yymm"`
		} `json:"output"`
	}
	if json.Unmarshal(data, &body) != nil || len(body.Output) == 0 {
		return nil, badKis(kisOptionListPath)
	}
	var out []string
	for _, r := range body.Output {
		if _, err := time.Parse("200601", r.Month); err != nil {
			return nil, badKis(kisOptionListPath)
		}
		out = append(out, r.Month)
	}
	slices.Sort(out)
	return out, nil
}

// atmIV quotes the call and put of month at strike and returns their mean implied volatility (percent)
// and the days left. The board gives the month's call and put code prefixes (the first six characters of
// optn_shrn_iscd, "B01612" and "C01612"); a quote naming another strike or right is a format change.
func (c *kisClient) atmIV(ctx context.Context, month string, strike float64) (float64, int, error) {
	data, err := c.call(ctx, kisOptionBoardPath, kisOptionBoardTR, url.Values{
		"FID_COND_MRKT_DIV_CODE": {"O"}, "FID_COND_SCR_DIV_CODE": {"20503"}, "FID_MRKT_CLS_CODE": {"CO"},
		"FID_MTRT_CNT": {month}, "FID_COND_MRKT_CLS_CODE": {""}, "FID_MRKT_CLS_CODE1": {"PO"},
	})
	if err != nil {
		return 0, 0, err
	}
	var board struct {
		Calls []struct {
			Code string `json:"optn_shrn_iscd"`
		} `json:"output1"`
		Puts []struct {
			Code string `json:"optn_shrn_iscd"`
		} `json:"output2"`
	}
	if json.Unmarshal(data, &board) != nil || len(board.Calls) == 0 || len(board.Puts) == 0 ||
		len(board.Calls[0].Code) < 9 || len(board.Puts[0].Code) < 9 {
		return 0, 0, badKis(kisOptionBoardPath)
	}
	code, ok := kisStrikeCode(strike)
	if !ok {
		return 0, 0, badKis(kisOptionBoardPath)
	}
	var sum float64
	remaining := 0
	for i, prefix := range []string{board.Calls[0].Code[:6], board.Puts[0].Code[:6]} {
		data, err := c.call(ctx, kisOptionPricePath, kisOptionPriceTR, url.Values{"FID_COND_MRKT_DIV_CODE": {"O"}, "FID_INPUT_ISCD": {prefix + code}})
		if err != nil {
			return 0, 0, err
		}
		var q kisOptionQuote
		if json.Unmarshal(data, &q) != nil {
			return 0, 0, badKis(kisOptionPricePath)
		}
		right := []string{"C ", "P "}[i]
		got, err1 := sentimentNumber(q.Output1.Strike)
		iv, err2 := sentimentNumber(q.Output1.IV)
		days, err3 := strconv.Atoi(strings.TrimSpace(q.Output1.Remaining))
		if err1 != nil || err2 != nil || err3 != nil || got != strike || iv <= 0 || !strings.HasPrefix(q.Output1.Name, right) {
			return 0, 0, badKis(kisOptionPricePath)
		}
		sum += iv
		remaining = days
	}
	return sum / 2, remaining, nil
}

// indicatorSpec is one fixed indicator: a stored series, or a put/call ratio of two.
type indicatorSpec struct {
	id, source, series string
	put, call          string // ratio of put over call when set
	monthly            bool
}

var sentimentIndicators = []indicatorSpec{
	{id: "putCallVolume", source: sourceDataGoKrOptions, series: "KOSPI200 P/C volume", put: seriesPutVolume, call: seriesCallVolume},
	{id: "putCallOpenInterest", source: sourceDataGoKrOptions, series: "KOSPI200 P/C OI", put: seriesPutOI, call: seriesCallOI},
	{id: "vkospi", source: sourceDataGoKrIndex, series: seriesVKOSPI},
	{id: "atmIv", source: sourceKis, series: seriesATMIV},
	{id: "vxn", source: sourceFred, series: seriesVXN},
	{id: "dram", source: sourceEcos, series: seriesDRAM, monthly: true},
	{id: "flash", source: sourceEcos, series: seriesFlash, monthly: true},
}

// readSeries returns the stored points of series from from on, oldest first.
func readSeries(ctx context.Context, q queryer, series, from string) ([]MarketPoint, error) {
	rows, err := q.QueryContext(ctx, `SELECT date, value FROM market_sentiment WHERE series = ? AND date >= ? ORDER BY date`, series, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MarketPoint{}
	for rows.Next() {
		var p MarketPoint
		if err := rows.Scan(&p.Date, &p.Value); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// historyOf reads one indicator: a ratio keeps the dates with both sides and a call side above zero.
func historyOf(ctx context.Context, q queryer, spec indicatorSpec, now time.Time) ([]MarketPoint, error) {
	days := sentimentHistoryDays
	if spec.monthly {
		days = sentimentKeepDays
	}
	from := now.In(shared.Seoul).AddDate(0, 0, -days).Format(shared.DateLayout)
	if spec.put == "" {
		return readSeries(ctx, q, spec.series, from)
	}
	puts, err := readSeries(ctx, q, spec.put, from)
	if err != nil {
		return nil, err
	}
	calls, err := readSeries(ctx, q, spec.call, from)
	if err != nil {
		return nil, err
	}
	byDate := make(map[string]float64, len(calls))
	for _, p := range calls {
		byDate[p.Date] = p.Value
	}
	out := []MarketPoint{}
	for _, p := range puts {
		if call, ok := byDate[p.Date]; ok && call > 0 {
			out = append(out, MarketPoint{p.Date, p.Value / call})
		}
	}
	return out, nil
}

// sentiment assembles the answer for the US symbols in tracked.
func (c *sentimentCollector) sentiment(ctx context.Context, tracked []string, now time.Time) (MarketSentiment, error) {
	out := MarketSentiment{Sources: []SentimentSource{}, Indicators: []SentimentIndicator{}}
	c.mu.Lock()
	for _, id := range sentimentSources {
		src := SentimentSource{ID: id, Status: c.status[id]}
		if at, ok := c.updated[id]; ok {
			src.UpdatedAt = new(at.UTC().Format(time.RFC3339))
		}
		out.Sources = append(out.Sources, src)
	}
	c.mu.Unlock()
	specs := slices.Clone(sentimentIndicators)
	symbols := map[int]string{}
	for _, sym := range tracked {
		if series, ok := stockVolSeries[sym]; ok {
			symbols[len(specs)] = sym
			specs = append(specs, indicatorSpec{id: "stockIv", source: sourceFred, series: series})
		}
	}
	for i, spec := range specs {
		history, err := historyOf(ctx, c.db, spec, now)
		if err != nil {
			return MarketSentiment{}, err
		}
		ind := SentimentIndicator{ID: spec.id, Source: spec.source, Series: spec.series, History: history}
		if sym, ok := symbols[i]; ok {
			ind.Symbol = &sym
		}
		out.Indicators = append(out.Indicators, ind)
	}
	return out, nil
}

// getMarketSentiment serves GET /api/stocks/sentiment from the stored rows; it never calls a source.
func (s *Server) getMarketSentiment(w http.ResponseWriter, r *http.Request, uid int64) {
	c := s.sentiment
	if c == nil {
		c = newSentimentCollector(s.db, nil)
	}
	tracked, err := s.userTrackedSymbols(r.Context(), uid, "US")
	if err != nil {
		shared.InternalError(w, "read tracked symbols", err)
		return
	}
	out, err := c.sentiment(r.Context(), tracked, time.Now())
	if err != nil {
		shared.InternalError(w, "read sentiment", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}
