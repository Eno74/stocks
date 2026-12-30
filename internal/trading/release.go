package trading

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
	// Own are the broker's ids of orders the owner says to have placed in the app: they are not looked at
	// for the stuck one.
	Own       []string
	Reason    string
	Confirmed bool // the owner confirmed it on the page, with a reason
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
//
// short reports that the broker holds fewer shares than the ledger counts then, by sales the owner made in
// the app: nothing resumes before those are booked too (BookHandSale).
func (e *Engine) Release(ctx context.Context, r ReleaseRequest, at time.Time) (out Intent, short bool, err error) {
	if r.Actor.Kind != ActorWeb || !r.Confirmed {
		return Intent{}, false, refuse(http.StatusBadRequest, "소유자가 웹에서 사유를 적고 확인해야 풀 수 있습니다.")
	}
	if err := e.hold(ctx); err != nil {
		return Intent{}, false, err
	}
	defer func() { <-e.busy }()
	in, err := e.stuckIntent(ctx, r.IntentID)
	if err != nil {
		return Intent{}, false, err
	}
	if why := r.unfit(in); why != "" {
		return Intent{}, false, refuse(http.StatusBadRequest, "%s", why)
	}
	if err := e.connected(ctx); err != nil {
		return Intent{}, false, err
	}
	if r.FX != 0 {
		if err := e.checkRate(ctx, r.FX); err != nil {
			return Intent{}, false, err
		}
	}
	found, err := e.checkRelease(ctx, in, r, at)
	if err != nil {
		return Intent{}, false, err
	}
	ev := OrderEvent{IntentID: in.ID, At: at, Kind: EventCanceled, FilledQuantity: r.Filled, AvgPrice: r.AvgPrice, FX: r.FX,
		BrokerOrderID: found.id}
	if r.Filled == in.Quantity {
		ev.Kind = EventFilled
	}
	if r.Filled > 0 && in.Currency == "KRW" {
		ev.FX = 1
	}
	detail, err := json.Marshal(releaseDetail{Intent: in.ID, Sleeve: in.Sleeve, Symbol: in.Symbol, Side: in.Side, Currency: in.Currency,
		Quantity: in.Quantity, Filled: ev.FilledQuantity, AvgPrice: ev.AvgPrice, FX: ev.FX, Broker: e.name, BrokerOrderID: found.id, Parts: found.parts, Rest: found.rest,
		Own: found.own, Reason: r.Reason})
	if err != nil {
		return Intent{}, false, err
	}
	if err := e.ledger.release(ctx, ev, AuditEntry{At: at, Actor: r.Actor, Action: AuditRelease, Detail: detail}); err != nil {
		return Intent{}, false, err
	}
	// The next check compares the shares of a split symbol with the broker's again.
	e.splits.brokerAt = time.Time{}
	if found.short {
		e.reconciled.Store(false)
	}
	if err := e.measureSplit(ctx, in.Symbol, in.CreatedAt); err != nil {
		log.Printf("trading: the days since a split before a release: %v", err)
	}
	log.Printf("trading: intent %d released by the owner: %s", in.ID, ev.Kind)
	e.cfg.Alerts.released(in, ev, at)
	out, err = e.ledger.Intent(ctx, in.ID)
	return out, found.short, err
}

// stuckIntent is the intent id, a refusal unless it is stuck.
func (e *Engine) stuckIntent(ctx context.Context, id int64) (Intent, error) {
	in, err := e.ledger.Intent(ctx, id)
	switch {
	case errors.Is(err, sql.ErrNoRows) || err == nil && in.Broker != e.name:
		return Intent{}, refuse(http.StatusNotFound, "원장에 없는 주문입니다.")
	case err != nil:
		return Intent{}, err
	case in.State != StateStuck:
		return Intent{}, refuse(http.StatusConflict, "결과를 모르는 상태가 아닙니다. 이미 풀었거나 끝난 주문입니다.")
	}
	return in, nil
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
	Broker        Broker  `json:"broker"`
	BrokerOrderID string  `json:"brokerOrderId,omitempty"`
	// Parts are the orders the broker's went on as after a change in the app, as far as Filled counts them
	// whole (Ledger.ordersKnown), and Rest the one it counts in part, made larger than the bot's: what else it
	// sold is the owner's own sale (Engine.ordersSince). Own are the ones the owner said to be none of the bot's.
	Parts  []string   `json:"parts,omitempty"`
	Rest   *OrderPart `json:"rest,omitempty"`
	Own    []OwnOrder `json:"ownOrders,omitempty"`
	Reason string     `json:"reason"`
}

// OrderPart is Quantity of the shares the order ID at the broker filled.
type OrderPart struct {
	ID       string  `json:"id"`
	Quantity float64 `json:"quantity"`
}

// OwnOrder is an order at the broker the owner placed in the app, as the broker showed it.
type OwnOrder struct {
	ID       string  `json:"id"`
	At       int64   `json:"at"` // Unix ms
	Quantity float64 `json:"quantity"`
	Filled   float64 `json:"filled"`
	AvgPrice float64 `json:"avgPrice"`
}

// unfit is why r cannot be the outcome of in by the order's own terms, "" when it can: whole shares up
// to the order's and a rate for dollars only. Its price against the limit needs the broker's word on
// whether the order was changed (checkRelease).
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
	case in.Currency == "KRW" && r.FX != 0:
		return "원화 종목에는 환율을 적지 않습니다."
	case in.Currency == "USD" && !(r.FX > 0):
		return "달러 종목은 적용할 환율을 0보다 크게 적으세요."
	}
	return ""
}

// worse reports whether a fill of in at price is one its limit rules out: above it for a buy, below it for
// a sell. No exchange fills an order so; only one changed in the app since.
func worse(in Intent, price float64) bool {
	near := in.LimitPrice * 1e-9
	return in.LimitPrice > 0 && (in.Side == SideBuy && price > in.LimitPrice+near || in.Side == SideSell && price < in.LimitPrice-near)
}

// checkRate refuses a rate the owner wrote far from the latest one (releaseFXBand).
func (e *Engine) checkRate(ctx context.Context, fx float64) error {
	_, rate, _ := e.Seen()
	if !(rate > 0) {
		var err error
		if rate, err = e.cfg.USDKRW(ctx); err != nil || !(rate > 0) {
			log.Printf("trading: checking the owner's USD/KRW rate: %v", err)
			return refuse(http.StatusBadGateway, "지금 환율을 읽지 못해 적은 환율을 확인할 수 없습니다. 아무것도 바꾸지 않았습니다. 잠시 뒤 다시 하세요.")
		}
	}
	if math.Abs(fx/rate-1) > releaseFXBand {
		return refuse(http.StatusBadRequest, "적은 환율이 지금 환율(%s)과 10%% 넘게 다릅니다.", priceText(rate, "KRW"))
	}
	return nil
}

// brokerSide is what the broker says around a stuck intent: strays, its ended orders of the intent's symbol
// and side since it was written that the ledger does not know, with the intent's own when the ledger does (it
// was changed in the app then), the oldest first, and of the symbol the orders since the bot
// first held it, the ones the ledger knows, and the shares held.
type brokerSide struct {
	strays, orders []OrderStatus
	known          map[string]bool
	held           Holding
}

// askBroker reads in's brokerSide. An order of the symbol the ledger does not know that still stands is a
// refusal: it may be in's and fill later.
func (e *Engine) askBroker(ctx context.Context, in Intent, now time.Time) (s brokerSide, err error) {
	fills, err := e.ledger.fills(ctx, e.name)
	if err != nil {
		return s, err
	}
	written := in.CreatedAt.Add(-releaseSlack)
	from, _ := handFrom(fills, in.Symbol, now)
	if written.Before(from) {
		from = written
	}
	open, err := e.broker.OpenOrders(ctx)
	if err != nil {
		return s, unread("open orders", err)
	}
	if s.orders, err = e.ordersSince(ctx, in.Symbol, from); err != nil {
		return s, unread("orders", err)
	}
	if head := in.BrokerOrderID; head != "" && !slices.ContainsFunc(s.orders, func(o OrderStatus) bool { return o.ID == head }) {
		// The list may leave out an order that was replaced.
		o, err := e.broker.Order(ctx, head)
		if err == nil {
			s.orders = append(s.orders, o)
		} else if !errors.Is(err, ErrNoOrder) {
			return s, unread("an order", err)
		}
	}
	if s.known, err = e.knownOrders(ctx, open, s.orders); err != nil {
		return s, err
	}
	if sold, err := e.stopSold(ctx, in.Symbol, s.orders, s.known, true); err != nil {
		return s, err
	} else if sold {
		return s, refuse(http.StatusConflict, stopSoldText)
	}
	if s.held, err = e.heldNow(ctx, in.Symbol); err != nil {
		return s, unread("holdings", err)
	}
	if standing(in.Symbol, open, s.orders, s.known) {
		return s, refuse(http.StatusConflict, "이 종목의 주문이 증권사에 아직 서 있습니다. 증권사 앱에서 취소한 뒤 다시 하세요.")
	}
	if i := slices.IndexFunc(s.orders, func(o OrderStatus) bool { return o.ID == in.BrokerOrderID }); i >= 0 && !s.orders[i].OrderedAt.IsZero() {
		// What a changed order went on as came after it, and a stop's intent is written long after its order.
		written = s.orders[i].OrderedAt
	}
	for _, o := range s.orders {
		if (!s.known[o.ID] || o.ID == in.BrokerOrderID) && o.Side == in.Side && (o.OrderedAt.IsZero() || !o.OrderedAt.Before(written)) {
			s.strays = append(s.strays, o)
		}
	}
	slices.SortStableFunc(s.strays, func(a, b OrderStatus) int { return a.OrderedAt.Compare(b.OrderedAt) })
	return s, nil
}

// releaseMatch is what the broker says of a released intent's order: its id ("" when the broker shows
// none), the other orders it went on as (releaseDetail.Parts and Rest), the orders the owner took out, and whether
// the broker is short of shares the owner sold in the app.
type releaseMatch struct {
	id    string
	parts []string
	rest  *OrderPart
	own   []OwnOrder
	short bool
}

// checkRelease compares r with the broker: no order of in's symbol that the ledger does not know may
// stand, the orders that may be in's (releaseOutcomes), without the ones the owner says to be his own, must
// say the same, and the account must hold the shares the ledger will count with r booked
// (checkReleaseShares).
//
// It cannot tell an order the broker's lists leave out: a buy that filled then only makes the account
// hold more than the ledger, as shares of the owner's own do.
func (e *Engine) checkRelease(ctx context.Context, in Intent, r ReleaseRequest, now time.Time) (releaseMatch, error) {
	var m releaseMatch
	s, err := e.askBroker(ctx, in, now)
	if err != nil {
		return m, err
	}
	strays := slices.Clone(s.strays)
	for _, id := range r.Own {
		i := slices.IndexFunc(strays, func(o OrderStatus) bool { return o.ID == id && !s.known[id] })
		switch {
		case i >= 0:
			o := strays[i]
			own := OwnOrder{ID: o.ID, Quantity: o.Quantity, Filled: o.FilledQuantity, AvgPrice: o.AvgPrice}
			if at := soldAt(o); !at.IsZero() {
				own.At = at.UnixMilli()
			}
			m.own = append(m.own, own)
			strays = slices.Delete(strays, i, i+1)
		case s.known[id]:
			return m, refuse(http.StatusConflict, "직접 냈다고 고른 주문은 이미 원장의 다른 주문에 연결돼 있습니다.")
		case !slices.ContainsFunc(m.own, func(o OwnOrder) bool { return o.ID == id }):
			return m, refuse(http.StatusConflict, "직접 냈다고 고른 주문이 증권사의 이 종목 주문 내역에 없습니다. 목록을 다시 읽으세요.")
		}
	}
	outcomes := releaseOutcomes(in, strays)
	changed := len(outcomes) == 1 && outcomes[0].State == orderReplaced
	if r.Filled > 0 && !changed && worse(in, r.AvgPrice) {
		than := "높습니다"
		if in.Side == SideSell {
			than = "낮습니다"
		}
		return m, refuse(http.StatusBadRequest, "평균 체결가가 지정가(%s)보다 %s. 봇의 주문이 그렇게 체결될 수는 없습니다. 직접 낸 다른 주문이면 '체결 없음'으로 푸세요.",
			priceText(in.LimitPrice, in.Currency), than)
	}
	if m.id, err = matchRelease(in, r, outcomes); err != nil {
		return m, err
	}
	if changed {
		m.parts, m.rest = chainParts(strays, m.id, r.Filled)
	}
	m.short, err = e.checkReleaseShares(ctx, in, r, now, s, m)
	return m, err
}

// chainParts are the ids of the orders of a changed one, the oldest first, but its own id, that filled shares
// count whole, until they are filled, and the part of the next one they still count.
func chainParts(chain []OrderStatus, id string, filled float64) (whole []string, rest *OrderPart) {
	for _, o := range chain {
		if o.part {
			continue
		}
		if o.FilledQuantity > filled {
			if filled > 0 && o.ID != id {
				rest = &OrderPart{o.ID, filled}
			}
			break
		}
		if filled -= o.FilledQuantity; o.ID != id {
			whole = append(whole, o.ID)
		}
	}
	return whole, rest
}

// checkReleaseShares compares what the account holds of in's symbol with the shares the ledger will count
// once r is booked and the splits since are taken (shareBook): at least as many, the rule of compare, once
// the sales the owner made in the app are booked too. short reports that some are: BookHandSale books
// them after. A difference a split explains is refused. The one let through is a split the release itself
// brings in: the ledger held none of the symbol before, so nothing would ever book it.
func (e *Engine) checkReleaseShares(ctx context.Context, in Intent, r ReleaseRequest, now time.Time, s brokerSide, m releaseMatch) (short bool, err error) {
	fills, err := e.ledger.fills(ctx, e.name)
	if err != nil {
		return false, err
	}
	// Some of it may be booked: what filled before the owner changed the order.
	more, amount := r.Filled, r.Filled*r.AvgPrice
	for _, f := range fills {
		if f.intentID == in.ID {
			more, amount = more-f.quantity, amount-f.quantity*f.price
		}
	}
	if more < 0 {
		return false, refuse(http.StatusConflict, "체결 수량이 이미 원장에 적힌 이 주문의 체결보다 적습니다. 정정하기 전에 체결된 것까지 합쳐 적으세요.")
	}
	var filled []fill
	if more > 0 {
		_, usdkrw, _ := e.Seen()
		filled = append(filled, fill{sleeve: in.Sleeve, symbol: in.Symbol, currency: in.Currency, side: in.Side, quantity: more,
			price: amount / more, fx: wonPer(in.Currency, usdkrw), at: now, day: tradingDay(in.CreatedAt), placed: afterRead(in.CreatedAt),
			order: m.id, ordered: in.CreatedAt, late: soldLate(in)})
	}
	b, err := e.shareBook(ctx, now, in.Symbol, in.Market, in.Currency, tradingDay(in.CreatedAt), filled, s.orders)
	if err != nil || len(b.fills) == 0 {
		return false, err
	}
	if len(b.splits) > len(b.booked) {
		before := b
		before.splits = b.booked
		if shares, _ := before.count(); shares == s.held.Quantity {
			return false, nil
		}
	}
	need, local := b.count()
	if short = s.held.Quantity < need; short {
		sales := slices.DeleteFunc(handSales(s.orders, s.known), func(o OrderStatus) bool {
			return o.ID == m.id || slices.Contains(m.parts, o.ID)
		})
		for i := range sales {
			if m.rest != nil && sales[i].ID == m.rest.ID {
				sales[i].FilledQuantity -= m.rest.Quantity
			}
		}
		b = b.sold(sales, s.held.Quantity)
		need, local = b.count()
	}
	switch {
	case splitExplains(now, in.Symbol, need, local, s.held, b.fills, b.splits, 0):
		return false, refuse(http.StatusConflict, "적은 대로면 이 종목은 %s인데 증권사 보유는 %s로, 액면분할·병합만큼 다릅니다. 수량이 맞은 뒤 다시 하세요.",
			sharesText(need), sharesText(s.held.Quantity))
	case s.held.Quantity < need:
		return false, refuse(http.StatusConflict, "적은 대로면 이 종목을 %s 이상 들고 있어야 하는데 증권사 보유는 %s입니다. 체결 수량을 다시 확인하세요.",
			sharesText(need), sharesText(s.held.Quantity))
	}
	return short, nil
}

// releaseOutcomes are the ended orders of strays (brokerSide) that may be in's: those of its shares whose
// fills its limit allows (worse). One of its shares that was replaced in the app, or the one the ledger knows
// to be in's, went on as another order, maybe of other shares at another price, so the strays then count
// together as one, in the state replaced and up to in's shares.
//
// Its price is of those shares: the ones that filled first.
func releaseOutcomes(in Intent, strays []OrderStatus) []OrderStatus {
	var out []OrderStatus
	whole := OrderStatus{ID: in.BrokerOrderID, Quantity: in.Quantity, State: orderReplaced}
	amount := 0.0
	for _, o := range strays {
		if o.part {
			continue // the rest of another released one is the owner's own
		}
		q := min(o.FilledQuantity, in.Quantity-whole.FilledQuantity)
		whole.FilledQuantity += q
		amount += q * o.AvgPrice
		switch {
		case o.Quantity != in.Quantity:
		case o.State == orderReplaced:
			whole.ID = cmp.Or(whole.ID, o.ID)
		case o.FilledQuantity == 0 || !worse(in, o.AvgPrice):
			out = append(out, o)
		}
	}
	if whole.ID == "" {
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
		return "", refuse(http.StatusConflict, "적은 내용이 증권사 주문 내역과 다릅니다. 증권사에는 '%s'(으)로 나옵니다. 직접 낸 다른 주문이면 목록에서 고르고 다시 하세요.",
			strings.Join(shown, "' 또는 '"))
	case r.Filled > 0:
		return "", refuse(http.StatusConflict, "증권사 주문 내역에 이 주문이 없습니다. 접수되지 않았다면 '체결 없음'으로 푸세요.")
	}
	return "", nil
}

// ReleaseOrder is an order at the broker of a stuck intent's symbol and side that the ledger does not know, or
// the intent's own before the owner changed it. Maybe reports that the owner may name it his own; Why is why
// not otherwise: bot is the intent's.
type ReleaseOrder struct {
	Order OrderStatus
	Maybe bool
	Why   string
}

// ReleaseOrders are the orders the owner chooses his own from before he releases the stuck intent id, the
// oldest first. It changes nothing.
func (e *Engine) ReleaseOrders(ctx context.Context, id int64, at time.Time) ([]ReleaseOrder, error) {
	if err := e.hold(ctx); err != nil {
		return nil, err
	}
	defer func() { <-e.busy }()
	in, err := e.stuckIntent(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := e.connected(ctx); err != nil {
		return nil, err
	}
	s, err := e.askBroker(ctx, in, at)
	if err != nil {
		return nil, err
	}
	outcomes := releaseOutcomes(in, s.strays)
	changed := len(outcomes) == 1 && outcomes[0].State == orderReplaced
	out := []ReleaseOrder{}
	for _, o := range s.strays {
		v := ReleaseOrder{Order: o}
		switch {
		case o.ID == in.BrokerOrderID:
			v.Why = "bot"
		case o.part:
			v.Why = "quantity"
		case changed || slices.ContainsFunc(outcomes, func(x OrderStatus) bool { return x.ID == o.ID }):
			v.Maybe = true
		case o.Quantity != in.Quantity:
			v.Why = "quantity"
		default:
			v.Why = "price"
		}
		out = append(out, v)
	}
	slices.SortStableFunc(out, func(a, b ReleaseOrder) int { return soldAt(a.Order).Compare(soldAt(b.Order)) })
	return out, nil
}

// wentOn are the orders a released one that was changed in the app went on as.
func (d releaseDetail) wentOn() []string {
	if d.Rest == nil {
		return d.Parts
	}
	return append(slices.Clip(d.Parts), d.Rest.ID)
}

// changedOrders reads the releases of broker's orders that were changed in the app (releaseDetail.wentOn).
func (l *Ledger) changedOrders(ctx context.Context, broker Broker) ([]releaseDetail, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT detail FROM trading_audit WHERE book = ? AND action = 'release'
		AND json_extract(detail, '$.broker') = ? AND (json_extract(detail, '$.parts') IS NOT NULL OR json_extract(detail, '$.rest') IS NOT NULL)`,
		l.book, broker)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []releaseDetail
	for rows.Next() {
		var detail []byte
		var d releaseDetail
		if err := rows.Scan(&detail); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(detail, &d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// afterRead is when the fills of a released order written at ordered take their place among the ledger's:
// right after the fills the check that wrote it had read, which are of the same millisecond.
func afterRead(ordered time.Time) time.Time { return ordered.Add(time.Millisecond) }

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
