package trading

import (
	"math"
	"sort"
	"time"

	"stocks/internal/shared"
)

// dayStartHour is when a trading day starts in Seoul: after the NYSE session of the day before ends
// (06:00 Seoul, 05:00 in New York summer time) and before NXT opens (08:00).
const dayStartHour = 7

// tradingDay is the trading day of t (docs/trading.md 8): the Seoul date of the 07:00–07:00 span it
// falls in, which holds that date's KRX session and the NYSE session of the same New York date.
func tradingDay(t time.Time) string {
	return t.In(shared.Seoul).Add(-dayStartHour * time.Hour).Format(shared.DateLayout)
}

// dayStart is when the trading day of t began.
func dayStart(t time.Time) time.Time {
	day, _ := time.ParseInLocation(shared.DateLayout, tradingDay(t), shared.Seoul)
	return day.Add(dayStartHour * time.Hour)
}

// wonPer is the won per unit of currency at the USD/KRW rate usdkrw (0 when that rate is unknown).
func wonPer(currency string, usdkrw float64) float64 {
	if currency == "USD" {
		return usdkrw
	}
	return 1
}

// fill is one fill of an order: quantity shares at price in its currency, booked at fx won per unit.
type fill struct {
	eventID          int64 // the event that raised the cumulative fill, 0 outside the ledger
	intentID         int64 // the ledger's intent, 0 for the paper broker's own record
	sleeve           string
	symbol, currency string
	side             string
	quantity, price  float64
	fx               float64
	at               time.Time
	day              string    // the trading day its order went out: what its shares count as (splits.go)
	placed           time.Time // when it takes its place among the fills booked before it (inOrder)
	order            string    // the broker's id of its order, "" when the ledger never learned it
	ordered          time.Time // when its order went out: it filled between then and at
	hand             bool      // a sale the owner made in the app, booked later than it happened (hands.go)
	late             bool      // a stop's sale beside another in its place, as one of them came late (Ledger.besideLate)
}

// lot is the holding of one symbol: shares, their cost in won and in the symbol's currency, how many
// of the symbol's booked splits its shares count, how many left it that the bot did not know of, sold by the
// owner in the app or by another sleeve in their place, and that no sale of the bot's sold again yet (spill),
// and the trading day of the last buy.
type lot struct {
	currency         string
	qty, cost, local float64
	splits           int
	hand             float64
	bought           string
}

// avg is the average price in the symbol's currency.
func (l *lot) avg() float64 {
	if l.qty <= 0 {
		return 0
	}
	return l.local / l.qty
}

// positions are one sleeve's holdings and realized profit, replayed from its fills in order on the
// average cost method: a buy adds its cost, a sell realizes its won proceeds against the average won
// cost. A distribution booked to the sleeve is realized too, net of its tax, on its pay date.
type positions struct {
	lots      map[string]*lot    // symbol → lot
	realized  map[string]float64 // trading day → realized profit in won, distributions included
	filled    map[int64]float64  // intent → shares filled
	dividends float64            // the won of the distributions booked, net of their tax
	splits    map[string][]BookedSplit
	oversold  map[string]bool // symbols sold beyond the shares held: the fills and splits contradict each other
	// spilled are the shares the bot's orders of this sleeve sold beyond its own, and beyond, by symbol, the ones
	// of them no sleeve held (spill), beyondAt when the latest of those were booked.
	spilled  float64
	covered  map[int64]float64 // event → spill covered entirely by other sleeves, not an oversale of the account
	beyond   map[string]float64
	beyondAt map[string]time.Time
}

// replay is the positions of each sleeve of fills, with the distributions ds booked to them, by sleeve:
// their shares as they are after splits, by symbol and oldest first (splitsBySymbol).
func replay(fills []fill, ds []BookedDividend, splits map[string][]BookedSplit) map[string]*positions {
	out := map[string]*positions{}
	of := func(sleeve string) *positions {
		p := out[sleeve]
		if p == nil {
			p = newPositions()
			p.splits = splits
			out[sleeve] = p
		}
		return p
	}
	for _, f := range fills {
		if f.side == SideSell && !f.hand {
			f.quantity -= spill(out, f)
		}
		of(f.sleeve).apply(f)
	}
	for _, p := range out {
		for symbol, l := range p.lots {
			p.split(symbol, l, allDays)
		}
	}
	for _, d := range ds {
		p := of(d.Sleeve)
		p.realized[d.PayDate] += d.Net
		p.dividends += d.Net
	}
	return out
}

// spill takes what f, a sale of the bot's, sold beyond its sleeve's shares out of the other sleeves of books,
// the one that holds the most first and by name among equals, and returns how much that was. The bot, or a
// broker stop, sells what the ledger counts for the sleeve: when the owner had sold some of that in the app
// and the ledger did not know yet, the rest were shares of another sleeve, or of the owner's own. So were the
// ones of a stop that came late, beside the sale made in its place (fill.late).
func spill(books map[string]*positions, f fill) float64 {
	own := books[f.sleeve]
	if own == nil || own.lots[f.symbol] == nil {
		return 0
	}
	l := own.lots[f.symbol]
	own.split(f.symbol, l, f.day)
	over := f.quantity - l.qty
	if over <= 0 || over > l.hand && !f.late {
		return 0
	}
	own.filled[f.intentID] += over
	l.hand -= min(l.hand, over)
	var others []HandPart
	for sleeve, p := range books {
		if x := p.lots[f.symbol]; sleeve != f.sleeve && x != nil {
			if p.split(f.symbol, x, f.day); x.qty > 0 {
				others = append(others, HandPart{sleeve, x.qty})
			}
		}
	}
	mostFirst(others)
	left := over
	for _, o := range others {
		q := min(left, o.Quantity)
		if left -= q; q > 0 {
			x := books[o.Sleeve].lots[f.symbol]
			books[o.Sleeve].sell(f.symbol, x, q, f.price*f.fx, tradingDay(f.at))
			// The bot still counted them there: the sale it, or a stop, makes of them is one of others in turn.
			x.hand += q
		}
	}
	own.spilled += over
	if left > 0 {
		if own.beyond == nil {
			own.beyond, own.beyondAt = map[string]float64{}, map[string]time.Time{}
		}
		own.beyond[f.symbol] += left
		own.beyondAt[f.symbol] = f.at
	} else if f.eventID != 0 {
		if own.covered == nil {
			own.covered = map[int64]float64{}
		}
		own.covered[f.eventID] = over
	}
	return over
}

func newPositions() *positions {
	return &positions{lots: map[string]*lot{}, realized: map[string]float64{}, filled: map[int64]float64{}}
}

// apply books f, the next fill of the sleeve.
func (p *positions) apply(f fill) {
	l := p.lots[f.symbol]
	if l == nil {
		l = &lot{currency: f.currency}
		p.lots[f.symbol] = l
	}
	p.split(f.symbol, l, f.day)
	p.filled[f.intentID] += f.quantity
	if f.side == SideBuy {
		l.qty += f.quantity
		l.cost += f.quantity * f.price * f.fx
		l.local += f.quantity * f.price
		l.bought = f.day
		return
	}
	if f.quantity <= 0 {
		return
	}
	if f.hand {
		l.hand += f.quantity
	}
	p.sell(f.symbol, l, f.quantity, f.price*f.fx, tradingDay(f.at))
}

// sell takes quantity shares out of l, the lot of symbol, at price won each, their profit realized on day. A
// sale of more than there are sold what there was.
func (p *positions) sell(symbol string, l *lot, quantity, price float64, day string) {
	if quantity > l.qty {
		if p.oversold == nil {
			p.oversold = map[string]bool{}
		}
		p.oversold[symbol] = true
		if quantity = l.qty; quantity <= 0 {
			return
		}
	}
	share, local := l.cost/l.qty, l.avg()
	p.realized[day] += (price - share) * quantity
	l.qty -= quantity
	l.cost -= share * quantity
	l.local -= local * quantity
	if l.qty == 0 {
		l.cost, l.local = 0, 0
	}
}

// writeOff drops the holding of symbol at nothing, its cost a realized loss of at's trading day (a
// delisted stock without a price, delistingPrice).
func (p *positions) writeOff(symbol string, at time.Time) {
	l := p.lots[symbol]
	if l == nil || l.qty == 0 {
		return
	}
	p.realized[tradingDay(at)] -= l.cost
	l.qty, l.cost, l.local = 0, 0, 0
}

// held is the shares of symbol held.
func (p *positions) held(symbol string) float64 {
	if p == nil || p.lots[symbol] == nil {
		return 0
	}
	return p.lots[symbol].qty
}

// filledShares is the shares of intent id filled.
func (p *positions) filledShares(id int64) float64 {
	if p == nil {
		return 0
	}
	return p.filled[id]
}

// pnl is the profit of the sleeves ps in won at now (docs/trading.md 5), measured against rows, those
// sleeves' daily rows. day is the trading day's profit: realized today plus the unrealized now less the
// unrealized of the latest day before today. drawdown is how far the equity now (realized to date plus
// unrealized) is below the highest equity at the end of a day, or below 0, as a positive amount. ok is
// false while a holding has no quote, or a dollar holding no USD/KRW rate. Fees and taxes are not
// counted.
func pnl(ps []*positions, now time.Time, quotes map[string]Quote, usdkrw float64, rows []DailyPnL) (day, drawdown float64, ok bool) {
	unrealized, realizedToday := 0.0, 0.0
	today := tradingDay(now)
	for _, p := range ps {
		for symbol, l := range p.lots {
			if l.qty == 0 {
				continue
			}
			q, quoted := quotes[symbol]
			rate := wonPer(l.currency, usdkrw)
			if !quoted || q.Price <= 0 || rate <= 0 {
				return 0, 0, false
			}
			unrealized += l.qty*q.Price*rate - l.cost
		}
		realizedToday += p.realized[today]
	}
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
	byDate := map[string]float64{}
	for _, r := range rows {
		if r.Date < today {
			byDate[r.Date] += r.Unrealized
		}
	}
	last, peak := "", 0.0
	for date, u := range byDate {
		last = max(last, date)
		peak = math.Max(peak, realizedTo(date)+u)
	}
	day = realizedToday + unrealized - byDate[last]
	return day, math.Max(0, peak-realizedTo(today)-unrealized), true
}

// invested is the won cost of the holdings of ps plus the part of each open buy among open that has not
// filled, at its expected price; open holds those sleeves' intents in flight.
func invested(ps []*positions, open []Intent, usdkrw float64) float64 {
	sum := 0.0
	filled := map[int64]float64{}
	for _, p := range ps {
		for _, l := range p.lots {
			sum += l.cost
		}
		for id, q := range p.filled {
			filled[id] += q
		}
	}
	for _, in := range open {
		if in.Side == SideBuy {
			sum += (in.Quantity - filled[in.ID]) * in.ExpectedAmount / in.Quantity * wonPer(in.Currency, usdkrw)
		}
	}
	return sum
}

// sleevesOf is the positions of sleeves in books, the ones without fills left out.
func sleevesOf(books map[string]*positions, sleeves ...string) []*positions {
	var out []*positions
	for _, s := range sleeves {
		if p := books[s]; p != nil {
			out = append(out, p)
		}
	}
	return out
}

// allSleeves is every sleeve of books, in order.
func allSleeves(books map[string]*positions) []string {
	out := make([]string, 0, len(books))
	for s := range books {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}
