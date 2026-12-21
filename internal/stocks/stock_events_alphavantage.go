package stocks

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"stocks/internal/shared"
)

// Alpha Vantage (free key ALPHAVANTAGE_API_KEY): announced US earnings dates from EARNINGS_CALENDAR
// (one call for every US company, next three months) and US dividend record dates from DIVIDENDS (one
// call per symbol). The free tier allows 25 calls a day; the collector spends at most
// alphaVantageDailyCalls in any 24 hours so manual checks keep some headroom. The key travels in the
// query string, so URLs and transport errors are never logged.

const (
	alphaVantageCalendarTTL = 24 * time.Hour
	alphaVantageDividendTTL = 7 * 24 * time.Hour
	alphaVantageDailyCalls  = 20
	alphaVantageGap         = 2 * time.Second
)

type alphaVantageSource struct {
	base, key string
	gap       time.Duration
}

func newAlphaVantageSource() *alphaVantageSource {
	return &alphaVantageSource{
		base: shared.EnvOr("ALPHAVANTAGE_BASE_URL", "https://www.alphavantage.co"),
		key:  strings.TrimSpace(os.Getenv("ALPHAVANTAGE_API_KEY")),
		gap:  alphaVantageGap,
	}
}

func (a *alphaVantageSource) id() string       { return "alphavantage" }
func (a *alphaVantageSource) configured() bool { return a.key != "" }

// errAlphaVantageLimit stops the run: the key is rejected or the daily limit is spent.
var errAlphaVantageLimit = fmt.Errorf("%w: rejected or rate limited", errStockEventUpstream)

// errAlphaVantageSymbol is Alpha Vantage's answer for a symbol it does not cover.
var errAlphaVantageSymbol = fmt.Errorf("%w: unknown symbol", errStockEventUpstream)

func (a *alphaVantageSource) query(ctx context.Context, q url.Values) ([]byte, error) {
	if err := shared.Sleep(ctx, a.gap); err != nil {
		return nil, err
	}
	q.Set("apikey", a.key)
	data, err := fetchStockEventBody(ctx, stockEventsClient, a.base+"/query?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	// Errors come as a JSON object, also from the CSV endpoint.
	if trimmed := bytes.TrimSpace(data); len(trimmed) > 0 && trimmed[0] == '{' {
		var msg map[string]any
		if json.Unmarshal(trimmed, &msg) == nil {
			if _, ok := msg["Error Message"]; ok {
				return nil, errAlphaVantageSymbol
			}
			if _, ok := msg["Information"]; ok {
				return nil, errAlphaVantageLimit
			}
			if _, ok := msg["Note"]; ok {
				return nil, errAlphaVantageLimit
			}
		}
	}
	return data, nil
}

// alphaVantageRelease is one EARNINGS_CALENDAR row: the New York date of a symbol's next release, its
// timing, and the fiscal quarter and EPS estimate it reports on when the row gives them.
type alphaVantageRelease struct {
	symbol, date, periodEnd string
	timing                  *string
	estimate                *float64
}

// alphaVantageCalendar parses the EARNINGS_CALENDAR CSV, keeping the symbols in want.
func alphaVantageCalendar(data []byte, want map[string]bool) ([]alphaVantageRelease, error) {
	rows, err := csv.NewReader(bytes.NewReader(data)).ReadAll()
	if err != nil || len(rows) == 0 {
		return nil, fmt.Errorf("%w: malformed calendar", errStockEventUpstream)
	}
	col := map[string]int{}
	for i, name := range rows[0] {
		col[strings.TrimSpace(name)] = i
	}
	symCol, okSym := col["symbol"]
	dateCol, okDate := col["reportDate"]
	if !okSym || !okDate {
		return nil, fmt.Errorf("%w: calendar columns", errStockEventUpstream)
	}
	timeCol, okTime := col["timeOfTheDay"]
	endCol, okEnd := col["fiscalDateEnding"]
	estCol, okEst := col["estimate"]
	cell := func(row []string, i int, ok bool) string {
		if !ok || i >= len(row) {
			return ""
		}
		return strings.TrimSpace(row[i])
	}
	var out []alphaVantageRelease
	for _, row := range rows[1:] {
		if len(row) <= max(symCol, dateCol) {
			continue
		}
		// Class shares are listed as "BRK-B".
		sym := strings.ReplaceAll(strings.ToUpper(strings.TrimSpace(row[symCol])), "-", ".")
		if !want[sym] {
			continue
		}
		date := strings.TrimSpace(row[dateCol])
		if _, err := time.Parse(shared.DateLayout, date); err != nil {
			continue
		}
		r := alphaVantageRelease{symbol: sym, date: date}
		switch cell(row, timeCol, okTime) {
		case "pre-market":
			r.timing = new("pre")
		case "post-market":
			r.timing = new("post")
		}
		if end := cell(row, endCol, okEnd); end != "" {
			if _, err := time.Parse(shared.DateLayout, end); err == nil {
				r.periodEnd = end
				r.estimate = avFigure(new(cell(row, estCol, okEst)))
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// calendarEvents are the tracked symbols' earnings events of a calendar answer.
func calendarEvents(releases []alphaVantageRelease, tracked map[string]bool) []StockEvent {
	var out []StockEvent
	for _, r := range releases {
		if tracked[r.symbol] {
			out = append(out, StockEvent{Symbol: r.symbol, Kind: "earnings", Date: r.date, Source: "alphavantage", Timing: r.timing})
		}
	}
	return out
}

// calendarEstimates are the pre-release rows of a calendar answer: the releases with a quarter and an
// EPS estimate.
func calendarEstimates(releases []alphaVantageRelease) []releaseEstimate {
	var out []releaseEstimate
	for _, r := range releases {
		if r.periodEnd != "" && r.estimate != nil {
			out = append(out, releaseEstimate{symbol: r.symbol, periodEnd: r.periodEnd, releaseDate: r.date, timing: r.timing,
				eps: *r.estimate})
		}
	}
	return out
}

// alphaVantageDividends keeps the declared dividends of symbol whose record date is today or later.
func alphaVantageDividends(symbol string, data []byte, today string) ([]StockEvent, error) {
	var body struct {
		Data []struct {
			ExDate     string `json:"ex_dividend_date"`
			RecordDate string `json:"record_date"`
			Amount     string `json:"amount"`
		} `json:"data"`
	}
	if json.Unmarshal(data, &body) != nil || body.Data == nil {
		return nil, fmt.Errorf("%w: malformed dividends", errStockEventUpstream)
	}
	var out []StockEvent
	for _, d := range body.Data {
		if _, err := time.Parse(shared.DateLayout, d.RecordDate); err != nil || d.RecordDate < today {
			continue
		}
		e := StockEvent{Symbol: symbol, Kind: "dividend", Date: d.RecordDate, Source: "alphavantage"}
		if amount, err := strconv.ParseFloat(d.Amount, 64); err == nil && amount > 0 {
			e.Amount = &amount
		}
		if _, err := time.Parse(shared.DateLayout, d.ExDate); err == nil {
			e.ExDate = new(d.ExDate)
		}
		out = append(out, e)
	}
	return out, nil
}

// refresh asks the calendar for every US symbol the server collects (releaseSymbols), keeping the
// tracked ones' dates as events and every one's EPS estimate as a pre-release row, and the tracked
// symbols' dividends.
func (a *alphaVantageSource) refresh(ctx context.Context, c *eventCollector, _, us []string, now time.Time) error {
	want, err := c.s.releaseSymbols(ctx)
	if err != nil {
		return err
	}
	tracked := map[string]bool{}
	for _, sym := range us {
		tracked[sym], want[sym] = true, true
	}
	if len(want) == 0 {
		return nil
	}
	// The estimates and the earnings surprises spend the same daily calls.
	used, err := alphaVantageCalls(ctx, c.s.db, now)
	if err != nil {
		return err
	}
	budget := alphaVantageDailyCalls - used[""]
	calls, failed, before := 0, 0, 0
	defer func() {
		if calls > 0 {
			log.Printf("stock events alphavantage: %d calls, %d failed, %d estimates before a release", calls, failed, before)
		}
	}()
	if budget > 0 && c.due(ctx, "alphavantage", "*", alphaVantageCalendarTTL, now) {
		calls++
		budget--
		data, err := a.query(ctx, url.Values{"function": {"EARNINGS_CALENDAR"}, "horizon": {"3month"}})
		if err != nil {
			failed++
			c.fail("alphavantage", "*", now)
			return err
		}
		releases, err := alphaVantageCalendar(data, want)
		if err != nil {
			failed++
			c.fail("alphavantage", "*", now)
			return err
		}
		if err := c.save(ctx, "alphavantage", "*", calendarEvents(releases, tracked), now); err != nil {
			return err
		}
		if before, err = c.s.storeReleaseEstimates(ctx, releaseSourceCalendar, calendarEstimates(releases), now); err != nil {
			return err
		}
	}
	for _, sym := range us {
		if budget <= 0 {
			break
		}
		if !c.due(ctx, "alphavantage", sym, alphaVantageDividendTTL, now) {
			continue
		}
		calls++
		budget--
		data, err := a.query(ctx, url.Values{"function": {"DIVIDENDS"}, "symbol": {sym}})
		var events []StockEvent
		switch {
		case err == errAlphaVantageSymbol:
			// Not covered (e.g. a fund): store nothing so the symbol is not asked again for a week.
		case err != nil:
			failed++
			c.fail("alphavantage", sym, now)
			return err
		default:
			if events, err = alphaVantageDividends(sym, data, marketToday(sym, now)); err != nil {
				failed++
				c.fail("alphavantage", sym, now)
				continue
			}
		}
		if err := c.save(ctx, "alphavantage", sym, events, now); err != nil {
			return err
		}
	}
	return nil
}
