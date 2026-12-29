package trading

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"stocks/internal/shared"
)

// The bot's verdict that a jump is no split (docs/trading.md 8 '봇의 분할 조사'). It is taken for the one doubt
// it names, at about the price the bot saw, and only while nothing the server can read speaks for a split: no
// stored split, no daily bar adjusted for one, and the broker counts the shares the ledger does. The price read
// is then a known one (trade_marks), as if a trade had told it: both books count the loss or the gain on the day
// it was, the symbol's orders are free and the next jump is a doubt of its own. Nothing else changes: no halt
// state, no order. A split's data that comes after all is booked as ever (judge, releasedAt).

const (
	// verdictDrift is how far, in log terms, the price may have moved since the bot listed the doubt.
	verdictDrift = 0.1
	// verdictReason and verdictLink bound the bot's reason (runes) and each of its links (bytes), and
	// verdictLinks how many of them it gives.
	verdictReason = 500
	verdictLink   = 500
	verdictLinks  = 5
)

// DoubtView is a doubt as the bot reads it.
type DoubtView struct {
	// Doubt names it with the price it was listed at: what a verdict has to give back.
	Doubt    string    `json:"doubt"`
	ID       int64     `json:"id"`
	Symbol   string    `json:"symbol"`
	Name     string    `json:"name,omitempty"`
	Market   string    `json:"market"`
	Currency string    `json:"currency"`
	Why      string    `json:"why"`   // "missing", "mismatch" or "broker" (splits.go)
	Since    time.Time `json:"since"` // when the orders were held
	// Known is the last price before the jump and the market's day it is of, Price the one read now, Change how
	// far it is from Known (-0.5: half) and Ratio the split that would explain it (2: 2 for 1, 0.1: 1 for 10).
	Known   *DoubtPrice `json:"known,omitempty"`
	Price   float64     `json:"price,omitempty"`
	PriceAt *time.Time  `json:"priceAt,omitempty"`
	Change  float64     `json:"change,omitempty"`
	Ratio   float64     `json:"ratio,omitempty"`
	// Releasable says that a verdict would be taken now, Blocked why not.
	Releasable bool        `json:"releasable"`
	Blocked    string      `json:"blocked,omitempty"`
	Books      []DoubtBook `json:"books"`
	// Splits are the stored splits since shortly before Known, Bars what the sources have, both as of now;
	// AskedAt is when the engine last asked for them.
	Splits  []DoubtSplit `json:"splits"`
	Bars    []DoubtBars  `json:"bars"`
	AskedAt *time.Time   `json:"askedAt,omitempty"`
}

type DoubtPrice struct {
	Day   string  `json:"day"`
	Price float64 `json:"price"`
}

type DoubtSplit struct {
	Date        string  `json:"date"`
	Numerator   float64 `json:"numerator"`
	Denominator float64 `json:"denominator"`
}

// DoubtBars is what a source of daily bars has: the date of its newest one, and its split-adjusted close of
// the known price's day (0: none).
type DoubtBars struct {
	Source     string  `json:"source"`
	Latest     string  `json:"latest,omitempty"`
	KnownClose float64 `json:"knownClose,omitempty"`
}

// DoubtBook is what a book holds of the symbol, and its account if the jump is no split: Change is what the
// jump is worth, counted on From, DayPnL and Drawdown the account's then, in won. Halt is its halt state now
// and Expected the one the limits call for then, by Trigger: the next order it decides applies it.
type DoubtBook struct {
	Book     BookID      `json:"book"`
	Shares   float64     `json:"shares"`
	Change   float64     `json:"change"`
	From     string      `json:"from,omitempty"`
	DayPnL   float64     `json:"dayPnl"`
	Drawdown float64     `json:"drawdown"`
	Halt     Halt        `json:"halt"`
	Expected Halt        `json:"expectedHalt"`
	Trigger  HaltTrigger `json:"trigger,omitempty"`
}

// verdictRead is what one list or one verdict reads: a time, the doubts' prices and the rate.
type verdictRead struct {
	now    time.Time
	quotes map[string]Quote
	usdkrw float64
}

// readDoubts reads the prices of symbols now, for both books alike.
func (e *Engine) readDoubts(ctx context.Context, symbols []string) (r verdictRead, err error) {
	if e.pair != nil {
		e.pair.reset(e.wall())
	}
	r.now = e.now()
	if r.quotes, err = e.cfg.Quotes(ctx, symbols); err != nil {
		log.Printf("trading: the prices of the doubts of splits: %v", err)
		return r, refuse(http.StatusBadGateway, "지금 시세를 읽지 못했습니다. 아무것도 바꾸지 않았습니다. 잠시 뒤 다시 하세요.")
	}
	if slices.ContainsFunc(symbols, func(s string) bool { return r.quotes[s].Currency == "USD" }) {
		if r.usdkrw, err = e.cfg.USDKRW(ctx); err != nil || !(r.usdkrw > 0) {
			log.Printf("trading: the rate for the doubts of splits: %v", err)
			return r, refuse(http.StatusBadGateway, "지금 환율을 읽지 못했습니다. 아무것도 바꾸지 않았습니다. 잠시 뒤 다시 하세요.")
		}
	}
	return r, nil
}

// Doubts are the doubts whether a symbol split that hold orders now, by symbol. It changes nothing.
func (e *Engine) Doubts(ctx context.Context) ([]DoubtView, error) {
	if err := e.hold(ctx); err != nil {
		return nil, err
	}
	defer func() { <-e.busy }()
	open, err := e.ledger.openDoubts(ctx)
	if err != nil || len(open) == 0 {
		return []DoubtView{}, err
	}
	symbols := slices.Sorted(maps.Keys(open))
	r, err := e.readDoubts(ctx, symbols)
	if err != nil {
		return nil, err
	}
	out := []DoubtView{}
	for _, symbol := range symbols {
		v, err := e.viewDoubt(ctx, r, open[symbol])
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// viewDoubt is d as the bot reads it.
func (e *Engine) viewDoubt(ctx context.Context, r verdictRead, d splitDoubt) (DoubtView, error) {
	q := r.quotes[d.symbol]
	v := DoubtView{ID: d.id, Symbol: d.symbol, Market: q.Market, Currency: q.Currency, Why: d.why, Since: d.opened,
		Books: []DoubtBook{}, Splits: []DoubtSplit{}, Bars: []DoubtBars{}}
	if q.Price > 0 {
		v.Price, v.PriceAt = q.Price, &q.At
	}
	v.Doubt = doubtRef(d.id, q.Price)
	from := addDays(tradingDay(r.now), -2*splitTwin)
	if d.why == splitMissing {
		v.Known, v.Ratio = &DoubtPrice{d.ref.day, d.ref.price}, d.ref.jump
		from = addDays(d.ref.day, -splitTwin)
		if q.Price > 0 {
			v.Change = q.Price/d.ref.price - 1
		}
	}
	var refused *releaseRefusal
	if _, err := e.weighVerdict(ctx, r, d); errors.As(err, &refused) {
		v.Blocked = refused.text
	} else if err != nil {
		return v, err
	} else {
		v.Releasable = true
	}
	for _, x := range e.engines() {
		b, ok, err := x.withoutSplit(ctx, r, d)
		if err != nil {
			return v, err
		}
		if ok {
			v.Books = append(v.Books, b)
		}
		if at, ok := x.splits.asked[d.symbol]; ok && (v.AskedAt == nil || at.After(*v.AskedAt)) {
			v.AskedAt = &at
		}
	}
	if e.cfg.Splits != nil {
		stored, err := e.cfg.Splits(ctx, []string{d.symbol}, from)
		if err != nil {
			return v, err
		}
		for _, s := range stored {
			v.Splits = append(v.Splits, DoubtSplit{s.Date, s.Numerator, s.Denominator})
		}
	}
	if e.cfg.Adjusted != nil {
		toss, yahoo, err := e.cfg.Adjusted(ctx, d.symbol, from)
		if err != nil {
			return v, err
		}
		for _, s := range []struct {
			name string
			bars []Close
		}{{"toss", toss}, {"yahoo", yahoo}} {
			b := DoubtBars{Source: s.name}
			if len(s.bars) > 0 {
				b.Latest = s.bars[len(s.bars)-1].Date
			}
			if d.ref.day != "" {
				b.KnownClose = closeOn(s.bars, d.ref.day)
			}
			v.Bars = append(v.Bars, b)
		}
	}
	return v, nil
}

// closeOn is the close of day in bars, in date order; 0 without one.
func closeOn(bars []Close, day string) float64 {
	if i, found := slices.BinarySearchFunc(bars, day, func(k Close, day string) int { return strings.Compare(k.Date, day) }); found {
		return bars[i].Close
	}
	return 0
}

// doubtRef names the doubt id listed at price.
func doubtRef(id int64, price float64) string {
	return strconv.FormatInt(id, 10) + ":" + strconv.FormatFloat(price, 'f', -1, 64)
}

// parseDoubt is what doubtRef named.
func parseDoubt(s string) (id int64, price float64, ok bool) {
	a, b, found := strings.Cut(s, ":")
	id, err := strconv.ParseInt(a, 10, 64)
	price, err2 := strconv.ParseFloat(b, 64)
	return id, price, found && err == nil && err2 == nil && id > 0 && price > 0 && !math.IsInf(price, 0)
}

// withoutSplit is what e's book holds of d's symbol and its account if the jump is no split. ok is false for
// a book that never held it.
func (e *Engine) withoutSplit(ctx context.Context, r verdictRead, d splitDoubt) (b DoubtBook, ok bool, err error) {
	b.Book = e.Book()
	books, fills, err := e.ledger.books(ctx, e.name)
	if err != nil || !slices.ContainsFunc(fills, func(f fill) bool { return f.symbol == d.symbol }) {
		return b, false, err
	}
	b.Shares = heldBy(books, d.symbol)
	st, err := e.ledger.State(ctx)
	if err != nil {
		return b, false, err
	}
	b.Halt, b.Expected = st.Halt, st.Halt
	q := r.quotes[d.symbol]
	if d.why != splitMissing || !(q.Price > 0) {
		return b, true, nil
	}
	seen, usdkrw, _ := e.Seen()
	mkt := market{quotes: maps.Clone(seen), usdkrw: cmp.Or(r.usdkrw, usdkrw), at: r.now}
	if mkt.quotes == nil {
		mkt.quotes = map[string]Quote{}
	}
	mkt.quotes[d.symbol] = q
	c, err := e.checkOf(ctx, r, d.symbol)
	if err != nil {
		return b, false, err
	}
	if c.heldBefore(dayAfter(d.ref.day)) > 0 {
		b.Change = b.Shares * (q.Price - d.ref.price) * c.fx
	}
	rows, err := e.ledger.PnL(ctx, e.name, "", allDays)
	if err != nil {
		return b, false, err
	}
	b.From = tradingDay(r.now)
	doubts, err := e.ledger.dayDoubts(ctx, e.name)
	if err != nil {
		return b, false, err
	}
	for day, held := range doubts {
		if _, ok := held[d.symbol]; ok {
			b.From = min(b.From, day)
		}
	}
	told, err := e.measured(ctx, d.symbol, b.From, allDays)
	if err != nil {
		return b, false, err
	}
	for i := range rows {
		for _, t := range told {
			if t.row.Date == rows[i].Date && t.row.Sleeve == rows[i].Sleeve {
				rows[i] = t.row
			}
		}
	}
	saved, err := e.ledger.Limits(ctx)
	if err != nil {
		return b, false, err
	}
	account := ResolveLimits(e.cfg.Caps, e.defaults, saved)
	at := Book{Now: r.now, Halt: st.Halt, LastPrice: q.Price, QuoteAt: q.At, FX: c.fx, Universe: e.cfg.Universe}
	if e.cfg.Compound {
		own, _, ok, err := e.compound(ctx, books, mkt, account)
		if err != nil {
			return b, false, err
		}
		if ok {
			at.Equity, account = own.equity, accountLimits(account, own.capital)
		}
	}
	if b.DayPnL, b.Drawdown, ok = pnl(sleevesOf(books, allSleeves(books)...), r.now, mkt.quotes, mkt.usdkrw, rows); !ok {
		return b, true, nil
	}
	// What the check of any order would call for (Engine.order).
	at.DayPnL, at.Drawdown = b.DayPnL, b.Drawdown
	res := CheckOrder(Order{Symbol: d.symbol, Market: c.market, Currency: q.Currency, Side: SideSell, OrderType: OrderMarket, Quantity: 1}, at, account)
	if res.Escalate.level() > st.Halt.level() {
		b.Expected, b.Trigger = res.Escalate, res.Trigger
	}
	return b, true, nil
}

// checkOf is symbol at the price r read, as a check of e's book sees it (watchSplits), with the stored splits.
func (e *Engine) checkOf(ctx context.Context, r verdictRead, symbol string) (*splitCheck, error) {
	all, err := e.ledger.fills(ctx, e.name)
	if err != nil {
		return nil, err
	}
	booked, err := readSplits(ctx, e.ledger.db)
	if err != nil {
		return nil, err
	}
	q := r.quotes[symbol]
	c := &splitCheck{now: r.now, today: tradingDay(r.now), symbol: symbol, market: marketOf(q.Currency), fx: wonPer(q.Currency, r.usdkrw), quote: q,
		quoted: q.Price > 0 && !q.At.IsZero()}
	c.fills = slices.DeleteFunc(slices.Clone(all), func(f fill) bool { return f.symbol != symbol })
	c.booked = slices.DeleteFunc(booked, func(s BookedSplit) bool { return s.Symbol != symbol })
	c.held = heldBy(replay(c.fills, nil, splitsBySymbol(c.booked, allDays)), symbol)
	if e.cfg.Splits != nil && len(c.fills) > 0 {
		if c.stored, err = e.cfg.Splits(ctx, []string{symbol}, c.fills[0].day); err != nil {
			log.Printf("trading: stored splits for the doubts: %v", err)
			return nil, refuse(http.StatusBadGateway, "액면분할·병합 자료를 읽지 못했습니다. 아무것도 바꾸지 않았습니다. 잠시 뒤 다시 하세요.")
		}
	}
	return c, nil
}

// weighVerdict is whether d may be told to be no split now, at the price r read, by everything the server
// knows; a *releaseRefusal says why not. It returns the engines whose books it concerns.
func (e *Engine) weighVerdict(ctx context.Context, r verdictRead, d splitDoubt) ([]*Engine, error) {
	switch d.why {
	case splitMismatch:
		return nil, refuse(http.StatusConflict, "저장된 액면분할·병합 자료가 있습니다. 자료가 가격과 맞거나 고쳐져야 풀립니다.")
	case splitBroker:
		return nil, refuse(http.StatusConflict, "증권사 보유 수량이 액면분할·병합만큼 원장과 다릅니다. 수량이 맞아야 풀립니다.")
	}
	marks, err := e.ledger.marks(ctx, d.symbol, allDays, 1)
	if err != nil {
		return nil, err
	}
	if len(marks) == 0 || marks[0] != d.ref {
		return nil, refuse(http.StatusConflict, "의심이 그 사이 바뀌었습니다. 다음 확인 뒤 목록을 다시 읽으세요.")
	}
	var concerned []*Engine
	for _, x := range e.engines() {
		c, err := x.checkOf(ctx, r, d.symbol)
		if err != nil {
			return nil, err
		}
		if len(c.fills) == 0 {
			continue
		}
		concerned = append(concerned, x)
		if !c.quoted {
			return nil, refuse(http.StatusBadGateway, "이 종목의 지금 시세가 없습니다. 아무것도 바꾸지 않았습니다. 시세가 돌아온 뒤 다시 하세요.")
		}
		if err := x.connected(ctx); err != nil {
			return nil, err
		}
		hold, err := x.judge(ctx, c)
		if err != nil {
			return nil, err
		}
		if hold != "" || len(c.accepts) > 0 || slices.ContainsFunc(c.stored, func(s Split) bool {
			return s.Date > d.ref.day && !slices.ContainsFunc(c.booked, func(b BookedSplit) bool { return sameSplit(s, b.Split) })
		}) {
			return nil, refuse(http.StatusConflict, "저장된 액면분할·병합 자료가 있습니다. 엔진이 자료를 가격과 맞춰 보고 반영합니다.")
		}
		v, err := x.weighPrice(ctx, c)
		if err != nil {
			return nil, err
		}
		if !v.doubt || len(v.closes) > 0 {
			return nil, refuse(http.StatusConflict, "지금 가격이나 일봉으로 이미 풀리는 의심입니다. 다음 확인에서 저절로 끝납니다.")
		}
		if err := x.barsAgree(ctx, d); err != nil {
			return nil, err
		}
		if err := x.sharesAgree(ctx, c, d); err != nil {
			return nil, err
		}
	}
	if len(concerned) == 0 {
		return nil, refuse(http.StatusConflict, "이 종목을 든 적 있는 장부가 없습니다.")
	}
	return concerned, nil
}

// barsAgree refuses when a source's close of the day d's known price is of is no longer that price but one of
// the shares after a split: it has adjusted its bars.
func (e *Engine) barsAgree(ctx context.Context, d splitDoubt) error {
	if e.cfg.Adjusted == nil {
		return nil
	}
	toss, yahoo, err := e.cfg.Adjusted(ctx, d.symbol, addDays(d.ref.day, -splitTwin))
	if err != nil {
		log.Printf("trading: stored closes for the doubts: %v", err)
		return refuse(http.StatusBadGateway, "저장된 일봉을 읽지 못했습니다. 아무것도 바꾸지 않았습니다. 잠시 뒤 다시 하세요.")
	}
	for _, bars := range [][]Close{toss, yahoo} {
		if v := closeOn(bars, d.ref.day); v > 0 && off(v, 1, d.ref.price) > off(v, d.ref.jump, d.ref.price) {
			return refuse(http.StatusConflict, "일봉이 이미 액면분할·병합만큼 고쳐져 있습니다. 분할 자료가 들어올 때까지 풀지 않습니다.")
		}
	}
	return nil
}

// sharesAgree refuses unless e's broker holds the shares of c's symbol the ledger counts, less the ones the
// owner sold in the app and the ledger does not know yet (hands.go), or more by no split's ratio: shares of
// the owner's own.
func (e *Engine) sharesAgree(ctx context.Context, c *splitCheck, d splitDoubt) error {
	if e.firing[c.symbol] {
		return refuse(http.StatusConflict, "이 종목의 증권사 손절이 발동해 체결을 적는 중입니다. 끝난 뒤 다시 하세요.")
	}
	holdings, err := e.broker.Holdings(ctx)
	if err != nil {
		return unread("holdings", err)
	}
	have := 0.0
	for _, h := range holdings {
		if h.Symbol == c.symbol {
			have = h.Quantity
		}
	}
	own := c.held
	if have < own {
		from, _ := handFrom(c.fills, c.symbol, c.now)
		orders, err := e.broker.OrdersSince(ctx, c.symbol, from)
		if err != nil {
			return unread("orders", err)
		}
		known, err := e.knownOrders(ctx, orders)
		if err != nil {
			return err
		}
		b := shareBook{symbol: c.symbol, currency: c.quote.Currency, fills: c.fills, booked: c.booked, splits: c.booked}
		own, _ = b.sold(handSales(orders, known), have).count()
	}
	if have == own {
		return nil
	}
	split := have < own || own == 0
	for _, ratio := range append(slices.Clone(splitRatios), d.ref.jump) {
		split = split || have == math.Floor(own*ratio+1e-9)
	}
	if split {
		return refuse(http.StatusConflict, "증권사 보유(%s)가 원장(%s)과 다릅니다. 액면분할·병합 때문일 수 있어 수량이 맞을 때까지 풀지 않습니다.",
			sharesText(have), sharesText(own))
	}
	return nil
}

// Verdict is the bot's word that the doubt Doubt (DoubtView) of Symbol is no split, with its reason and the
// links it found it in.
type Verdict struct {
	Symbol   string   `json:"symbol"`
	Doubt    string   `json:"doubt"`
	Reason   string   `json:"reason"`
	Evidence []string `json:"evidence"`
}

// unfit is why v is no verdict at all, "" when it is one.
func (v Verdict) unfit() string {
	plain := func(s string) bool { return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl) }
	switch _, _, ok := parseDoubt(v.Doubt); {
	case v.Symbol == "":
		return "종목이 없습니다."
	case !ok:
		return "의심을 가리키는 값은 목록이 준 doubt를 그대로 적으세요."
	case strings.TrimSpace(v.Reason) == "" || utf8.RuneCountInString(v.Reason) > verdictReason || !plain(v.Reason):
		return fmt.Sprintf("사유를 한 줄로 %d자 안에 적으세요.", verdictReason)
	case len(v.Evidence) == 0 || len(v.Evidence) > verdictLinks:
		return fmt.Sprintf("근거 링크를 1개에서 %d개까지 적으세요.", verdictLinks)
	}
	for _, link := range v.Evidence {
		if u, err := url.Parse(link); err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || len(link) > verdictLink ||
			!plain(link) || strings.ContainsAny(link, " <>") {
			return "근거는 http나 https 주소여야 합니다."
		}
	}
	return ""
}

// verdictDetail is the detail of a verdict's audit row: By says that it was the bot, and no word of the owner's.
type verdictDetail struct {
	By       string   `json:"by"`
	NoSplit  bool     `json:"notSplit"`
	Doubt    int64    `json:"doubt"`
	Symbol   string   `json:"symbol"`
	Currency string   `json:"currency"`
	KnownDay string   `json:"knownDay"`
	Known    float64  `json:"known"`
	Price    float64  `json:"price"`
	Reason   string   `json:"reason"`
	Evidence []string `json:"evidence"`
}

// NotASplit takes the bot's verdict v: the doubt it names ends, the price read now is a known one, and the days
// of both books in doubt are measured anew with it. The audit rows, the price and the end of the doubt are one
// transaction. It waits for a tick in progress. The halt state stays and nothing is sent: the next check
// decides by the limits as ever. A refusal is a *releaseRefusal and changes nothing. It returns the doubt as it
// was with the books as they are counted now.
func (e *Engine) NotASplit(ctx context.Context, v Verdict) (DoubtView, error) {
	if why := v.unfit(); why != "" {
		return DoubtView{}, refuse(http.StatusBadRequest, "%s", why)
	}
	id, listed, _ := parseDoubt(v.Doubt)
	if err := e.hold(ctx); err != nil {
		return DoubtView{}, err
	}
	defer func() { <-e.busy }()
	d, err := e.namedDoubt(ctx, v.Symbol, id)
	if err != nil {
		return DoubtView{}, err
	}
	r, err := e.readDoubts(ctx, []string{v.Symbol})
	if err != nil {
		return DoubtView{}, err
	}
	concerned, err := e.weighVerdict(ctx, r, d)
	if err != nil {
		return DoubtView{}, err
	}
	q := r.quotes[v.Symbol]
	if off(q.Price, 1, listed) > verdictDrift {
		return DoubtView{}, refuse(http.StatusConflict, "목록을 읽은 뒤 가격이 %s에서 %s(으)로 크게 바뀌었습니다. 목록을 다시 읽고 확인하세요.",
			priceText(listed, q.Currency), priceText(q.Price, q.Currency))
	}
	out, err := e.viewDoubt(ctx, r, d)
	if err != nil {
		return DoubtView{}, err
	}

	detail, err := json.Marshal(verdictDetail{By: "bot", NoSplit: true, Doubt: d.id, Symbol: d.symbol, Currency: q.Currency, KnownDay: d.ref.day,
		Known: d.ref.price, Price: q.Price, Reason: v.Reason, Evidence: v.Evidence})
	if err != nil {
		return DoubtView{}, err
	}
	books := make([]BookID, len(concerned))
	for i, x := range concerned {
		books[i] = x.Book()
	}
	m := splitMark{day: sharesDay(marketOf(q.Currency), d.ref.day, q.At), price: q.Price}
	if err := e.ledger.endDoubt(ctx, d, m, q.At, books, AuditEntry{At: r.now, Actor: Actor{Kind: ActorAuto}, Action: AuditRelease, Detail: detail}); err != nil {
		return DoubtView{}, err
	}
	log.Printf("trading: the bot told that the doubt %d is no split", d.id)
	for _, x := range e.engines() {
		// What the last check kept of the doubt goes with it. A day that does not measure now is measured by the
		// next check, which finds the price known.
		if err := x.settleDays(ctx, d.symbol, allDays, r.now); err != nil {
			log.Printf("trading: book %s: measuring the days of a doubt the bot ended: %v", x.Book(), err)
		}
		delete(x.splits.holds, d.symbol)
		delete(x.splits.raw, d.symbol)
		delete(x.splits.awaited, d.symbol)
		if s := x.seen.Load(); s != nil {
			if _, ok := s.mkt.quotes[d.symbol]; ok {
				now := *s
				now.mkt.quotes = maps.Clone(s.mkt.quotes)
				now.mkt.quotes[d.symbol] = q
				x.seen.Store(&now)
			}
		}
		x.publishWatch()
	}
	e.cfg.Alerts.splitReleased(d.symbol, q.Currency, d.ref.price, q.Price, v.Reason, v.Evidence, r.now)
	e.cfg.SplitHook.tell(splitEvent{Event: "closed", ID: d.id, Symbol: d.symbol, Why: d.why, Outcome: "released", At: r.now})
	return out, nil
}

// namedDoubt is the open doubt id of symbol; a refusal when it has ended or is another's.
func (e *Engine) namedDoubt(ctx context.Context, symbol string, id int64) (splitDoubt, error) {
	open, err := e.ledger.openDoubts(ctx)
	if err != nil {
		return splitDoubt{}, err
	}
	if d, ok := open[symbol]; ok && d.id == id {
		return d, nil
	}
	var outcome sql.NullString
	switch err := e.ledger.db.QueryRowContext(ctx, `SELECT outcome FROM trade_split_doubts WHERE id = ? AND symbol = ?`, id, symbol).Scan(&outcome); {
	case errors.Is(err, sql.ErrNoRows):
		return splitDoubt{}, refuse(http.StatusNotFound, "이 종목에 그런 의심이 없습니다. 목록을 다시 읽으세요.")
	case err != nil:
		return splitDoubt{}, err
	}
	how := map[string]string{"split": "분할이 반영됐습니다", "released": "이미 풀었습니다", "replaced": "다른 의심으로 바뀌었습니다", "cleared": "저절로 풀렸습니다"}
	return splitDoubt{}, refuse(http.StatusConflict, "이미 끝난 의심입니다(%s). 목록을 다시 읽으세요.", how[outcome.String])
}

// sharesDay is the day a price traded at at is known for once the bot told that the way to it from the known
// one of refDay is no split: its session's (openedDay), or, traded before the next one opened, that one's, so
// that the price before the jump stays the known one of its day.
func sharesDay(market, refDay string, at time.Time) string {
	day, _ := openedDay(market, at)
	if day > refDay {
		return day
	}
	y, m, d := at.In(shared.MarketLocation(market)).Date()
	for ahead := range 15 {
		date := time.Date(y, m, d+ahead, 12, 0, 0, 0, shared.MarketLocation(market))
		if s, ok := OrderSession(market, date); ok && s.Open.After(at) && date.Format(shared.DateLayout) > refDay {
			return date.Format(shared.DateLayout)
		}
	}
	return dayAfter(refDay)
}

// endDoubt writes that d is no split: the known price m, read at at, the end of the doubt and an audit row in
// each of books. A doubt that ended meanwhile is a refusal.
func (l *Ledger) endDoubt(ctx context.Context, d splitDoubt, m splitMark, at time.Time, books []BookID, audit AuditEntry) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE trade_split_doubts SET closed_at = ?, outcome = 'released' WHERE id = ? AND closed_at IS NULL`,
		audit.At.UnixMilli(), d.id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return cmp.Or(err, refuse(http.StatusConflict, "이미 끝난 의심입니다. 목록을 다시 읽으세요."))
	}
	if err := setMark(ctx, tx, d.symbol, m, at); err != nil {
		return err
	}
	for _, book := range books {
		if _, err := appendAudit(ctx, tx, book, audit); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SplitRoutes are the two things the bot may do, for the socket only the server's own account opens
// (cmd/server): GET /splits is the doubts and POST /splits/release a verdict that one is no split. Nothing
// else answers there.
func (a *API) SplitRoutes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /splits", a.getDoubts)
	mux.HandleFunc("POST /splits/release", a.postVerdict)
	mux.HandleFunc("/", http.NotFound)
	return mux
}

func (a *API) getDoubts(w http.ResponseWriter, r *http.Request) {
	if a.engine == nil {
		http.Error(w, "auto-trading is off", http.StatusServiceUnavailable)
		return
	}
	doubts, err := a.engine.Doubts(r.Context())
	if err != nil {
		answerRefusal(w, "read the doubts of splits", err)
		return
	}
	if a.Names != nil && len(doubts) > 0 {
		symbols := make([]string, len(doubts))
		for i, d := range doubts {
			symbols[i] = d.Symbol
		}
		names := a.Names(r.Context(), symbols)
		for i := range doubts {
			doubts[i].Name = names[doubts[i].Symbol]
		}
	}
	shared.WriteJSON(w, http.StatusOK, struct {
		Doubts []DoubtView `json:"doubts"`
	}{doubts})
}

func (a *API) postVerdict(w http.ResponseWriter, r *http.Request) {
	var v Verdict
	if !decodeUpTo(w, r, &v, 16<<10) {
		http.Error(w, "bad verdict", http.StatusBadRequest)
		return
	}
	if a.engine == nil {
		http.Error(w, "auto-trading is off", http.StatusServiceUnavailable)
		return
	}
	d, err := a.engine.NotASplit(r.Context(), v)
	if err != nil {
		answerRefusal(w, "end a doubt of a split", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, struct {
		Released DoubtView `json:"released"`
	}{d})
}

// answerRefusal answers err: a refusal in its own words, anything else as what failed.
func answerRefusal(w http.ResponseWriter, what string, err error) {
	var refused *releaseRefusal
	if errors.As(err, &refused) {
		http.Error(w, refused.text, refused.status)
		return
	}
	shared.InternalError(w, what, err)
}
