package trading

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Releasing a stuck intent (docs/trading.md 7 '결과를 모르는 주문 풀기'). Toss shows no client order id with
// an order, so the engine cannot tell for certain which order at the broker is the one whose answer was
// lost: the owner reads it in the broker's app and writes down what became of it. Before the ledger takes
// that, it is compared with the broker's open orders, its orders of the symbol since the intent and its
// holdings, and one that contradicts them, or a broker that does not answer, releases nothing.
//
// The fills are booked at the time of the release, as every fill is when the engine learns of it: its
// profit counts on that day and no row of an earlier day changes. Their shares are those of the trading
// day the order went out (Ledger.fills), so a split since then changes them as it does any others, and the
// owner writes the shares and the price of the order as the broker lists it.

const (
	// releaseSlack is how much before its intent an order may be by the broker's clock, which may run
	// behind and tells whole seconds.
	releaseSlack = time.Minute
	// releaseFXBand is how far the exchange rate the owner writes may be from the latest one, as a
	// fraction of it: a slip of a digit would stay in the ledger for good.
	releaseFXBand = 0.1
)

// ReleaseRequest is what became of a stuck intent's order, as the owner read it in the broker's app.
type ReleaseRequest struct {
	Actor    Actor
	IntentID int64
	// Filled is the shares that filled: 0 when the order was never placed, or ended without a fill. The
	// rest of the order must have ended.
	Filled float64
	// AvgPrice is their average price in the intent's currency and FX the won per dollar to book a dollar
	// fill at, 0 for a won one; both 0 without a fill.
	AvgPrice, FX float64
	Reason       string
	Confirmed    bool // the owner confirmed it on the page, with a reason
}

// releaseRefusal is why a release was refused, in the owner's language as the page shows it: only the
// server knows what it compared. status is its HTTP status.
type releaseRefusal struct {
	status int
	text   string
}

func (r *releaseRefusal) Error() string { return "trading: not released: " + r.text }

func refuse(status int, format string, args ...any) error {
	return &releaseRefusal{status, fmt.Sprintf(format, args...)}
}

func sharesText(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) + "주" }

// Release ends a stuck intent with the outcome the owner wrote down, after checking it against the
// intent's terms and the broker (checkRelease), and returns the intent after. The event, the intent's
// state and the audit row are one transaction. The halt state stays, and nothing is sent. It waits for a
// tick in progress, and an intent that is not stuck (any more) is refused, so one outcome is booked
// whatever number of requests ask for it. A refusal is a *releaseRefusal. at is the time of the request.
func (e *Engine) Release(ctx context.Context, r ReleaseRequest, at time.Time) (Intent, error) {
	if r.Actor.Kind != ActorWeb || !r.Confirmed {
		return Intent{}, refuse(http.StatusBadRequest, "소유자가 웹에서 사유를 적고 확인해야 풀 수 있습니다.")
	}
	if err := e.hold(ctx); err != nil {
		return Intent{}, err
	}
	defer func() { <-e.busy }()
	in, err := e.ledger.Intent(ctx, r.IntentID)
	switch {
	case errors.Is(err, sql.ErrNoRows) || err == nil && in.Broker != e.name:
		return Intent{}, refuse(http.StatusNotFound, "원장에 없는 주문입니다.")
	case err != nil:
		return Intent{}, err
	case in.State != StateStuck:
		return Intent{}, refuse(http.StatusConflict, "결과를 모르는 상태가 아닙니다. 이미 풀었거나 끝난 주문입니다.")
	}
	if why := r.unfit(in); why != "" {
		return Intent{}, refuse(http.StatusBadRequest, "%s", why)
	}
	st, err := e.ledger.State(ctx)
	if err != nil {
		return Intent{}, err
	}
	if e.broker == nil || st.Mode.rank() < e.mode.rank() {
		return Intent{}, refuse(http.StatusConflict, "아직 증권사에 연결하지 않아 확인할 수 없습니다. 서버의 첫 확인이 끝난 뒤 다시 하세요.")
	}
	if err := e.checkReleaseFX(ctx, in, r); err != nil {
		return Intent{}, err
	}
	orderID, err := e.checkRelease(ctx, in, r, at)
	if err != nil {
		return Intent{}, err
	}
	ev := OrderEvent{IntentID: in.ID, At: at, Kind: EventCanceled, FilledQuantity: r.Filled, AvgPrice: r.AvgPrice, FX: r.FX,
		BrokerOrderID: orderID}
	if r.Filled == in.Quantity {
		ev.Kind = EventFilled
	}
	if r.Filled > 0 && in.Currency == "KRW" {
		ev.FX = 1
	}
	detail, err := json.Marshal(releaseDetail{Intent: in.ID, Sleeve: in.Sleeve, Symbol: in.Symbol, Side: in.Side, Currency: in.Currency,
		Quantity: in.Quantity, Filled: ev.FilledQuantity, AvgPrice: ev.AvgPrice, FX: ev.FX, BrokerOrderID: orderID, Reason: r.Reason})
	if err != nil {
		return Intent{}, err
	}
	if err := e.ledger.release(ctx, ev, AuditEntry{At: at, Actor: r.Actor, Action: AuditRelease, Detail: detail}); err != nil {
		return Intent{}, err
	}
	// The next check compares the shares of a split symbol with the broker's again.
	e.splits.brokerAt = time.Time{}
	log.Printf("trading: intent %d released by the owner: %s", in.ID, ev.Kind)
	e.cfg.Alerts.released(in, ev, at)
	return e.ledger.Intent(ctx, in.ID)
}

// releaseDetail is the detail of a release's audit row: the intent and the outcome the owner wrote down.
type releaseDetail struct {
	Intent        int64   `json:"intent"`
	Sleeve        string  `json:"sleeve"`
	Symbol        string  `json:"symbol"`
	Side          string  `json:"side"`
	Currency      string  `json:"currency"`
	Quantity      float64 `json:"quantity"`
	Filled        float64 `json:"filled"`
	AvgPrice      float64 `json:"avgPrice,omitempty"`
	FX            float64 `json:"fx,omitempty"`
	BrokerOrderID string  `json:"brokerOrderId,omitempty"`
	Reason        string  `json:"reason"`
}

// unfit is why r cannot be the outcome of in by the order's own terms, "" when it can: whole shares up
// to the order's, a price no worse than its limit, and a rate for dollars only.
func (r ReleaseRequest) unfit(in Intent) string {
	switch {
	case r.Filled < 0 || r.Filled != math.Trunc(r.Filled):
		return "체결 수량은 0 이상의 정수로 적으세요."
	case r.Filled > in.Quantity:
		return fmt.Sprintf("체결 수량이 주문 수량(%s)보다 많습니다.", sharesText(in.Quantity))
	case r.Filled == 0 && (r.AvgPrice != 0 || r.FX != 0):
		return "체결이 없으면 가격과 환율을 적지 않습니다."
	case r.Filled == 0:
		return ""
	case !(r.AvgPrice > 0):
		return "평균 체결가는 0보다 커야 합니다."
	case in.LimitPrice > 0 && in.Side == SideBuy && r.AvgPrice > in.LimitPrice:
		return fmt.Sprintf("매수 평균 체결가가 지정가(%s)보다 높습니다.", priceText(in.LimitPrice, in.Currency))
	case in.LimitPrice > 0 && in.Side == SideSell && r.AvgPrice < in.LimitPrice:
		return fmt.Sprintf("매도 평균 체결가가 지정가(%s)보다 낮습니다.", priceText(in.LimitPrice, in.Currency))
	case in.Currency == "KRW" && r.FX != 0:
		return "원화 종목에는 환율을 적지 않습니다."
	case in.Currency == "USD" && !(r.FX > 0):
		return "달러 종목은 적용할 환율을 0보다 크게 적으세요."
	}
	return ""
}

// checkReleaseFX refuses a rate far from the latest one (releaseFXBand).
func (e *Engine) checkReleaseFX(ctx context.Context, in Intent, r ReleaseRequest) error {
	if r.FX == 0 {
		return nil
	}
	_, rate, _ := e.Seen()
	if !(rate > 0) {
		var err error
		if rate, err = e.cfg.USDKRW(ctx); err != nil || !(rate > 0) {
			log.Printf("trading: releasing intent %d: the USD/KRW rate: %v", in.ID, err)
			return refuse(http.StatusBadGateway, "지금 환율을 읽지 못해 적은 환율을 확인할 수 없습니다. 풀지 않았습니다. 잠시 뒤 다시 하세요.")
		}
	}
	if math.Abs(r.FX/rate-1) > releaseFXBand {
		return refuse(http.StatusBadRequest, "적은 환율이 지금 환율(%s)과 10%% 넘게 다릅니다.", priceText(rate, "KRW"))
	}
	return nil
}

// checkRelease compares r with the broker: no order of in's symbol that the ledger does not know may
// stand, the orders of in's side and shares since it was written must say the same (releaseOutcomes),
// and the account must hold the shares the ledger will count with r booked (checkReleaseShares). It
// returns the broker's id of in's order, "" when the broker shows none.
//
// It cannot tell an order the broker's lists leave out: a buy that filled then only makes the account
// hold more than the ledger, as shares of the owner's own do.
func (e *Engine) checkRelease(ctx context.Context, in Intent, r ReleaseRequest, now time.Time) (string, error) {
	unread := func(what string, err error) error {
		log.Printf("trading: releasing intent %d: %s: %v", in.ID, what, err)
		return refuse(http.StatusBadGateway, "증권사에서 주문과 보유를 읽지 못해 적은 내용을 확인할 수 없습니다. 풀지 않았습니다. 잠시 뒤 다시 하세요.")
	}
	open, err := e.broker.OpenOrders(ctx)
	if err != nil {
		return "", unread("open orders", err)
	}
	since, err := e.broker.OrdersSince(ctx, in.Symbol, in.CreatedAt.Add(-releaseSlack))
	if err != nil {
		return "", unread("orders", err)
	}
	holdings, err := e.broker.Holdings(ctx)
	if err != nil {
		return "", unread("holdings", err)
	}

	var ids []string
	for _, o := range open {
		ids = append(ids, o.ID)
	}
	for _, o := range since {
		ids = append(ids, o.ID)
	}
	known, err := e.ledger.ordersKnown(ctx, e.name, ids)
	if err != nil {
		return "", err
	}
	var strays []OrderStatus // of in's side
	for _, o := range since {
		if o.State == OrderOpen {
			open = append(open, o)
		}
		if !known[o.ID] && o.Side == in.Side {
			strays = append(strays, o)
		}
	}
	for _, o := range open {
		if o.Symbol == in.Symbol && !known[o.ID] {
			return "", refuse(http.StatusConflict, "이 종목의 주문이 증권사에 아직 서 있습니다. 증권사 앱에서 취소한 뒤 다시 하세요.")
		}
	}
	orderID, err := matchRelease(in, r, releaseOutcomes(in, strays))
	if err != nil {
		return "", err
	}

	var held Holding
	for _, h := range holdings {
		if h.Symbol == in.Symbol {
			held = h
		}
	}
	return orderID, e.checkReleaseShares(ctx, in, r, now, since, held)
}

// checkReleaseShares compares held, what the account holds of in's symbol, with the shares the ledger will
// count once r is booked and the splits since are taken: at least as many, the rule of compare. since are
// the broker's orders of the symbol. While a split of the symbol is in doubt, judged with r's fill as the
// checks after the release would (watchSplits), or explains a difference between the two, the shares
// tell nothing and r is refused. The one difference let through is a split the release itself brings in:
// the ledger held none of the symbol before, so nothing would ever book it.
func (e *Engine) checkReleaseShares(ctx context.Context, in Intent, r ReleaseRequest, now time.Time, since []OrderStatus, held Holding) error {
	all, err := e.ledger.fills(ctx, e.name)
	if err != nil {
		return err
	}
	var fills []fill
	for _, f := range all {
		if f.symbol == in.Symbol {
			fills = append(fills, f)
		}
	}
	quotes, usdkrw, seenAt := e.Seen()
	add := func(sleeve, side string, quantity, price float64, day string) {
		if quantity > 0 {
			fills = append(fills, fill{sleeve: sleeve, symbol: in.Symbol, currency: in.Currency, side: side, quantity: quantity, price: price,
				fx: wonPer(in.Currency, usdkrw), at: now, day: day})
		}
	}
	ordered, today := tradingDay(in.CreatedAt), tradingDay(now)
	add(in.Sleeve, in.Side, r.Filled, r.AvgPrice, ordered)
	// The order of a triggered stop waits for the symbol to be released before it is booked: what it sold
	// is gone from the account and not from the ledger yet.
	stops, err := e.ledger.openStops(ctx, e.name)
	if err != nil {
		return err
	}
	for _, s := range stops {
		for _, o := range since {
			if s.OrderID == "" || s.OrderID != o.ID {
				continue
			}
			day := today
			if !o.OrderedAt.IsZero() {
				day = tradingDay(o.OrderedAt)
			}
			add(s.Sleeve, SideSell, o.FilledQuantity, o.AvgPrice, day)
		}
	}
	if len(fills) == 0 {
		return nil
	}

	booked, err := readSplits(ctx, e.ledger.db)
	if err != nil {
		return err
	}
	booked = slices.DeleteFunc(booked, func(s BookedSplit) bool { return s.Symbol != in.Symbol })
	count := func(splits []BookedSplit) map[string]*positions {
		return replay(fills, nil, splitsBySymbol(splits, allDays))
	}
	c := &splitCheck{now: now, today: today, symbol: in.Symbol, market: in.Market, fx: wonPer(in.Currency, usdkrw), fills: fills,
		booked: booked, held: heldBy(count(booked), in.Symbol)}
	c.quote, c.quoted = quotes[in.Symbol]
	raw, doubted := e.splits.raw[in.Symbol]
	if doubted {
		c.quote = raw
	}
	c.quoted = c.quoted && c.quote.Price > 0
	if ordered < today && (!c.quoted || tradingDay(seenAt) != today) {
		return refuse(http.StatusBadGateway, "오늘 시세를 읽지 못해 주문한 날 뒤로 액면분할·병합이 있었는지 알 수 없습니다. 풀지 않았습니다. 시세가 돌아온 뒤 다시 하세요.")
	}
	if e.cfg.Splits != nil {
		if c.stored, err = e.cfg.Splits(ctx, []string{in.Symbol}, fills[0].day); err != nil {
			log.Printf("trading: releasing intent %d: stored splits: %v", in.ID, err)
			return refuse(http.StatusBadGateway, "액면분할·병합 자료를 읽지 못해 보유 수량을 확인할 수 없습니다. 풀지 않았습니다. 잠시 뒤 다시 하세요.")
		}
	}
	hold, err := e.judge(ctx, c)
	if err != nil {
		return err
	}
	if len(c.accepts) == 0 && hold == "" {
		_, jumped, err := e.jumped(ctx, c, doubted)
		// What it found out holds with r's fill only.
		delete(e.splits.settled, in.Symbol)
		if err != nil {
			return err
		}
		if jumped {
			hold = splitMissing
		}
	}
	counted := slices.DeleteFunc(slices.Clone(booked), func(b BookedSplit) bool {
		return slices.ContainsFunc(c.accepts, func(a BookedSplit) bool { return a.Date == b.Date })
	})
	counted = append(counted, c.accepts...)
	slices.SortStableFunc(counted, func(a, b BookedSplit) int { return strings.Compare(a.Effective, b.Effective) })
	need, local := 0.0, 0.0
	for _, p := range count(counted) {
		need += p.held(in.Symbol)
		if l := p.lots[in.Symbol]; l != nil {
			local += l.local
		}
		if p.oversold[in.Symbol] {
			hold = splitMismatch
		}
	}
	if hold != "" {
		return refuse(http.StatusConflict, "이 종목은 액면분할·병합이 있었는지 확인하는 중이라 보유 수량을 맞춰 볼 수 없습니다. 확인이 끝나면 다시 하세요.")
	}
	if len(c.accepts) > 0 && held.Quantity == heldBy(count(booked), in.Symbol) {
		return nil
	}
	switch {
	case splitExplains(now, in.Symbol, need, local, held, fills, counted, 0):
		return refuse(http.StatusConflict, "적은 대로면 이 종목은 %s인데 증권사 보유는 %s로, 액면분할·병합만큼 다릅니다. 수량이 맞은 뒤 다시 하세요.",
			sharesText(need), sharesText(held.Quantity))
	case held.Quantity < need:
		return refuse(http.StatusConflict, "적은 대로면 이 종목을 %s 이상 들고 있어야 하는데 증권사 보유는 %s입니다. 체결 수량을 다시 확인하세요.",
			sharesText(need), sharesText(held.Quantity))
	}
	return nil
}

// releaseOutcomes are the ended orders of strays, the broker's orders of in's symbol and side the ledger
// does not know, that may be in's: those of its shares. One of them that was replaced in the app went on
// as another order, maybe of other shares, so the strays then count together as one.
func releaseOutcomes(in Intent, strays []OrderStatus) []OrderStatus {
	var out []OrderStatus
	var whole OrderStatus
	amount, replaced := 0.0, false
	for _, o := range strays {
		whole.FilledQuantity += o.FilledQuantity
		amount += o.FilledQuantity * o.AvgPrice
		if o.Quantity != in.Quantity {
			continue
		}
		if o.State == orderReplaced {
			replaced, whole.ID = true, o.ID
		}
		out = append(out, o)
	}
	if !replaced {
		return out
	}
	if whole.FilledQuantity > 0 {
		whole.AvgPrice = amount / whole.FilledQuantity
	}
	return []OrderStatus{whole}
}

// matchRelease is the id of the outcome r tells, among outcomes: its shares, at its price as an app
// rounds it (a won or a cent). An order that was never placed is in no outcome (""); a fill has to be.
func matchRelease(in Intent, r ReleaseRequest, outcomes []OrderStatus) (string, error) {
	rounding := 1.0
	if in.Currency == "USD" {
		rounding = 0.01
	}
	var shown []string
	for _, o := range outcomes {
		if o.FilledQuantity == r.Filled && (r.Filled == 0 || math.Abs(o.AvgPrice-r.AvgPrice) <= rounding+1e-9) {
			return o.ID, nil
		}
		text := "체결 없음"
		if o.FilledQuantity > 0 {
			text = sharesText(o.FilledQuantity) + " 체결, 평균 " + priceText(o.AvgPrice, in.Currency)
		}
		shown = append(shown, text)
	}
	switch {
	case len(outcomes) > 0:
		return "", refuse(http.StatusConflict, "적은 내용이 증권사 주문 내역과 다릅니다. 증권사에는 '%s'(으)로 나옵니다.", strings.Join(shown, "' 또는 '"))
	case r.Filled > 0:
		return "", refuse(http.StatusConflict, "증권사 주문 내역에 이 주문이 없습니다. 접수되지 않았다면 '체결 없음'으로 푸세요.")
	}
	return "", nil
}

// release books ev, the outcome of a stuck intent, with its audit row in one transaction. An intent that
// is not stuck is ErrTransition.
func (l *Ledger) release(ctx context.Context, ev OrderEvent, audit AuditEntry) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var state IntentState
	if err := tx.QueryRowContext(ctx, `SELECT state FROM trade_intents WHERE book = ? AND id = ?`, l.book, ev.IntentID).Scan(&state); err != nil {
		return err
	}
	if state != StateStuck {
		return fmt.Errorf("%w: a release after %s", ErrTransition, state)
	}
	if _, err := appendEvent(ctx, tx, l.book, ev); err != nil {
		return err
	}
	if _, err := appendAudit(ctx, tx, l.book, audit); err != nil {
		return err
	}
	return tx.Commit()
}
