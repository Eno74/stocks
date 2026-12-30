package trading

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"
)

// Shares the owner sold in the broker's app (docs/trading.md 8 '앱에서 판 주식'). The bot placed no order
// for them, so the ledger still counts them, the broker holds fewer and nothing resumes. The owner picks the
// sale among the broker's orders the ledger does not know and it is booked as that: an intent of its own,
// marked by RiskVerdict.Hand, with one fill at the time of the sale. Only the broker's record of the sale is
// booked, never more of it than the broker is short of, and each order once.

const (
	// handReach is how far back a sale is looked for.
	handReach = 90 * 24 * time.Hour
	// handAgain is how long after a sale was booked a server that starts measures its days anew: the one
	// that booked it may have ended before it did.
	handAgain = 7 * 24 * time.Hour
)

// HandRecord marks, in the risk verdict kept with an intent, a sale the owner made in the app: OrderID is
// the broker's order and Filled what all of it sold; the intent has the part of one sleeve. Placed is when
// it takes its place among the ledger's fills (Unix ms), 0 for the time of the sale: the bot's fill it sold
// may have been booked after it (shareBook.places).
type HandRecord struct {
	OrderID string  `json:"orderId"`
	Filled  float64 `json:"filled"`
	Placed  int64   `json:"placed,omitempty"`
}

// HandPart is what a sale takes from one sleeve, in the shares of the day of the sale.
type HandPart struct {
	Sleeve   string  `json:"sleeve"`
	Quantity float64 `json:"quantity"`
}

// handSold reports whether in is a sale the owner made in the app, no order of the bot's.
func handSold(in Intent) bool {
	var v struct{ Hand *HandRecord }
	return json.Unmarshal(in.Risk, &v) == nil && v.Hand != nil
}

// inOrder is fills, in the order they were booked, with the owner's own sales, which were booked later, at
// the time they were placed at: before the fills of the symbol after it.
func inOrder(fills []fill) []fill {
	if !slices.ContainsFunc(fills, func(f fill) bool { return f.hand }) {
		return fills
	}
	var out, hands []fill
	for _, f := range fills {
		if f.hand {
			hands = append(hands, f)
		} else {
			out = append(out, f)
		}
	}
	slices.SortStableFunc(hands, func(a, b fill) int { return a.placed.Compare(b.placed) })
	for _, h := range hands {
		i := slices.IndexFunc(out, func(f fill) bool { return f.symbol == h.symbol && f.placed.After(h.placed) })
		if i < 0 {
			i = len(out)
		}
		out = slices.Insert(out, i, h)
	}
	return out
}

// soldAt is when the ended order o filled, or was ordered when the broker does not say; zero for neither.
func soldAt(o OrderStatus) time.Time {
	if !o.FilledAt.IsZero() {
		return o.FilledAt
	}
	return o.OrderedAt
}

// handSales are the sales among orders, the broker's of one symbol, that are the owner's own as far as the
// ledger knows: ended with shares sold, and in none of known. The oldest is first.
func handSales(orders []OrderStatus, known map[string]bool) []OrderStatus {
	var out []OrderStatus
	for _, o := range orders {
		if o.Side == SideSell && o.State != OrderOpen && o.FilledQuantity > 0 && o.AvgPrice > 0 && !known[o.ID] && !soldAt(o).IsZero() {
			out = append(out, o)
		}
	}
	slices.SortStableFunc(out, func(a, b OrderStatus) int { return soldAt(a).Compare(soldAt(b)) })
	return out
}

// handFrom is since when the sales of symbol matter: from the order of its first fill in the ledger on (the
// fill may have been booked long after), within handReach. ok is false for a symbol the ledger never held.
func handFrom(fills []fill, symbol string, now time.Time) (from time.Time, ok bool) {
	from = now
	for _, f := range fills {
		if f.symbol == symbol && f.ordered.Before(from) {
			from, ok = f.ordered, true
		}
	}
	if reach := now.Add(-handReach); from.Before(reach) {
		from = reach
	}
	return from.Add(-releaseSlack), ok
}

// shareBook is what the ledger counts of one symbol: its fills, with ones not booked yet, and its splits,
// with the ones the next check will book for them. filledAt is when the broker says its orders filled last.
type shareBook struct {
	symbol, currency string
	fills            []fill
	booked, splits   []BookedSplit
	filledAt         map[string]time.Time
}

// replay is the sleeves' positions once more is booked too.
func (b shareBook) replay(more ...fill) map[string]*positions {
	return replay(inOrder(slices.Concat(b.fills, more)), nil, splitsBySymbol(b.splits, allDays))
}

// count is the shares all sleeves hold and what they cost in the symbol's currency.
func (b shareBook) count() (shares, local float64) {
	for _, p := range b.replay() {
		if l := p.lots[b.symbol]; l != nil {
			shares += l.qty
			local += l.local
		}
	}
	return shares, local
}

// holders are the sleeves that hold shares now, the one with the most first and by name among equals: the
// order a sale of the owner's comes off them.
func (b shareBook) holders() []HandPart {
	var out []HandPart
	for sleeve, p := range b.replay() {
		if q := p.held(b.symbol); q > 0 {
			out = append(out, HandPart{sleeve, q})
		}
	}
	mostFirst(out)
	return out
}

// mostFirst sorts what sleeves hold of a symbol: the one with the most first, by name among equals.
func mostFirst(parts []HandPart) {
	slices.SortFunc(parts, func(x, y HandPart) int {
		return cmp.Or(cmp.Compare(y.Quantity, x.Quantity), strings.Compare(x.Sleeve, y.Sleeve))
	})
}

// handFill is part, a part of the owner's sale o placed at placed, as the ledger counts it.
func (b shareBook) handFill(o OrderStatus, part HandPart, placed time.Time) fill {
	at := soldAt(o)
	return fill{sleeve: part.Sleeve, symbol: b.symbol, currency: b.currency, side: SideSell, quantity: part.Quantity, price: o.AvgPrice,
		fx: 1, at: at, day: tradingDay(at), placed: placed, order: o.ID, ordered: at, hand: true}
}

// places are the times the owner's sale o may take its place at among the ledger's fills. The ledger has
// those of the bot when it read them, after the sale when the server was down or read them late, so a sale
// goes after the ones that filled before it: as far as the broker times them, and orders end with their
// trading day. The second time is for an order that filled in parts, or that the broker does not time: after
// every fill of an order that was out when the owner sold.
func (b shareBook) places(o OrderStatus) []time.Time {
	at := soldAt(o)
	day := tradingDay(at)
	bots := slices.DeleteFunc(slices.Clone(b.fills), func(f fill) bool { return f.hand })
	filled, out := 0, 0
	for i, f := range bots {
		when := f.placed
		if t := b.filledAt[f.order]; !t.IsZero() && t.Before(f.at) {
			when = t
		}
		if !when.After(at) || f.day < day {
			filled = i + 1
		}
		if !f.ordered.After(at) {
			out = i + 1
		}
	}
	// after is the time nearest to the sale that inOrder puts behind the first n fills.
	after := func(n int) time.Time {
		t := at
		if n < len(bots) && !bots[n].placed.After(t) {
			t = bots[n].placed.Add(-time.Millisecond)
		}
		if n > 0 && bots[n-1].placed.After(t) {
			t = bots[n-1].placed
		}
		return t
	}
	if out <= filled {
		return []time.Time{after(filled)}
	}
	return []time.Time{after(filled), after(out)}
}

// take is what the owner's sale o takes from each sleeve and the time it is placed at (places): the later
// one, and shares the bot sold after them (spill), only when more of it is explained so.
func (b shareBook) take(o OrderStatus, held float64) (parts []HandPart, placed time.Time) {
	most := 0.0
	for _, resold := range []bool{false, true} {
		for _, at := range b.places(o) {
			sum := 0.0
			got := b.takeAt(o, at, held, resold)
			for _, p := range got {
				sum += p.Quantity
			}
			if placed.IsZero() || sum > most+1e-9 {
				parts, placed, most = got, at, sum
			}
		}
	}
	return parts, placed
}

// takeAt is what the owner's sale o placed at at takes from each sleeve (holders' order): as much of it as
// leaves the ledger with no fewer shares than held, the broker's, and no sale of the bot's since with more
// shares than its sleeve held, or with resold than all held. b has no sleeve oversold.
func (b shareBook) takeAt(o OrderStatus, at time.Time, held float64, resold bool) []HandPart {
	const near = 1e-9
	var parts []HandPart
	var taken []fill
	left := o.FilledQuantity
	before := b.replay()
	from := b.holders()
	if resold {
		// A sleeve that holds nothing now held them when the owner sold: the bot sold them again since.
		for _, sleeve := range allSleeves(before) {
			if before[sleeve].held(b.symbol) <= 0 {
				from = append(from, HandPart{Sleeve: sleeve})
			}
		}
	}
	for _, h := range from {
		counts := func(q float64) (float64, bool) {
			books := b.replay(append(slices.Clone(taken), b.handFill(o, HandPart{h.Sleeve, q}, at))...)
			for sleeve, p := range books {
				if p.oversold[b.symbol] || p.beyond[b.symbol] > before[sleeve].beyond[b.symbol] || !resold && p.spilled > before[sleeve].spilled {
					return 0, false
				}
			}
			return heldBy(books, b.symbol), true
		}
		fits := func(q float64) bool {
			shares, ok := counts(q)
			return ok && shares >= held-near
		}
		most := float64(sort.Search(int(left), func(i int) bool { return !fits(float64(i + 1)) }))
		// A part of a share: all that is left, all the broker is short of, or all the sleeve holds.
		for _, q := range []float64{left, heldBy(b.replay(taken...), b.symbol) - held, h.Quantity} {
			if q > most && q <= left && fits(q) {
				most = q
			}
		}
		if most <= near {
			continue
		}
		parts = append(parts, HandPart{h.Sleeve, most})
		taken = append(taken, b.handFill(o, HandPart{h.Sleeve, most}, at))
		if left -= most; left <= near {
			break
		}
	}
	return parts
}

// sold is b with each of sales booked as far as take lets it, the oldest first.
func (b shareBook) sold(sales []OrderStatus, held float64) shareBook {
	for _, o := range sales {
		parts, at := b.take(o, held)
		for _, part := range parts {
			b.fills = append(slices.Clip(b.fills), b.handFill(o, part, at))
		}
	}
	b.fills = inOrder(b.fills)
	return b
}

// HandSale is an ended sale of a symbol at the broker the ledger does not know, and what booking it now
// would take from the sleeves (none: the broker is not short of its shares).
type HandSale struct {
	Order  OrderStatus
	Parts  []HandPart
	placed time.Time // shareBook.places
}

// HandSymbol is a symbol the broker holds fewer shares of than the ledger: Short of them, of which
// Unexplained even with all of Sales booked. Blocked is why none can be booked now, "" when one can.
type HandSymbol struct {
	Symbol, Market, Currency string
	Ledger, Broker           float64
	Short, Unexplained       float64
	Sleeves                  []HandPart
	Sales                    []HandSale
	Blocked                  string
}

// connected refuses while the engine has no broker to ask, or the saved mode is below its own.
func (e *Engine) connected(ctx context.Context) error {
	st, err := e.ledger.State(ctx)
	if err != nil {
		return err
	}
	if e.broker == nil || st.Mode.rank() < e.mode.rank() {
		return refuse(http.StatusConflict, "아직 증권사에 연결하지 않아 확인할 수 없습니다. 서버의 첫 확인이 끝난 뒤 다시 하세요.")
	}
	return nil
}

// unread is the refusal after the broker did not answer what.
func unread(what string, err error) error {
	log.Printf("trading: comparing with the broker for the owner: %s: %v", what, err)
	return refuse(http.StatusBadGateway, "증권사에서 주문과 보유를 읽지 못해 확인할 수 없습니다. 아무것도 바꾸지 않았습니다. 잠시 뒤 다시 하세요.")
}

// HandSales are the symbols the broker is short of, by symbol, each with the sales the ledger does not know
// (docs/trading.md 8 '앱에서 판 주식'). It changes nothing.
func (e *Engine) HandSales(ctx context.Context, at time.Time) ([]HandSymbol, error) {
	if err := e.hold(ctx); err != nil {
		return nil, err
	}
	defer func() { <-e.busy }()
	return e.handSymbols(ctx, "", at)
}

// handSymbols is HandSales for the symbol only, or for all with "".
func (e *Engine) handSymbols(ctx context.Context, only string, now time.Time) ([]HandSymbol, error) {
	if err := e.connected(ctx); err != nil {
		return nil, err
	}
	books, err := e.books(ctx)
	if err != nil {
		return nil, err
	}
	fills, err := e.ledger.fills(ctx, e.name)
	if err != nil {
		return nil, err
	}
	inFlight, err := e.openIntents(ctx)
	if err != nil {
		return nil, err
	}
	holdings, err := e.broker.Holdings(ctx)
	if err != nil {
		return nil, unread("holdings", err)
	}
	open, err := e.broker.OpenOrders(ctx)
	if err != nil {
		return nil, unread("open orders", err)
	}
	currency := map[string]string{}
	for _, p := range books {
		for symbol, l := range p.lots {
			if l.qty > 0 && (only == "" || symbol == only) {
				currency[symbol] = l.currency
			}
		}
	}
	symbols := make([]string, 0, len(currency))
	for symbol := range currency {
		symbols = append(symbols, symbol)
	}
	sort.Strings(symbols)
	out := []HandSymbol{}
	for _, symbol := range symbols {
		var held Holding
		for _, h := range holdings {
			if h.Symbol == symbol {
				held = h
			}
		}
		if held.Quantity >= heldBy(books, symbol) {
			continue
		}
		s := HandSymbol{Symbol: symbol, Market: marketOf(currency[symbol]), Currency: currency[symbol], Ledger: heldBy(books, symbol),
			Broker: held.Quantity}
		s.Short = s.Ledger - s.Broker
		s.Unexplained = s.Short
		var refused *releaseRefusal
		if err := e.weighHand(ctx, &s, fills, inFlight, open, now); errors.As(err, &refused) && refused.status == http.StatusConflict {
			s.Blocked = refused.text
		} else if err != nil {
			return nil, err
		}
		if s.Short > 0 {
			out = append(out, s)
		}
	}
	return out, nil
}

// weighHand fills in what of s the broker's orders explain. What keeps its sales from being told, an order
// in flight, a stop that sold or a split in doubt, is a refusal.
func (e *Engine) weighHand(ctx context.Context, s *HandSymbol, fills []fill, inFlight []Intent, open []OrderStatus, now time.Time) error {
	for _, in := range inFlight {
		if in.Symbol != s.Symbol {
			continue
		}
		if in.State == StateStuck {
			return refuse(http.StatusConflict, "이 종목에 결과 모르는 주문이 있습니다. 그 주문을 먼저 푸세요.")
		}
		return refuse(http.StatusConflict, "이 종목에 진행 중인 봇의 주문이 있습니다. 끝난 뒤 다시 하세요.")
	}
	from, _ := handFrom(fills, s.Symbol, now)
	orders, err := e.ordersSince(ctx, s.Symbol, from)
	if err != nil {
		return unread("orders", err)
	}
	known, err := e.knownOrders(ctx, open, orders)
	if err != nil {
		return err
	}
	if standing(s.Symbol, open, orders, known) {
		return refuse(http.StatusConflict, "이 종목의 주문이 증권사에 아직 서 있습니다. 끝나거나 취소된 뒤 다시 하세요.")
	}
	if sold, err := e.stopSold(ctx, s.Symbol, orders, known, false); err != nil {
		return err
	} else if sold {
		return refuse(http.StatusConflict, stopSoldText)
	}
	// Read after the orders: a sale that ended between the two would be booked for less than it sold, once.
	held, err := e.heldNow(ctx, s.Symbol)
	if err != nil {
		return unread("holdings", err)
	}
	s.Broker = held.Quantity
	sales := handSales(orders, known)
	day := tradingDay(now)
	if len(sales) > 0 {
		day = tradingDay(soldAt(sales[0]))
	}
	b, err := e.shareBook(ctx, now, s.Symbol, s.Market, s.Currency, day, nil, orders)
	if err != nil {
		return err
	}
	s.Ledger, _ = b.count()
	s.Short = max(0, s.Ledger-held.Quantity)
	after := b.sold(sales, held.Quantity)
	shares, local := after.count()
	s.Unexplained = max(0, shares-held.Quantity)
	if splitExplains(now, s.Symbol, shares, local, held, after.fills, after.splits, 0) {
		return refuse(http.StatusConflict, "증권사 보유가 액면분할·병합만큼 원장과 다릅니다. 새 주식이 입고돼 수량이 맞은 뒤 다시 하세요.")
	}
	s.Sleeves = b.holders()
	for _, o := range sales {
		parts, placed := b.take(o, held.Quantity)
		s.Sales = append(s.Sales, HandSale{o, parts, placed})
	}
	return nil
}

// heldNow is the account's holding of symbol, none when it has none.
func (e *Engine) heldNow(ctx context.Context, symbol string) (Holding, error) {
	holdings, err := e.broker.Holdings(ctx)
	if err != nil {
		return Holding{}, err
	}
	for _, h := range holdings {
		if h.Symbol == symbol {
			return h, nil
		}
	}
	return Holding{Symbol: symbol}, nil
}

// stopSoldText refuses while a stop's sale is not booked yet: the owner's own are not told from it.
const stopSoldText = "이 종목의 증권사 손절이 나갔는지 확인하는 중입니다. 다음 확인(1분 안)이 손절을 원장에 적은 뒤 다시 하세요."

// stopSold reports whether one of orders, the broker's of symbol, may be the sale of a broker stop the ledger
// has not read yet (followStops, which the next check runs): the sale is none of the owner's then. It is
// called after orders was read, so a stop that still watches placed none of them. A stop the broker shows no
// more sold what the next check will take for its order (stopLeft), and an order that waits to be booked may
// have been changed in the app. certain leaves both out, for a release: they wait for its stuck intent.
func (e *Engine) stopSold(ctx context.Context, symbol string, orders []OrderStatus, known map[string]bool, certain bool) (bool, error) {
	sp := e.stopper()
	if sp == nil {
		return false, nil
	}
	rows, err := e.ledger.openStops(ctx, e.name)
	if err != nil {
		return false, err
	}
	books, err := e.books(ctx)
	if err != nil {
		return false, err
	}
	splits, err := readSplits(ctx, e.ledger.db)
	if err != nil {
		return false, err
	}
	for _, r := range rows {
		if r.Symbol != symbol || r.OrderID != "" && certain {
			continue
		}
		if r.Stage == StagePlacing || r.OrderID != "" {
			return true, nil
		}
		st, err := sp.Stop(ctx, r.BrokerID)
		switch {
		case err == nil && (st.State == StopOrdering || st.State == StopOrdered):
			return true, nil
		case errors.Is(err, ErrNoStop) || err == nil && st.State == StopEnded:
			if o, _ := stopOrder(r, orders, known, books, splits); o != "" && !certain {
				return true, nil
			}
		case err != nil:
			return false, unread("a stop", err)
		}
	}
	// One the ledger had given up may have come after all and sold (Engine.lateStop).
	given, err := e.ledger.givenUp(ctx, e.name, symbol)
	if err != nil || len(given) == 0 {
		return false, err
	}
	open, err := sp.OpenStops(ctx)
	if err != nil {
		return false, unread("the stops", err)
	}
	ended, err := sp.EndedStops(ctx, symbol)
	if err != nil {
		return false, unread("the ended stops", err)
	}
	for _, s := range slices.Concat(open, ended) {
		if s.OrderID == "" || !slices.ContainsFunc(given, func(r Stop) bool { return placedAs(s, r) }) {
			continue
		}
		if known, err := e.ledger.stopsKnown(ctx, e.name, []string{s.ID}); err != nil || !known[s.ID] {
			return err == nil, err
		}
	}
	return false, nil
}

// ordersSince are the broker's orders of symbol since since, each without the shares a release counts of it
// (releaseDetail.Rest).
func (e *Engine) ordersSince(ctx context.Context, symbol string, since time.Time) ([]OrderStatus, error) {
	orders, err := e.broker.OrdersSince(ctx, symbol, since)
	if err != nil {
		return nil, err
	}
	changed, err := e.ledger.changedOrders(ctx, e.name)
	if err != nil {
		return nil, err
	}
	for _, d := range changed {
		for i := range orders {
			if d.Rest != nil && orders[i].ID == d.Rest.ID {
				orders[i].FilledQuantity -= d.Rest.Quantity
				orders[i].part = true
			}
		}
	}
	return orders, nil
}

// knownOrders is which of the orders of the lists the ledger knows.
func (e *Engine) knownOrders(ctx context.Context, lists ...[]OrderStatus) (map[string]bool, error) {
	var ids []string
	for _, o := range slices.Concat(lists...) {
		ids = append(ids, o.ID)
	}
	return e.ledger.ordersKnown(ctx, e.name, ids)
}

// standing reports whether an order of symbol the ledger does not know is open at the broker: in open, or
// still so in since, read after it.
func standing(symbol string, open, since []OrderStatus, known map[string]bool) bool {
	return slices.ContainsFunc(open, func(o OrderStatus) bool { return o.Symbol == symbol && !known[o.ID] }) ||
		slices.ContainsFunc(since, func(o OrderStatus) bool { return o.State == OrderOpen && !known[o.ID] })
}

// shareBook is the ledger's count of symbol with extra booked too, for a comparison with the broker's
// shares; orders are the broker's of the symbol and from the earliest trading day the comparison is about.
// While a split of the symbol is in doubt, judged with extra as the checks after its booking would
// (watchSplits), the shares tell nothing: a refusal.
func (e *Engine) shareBook(ctx context.Context, now time.Time, symbol, market, currency, from string, extra []fill, orders []OrderStatus) (shareBook, error) {
	b := shareBook{symbol: symbol, currency: currency, filledAt: map[string]time.Time{}}
	for _, o := range orders {
		b.filledAt[o.ID] = o.FilledAt
	}
	changed, err := e.ledger.changedOrders(ctx, e.name)
	if err != nil {
		return b, err
	}
	for _, d := range changed {
		// The intent has the id of the order before the change, and the ones it went on as filled.
		for _, id := range d.wentOn() {
			if t := b.filledAt[id]; t.After(b.filledAt[d.BrokerOrderID]) {
				b.filledAt[d.BrokerOrderID] = t
			}
		}
	}
	all, err := e.ledger.fills(ctx, e.name)
	if err != nil {
		return b, err
	}
	for _, f := range slices.Concat(all, extra) {
		if f.symbol == symbol {
			b.fills = append(b.fills, f)
		}
	}
	quotes, usdkrw, seenAt := e.Seen()
	today := tradingDay(now)
	// The order of a triggered stop waits for the symbol to have no intent in flight before it is booked:
	// what it sold is gone from the account and not from the ledger yet.
	stops, err := e.ledger.openStops(ctx, e.name)
	if err != nil {
		return b, err
	}
	for _, s := range stops {
		for _, o := range orders {
			if s.OrderID == "" || s.OrderID != o.ID || o.FilledQuantity == 0 {
				continue
			}
			late, err := e.ledger.besideLate(ctx, s)
			if err != nil {
				return b, err
			}
			ordered := now
			if !o.OrderedAt.IsZero() {
				ordered = o.OrderedAt
			}
			b.fills = append(b.fills, fill{sleeve: s.Sleeve, symbol: symbol, currency: currency, side: SideSell, quantity: o.FilledQuantity,
				price: o.AvgPrice, fx: wonPer(currency, usdkrw), at: now, day: tradingDay(ordered), placed: now, order: o.ID, ordered: ordered,
				late: late})
		}
	}
	b.fills = inOrder(b.fills)
	if len(b.fills) == 0 {
		return b, nil
	}

	if b.booked, err = readSplits(ctx, e.ledger.db); err != nil {
		return b, err
	}
	b.booked = slices.DeleteFunc(b.booked, func(s BookedSplit) bool { return s.Symbol != symbol })
	b.splits = b.booked
	held, _ := b.count()
	c := &splitCheck{now: now, today: today, symbol: symbol, market: market, fx: wonPer(currency, usdkrw), fills: b.fills,
		booked: b.booked, held: held}
	c.quote, c.quoted = quotes[symbol]
	if raw, doubted := e.splits.raw[symbol]; doubted {
		c.quote = raw
	}
	c.quoted = c.quoted && c.quote.Price > 0
	if from < today && (!c.quoted || tradingDay(seenAt) != today) {
		return b, refuse(http.StatusBadGateway, "오늘 시세를 읽지 못해 주문한 날 뒤로 액면분할·병합이 있었는지 알 수 없습니다. 아무것도 바꾸지 않았습니다. 시세가 돌아온 뒤 다시 하세요.")
	}
	if e.cfg.Splits != nil {
		if c.stored, err = e.cfg.Splits(ctx, []string{symbol}, b.fills[0].day); err != nil {
			log.Printf("trading: comparing with the broker for the owner: stored splits: %v", err)
			return b, refuse(http.StatusBadGateway, "액면분할·병합 자료를 읽지 못해 보유 수량을 확인할 수 없습니다. 아무것도 바꾸지 않았습니다. 잠시 뒤 다시 하세요.")
		}
	}
	hold, err := e.judge(ctx, c)
	if err != nil {
		return b, err
	}
	if len(c.accepts) == 0 && hold == "" {
		// Nothing of it is written: it holds with extra only.
		v, err := e.weighPrice(ctx, c)
		if err != nil {
			return b, err
		}
		if v.doubt {
			hold = splitMissing
		}
	}
	b.splits = slices.DeleteFunc(slices.Clone(b.booked), func(x BookedSplit) bool {
		return slices.ContainsFunc(c.accepts, func(a BookedSplit) bool { return a.Date == x.Date })
	})
	b.splits = append(b.splits, c.accepts...)
	slices.SortStableFunc(b.splits, func(x, y BookedSplit) int { return strings.Compare(x.Effective, y.Effective) })
	for _, p := range b.replay() {
		if p.oversold[symbol] {
			hold = splitMismatch
		}
	}
	if hold != "" {
		return b, refuse(http.StatusConflict, "이 종목은 액면분할·병합이 있었는지 확인하는 중이라 보유 수량을 맞춰 볼 수 없습니다. 확인이 끝나면 다시 하세요.")
	}
	return b, nil
}

// HandSaleRequest books the owner's sale OrderID of Symbol. Parts is what the page showed it to take from
// the sleeves: when that is not so any more nothing is booked. FX is the won per dollar to book it at, 0
// for a won sale.
type HandSaleRequest struct {
	Actor     Actor
	Symbol    string
	OrderID   string
	Parts     []HandPart
	FX        float64
	Reason    string
	Confirmed bool // the owner confirmed it on the page, with a reason
}

// handDetail is the detail of the audit row of a sale the owner made in the app. The row's action is
// release, as of a stuck order: both are the owner's word on a symbol the ledger and the broker differ in.
type handDetail struct {
	Hand     bool       `json:"handSale"`
	Broker   Broker     `json:"broker"`
	Symbol   string     `json:"symbol"`
	Currency string     `json:"currency"`
	OrderID  string     `json:"brokerOrderId"`
	SoldAt   int64      `json:"soldAt"` // Unix ms
	Filled   float64    `json:"filled"`
	AvgPrice float64    `json:"avgPrice"`
	FX       float64    `json:"fx"`
	Parts    []HandPart `json:"sleeves"`
	Reason   string     `json:"reason"`
}

// BookHandSale books a sale the owner made in the app, as HandSales shows it. The parts of the sleeves and
// the audit row are one transaction; the days since the sale are then measured anew. The halt state stays
// and nothing is sent. Unless the broker then agrees with the ledger as a whole, the engine reconciles again
// before anything resumes. A refusal is a *releaseRefusal.
func (e *Engine) BookHandSale(ctx context.Context, r HandSaleRequest, at time.Time) error {
	if r.Actor.Kind != ActorWeb || !r.Confirmed {
		return refuse(http.StatusBadRequest, "소유자가 웹에서 사유를 적고 확인해야 적을 수 있습니다.")
	}
	if err := e.hold(ctx); err != nil {
		return err
	}
	defer func() { <-e.busy }()
	if known, err := e.ledger.ordersKnown(ctx, e.name, []string{r.OrderID}); err != nil {
		return err
	} else if known[r.OrderID] {
		return refuse(http.StatusConflict, "이미 원장에 있는 주문입니다. 같은 주문을 두 번 적을 수 없습니다.")
	}
	list, err := e.handSymbols(ctx, r.Symbol, at)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return refuse(http.StatusConflict, "이 종목은 증권사 보유가 원장보다 적지 않아 적을 것이 없습니다.")
	}
	s := list[0]
	if s.Blocked != "" {
		return refuse(http.StatusConflict, "%s", s.Blocked)
	}
	i := slices.IndexFunc(s.Sales, func(x HandSale) bool { return x.Order.ID == r.OrderID })
	if i < 0 {
		return refuse(http.StatusNotFound, "증권사 주문 내역에 이 종목의 끝난 매도로 나오지 않는 주문입니다.")
	}
	sale := s.Sales[i]
	switch {
	case len(sale.Parts) == 0:
		return refuse(http.StatusConflict, "이 매도로 모자란 주식이 없습니다.")
	case !slices.Equal(sale.Parts, r.Parts):
		return refuse(http.StatusConflict, "그 사이 보유가 바뀌어 묶음에서 뺄 수량이 달라졌습니다. 목록을 다시 읽고 확인하세요.")
	case s.Currency == "KRW" && r.FX != 0:
		return refuse(http.StatusBadRequest, "원화 종목에는 환율을 적지 않습니다.")
	case s.Currency == "USD" && !(r.FX > 0):
		return refuse(http.StatusBadRequest, "달러 종목은 적용할 환율을 0보다 크게 적으세요.")
	}
	fx := r.FX
	if s.Currency == "KRW" {
		fx = 1
	} else if err := e.checkRate(ctx, r.FX); err != nil {
		return err
	}

	o, sold := sale.Order, soldAt(sale.Order)
	hand := &HandRecord{OrderID: o.ID, Filled: o.FilledQuantity}
	if !sale.placed.Equal(sold) {
		hand.Placed = sale.placed.UnixMilli()
	}
	risk, err := json.Marshal(RiskVerdict{Outcome: RiskPass, Sleeve: RiskResult{Outcome: RiskPass, Checks: []RiskCheck{}},
		Account: RiskResult{Outcome: RiskPass, Checks: []RiskCheck{}}, Hand: hand})
	if err != nil {
		return err
	}
	var intents []Intent
	for _, part := range sale.Parts {
		intents = append(intents, Intent{ClientOrderID: fmt.Sprintf("hand:%s:%s:%s:%s", e.ledger.book, e.name, o.ID, part.Sleeve), Sleeve: part.Sleeve,
			Broker: e.name, Mode: e.mode, Symbol: s.Symbol, Market: s.Market, Currency: s.Currency, Side: SideSell, OrderType: OrderMarket,
			Quantity: part.Quantity, ExpectedAmount: part.Quantity * o.AvgPrice, RiskPassed: true, Risk: risk, BrokerOrderID: o.ID, CreatedAt: sold})
	}
	detail, err := json.Marshal(handDetail{Hand: true, Broker: e.name, Symbol: s.Symbol, Currency: s.Currency, OrderID: o.ID,
		SoldAt: sold.UnixMilli(), Filled: o.FilledQuantity, AvgPrice: o.AvgPrice, FX: fx, Parts: sale.Parts, Reason: r.Reason})
	if err != nil {
		return err
	}
	if err := e.ledger.bookHandSale(ctx, intents, o.AvgPrice, fx, AuditEntry{At: at, Actor: r.Actor, Action: AuditRelease, Detail: detail}); err != nil {
		return err
	}
	log.Printf("trading: a sale the owner made in the app is booked to %d sleeves", len(intents))
	e.cfg.Alerts.handSold(intents, o, at)
	e.unmeasured = append(e.unmeasured, handDay{s.Symbol, tradingDay(sold)})
	e.splits.brokerAt = time.Time{}
	// The sale is booked: what fails from here on the next check does again.
	if err := e.measureHands(ctx, at); err != nil {
		log.Printf("trading: measuring the days since a sale made in the app: %v", err)
	}
	if agree, err := e.compare(ctx, at); err != nil || !agree {
		e.reconciled.Store(false)
		if err != nil {
			log.Printf("trading: comparing after a sale made in the app: %v", err)
		}
	}
	return nil
}

// bookHandSale writes the parts of a sale the owner made in the app, each an intent that filled at price when
// it was sold, and audit, in one transaction.
func (l *Ledger) bookHandSale(ctx context.Context, parts []Intent, price, fx float64, audit AuditEntry) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, in := range parts {
		id, err := insertPlaced(ctx, tx, l.book, in, in.CreatedAt)
		if err != nil {
			return err
		}
		if _, err := appendEvent(ctx, tx, l.book, OrderEvent{IntentID: id, At: in.CreatedAt, Kind: EventFilled, FilledQuantity: in.Quantity,
			AvgPrice: price, FX: fx, BrokerOrderID: in.BrokerOrderID}); err != nil {
			return err
		}
	}
	if _, err := appendAudit(ctx, tx, l.book, audit); err != nil {
		return err
	}
	return tx.Commit()
}

// handDay is a trading day a sale made in the app was on: the ended days from it on counted its shares.
type handDay struct{ symbol, day string }

// measureSplit has the days from symbol's first split after ordered on measured anew: the fill of an order that
// went out then, booked after the split, changes the part of a share the split paid.
func (e *Engine) measureSplit(ctx context.Context, symbol string, ordered time.Time) error {
	splits, err := readSplits(ctx, e.ledger.db)
	if err != nil {
		return err
	}
	if i := slices.IndexFunc(splits, func(s BookedSplit) bool { return s.Symbol == symbol && s.Effective > tradingDay(ordered) }); i >= 0 {
		e.unmeasured = append(e.unmeasured, handDay{symbol, splits[i].Effective})
	}
	return nil
}

// measureHands measures the days since the sales booked late anew (measureDays): the ones of this process
// not measured yet, and once after a start the ones booked within handAgain.
func (e *Engine) measureHands(ctx context.Context, now time.Time) error {
	if !e.handsRead {
		rows, err := e.ledger.db.QueryContext(ctx, `SELECT detail FROM trading_audit WHERE book = ? AND action = 'release' AND at >= ?
			AND json_extract(detail, '$.handSale') AND json_extract(detail, '$.broker') = ?`, e.ledger.book, now.Add(-handAgain).UnixMilli(), e.name)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var detail []byte
			var d handDetail
			if err := rows.Scan(&detail); err != nil {
				return err
			}
			if err := json.Unmarshal(detail, &d); err != nil {
				return err
			}
			if h := (handDay{d.Symbol, tradingDay(time.UnixMilli(d.SoldAt))}); !slices.Contains(e.unmeasured, h) {
				e.unmeasured = append(e.unmeasured, h)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		e.handsRead = true
	}
	for len(e.unmeasured) > 0 {
		if err := e.measureDays(ctx, e.unmeasured[0].symbol, e.unmeasured[0].day, ""); err != nil {
			return err
		}
		e.unmeasured = e.unmeasured[1:]
	}
	return nil
}
