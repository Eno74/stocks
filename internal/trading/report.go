package trading

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"time"

	"stocks/internal/shared"
)

// The screens of the paper record (docs/trading.md 8 '화면 API'): how the account and each sleeve did
// since the ledger started against holding an S&P 500 ETF, and the order log over a span of days.

const (
	defaultLogDays = 7
	maxLogDays     = 92
	// benchmarkLead is how far before the start the benchmark's closes are read, to find the last close
	// before it.
	benchmarkLead = 30 * 24 * time.Hour
)

// Point kinds of a curve.
const (
	pointStart = "start" // the capital before the first trading day
	pointClose = "close" // the end of a trading day (its daily snapshot)
	pointNow   = "now"   // the latest quotes
)

type curvePointJSON struct {
	Date   string  `json:"date"`
	Kind   string  `json:"kind"`
	Equity float64 `json:"equity"`
}

// curveJSON is the equity of the account or of one sleeve (ID) in won: the capital, plus the realized
// profit to date less fees and taxes, plus the unrealized profit at each point.
type curveJSON struct {
	ID      string           `json:"id,omitempty"`
	Capital float64          `json:"capital"`
	Points  []curvePointJSON `json:"points"`
}

// benchmarkJSON is the account's capital put in Symbol at the last close before the start (BaseDate,
// BaseClose) and held, its distributions reinvested after their tax (heldGrowth), at the account's
// points: each day's close (the last one on or before it) and the latest quote.
type benchmarkJSON struct {
	Symbol    string           `json:"symbol"`
	BaseDate  string           `json:"baseDate"`
	BaseClose float64          `json:"baseClose"`
	Points    []curvePointJSON `json:"points"`
}

type performanceJSON struct {
	// Start is the trading day the ledger started (its first mode audit row); null before it did.
	Start     *string        `json:"start"`
	Account   *curveJSON     `json:"account"`
	Sleeves   []curveJSON    `json:"sleeves"`
	Benchmark *benchmarkJSON `json:"benchmark"`
	// Comparison is book A against book B (compare.go); null without a book B or before both closed a
	// day since it started.
	Comparison *Comparison `json:"comparison"`
	// Trial is what book B runs (rounds.go); null without a book B.
	Trial *BookPlan `json:"trial"`
	// Bar is the owner's bar the screen also holds the account against the benchmark by.
	Bar OwnerBar `json:"bar"`
}

// benchmarkSymbol is the symbol the account is compared with: the first accumulating sleeve's (the
// S&P 500 ETF of docs/trading.md 9), the backtest's default benchmark; "" without one.
func benchmarkSymbol(sleeves []Sleeve) string {
	for _, s := range sleeves {
		if a, ok := s.Strategy.(Accumulate); ok {
			return a.Symbol
		}
	}
	return ""
}

func (a *API) getPerformance(w http.ResponseWriter, r *http.Request, _ int64) {
	out, err := a.performance(r.Context())
	if err != nil {
		shared.InternalError(w, "read trading performance", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

// performance is the equity of the account and each sleeve at the start, at the end of each trading
// day since (the daily rows) and at the latest quotes, and the benchmark at the same points.
func (a *API) performance(ctx context.Context) (performanceJSON, error) {
	out := performanceJSON{Sleeves: []curveJSON{}, Bar: a.bar()}
	started, err := a.ledger.started(ctx)
	if err != nil || started.IsZero() {
		return out, err
	}
	now, broker := a.now(), a.broker()
	start, today := tradingDay(started), tradingDay(now)
	out.Start = new(start)
	if out.Comparison, err = a.Compare(ctx, ""); err != nil {
		return out, fmt.Errorf("compare the books: %w", err)
	}
	if b := a.engine.Trial(); b != nil {
		plan, err := planOfBook(ctx, b)
		if err != nil {
			return out, fmt.Errorf("book B's plan: %w", err)
		}
		out.Trial = &plan
	}
	st, _, err := a.status(ctx)
	if err != nil {
		return out, err
	}
	rows, err := a.ledger.PnL(ctx, broker, start, today)
	if err != nil {
		return out, fmt.Errorf("daily profit: %w", err)
	}
	books, _, err := a.ledger.books(ctx, broker)
	if err != nil {
		return out, err
	}

	// latest is each sleeve's newest row: its capital when the configuration has none.
	latest := map[string]DailyPnL{}
	for _, row := range rows {
		latest[row.Sleeve] = row
	}
	capitalOf := func(b bookJSON, rowCapital float64) (float64, bool) {
		if b.Capital != nil {
			return *b.Capital, *b.Capital > 0
		}
		return rowCapital, rowCapital > 0
	}
	for _, s := range st.Sleeves {
		capital, ok := capitalOf(s.bookJSON, latest[s.ID].Capital)
		if !ok {
			continue
		}
		mine := func(id string) bool { return id == s.ID }
		out.Sleeves = append(out.Sleeves, curveJSON{ID: s.ID, Capital: capital,
			Points: equityCurve(start, today, capital, rows, mine, sleevesOf(books, s.ID), s.bookJSON)})
	}
	sum := 0.0
	for _, row := range latest {
		sum += row.Capital
	}
	capital, ok := capitalOf(st.Account, sum)
	if !ok {
		return out, nil
	}
	all := func(string) bool { return true }
	account := curveJSON{Capital: capital, Points: equityCurve(start, today, capital, rows, all, sleevesOf(books, allSleeves(books)...), st.Account)}
	out.Account = &account

	if a.engine == nil || a.engine.cfg.Daily == nil {
		return out, nil
	}
	symbol := benchmarkSymbol(a.engine.cfg.Sleeves)
	if symbol == "" {
		return out, nil
	}
	closes, ds, err := a.benchmarkData(ctx, symbol, started)
	if err != nil {
		return out, err
	}
	quotes, _, _ := a.engine.Seen()
	out.Benchmark = benchmark(symbol, closes, ds, quotes[symbol], account)
	return out, nil
}

// benchmarkData is the benchmark's total-return closes and distributions from benchmarkLead before
// start on.
func (a *API) benchmarkData(ctx context.Context, symbol string, start time.Time) ([]Close, []Dividend, error) {
	from := start.Add(-benchmarkLead).In(shared.Seoul).Format(shared.DateLayout)
	closes, err := a.engine.cfg.Daily(ctx, []string{symbol}, from)
	if err != nil {
		return nil, nil, fmt.Errorf("benchmark closes: %w", err)
	}
	if a.engine.cfg.Dividends == nil {
		return closes[symbol], nil, nil
	}
	ds, err := a.engine.cfg.Dividends(ctx, []string{symbol}, from)
	if err != nil {
		return nil, nil, fmt.Errorf("benchmark distributions: %w", err)
	}
	return closes[symbol], ds, nil
}

// heldGrowth is what a won in a KRX listing at the last of closes before start has grown to at the last
// close on or before a day from start on, its distributions ds reinvested on their ex-dates after their
// tax, as the books' are taxed. closes reinvest them whole: each one since the start takes its tax's
// part of the close before it off. Nil without a close before start.
func heldGrowth(closes []Close, ds []Dividend, start string) func(date string) float64 {
	i := sort.Search(len(closes), func(i int) bool { return closes[i].Date >= start })
	if i == 0 || closes[i-1].Close <= 0 {
		return nil
	}
	base := closes[i-1].Close
	return func(date string) float64 {
		// j > 0: the base is on or before every day asked for.
		j := sort.Search(len(closes), func(i int) bool { return closes[i].Date > date })
		return closes[j-1].Close / base * taxedPart(closes, ds, start, date)
	}
}

// taxedPart is what is left of a holding's growth from start to date once the tax of its distributions
// is taken from what they reinvest.
func taxedPart(closes []Close, ds []Dividend, start, date string) float64 {
	left := 1.0
	for _, d := range ds {
		if d.Date < start || d.Date > date || !(d.Amount > 0) {
			continue
		}
		if k := sort.Search(len(closes), func(i int) bool { return closes[i].Date >= d.Date }); k > 0 && closes[k-1].Close > d.Amount {
			left *= 1 - DividendTaxKR*d.Amount/closes[k-1].Close
		}
	}
	return left
}

// equityCurve is the equity points of the sleeves whose rows mine picks, with ps their positions and now
// their money at the latest quotes: the start, each trading day with a row up to before today, and now
// when every holding has a quote.
func equityCurve(start, today string, capital float64, rows []DailyPnL, mine func(string) bool, ps []*positions, now bookJSON) []curvePointJSON {
	points := []curvePointJSON{{Date: start, Kind: pointStart, Equity: capital}}
	unrealized := map[string]float64{}
	costs := map[string]float64{}
	var dates []string
	for _, row := range rows {
		if !mine(row.Sleeve) {
			continue
		}
		if _, ok := unrealized[row.Date]; !ok {
			dates = append(dates, row.Date)
		}
		unrealized[row.Date] += row.Unrealized
		costs[row.Date] += row.Fees + row.Taxes
	}
	sort.Strings(dates)
	realizedTo := func(date string) float64 {
		sum := 0.0
		for _, p := range ps {
			for d, v := range p.realized {
				if d <= date {
					sum += v
				}
			}
		}
		return sum
	}
	paid := 0.0
	for _, date := range dates {
		paid += costs[date]
		if date >= today {
			break
		}
		points = append(points, curvePointJSON{Date: date, Kind: pointClose, Equity: capital + realizedTo(date) - paid + unrealized[date]})
	}
	if now.Unrealized != nil {
		points = append(points, curvePointJSON{Date: today, Kind: pointNow, Equity: capital + now.Realized - paid + *now.Unrealized})
	}
	return points
}

// benchmark is the account's capital in symbol at the last of closes before the start, held through the
// account's points with its distributions ds reinvested after their tax (heldGrowth): at a day's end the
// last close on or before that day, now the latest quote (the last close without one). Nil without a
// close before the start.
func benchmark(symbol string, closes []Close, ds []Dividend, quote Quote, account curveJSON) *benchmarkJSON {
	start := account.Points[0].Date
	growth := heldGrowth(closes, ds, start)
	if growth == nil {
		return nil
	}
	base := closes[sort.Search(len(closes), func(i int) bool { return closes[i].Date >= start })-1]
	b := &benchmarkJSON{Symbol: symbol, BaseDate: base.Date, BaseClose: base.Close, Points: make([]curvePointJSON, 0, len(account.Points))}
	for _, p := range account.Points {
		grown := growth(p.Date)
		switch {
		case p.Kind == pointStart:
			grown = 1
		case p.Kind == pointNow && quote.Price > 0:
			grown = quote.Price / base.Close * taxedPart(closes, ds, start, p.Date)
		}
		b.Points = append(b.Points, curvePointJSON{Date: p.Date, Kind: p.Kind, Equity: account.Capital * grown})
	}
	return b
}

// ---- the order log ----

// dayRange is the query's span of trading days from and to (YYYY-MM-DD, inclusive): to defaults to
// today and from to days before it, inclusive. limit (0: none) is the longest span. It also returns
// when the span starts and ends.
func (a *API) dayRange(r *http.Request, days, limit int) (from, to string, start, end time.Time, ok bool) {
	q := r.URL.Query()
	to, from = q.Get("to"), q.Get("from")
	if to == "" {
		to = tradingDay(a.now())
	}
	last, err := time.ParseInLocation(shared.DateLayout, to, shared.Seoul)
	if err != nil {
		return "", "", time.Time{}, time.Time{}, false
	}
	if from == "" {
		from = last.AddDate(0, 0, 1-days).Format(shared.DateLayout)
	}
	first, err := time.ParseInLocation(shared.DateLayout, from, shared.Seoul)
	if err != nil || from > to || limit > 0 && !first.AddDate(0, 0, limit).After(last) {
		return "", "", time.Time{}, time.Time{}, false
	}
	return from, to, first.Add(dayStartHour * time.Hour), last.AddDate(0, 0, 1).Add(dayStartHour * time.Hour), true
}

func signalOut(s Signal) signalJSON {
	return signalJSON{ID: s.ID, Sleeve: s.Sleeve, Strategy: s.Strategy, Version: s.Version, Mode: s.Mode, AsOf: *stamp(s.AsOf),
		Symbol: s.Symbol, TargetKind: s.TargetKind, Target: s.Target, Evidence: rawJSON(s.Evidence), CreatedAt: *stamp(s.CreatedAt),
		Note: rawJSON(s.Note)}
}

func auditOut(e AuditEntry) auditJSON {
	return auditJSON{ID: e.ID, At: *stamp(e.At), Actor: e.Actor.Kind, Action: e.Action, Detail: rawJSON(e.Detail)}
}

// dividendJSON is one distribution the ledger booked to a sleeve (dividends.go): Shares held before
// the ex-date, Amount per share in Currency, Rate the tax withheld and FX the won per unit it was
// booked at; Gross, Tax and Net are won (Net = Gross − Tax, counted on PayDate).
type dividendJSON struct {
	ID       int64   `json:"id"`
	At       string  `json:"at"`
	Sleeve   string  `json:"sleeve"`
	Symbol   string  `json:"symbol"`
	Currency string  `json:"currency"`
	ExDate   string  `json:"exDate"`
	PayDate  string  `json:"payDate"`
	Shares   float64 `json:"shares"`
	Amount   float64 `json:"amount"`
	Rate     float64 `json:"rate"`
	FX       float64 `json:"fx"`
	Gross    float64 `json:"gross"`
	Tax      float64 `json:"tax"`
	Net      float64 `json:"net"`
}

func dividendOut(d BookedDividend) dividendJSON {
	return dividendJSON{ID: d.ID, At: *stamp(d.At), Sleeve: d.Sleeve, Symbol: d.Symbol, Currency: d.Currency, ExDate: d.ExDate,
		PayDate: d.PayDate, Shares: d.Shares, Amount: d.Amount, Rate: d.Rate, FX: d.FX, Gross: d.gross(), Tax: d.gross() - d.Net,
		Net: d.Net}
}

// getLog is the order log of the trading days from to to (inclusive, default the last defaultLogDays,
// at most maxLogDays): the engine's broker's intents, each with its signal and events, the audit rows
// (halts, resumes, modes, limits) and the distributions booked, all newest first.
func (a *API) getLog(w http.ResponseWriter, r *http.Request, _ int64) {
	from, to, start, end, ok := a.dayRange(r, defaultLogDays, maxLogDays)
	if !ok {
		http.Error(w, "bad date range", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	intents, err := a.ledger.BrokerIntents(ctx, a.broker(), start, end)
	if err != nil {
		shared.InternalError(w, "read intents", err)
		return
	}
	// A signal is written in the tick of its intent, just before it: a day earlier covers a tick across
	// the start of the span.
	signals, err := a.ledger.Signals(ctx, start.AddDate(0, 0, -1), end)
	if err != nil {
		shared.InternalError(w, "read signals", err)
		return
	}
	audit, err := a.ledger.AuditBetween(ctx, start, end)
	if err != nil {
		shared.InternalError(w, "read trading audit", err)
		return
	}
	dividends, err := a.ledger.dividendsBetween(ctx, a.broker(), start, end)
	if err != nil {
		shared.InternalError(w, "read distributions", err)
		return
	}
	byID := make(map[int64]Signal, len(signals))
	for _, s := range signals {
		byID[s.ID] = s
	}
	out := struct {
		From      string         `json:"from"`
		To        string         `json:"to"`
		Intents   []intentJSON   `json:"intents"`
		Audit     []auditJSON    `json:"audit"`
		Dividends []dividendJSON `json:"dividends"`
	}{from, to, make([]intentJSON, 0, len(intents)), make([]auditJSON, 0, len(audit)), make([]dividendJSON, 0, len(dividends))}
	for _, in := range slices.Backward(intents) {
		j, err := a.withEvents(ctx, in)
		if err != nil {
			shared.InternalError(w, "read intent events", err)
			return
		}
		if s, ok := byID[in.SignalID]; ok {
			j.Signal = new(signalOut(s))
		}
		out.Intents = append(out.Intents, j)
	}
	for _, e := range audit {
		out.Audit = append(out.Audit, auditOut(e))
	}
	for _, d := range dividends {
		out.Dividends = append(out.Dividends, dividendOut(d))
	}
	shared.WriteJSON(w, http.StatusOK, out)
}
