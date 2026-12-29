package trading

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"stocks/internal/shared"
)

const (
	maxReason        = 200 // runes of the owner's reason for a halt or a resume
	maxAPIBody       = 4 << 10
	recentIntents    = 20 // intents the status lists
	defaultAuditRows = 50
	maxAuditRows     = 200
	defaultPnLDays   = 90
)

// limitOrder lists the limit keys in the order of docs/trading.md 5.
var limitOrder = []string{LimitCapitalKRW, LimitOrderAmountKRW, LimitPositionWeight, LimitPriceBand, LimitDailyLoss,
	LimitDrawdown, LimitDailyOrders, LimitCooldownMin, LimitQuoteAgeSec, LimitMarketOrders, LimitWindowOpenMin,
	LimitWindowCloseMin}

// API is /api/trading/* (docs/architecture.md 3): the trading state with each sleeve's capital,
// holdings and profit, the owner's halt, resume and release of a stuck order, the ledger's log and the
// risk limits, which the owner may only tighten. It reads the ledger and the engine's latest quotes;
// nothing it serves calls a broker but GET /api/trading/account, which reads the real account's holdings
// (account.go), and /api/trading/release and /api/trading/hand-sales, which read the engine's broker
// (release.go, hands.go).
type API struct {
	ledger *Ledger
	engine *Engine // nil while trading is off in this process
	alerts *Alerts // nil without the trading channel
	// ref is the audit reference of a request's web identity (IdentityRef).
	ref func(*http.Request) []byte
	now func() time.Time
	// Bar is the owner's bar on the books' comparison (OwnerBarFromEnv; zero: DefaultOwnerBar).
	Bar OwnerBar
	// Universe is the rule selection of the stocks sleeve's candidates (nil: none picks by rule),
	// Questions the owner's Discord questions to the outside reviewer (nil: none).
	Universe  *Selector
	Questions *Questions
	// Names labels the stocks of the Discord replies (Chat; nil: symbols alone).
	Names NameFunc
	// Account is the owner's real Toss account (nil: no Toss keys).
	Account *RealAccount
}

// NewAPI serves the ledger of db and engine (nil when trading is off). ref reads the audit reference
// of a request that passed the identity check. With a book B beside engine (NewPaperBooks) it posts that
// book's daily summary to alerts: call it before the engine runs.
func NewAPI(db *sql.DB, engine *Engine, alerts *Alerts, ref func(*http.Request) []byte) *API {
	a := &API{ledger: NewLedger(db), engine: engine, alerts: alerts, ref: ref, now: time.Now}
	if b := engine.Trial(); b != nil {
		b.onClose = a.trialSummary
	}
	return a
}

// Register adds /api/trading/*, each route behind authed.
func (a *API) Register(mux *http.ServeMux, authed func(func(http.ResponseWriter, *http.Request, int64)) http.HandlerFunc) {
	mux.HandleFunc("GET /api/trading/status", authed(a.getStatus))
	mux.HandleFunc("POST /api/trading/halt", authed(a.postHalt))
	mux.HandleFunc("POST /api/trading/resume", authed(a.postResume))
	mux.HandleFunc("POST /api/trading/live", authed(a.postLive))
	mux.HandleFunc("GET /api/trading/release", authed(a.getRelease))
	mux.HandleFunc("POST /api/trading/release", authed(a.postRelease))
	mux.HandleFunc("GET /api/trading/hand-sales", authed(a.getHandSales))
	mux.HandleFunc("POST /api/trading/hand-sales", authed(a.postHandSale))
	mux.HandleFunc("GET /api/trading/intents", authed(a.getIntents))
	mux.HandleFunc("GET /api/trading/signals", authed(a.getSignals))
	mux.HandleFunc("GET /api/trading/pnl", authed(a.getPnL))
	mux.HandleFunc("GET /api/trading/audit", authed(a.getAudit))
	mux.HandleFunc("GET /api/trading/performance", authed(a.getPerformance))
	mux.HandleFunc("GET /api/trading/log", authed(a.getLog))
	mux.HandleFunc("GET /api/trading/fills", authed(a.getFills))
	mux.HandleFunc("GET /api/trading/limits", authed(a.getLimits))
	mux.HandleFunc("PUT /api/trading/limits", authed(a.putLimit))
	mux.HandleFunc("GET /api/trading/universe", authed(a.getUniverse))
	mux.HandleFunc("PUT /api/trading/universe/overrides", authed(a.putOverride))
	mux.HandleFunc("GET /api/trading/account", authed(a.getAccount))
}

// broker is the broker whose ledger the API shows: the engine's, else the paper broker.
func (a *API) broker() Broker {
	if a.engine != nil {
		return a.engine.name
	}
	return BrokerPaper
}

// config is the engine's sleeves, caps and defaults; none while trading is off.
func (a *API) config() ([]Sleeve, map[string]float64, map[string]float64) {
	if a.engine == nil {
		return nil, nil, nil
	}
	return a.engine.Sleeves(), a.engine.cfg.Caps, a.engine.defaults
}

// ---- JSON ----

// stamp is t in RFC 3339 UTC, nil for zero.
func stamp(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	return new(t.UTC().Format(time.RFC3339))
}

// rawJSON is b, nil (null) for none: an empty raw message does not marshal.
func rawJSON(b []byte) json.RawMessage {
	if len(b) == 0 {
		return nil
	}
	return b
}

// optional is s, nil (null) for "".
func optional(s string) *string {
	if s == "" {
		return nil
	}
	return new(s)
}

type stateJSON struct {
	Mode      Mode      `json:"mode"`
	Halt      Halt      `json:"halt"`
	Reason    string    `json:"reason"`
	ChangedAt *string   `json:"changedAt"`
	ChangedBy ActorKind `json:"changedBy"`
}

func stateOut(st State) stateJSON {
	return stateJSON{Mode: st.Mode, Halt: st.Halt, Reason: st.Reason, ChangedAt: stamp(st.ChangedAt), ChangedBy: st.ChangedBy}
}

// bookJSON is the money of a sleeve or the account, in won. Value, Unrealized, DayPnL and Drawdown are
// null while a holding has no quote (or a dollar holding no rate). Cash is the capital and the realized
// profit less the cost of the holdings, null without a capital; the sweep sleeve's can go below 0, as
// it spends the other sleeves' leftovers. Realized holds Dividends, the distributions booked net of
// their tax.
type bookJSON struct {
	Capital     *float64 `json:"capital"`
	Cash        *float64 `json:"cash"`
	Invested    float64  `json:"invested"`
	Value       *float64 `json:"value"`
	Realized    float64  `json:"realized"`
	Dividends   float64  `json:"dividends"`
	Unrealized  *float64 `json:"unrealized"`
	DayPnL      *float64 `json:"dayPnl"`
	Drawdown    *float64 `json:"drawdown"`
	OrdersToday int      `json:"ordersToday"`
	cost        float64  // the won cost of the holdings
}

// setCapital sets the capital and the cash beside the holdings.
func (b *bookJSON) setCapital(capital float64) {
	b.Capital, b.Cash = new(capital), new(capital+b.Realized-b.cost)
}

type holdingJSON struct {
	Symbol     string   `json:"symbol"`
	Currency   string   `json:"currency"`
	Quantity   float64  `json:"quantity"`
	AvgPrice   float64  `json:"avgPrice"`
	Cost       float64  `json:"cost"`
	Price      *float64 `json:"price"`
	Value      *float64 `json:"value"`
	Unrealized *float64 `json:"unrealized"`
	// Fund is the listing's fund type (Config.Funds), "" for one not named there: a single stock or
	// an ETF outside the sleeves' lists.
	Fund string `json:"fund"`
	// Premium is the latest premium read of a KRX ETF (Config.Premiums), null before one.
	Premium *PremiumRecord `json:"premium"`
}

type sleeveJSON struct {
	ID       string   `json:"id"`
	Strategy string   `json:"strategy"`
	Weight   *float64 `json:"weight"`
	bookJSON
	Holdings []holdingJSON `json:"holdings"`
}

type eventJSON struct {
	ID             int64     `json:"id"`
	At             string    `json:"at"`
	Kind           EventKind `json:"kind"`
	FilledQuantity *float64  `json:"filledQuantity"`
	AvgPrice       *float64  `json:"avgPrice"`
	FX             *float64  `json:"fx"`
	BrokerOrderID  *string   `json:"brokerOrderId"`
	ErrorCode      *string   `json:"errorCode"`
}

type intentJSON struct {
	ID             int64           `json:"id"`
	ClientOrderID  string          `json:"clientOrderId"`
	Sleeve         string          `json:"sleeve"`
	SignalID       *int64          `json:"signalId"`
	Broker         Broker          `json:"broker"`
	Mode           Mode            `json:"mode"`
	Symbol         string          `json:"symbol"`
	Market         string          `json:"market"`
	Currency       string          `json:"currency"`
	Side           string          `json:"side"`
	OrderType      string          `json:"orderType"`
	Quantity       float64         `json:"quantity"`
	LimitPrice     *float64        `json:"limitPrice"`
	ExpectedAmount float64         `json:"expectedAmount"`
	FilledQuantity float64         `json:"filledQuantity"`
	RiskPassed     bool            `json:"riskPassed"`
	Risk           json.RawMessage `json:"risk"`
	State          IntentState     `json:"state"`
	BrokerOrderID  *string         `json:"brokerOrderId"`
	CreatedAt      string          `json:"createdAt"`
	UpdatedAt      string          `json:"updatedAt"`
	Events         []eventJSON     `json:"events,omitempty"`
	// Signal is the strategy's decision behind the intent, in the log (GET /api/trading/log) only.
	Signal *signalJSON `json:"signal,omitempty"`
}

func intentOut(in Intent, filled float64) intentJSON {
	out := intentJSON{ID: in.ID, ClientOrderID: in.ClientOrderID, Sleeve: in.Sleeve, Broker: in.Broker, Mode: in.Mode,
		Symbol: in.Symbol, Market: in.Market, Currency: in.Currency, Side: in.Side, OrderType: in.OrderType,
		Quantity: in.Quantity, ExpectedAmount: in.ExpectedAmount, FilledQuantity: filled, RiskPassed: in.RiskPassed,
		Risk: rawJSON(in.Risk), State: in.State, BrokerOrderID: optional(in.BrokerOrderID), CreatedAt: *stamp(in.CreatedAt),
		UpdatedAt: *stamp(in.UpdatedAt)}
	if in.SignalID != 0 {
		out.SignalID = new(in.SignalID)
	}
	if in.LimitPrice != 0 {
		out.LimitPrice = new(in.LimitPrice)
	}
	return out
}

func eventOut(e OrderEvent) eventJSON {
	out := eventJSON{ID: e.ID, At: *stamp(e.At), Kind: e.Kind, BrokerOrderID: optional(e.BrokerOrderID), ErrorCode: optional(e.ErrorCode)}
	if e.FilledQuantity != 0 {
		out.FilledQuantity, out.AvgPrice, out.FX = new(e.FilledQuantity), new(e.AvgPrice), new(e.FX)
	}
	return out
}

// ---- status ----

type statusJSON struct {
	stateJSON
	// EngineMode is the mode this process started in (off without an engine): the cap of the saved mode.
	// An engine in live mode places no order until the saved mode is live too (POST /api/trading/live).
	EngineMode Mode `json:"engineMode"`
	// Running: the engine runs in this process. Reconciled: its broker matched the ledger since the
	// start, which a resume needs.
	Running    bool         `json:"running"`
	Reconciled bool         `json:"reconciled"`
	TradingDay string       `json:"tradingDay"`
	QuotesAt   *string      `json:"quotesAt"`
	USDKRW     *float64     `json:"usdKrw"`
	Account    bookJSON     `json:"account"`
	Sleeves    []sleeveJSON `json:"sleeves"`
	Recent     []intentJSON `json:"recentIntents"`
	// Stuck are the orders whose outcome is not known, oldest first: each blocks its symbol until the
	// owner releases it (POST /api/trading/release).
	Stuck  []intentJSON `json:"stuckIntents"`
	Alerts struct {
		On           bool `json:"on"`
		HaltFailures int  `json:"haltFailures"`
	} `json:"alerts"`
	// SP500 is the account's exposure to the S&P 500 through the listings of Config.SP500, shown only.
	SP500 exposureJSON `json:"sp500"`
	// Outlook is what the engine's latest check decided for each sleeve (outlook.go), TrialOutlook book
	// B's; null without the engine or book B, or before its first decision.
	Outlook      *outlookJSON `json:"outlook"`
	TrialOutlook *outlookJSON `json:"trialOutlook"`
}

// exposureJSON is the market value of the listings of one index family the account holds, over the
// account's equity (its capital plus the realized and unrealized profit, fees not counted), and each
// listing's part. A value is null while a listing held has no quote; a weight also without a capital.
type exposureJSON struct {
	Weight *float64           `json:"weight"`
	Value  *float64           `json:"value"`
	Parts  []exposurePartJSON `json:"parts"`
}

type exposurePartJSON struct {
	Symbol string   `json:"symbol"`
	Index  string   `json:"index"`
	Value  *float64 `json:"value"`
	Weight *float64 `json:"weight"`
}

// exposure is the account's (book's) exposure through the listings of index (symbol → its index) the
// sleeves ps hold, at the quotes.
func exposure(ps []*positions, index map[string]string, quotes map[string]Quote, usdkrw float64, book bookJSON) exposureJSON {
	out := exposureJSON{Parts: []exposurePartJSON{}}
	held, currency := map[string]float64{}, map[string]string{}
	for _, p := range ps {
		for symbol, l := range p.lots {
			if _, ok := index[symbol]; ok && l.qty != 0 {
				held[symbol] += l.qty
				currency[symbol] = l.currency
			}
		}
	}
	equity := 0.0
	if book.Capital != nil && book.Unrealized != nil {
		equity = *book.Capital + book.Realized + *book.Unrealized
	}
	weight := func(v float64) *float64 {
		if equity > 0 {
			return new(v / equity)
		}
		return nil
	}
	total, priced := 0.0, true
	for _, symbol := range slices.Sorted(maps.Keys(held)) {
		part := exposurePartJSON{Symbol: symbol, Index: index[symbol]}
		q, ok := quotes[symbol]
		if fx := wonPer(currency[symbol], usdkrw); ok && q.Price > 0 && fx > 0 {
			v := held[symbol] * q.Price * fx
			part.Value, part.Weight = new(v), weight(v)
			total += v
		} else {
			priced = false
		}
		out.Parts = append(out.Parts, part)
	}
	if priced {
		out.Value, out.Weight = new(total), weight(total)
	}
	return out
}

// measure is the money of the sleeves ps (with open, their intents in flight, and rows, their daily
// rows) at the quotes, and their holdings when listed.
func measure(ps []*positions, open []Intent, rows []DailyPnL, quotes map[string]Quote, usdkrw float64, now time.Time) (bookJSON, []holdingJSON) {
	b := bookJSON{Invested: invested(ps, open, usdkrw)}
	holdings := []holdingJSON{}
	value, unrealized, priced := 0.0, 0.0, true
	for _, p := range ps {
		for _, v := range p.realized {
			b.Realized += v
		}
		b.Dividends += p.dividends
		for symbol, l := range p.lots {
			if l.qty == 0 {
				continue
			}
			h := holdingJSON{Symbol: symbol, Currency: l.currency, Quantity: l.qty, AvgPrice: l.avg(), Cost: l.cost}
			b.cost += l.cost
			q, ok := quotes[symbol]
			if fx := wonPer(l.currency, usdkrw); ok && q.Price > 0 && fx > 0 {
				v := l.qty * q.Price * fx
				h.Price, h.Value, h.Unrealized = new(q.Price), new(v), new(v-l.cost)
				value += v
				unrealized += v - l.cost
			} else {
				priced = false
			}
			holdings = append(holdings, h)
		}
	}
	sort.Slice(holdings, func(i, j int) bool { return holdings[i].Symbol < holdings[j].Symbol })
	if priced {
		b.Value, b.Unrealized = new(value), new(unrealized)
	}
	if day, drawdown, ok := pnl(ps, now, quotes, usdkrw, rows); ok {
		b.DayPnL, b.Drawdown = new(day), new(drawdown)
	}
	return b, holdings
}

func (a *API) getStatus(w http.ResponseWriter, r *http.Request, _ int64) {
	out, _, err := a.status(r.Context())
	if err != nil {
		shared.InternalError(w, "read trading status", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

// status is the trading state with each sleeve's money as GET /api/trading/status shows it, and the
// intents in flight at the engine's broker, oldest first.
func (a *API) status(ctx context.Context) (statusJSON, []Intent, error) {
	now, broker := a.now(), a.broker()
	st, err := a.ledger.State(ctx)
	if err != nil {
		return statusJSON{}, nil, fmt.Errorf("state: %w", err)
	}
	saved, err := a.ledger.Limits(ctx)
	if err != nil {
		return statusJSON{}, nil, fmt.Errorf("limits: %w", err)
	}
	books, _, err := a.ledger.books(ctx, broker)
	if err != nil {
		return statusJSON{}, nil, err
	}
	inFlight, err := a.ledger.OpenIntents(ctx)
	if err != nil {
		return statusJSON{}, nil, fmt.Errorf("open intents: %w", err)
	}
	rows, err := a.ledger.PnL(ctx, broker, "", tradingDay(now))
	if err != nil {
		return statusJSON{}, nil, fmt.Errorf("daily profit: %w", err)
	}
	counts, err := a.ledger.passedSince(ctx, broker, dayStart(now))
	if err != nil {
		return statusJSON{}, nil, fmt.Errorf("count orders: %w", err)
	}
	recent, err := a.ledger.RecentIntents(ctx, recentIntents)
	if err != nil {
		return statusJSON{}, nil, fmt.Errorf("recent intents: %w", err)
	}
	var open []Intent
	for _, in := range inFlight {
		if in.Broker == broker {
			open = append(open, in)
		}
	}
	var quotes map[string]Quote
	var usdkrw float64
	var seenAt time.Time
	if a.engine != nil {
		quotes, usdkrw, seenAt = a.engine.Seen()
	}
	sleeves, caps, defaults := a.config()
	account := ResolveLimits(caps, defaults, saved)

	out := statusJSON{stateJSON: stateOut(st), EngineMode: ModeOff, Running: a.engine != nil,
		Reconciled: a.engine != nil && a.engine.Reconciled(),
		TradingDay: tradingDay(now), QuotesAt: stamp(seenAt), Sleeves: []sleeveJSON{}, Recent: []intentJSON{}, Stuck: []intentJSON{}}
	if a.engine != nil {
		out.EngineMode = a.engine.mode
	}
	out.Outlook, out.TrialOutlook = outlookOut(a.engine), outlookOut(a.engine.Trial())
	if usdkrw > 0 {
		out.USDKRW = new(usdkrw)
	}
	out.Alerts.On, out.Alerts.HaltFailures = a.alerts != nil, a.alerts.HaltFailures()

	ids := allSleeves(books)
	configured := map[string]Sleeve{}
	for _, s := range sleeves {
		configured[s.ID] = s
	}
	order := make([]string, 0, len(sleeves)+len(ids))
	for _, s := range sleeves {
		order = append(order, s.ID)
	}
	for _, id := range ids {
		if _, ok := configured[id]; !ok {
			order = append(order, id)
		}
	}
	for _, id := range order {
		var sleeveOpen []Intent
		var sleeveRows []DailyPnL
		for _, in := range open {
			if in.Sleeve == id {
				sleeveOpen = append(sleeveOpen, in)
			}
		}
		for _, row := range rows {
			if row.Sleeve == id {
				sleeveRows = append(sleeveRows, row)
			}
		}
		b, holdings := measure(sleevesOf(books, id), sleeveOpen, sleeveRows, quotes, usdkrw, now)
		if a.engine != nil {
			for i := range holdings {
				holdings[i].Fund = a.engine.cfg.Funds[holdings[i].Symbol]
				holdings[i].Premium = a.engine.cfg.Premiums.Latest(holdings[i].Symbol)
			}
		}
		b.OrdersToday = counts[id]
		s := sleeveJSON{ID: id, Holdings: holdings}
		if c, ok := configured[id]; ok {
			s.Weight = new(c.Weight)
			if c.Strategy != nil {
				s.Strategy = c.Strategy.Name()
			}
			if capital, ok := SleeveLimits(account, id, c.Weight, c.PositionWeight, saved)[LimitCapitalKRW]; ok {
				b.setCapital(capital)
			}
		}
		s.bookJSON = b
		out.Sleeves = append(out.Sleeves, s)
	}
	out.Account, _ = measure(sleevesOf(books, ids...), open, rows, quotes, usdkrw, now)
	for _, n := range counts {
		out.Account.OrdersToday += n
	}
	if capital, ok := account[LimitCapitalKRW]; ok {
		out.Account.setCapital(capital)
	}
	var index map[string]string
	if a.engine != nil {
		index = a.engine.cfg.SP500
	}
	out.SP500 = exposure(sleevesOf(books, ids...), index, quotes, usdkrw, out.Account)
	for _, in := range recent {
		out.Recent = append(out.Recent, intentOut(in, books[in.Sleeve].filledShares(in.ID)))
	}
	for _, in := range open {
		if in.State == StateStuck {
			out.Stuck = append(out.Stuck, intentOut(in, books[in.Sleeve].filledShares(in.ID)))
		}
	}
	return out, open, nil
}

// ---- halt and resume ----

// decodeBody decodes one JSON object into v, refusing unknown fields and trailing data. An empty body
// leaves v as it is.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeUpTo(w, r, v, maxAPIBody)
}

// decodeUpTo is decodeBody for a body of at most limit bytes.
func decodeUpTo(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); errors.Is(err, io.EOF) {
		return true
	} else if err != nil {
		return false
	}
	var extra json.RawMessage
	return dec.Decode(&extra) == io.EOF
}

type haltBody struct {
	To     Halt   `json:"to"`
	Reason string `json:"reason"`
}

func (a *API) actor(r *http.Request, uid int64) Actor {
	return Actor{Kind: ActorWeb, UserID: uid, Session: a.ref(r)}
}

// changeHalt applies req the way way allows, through the engine when it runs (which waits for its tick
// and gates a resume on its reconciliation).
func (a *API) changeHalt(ctx context.Context, req HaltRequest, way haltWay) (State, AuditAction, error) {
	now := a.now()
	if a.engine != nil {
		return a.engine.applyHalt(ctx, req, now, way)
	}
	st, action, err := a.ledger.applyHalt(ctx, req, now, way)
	if action != "" {
		a.alerts.haltChanged(st, req.Actor.Kind, action, now)
	}
	return st, action, err
}

// changeJSON answers a change of the saved state: whether it changed, and the state after.
type changeJSON struct {
	Changed bool      `json:"changed"`
	State   stateJSON `json:"state"`
}

func writeHalt(w http.ResponseWriter, st State, action AuditAction, err error) {
	switch {
	case errors.Is(err, errHaltWay):
		http.Error(w, "the halt state goes the other way", http.StatusConflict)
	case errors.Is(err, ErrHalt):
		http.Error(w, "resume needs a passed reconciliation with the broker", http.StatusConflict)
	case err != nil:
		shared.InternalError(w, "change halt state", err)
	default:
		shared.WriteJSON(w, http.StatusOK, changeJSON{action != "", stateOut(st)})
	}
}

// postHalt tightens the halt state: to halted (the default) or reducing.
func (a *API) postHalt(w http.ResponseWriter, r *http.Request, uid int64) {
	in := haltBody{To: HaltHalted}
	if !decodeBody(w, r, &in) || in.To != HaltHalted && in.To != HaltReducing || utf8.RuneCountInString(in.Reason) > maxReason {
		http.Error(w, "bad halt request", http.StatusBadRequest)
		return
	}
	st, action, err := a.changeHalt(r.Context(), HaltRequest{Actor: a.actor(r, uid), To: in.To, Reason: in.Reason}, tightenOnly)
	writeHalt(w, st, action, err)
}

// confirmBody is a resume or an allowing of live orders: the owner's explicit confirmation of this
// change, made on the page right before it, with the reason written there.
type confirmBody struct {
	To      Halt   `json:"to"`
	Reason  string `json:"reason"`
	Confirm bool   `json:"confirm"`
}

// confirmed reports whether in carries the owner's confirmation and a reason.
func (in confirmBody) confirmed() bool { return in.Confirm && strings.TrimSpace(in.Reason) != "" }

// postResume loosens the halt state: to active (the default) or reducing. It needs the owner's
// confirmation with a reason and an engine whose broker reconciled with the ledger since the start.
func (a *API) postResume(w http.ResponseWriter, r *http.Request, uid int64) {
	in := confirmBody{To: HaltActive}
	if !decodeBody(w, r, &in) || in.To != HaltActive && in.To != HaltReducing || utf8.RuneCountInString(in.Reason) > maxReason {
		http.Error(w, "bad resume request", http.StatusBadRequest)
		return
	}
	if !in.confirmed() {
		http.Error(w, "resume needs the owner's confirmation and a reason", http.StatusBadRequest)
		return
	}
	if a.engine == nil {
		http.Error(w, "auto-trading is off", http.StatusServiceUnavailable)
		return
	}
	req := HaltRequest{Actor: a.actor(r, uid), To: in.To, Reason: in.Reason, Confirmed: true}
	st, action, err := a.changeHalt(r.Context(), req, loosenOnly)
	writeHalt(w, st, action, err)
}

// postLive is the web half of the live lock (docs/trading.md 5): it saves the mode live, halted. It
// needs the owner's confirmation with a reason and an engine this process started in live mode.
// Orders still wait for the reconciliation with the broker and a resume.
func (a *API) postLive(w http.ResponseWriter, r *http.Request, uid int64) {
	var in confirmBody
	if !decodeBody(w, r, &in) || in.To != "" || utf8.RuneCountInString(in.Reason) > maxReason {
		http.Error(w, "bad live request", http.StatusBadRequest)
		return
	}
	if !in.confirmed() {
		http.Error(w, "allowing live orders needs the owner's confirmation and a reason", http.StatusBadRequest)
		return
	}
	if a.engine == nil {
		http.Error(w, "auto-trading is off", http.StatusServiceUnavailable)
		return
	}
	st, changed, err := a.engine.AllowLive(r.Context(), LiveRequest{Actor: a.actor(r, uid), Reason: in.Reason, Confirmed: true}, a.now())
	switch {
	case errors.Is(err, ErrLive):
		http.Error(w, "this server is not started in live mode", http.StatusConflict)
	case err != nil:
		shared.InternalError(w, "allow live orders", err)
	default:
		shared.WriteJSON(w, http.StatusOK, changeJSON{changed, stateOut(st)})
	}
}

// writeRefusal answers err of a comparison with the broker: a refusal in the owner's language, as the panel
// shows it, or an internal error of what.
func writeRefusal(w http.ResponseWriter, what string, err error) {
	var refused *releaseRefusal
	if errors.As(err, &refused) {
		http.Error(w, refused.text, refused.status)
		return
	}
	shared.InternalError(w, what, err)
}

// engineOr503 is the engine; without one it answers so and is nil.
func (a *API) engineOr503(w http.ResponseWriter) *Engine {
	if a.engine == nil {
		http.Error(w, "auto-trading is off", http.StatusServiceUnavailable)
	}
	return a.engine
}

// brokerOrderJSON is an ended order at the broker the ledger does not know: at is when it filled, or was
// ordered.
type brokerOrderJSON struct {
	ID             string  `json:"id"`
	At             *string `json:"at"`
	Quantity       float64 `json:"quantity"`
	FilledQuantity float64 `json:"filledQuantity"`
	AvgPrice       float64 `json:"avgPrice"`
}

func brokerOrderOut(o OrderStatus) brokerOrderJSON {
	return brokerOrderJSON{ID: o.ID, At: stamp(soldAt(o)), Quantity: o.Quantity, FilledQuantity: o.FilledQuantity, AvgPrice: o.AvgPrice}
}

// getRelease is the broker's orders the stuck order intentId may be, or is not (Engine.ReleaseOrders).
func (a *API) getRelease(w http.ResponseWriter, r *http.Request, _ int64) {
	id, err := strconv.ParseInt(r.URL.Query().Get("intentId"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "bad intentId", http.StatusBadRequest)
		return
	}
	e := a.engineOr503(w)
	if e == nil {
		return
	}
	orders, err := e.ReleaseOrders(r.Context(), id, a.now())
	if err != nil {
		writeRefusal(w, "read the orders of a stuck order", err)
		return
	}
	type orderJSON struct {
		brokerOrderJSON
		Maybe bool   `json:"maybe"`
		Why   string `json:"why"`
	}
	out := struct {
		Orders []orderJSON `json:"orders"`
	}{[]orderJSON{}}
	for _, o := range orders {
		out.Orders = append(out.Orders, orderJSON{brokerOrderOut(o.Order), o.Maybe, o.Why})
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

// postRelease ends a stuck order with the outcome the owner read in the broker's app (Engine.Release),
// under the confirmation a resume needs. FilledQuantity has to be there: left out, it does not say that
// nothing filled.
func (a *API) postRelease(w http.ResponseWriter, r *http.Request, uid int64) {
	var in struct {
		IntentID       int64    `json:"intentId"`
		FilledQuantity *float64 `json:"filledQuantity"`
		AvgPrice       float64  `json:"avgPrice"`
		FX             float64  `json:"fx"`
		OwnOrders      []string `json:"ownOrders"`
		Reason         string   `json:"reason"`
		Confirm        bool     `json:"confirm"`
	}
	if !decodeBody(w, r, &in) || in.IntentID <= 0 || in.FilledQuantity == nil || utf8.RuneCountInString(in.Reason) > maxReason {
		http.Error(w, "bad release request", http.StatusBadRequest)
		return
	}
	if !(confirmBody{Reason: in.Reason, Confirm: in.Confirm}).confirmed() {
		http.Error(w, "releasing an order needs the owner's confirmation and a reason", http.StatusBadRequest)
		return
	}
	e := a.engineOr503(w)
	if e == nil {
		return
	}
	out, short, err := e.Release(r.Context(), ReleaseRequest{Actor: a.actor(r, uid), IntentID: in.IntentID, Filled: *in.FilledQuantity,
		AvgPrice: in.AvgPrice, FX: in.FX, Own: in.OwnOrders, Reason: in.Reason, Confirmed: true}, a.now())
	if err != nil {
		writeRefusal(w, "release a stuck order", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, struct {
		Intent intentJSON `json:"intent"`
		// Short: shares the owner sold in the app are still to be booked (POST /api/trading/hand-sales).
		Short bool `json:"short"`
	}{intentOut(out, *in.FilledQuantity), short})
}

type handSaleJSON struct {
	brokerOrderJSON
	Sleeves []HandPart `json:"sleeves"`
}

type handSymbolJSON struct {
	Symbol      string         `json:"symbol"`
	Market      string         `json:"market"`
	Currency    string         `json:"currency"`
	Ledger      float64        `json:"ledger"`
	Broker      float64        `json:"broker"`
	Short       float64        `json:"short"`
	Unexplained float64        `json:"unexplained"`
	Sleeves     []HandPart     `json:"sleeves"`
	Orders      []handSaleJSON `json:"orders"`
	Blocked     string         `json:"blocked"`
}

// getHandSales is the symbols the broker holds fewer shares of than the ledger, with the sales it may be by
// (Engine.HandSales).
func (a *API) getHandSales(w http.ResponseWriter, r *http.Request, _ int64) {
	e := a.engineOr503(w)
	if e == nil {
		return
	}
	list, err := e.HandSales(r.Context(), a.now())
	if err != nil {
		writeRefusal(w, "compare the holdings", err)
		return
	}
	out := struct {
		Symbols []handSymbolJSON `json:"symbols"`
	}{[]handSymbolJSON{}}
	parts := func(ps []HandPart) []HandPart { return append([]HandPart{}, ps...) }
	for _, s := range list {
		j := handSymbolJSON{Symbol: s.Symbol, Market: s.Market, Currency: s.Currency, Ledger: s.Ledger, Broker: s.Broker, Short: s.Short,
			Unexplained: s.Unexplained, Sleeves: parts(s.Sleeves), Orders: []handSaleJSON{}, Blocked: s.Blocked}
		for _, o := range s.Sales {
			j.Orders = append(j.Orders, handSaleJSON{brokerOrderOut(o.Order), parts(o.Parts)})
		}
		out.Symbols = append(out.Symbols, j)
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

// postHandSale books a sale the owner made in the broker's app (Engine.BookHandSale), under the
// confirmation a resume needs. Sleeves is what the page showed it to take from each.
func (a *API) postHandSale(w http.ResponseWriter, r *http.Request, uid int64) {
	var in struct {
		Symbol  string     `json:"symbol"`
		OrderID string     `json:"orderId"`
		Sleeves []HandPart `json:"sleeves"`
		FX      float64    `json:"fx"`
		Reason  string     `json:"reason"`
		Confirm bool       `json:"confirm"`
	}
	if !decodeBody(w, r, &in) || in.Symbol == "" || in.OrderID == "" || len(in.Sleeves) == 0 || utf8.RuneCountInString(in.Reason) > maxReason {
		http.Error(w, "bad hand sale request", http.StatusBadRequest)
		return
	}
	if !(confirmBody{Reason: in.Reason, Confirm: in.Confirm}).confirmed() {
		http.Error(w, "booking a sale needs the owner's confirmation and a reason", http.StatusBadRequest)
		return
	}
	e := a.engineOr503(w)
	if e == nil {
		return
	}
	if err := e.BookHandSale(r.Context(), HandSaleRequest{Actor: a.actor(r, uid), Symbol: in.Symbol, OrderID: in.OrderID, Parts: in.Sleeves,
		FX: in.FX, Reason: in.Reason, Confirmed: true}, a.now()); err != nil {
		writeRefusal(w, "book a sale made in the app", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, struct {
		Reconciled bool `json:"reconciled"`
	}{e.Reconciled()})
}

// ---- the log ----

// dayParam is the trading day of the query's date (YYYY-MM-DD), today's by default, and when it starts.
func (a *API) dayParam(r *http.Request) (string, time.Time, bool) {
	day := r.URL.Query().Get("date")
	if day == "" {
		day = tradingDay(a.now())
	}
	d, err := time.ParseInLocation(shared.DateLayout, day, shared.Seoul)
	if err != nil {
		return "", time.Time{}, false
	}
	return day, d.Add(dayStartHour * time.Hour), true
}

// getIntents is the intents of one trading day, oldest first, each with its events.
func (a *API) getIntents(w http.ResponseWriter, r *http.Request, _ int64) {
	day, from, ok := a.dayParam(r)
	if !ok {
		http.Error(w, "bad date", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	intents, err := a.ledger.Intents(ctx, from, from.AddDate(0, 0, 1))
	if err != nil {
		shared.InternalError(w, "read intents", err)
		return
	}
	out := struct {
		Date    string       `json:"date"`
		Intents []intentJSON `json:"intents"`
	}{day, []intentJSON{}}
	for _, in := range intents {
		j, err := a.withEvents(ctx, in)
		if err != nil {
			shared.InternalError(w, "read intent events", err)
			return
		}
		out.Intents = append(out.Intents, j)
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

// withEvents is in with its events, its fills counted from them.
func (a *API) withEvents(ctx context.Context, in Intent) (intentJSON, error) {
	events, err := a.ledger.Events(ctx, in.ID)
	if err != nil {
		return intentJSON{}, err
	}
	filled := 0.0
	list := make([]eventJSON, 0, len(events))
	for _, e := range events {
		filled = max(filled, e.FilledQuantity)
		list = append(list, eventOut(e))
	}
	j := intentOut(in, filled)
	j.Events = list
	return j, nil
}

type signalJSON struct {
	ID         int64           `json:"id"`
	Sleeve     string          `json:"sleeve"`
	Strategy   string          `json:"strategy"`
	Version    int             `json:"version"`
	Mode       Mode            `json:"mode"`
	AsOf       string          `json:"asOf"`
	Symbol     string          `json:"symbol"`
	TargetKind TargetKind      `json:"targetKind"`
	Target     float64         `json:"target"`
	Evidence   json.RawMessage `json:"evidence"`
	CreatedAt  string          `json:"createdAt"`
	// Note is what the engine saw around the order (SignalNote), null for none.
	Note json.RawMessage `json:"note"`
}

// getSignals is the strategy signals of one trading day, oldest first.
func (a *API) getSignals(w http.ResponseWriter, r *http.Request, _ int64) {
	day, from, ok := a.dayParam(r)
	if !ok {
		http.Error(w, "bad date", http.StatusBadRequest)
		return
	}
	signals, err := a.ledger.Signals(r.Context(), from, from.AddDate(0, 0, 1))
	if err != nil {
		shared.InternalError(w, "read signals", err)
		return
	}
	out := struct {
		Date    string       `json:"date"`
		Signals []signalJSON `json:"signals"`
	}{day, []signalJSON{}}
	for _, s := range signals {
		out.Signals = append(out.Signals, signalOut(s))
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

type pnlJSON struct {
	Date       string  `json:"date"`
	Sleeve     string  `json:"sleeve"`
	Realized   float64 `json:"realized"`
	Unrealized float64 `json:"unrealized"`
	Fees       float64 `json:"fees"`
	Taxes      float64 `json:"taxes"`
	Capital    float64 `json:"capital"`
}

// getPnL is each sleeve's daily profit rows from from to to (trading days, inclusive), oldest first;
// by default the last defaultPnLDays days to today.
func (a *API) getPnL(w http.ResponseWriter, r *http.Request, _ int64) {
	from, to, _, _, ok := a.dayRange(r, defaultPnLDays, 0)
	if !ok {
		http.Error(w, "bad date", http.StatusBadRequest)
		return
	}
	rows, err := a.ledger.PnL(r.Context(), a.broker(), from, to)
	if err != nil {
		shared.InternalError(w, "read daily profit", err)
		return
	}
	out := struct {
		From string    `json:"from"`
		To   string    `json:"to"`
		Rows []pnlJSON `json:"rows"`
	}{from, to, []pnlJSON{}}
	for _, p := range rows {
		out.Rows = append(out.Rows, pnlJSON{Date: p.Date, Sleeve: p.Sleeve, Realized: p.Realized, Unrealized: p.Unrealized,
			Fees: p.Fees, Taxes: p.Taxes, Capital: p.Capital})
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

type auditJSON struct {
	ID     int64           `json:"id"`
	At     string          `json:"at"`
	Actor  ActorKind       `json:"actor"`
	Action AuditAction     `json:"action"`
	Detail json.RawMessage `json:"detail"`
}

// getAudit is the newest audit rows (limit, default defaultAuditRows), newest first. Who signed in
// and the session are not shown.
func (a *API) getAudit(w http.ResponseWriter, r *http.Request, _ int64) {
	n := defaultAuditRows
	if v := r.URL.Query().Get("limit"); v != "" {
		var err error
		if n, err = strconv.Atoi(v); err != nil || n < 1 || n > maxAuditRows {
			http.Error(w, "bad limit", http.StatusBadRequest)
			return
		}
	}
	entries, err := a.ledger.Audit(r.Context(), n)
	if err != nil {
		shared.InternalError(w, "read trading audit", err)
		return
	}
	out := struct {
		Entries []auditJSON `json:"entries"`
	}{[]auditJSON{}}
	for _, e := range entries {
		out.Entries = append(out.Entries, auditOut(e))
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

// ---- limits ----

type limitKeyJSON struct {
	Key string `json:"key"`
	// Tighter is the way a value tightens the limit: "lower" or "higher" (waits and window margins).
	Tighter string   `json:"tighter"`
	Cap     *float64 `json:"cap"`
	Default *float64 `json:"default"`
	Saved   *float64 `json:"saved"`
	Value   *float64 `json:"value"`
}

type sleeveLimitsJSON struct {
	ID     string             `json:"id"`
	Weight float64            `json:"weight"`
	Saved  map[string]float64 `json:"saved"`
	Values map[string]float64 `json:"values"`
}

type limitsJSON struct {
	Keys    []limitKeyJSON     `json:"keys"`
	Sleeves []sleeveLimitsJSON `json:"sleeves"`
}

// limitsView is every limit key of the account with its cap, default, saved row and value in force,
// and each configured sleeve's saved rows and limits in force.
func (a *API) limitsView(ctx context.Context) (limitsJSON, error) {
	saved, err := a.ledger.Limits(ctx)
	if err != nil {
		return limitsJSON{}, err
	}
	sleeves, caps, defaults := a.config()
	account := ResolveLimits(caps, defaults, saved)
	out := limitsJSON{Keys: []limitKeyJSON{}, Sleeves: []sleeveLimitsJSON{}}
	pick := func(m map[string]float64, key string) *float64 {
		if v, ok := m[key]; ok {
			return new(v)
		}
		return nil
	}
	rows := map[string]map[string]float64{}
	for _, l := range saved {
		if rows[l.Sleeve] == nil {
			rows[l.Sleeve] = map[string]float64{}
		}
		rows[l.Sleeve][l.Key] = l.Value
	}
	for _, key := range limitOrder {
		k := limitKeyJSON{Key: key, Tighter: "lower", Cap: pick(caps, key), Default: pick(defaults, key), Saved: pick(rows[""], key),
			Value: pick(account, key)}
		if limitKeys[key] {
			k.Tighter = "higher"
		}
		out.Keys = append(out.Keys, k)
	}
	for _, s := range sleeves {
		own := rows[s.ID]
		if own == nil {
			own = map[string]float64{}
		}
		out.Sleeves = append(out.Sleeves, sleeveLimitsJSON{ID: s.ID, Weight: s.Weight, Saved: own,
			Values: SleeveLimits(account, s.ID, s.Weight, s.PositionWeight, saved)})
	}
	return out, nil
}

func (a *API) getLimits(w http.ResponseWriter, r *http.Request, _ int64) {
	out, err := a.limitsView(r.Context())
	if err != nil {
		shared.InternalError(w, "read trading limits", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

// putLimit saves one limit of the account (sleeve "") or a configured sleeve, only no looser than the
// limit in force: under its cap (CheckLimit) and the value the engine uses now.
func (a *API) putLimit(w http.ResponseWriter, r *http.Request, uid int64) {
	var in struct {
		Sleeve string   `json:"sleeve"`
		Key    string   `json:"key"`
		Value  *float64 `json:"value"`
	}
	if !decodeBody(w, r, &in) || in.Value == nil {
		http.Error(w, "bad limit request", http.StatusBadRequest)
		return
	}
	v := *in.Value
	sleeves, caps, defaults := a.config()
	if CheckLimit(in.Key, v, caps, defaults) != nil || in.Key == LimitMarketOrders && v != 0 && v != 1 {
		http.Error(w, "unknown key, unset limit, or a value that is negative or over its cap", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	saved, err := a.ledger.Limits(ctx)
	if err != nil {
		shared.InternalError(w, "read trading limits", err)
		return
	}
	limits := ResolveLimits(caps, defaults, saved)
	if in.Sleeve != "" {
		i := -1
		for j, s := range sleeves {
			if s.ID == in.Sleeve {
				i = j
			}
		}
		if i < 0 {
			http.Error(w, "unknown sleeve", http.StatusBadRequest)
			return
		}
		s := sleeves[i]
		limits = SleeveLimits(limits, s.ID, s.Weight, s.PositionWeight, saved)
	}
	current, ok := limits[in.Key]
	if !ok || tighter(in.Key, current, v) {
		http.Error(w, "limits only tighten", http.StatusBadRequest)
		return
	}
	if err := a.ledger.SetLimit(ctx, in.Sleeve, in.Key, v, a.actor(r, uid), a.now()); err != nil {
		shared.InternalError(w, "save trading limit", err)
		return
	}
	out, err := a.limitsView(ctx)
	if err != nil {
		shared.InternalError(w, "read trading limits", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}
