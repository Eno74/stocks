package trading

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"stocks/internal/shared"
)

// These tests let two books live through made-up courses of prices, with falls, splits and bars that come
// late, and compare every day's rows with what the prices, the split and the fills alone say
// (coursesRun.verify), computed here without the engine's code.

// course is one symbol's sessions from the Monday 2026-12-21 on.
type course struct {
	market string
	prices [][3]float64 // each session's open, middle and close, as fractions of the price before them
	// toss and yahoo are how many days later than its evening a session's bar is in each source.
	toss, yahoo []int
	// split is the session a split of ratio starts in (0: none). Its data comes data after the open, and
	// adjusts says that Yahoo's bars are adjusted with it and not with the session's own bar.
	split   int
	ratio   float64
	data    time.Duration
	adjusts bool
	// buy is the session each book first buys in, and sell the one both sell half in (0: none).
	buy  [2]int
	sell int
	// dividend is the session whose shares before it are paid 0.02 each of the first price (0: none).
	dividend int
	// app is the session in the middle of which the owner sells a quarter of the shares in the app, booked
	// appLate later or once no split is in doubt (0: none).
	app     int
	appLate time.Duration
	// bot is how many checks after a doubt the bot tells that it is no split, right or wrong (0: never).
	bot int
}

func (c course) base() float64 {
	if c.market == "US" {
		return 1
	}
	return 1_000
}

func (c course) fx() float64 {
	if c.market == "US" {
		return 1_400
	}
	return 1
}

// coursesRun is a pair of books on courses.
type coursesRun struct {
	*booksRig
	courses  []course
	symbols  []string
	sessions [][]Session
	dates    [][]string
	want     [2]*fixedTargets
	phase    [2][]int // of each book's symbol: 0 to buy, 1 bought, 2 to sell, 3 done
	goal     [2][]float64
	sold     [2][]bool // the sale in the app is booked
	doubted  []int     // how many checks each symbol has been in doubt for
	verdicts int
	round    int // book B's configured round
	roundAt  time.Time
}

func newCoursesRun(t *testing.T, courses []course) *coursesRun {
	r := &coursesRun{courses: courses}
	for b := range r.want {
		r.want[b] = &fixedTargets{}
		r.phase[b], r.goal[b], r.sold[b] = make([]int, len(courses)), make([]float64, len(courses)), make([]bool, len(courses))
	}
	r.doubted = make([]int, len(courses))
	r.booksRig = newBooksRig(t, r.sleeves(0), r.sleeves(1), nil)
	for i, c := range courses {
		symbol := "ZZZZ"
		if c.market == "KR" {
			symbol = fmt.Sprintf("A00000%d", i+1)
		}
		r.symbols = append(r.symbols, symbol)
		var ss []Session
		var dates []string
		for d := time.Date(2026, 12, 21, 12, 0, 0, 0, shared.MarketLocation(c.market)); len(ss) < len(c.prices)+7; d = d.AddDate(0, 0, 1) {
			if s, ok := OrderSession(c.market, d); ok {
				ss, dates = append(ss, s), append(dates, d.Format(shared.DateLayout))
			}
		}
		r.sessions, r.dates = append(r.sessions, ss), append(r.dates, dates)
	}
	// The checks are hours apart, which no price jump of a session may halt on.
	r.cfg.Guard.PriceJump = 1
	r.cfg.Splits = func(_ context.Context, symbols []string, from string) (out []Split, _ error) {
		for i, c := range r.courses {
			if c.split > 0 && r.known(i) && r.dates[i][c.split] >= from && slices.Contains(symbols, r.symbols[i]) {
				num, den := c.ratio, 1.0
				if num < 1 {
					num, den = 1, math.Round(1/num)
				}
				out = append(out, Split{r.symbols[i], r.dates[i][c.split], num, den})
			}
		}
		return out, nil
	}
	r.cfg.Dividends = func(_ context.Context, symbols []string, from string) (out []Dividend, _ error) {
		for i, c := range r.courses {
			if c.dividend == 0 || r.dates[i][c.dividend] < from || !slices.Contains(symbols, r.symbols[i]) ||
				r.clock.Before(r.sessions[i][c.dividend].Open) {
				continue
			}
			amount := 0.02 * c.base()
			if c.split > c.dividend && r.known(i) {
				amount /= c.ratio // stored per share of today
			}
			out = append(out, Dividend{Symbol: r.symbols[i], Date: r.dates[i][c.dividend], Amount: amount})
		}
		return out, nil
	}
	r.cfg.Adjusted = func(_ context.Context, symbol, from string) (toss, yahoo []Close, _ error) {
		i := slices.Index(r.symbols, symbol)
		c := r.courses[i]
		bars := func(late []int, adjusted bool) (out []Close) {
			for k := range c.prices {
				if r.clock.Before(r.barAt(i, k, late)) {
					break
				}
				v := c.prices[k][2] * c.base()
				if adjusted && k < c.split {
					v /= c.ratio
				}
				if r.dates[i][k] >= from {
					out = append(out, Close{r.dates[i][k], v})
				}
			}
			return out
		}
		in := func(late []int) bool { return c.split > 0 && !r.clock.Before(r.barAt(i, c.split, late)) }
		return bars(c.toss, in(c.toss)), bars(c.yahoo, !c.adjusts && in(c.yahoo) || c.adjusts && c.split > 0 && r.known(i)), nil
	}
	r.cfg.Recollect = func([]string) {}
	return r
}

func (r *coursesRun) sleeves(book int) []Sleeve {
	return []Sleeve{{ID: "core", Weight: 0.5, PositionWeight: 1, Strategy: r.want[book]}}
}

// again restarts the server.
func (r *coursesRun) again() {
	cfg := r.cfg
	cfg.Sleeves, cfg.Round = r.sleeves(1), r.round
	e, err := NewPaperBooks(r.db, r.cfg, cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	e.wall = func() time.Time { return r.clock }
	e.newID = func() string { r.ids++; return fmt.Sprintf("a-%d", r.ids) }
	e.trial.newID = func() string { r.ids++; return fmt.Sprintf("b-%d", r.ids) }
	r.e, r.b = e, e.trial
}

// known reports whether the data of course i's split is in the store.
func (r *coursesRun) known(i int) bool {
	c := r.courses[i]
	return !r.clock.Before(r.sessions[i][c.split].Open.Add(c.data))
}

// barAt is when the bar of session k is in the source late: in the evening of its market, or days later.
func (r *coursesRun) barAt(i, k int, late []int) time.Time {
	y, m, d := r.sessions[i][k].Open.In(shared.MarketLocation(r.courses[i].market)).Date()
	return time.Date(y, m, d+late[k], 20, 35, 0, 0, shared.MarketLocation(r.courses[i].market))
}

// last is the last trade of course i.
func (r *coursesRun) last(i int) (price float64, at time.Time) {
	price, at = 1, r.sessions[i][0].Open.Add(-24*time.Hour)
	for k, s := range r.sessions[i] {
		p := [3]float64{price, price, price} // the sessions after the course go sideways
		if k < len(r.courses[i].prices) {
			p = r.courses[i].prices[k]
		}
		switch {
		case r.clock.Before(s.Open.Add(time.Second)):
		case r.clock.Before(s.Open.Add(3 * time.Hour)):
			// It falls a little by the minute, so an order at the price before fills.
			price, at = p[0], r.clock.Add(-time.Second)
			if k < len(r.courses[i].prices) {
				price *= 1 - 0.0002*r.clock.Sub(s.Open).Minutes()
			}
		case r.clock.Before(s.Close.Add(-30 * time.Minute)):
			price, at = p[1], r.clock.Add(-time.Second)
		case r.clock.Before(s.Close):
			price, at = p[2], r.clock.Add(-time.Second)
		default:
			price, at = p[2], s.Close.Add(-time.Second)
		}
	}
	return price * r.courses[i].base(), at
}

// aim sets what each book is to order now.
func (r *coursesRun) aim() {
	for b, e := range []*Engine{r.e, r.b} {
		books, err := e.books(context.Background())
		if err != nil {
			r.t.Fatal(err)
		}
		targets := []Target{}
		for i, c := range r.courses {
			held := books["core"].held(r.symbols[i])
			phase := &r.phase[b][i]
			if *phase == 0 && held > 0 {
				*phase = 1
			}
			if *phase == 1 && c.sell > 0 && !r.clock.Before(r.sessions[i][c.sell].Open.Add(time.Hour)) {
				*phase, r.goal[b][i] = 2, held/2
			}
			if *phase == 2 && held <= r.goal[b][i] {
				*phase = 3
			}
			switch {
			case *phase == 0 && !r.clock.Before(r.sessions[i][c.buy[b]].Open):
				targets = append(targets, Target{Symbol: r.symbols[i], Kind: TargetQuantity, Value: 120})
			case *phase == 2:
				targets = append(targets, Target{Symbol: r.symbols[i], Kind: TargetQuantity, Value: r.goal[b][i]})
			}
		}
		r.want[b].targets = targets
	}
}

// sellInTheApp books the sales the owner made in the app, as BookHandSale does once it chose the parts, and
// has the paper broker, which takes none, know them too.
func (r *coursesRun) sellInTheApp() {
	r.t.Helper()
	ctx := context.Background()
	for b, e := range []*Engine{r.e, r.b} {
		for i, c := range r.courses {
			if c.app == 0 || r.sold[b][i] || e.waitsOnSplit(r.symbols[i]) || r.count(`trade_marks WHERE jump IS NOT NULL AND symbol = '`+r.symbols[i]+`'`) > 0 {
				continue
			}
			at := r.sessions[i][c.app].Open.Add(200 * time.Minute)
			if r.clock.Before(at.Add(c.appLate)) {
				continue
			}
			if c.split > 0 && c.app >= c.split && r.count(`trade_splits WHERE symbol = '`+r.symbols[i]+`'`) == 0 {
				continue // more shares than the ledger knows of
			}
			open, err := e.openIntents(ctx)
			if err != nil {
				r.t.Fatal(err)
			}
			if slices.ContainsFunc(open, func(in Intent) bool { return in.Symbol == r.symbols[i] }) {
				continue // refused while an order of the symbol is in flight
			}
			r.sold[b][i] = true
			fills, err := e.ledger.fills(ctx, BrokerPaper)
			if err != nil {
				r.t.Fatal(err)
			}
			shares, split := 0.0, false
			for _, f := range fills {
				if f.symbol != r.symbols[i] || !f.at.Before(at) {
					continue
				}
				if c.split > 0 && !split && f.day >= r.dates[i][c.split] {
					shares, split = math.Floor(shares*c.ratio+1e-9), true
				}
				if shares += f.quantity; f.side == SideSell {
					shares -= 2 * f.quantity
				}
			}
			if c.split > 0 && !split && c.app >= c.split {
				shares = math.Floor(shares*c.ratio + 1e-9)
			}
			quantity := math.Floor(shares / 4)
			paid := r.count(fmt.Sprintf(`trade_dividends WHERE book = '%s' AND symbol = '%s'`, e.Book(), r.symbols[i])) > 0
			if quantity == 0 || paid && c.app < c.dividend {
				continue // a distribution is booked once, on the shares known then
			}
			splits, err := readSplits(ctx, r.db)
			if err != nil {
				r.t.Fatal(err)
			}
			sale := fill{sleeve: "core", symbol: r.symbols[i], side: SideSell, quantity: quantity, price: 1, fx: 1, at: at, day: tradingDay(at), placed: at, hand: true}
			if replay(inOrder(append(fills, sale)), nil, splitsBySymbol(splits, allDays))["core"].oversold[r.symbols[i]] {
				continue // the bot has sold them since
			}
			currency := map[string]string{"KR": "KRW", "US": "USD"}[c.market]
			in := Intent{ClientOrderID: fmt.Sprintf("hand:%s:%d", e.Book(), i), Sleeve: "core", Broker: BrokerPaper, Mode: ModePaper, Symbol: r.symbols[i],
				Market: c.market, Currency: currency, Side: SideSell, OrderType: OrderMarket, Quantity: quantity, ExpectedAmount: 1, RiskPassed: true,
				Risk: json.RawMessage(`{"hand":{"orderId":"made-up","filled":1}}`), BrokerOrderID: fmt.Sprintf("made-up-%s-%d", e.Book(), i), CreatedAt: at}
			if err := e.ledger.bookHandSale(ctx, []Intent{in}, c.prices[c.app][1]*c.base(), c.fx(),
				AuditEntry{At: r.clock, Actor: webActor, Action: AuditRelease, Detail: json.RawMessage(`{}`)}); err != nil {
				r.t.Fatal(err)
			}
			if _, err := r.db.Exec(`INSERT INTO paper_orders (client_order_id, symbol, market, currency, side, order_type, quantity, state,
					avg_price, filled_at, created_at, book) VALUES (?, ?, ?, ?, 'sell', 'market', ?, 'filled', ?, ?, ?, ?)`, in.ClientOrderID,
				in.Symbol, c.market, currency, quantity, c.prices[c.app][1]*c.base(), at.UnixMilli(), at.UnixMilli(), e.Book()); err != nil {
				r.t.Fatal(err)
			}
			e.unmeasured = append(e.unmeasured, handDay{r.symbols[i], tradingDay(at)})
			if err := e.measureHands(ctx, r.clock); err != nil {
				r.t.Fatal(err)
			}
		}
	}
}

func (r *coursesRun) check(now time.Time) {
	r.t.Helper()
	r.clock = now
	for i, c := range r.courses {
		price, when := r.last(i)
		r.board.quotes[r.symbols[i]] = Quote{Market: c.market, Currency: map[string]string{"KR": "KRW", "US": "USD"}[c.market], Price: price, At: when}
	}
	r.aim()
	if err := r.e.step(context.Background()); err != nil {
		r.t.Fatalf("%s: %v", now, err)
	}
	r.sellInTheApp()
	r.askTheBot()
}

// askTheBot takes the bot's verdicts that are due.
func (r *coursesRun) askTheBot() {
	r.t.Helper()
	if !slices.ContainsFunc(r.courses, func(c course) bool { return c.bot > 0 }) {
		return
	}
	doubts, err := r.e.Doubts(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	for i, symbol := range r.symbols {
		k := slices.IndexFunc(doubts, func(d DoubtView) bool { return d.Symbol == symbol && d.Releasable })
		if k < 0 {
			r.doubted[i] = 0
			continue
		}
		if r.doubted[i]++; r.courses[i].bot == 0 || r.doubted[i] < r.courses[i].bot {
			continue
		}
		if _, err := r.e.NotASplit(context.Background(), Verdict{Symbol: symbol, Doubt: doubts[k].Doubt, Reason: "made up",
			Evidence: []string{"https://example.com/none"}}); err != nil {
			r.t.Fatalf("%s: a verdict the list allows: %v", r.clock, err)
		}
		r.verdicts++
		for _, e := range []*Engine{r.e, r.b} {
			if e.waitsOnSplit(symbol) {
				r.t.Fatalf("book %s still waits after the verdict", e.Book())
			}
		}
	}
}

// moments are the times of day of the checks: around 07:00, KRX's open, middle and close, the bars of the
// US and of KRX, and the US open, middle and close in Seoul.
var moments = []string{"05:45", "07:00", "07:01", "09:06", "09:07", "09:08", "10:36", "10:47", "12:10", "15:10", "20:36", "23:36", "23:37", "23:38", "23:47", "02:40"}

// live runs the checks from the first session to days after the last, each restart in 0..1 of the way a restart
// before a check. Book B's round is configured anew at the check roundAt.
func (r *coursesRun) live(restart func() bool, roundAt string) {
	r.t.Helper()
	r.again()
	r.check(at(r.t, shared.Seoul, "2026-12-21 09:00:30"))
	if _, _, err := r.e.ApplyHalt(context.Background(), resume, r.clock); err != nil {
		r.t.Fatal(err)
	}
	sessions := 0
	for _, c := range r.courses {
		sessions = max(sessions, len(c.prices))
	}
	last := r.sessions[0][sessions-1].Close.AddDate(0, 0, 7)
	for day := time.Date(2026, 12, 21, 0, 0, 0, 0, shared.Seoul); day.Before(last); day = day.AddDate(0, 0, 1) {
		for _, m := range slices.Sorted(slices.Values(moments)) {
			now := at(r.t, shared.Seoul, day.Format(shared.DateLayout)+" "+m+":00")
			if !now.After(r.clock) {
				continue
			}
			if roundAt != "" && now.Format("2006-01-02 15:04") == roundAt {
				r.round = 2
				r.again()
			} else if restart() {
				r.again()
			}
			was := r.b.ledger.since.Load()
			r.check(now)
			if since := r.b.ledger.since.Load(); since != was {
				r.roundAt = time.UnixMilli(since)
				for i := range r.phase[1] {
					r.phase[1][i], r.sold[1][i] = 0, false
				}
			}
		}
	}
}

type courseFill struct {
	symbol, side string
	day, booked  string
	at           time.Time
	shares, won  float64
	app          bool
}

// toldAfter reports whether a split in effect by date was not booked before book B's first round ended: no
// row of an ended round changes.
func (r *coursesRun) toldAfter(date string) bool {
	for i, c := range r.courses {
		if c.split > 0 && r.dates[i][c.split] <= date && r.count(fmt.Sprintf(`trade_splits WHERE symbol = '%s' AND at < %d`, r.symbols[i],
			r.roundAt.UnixMilli())) == 0 {
			return true
		}
	}
	return false
}

// undone reports whether f sold course i's shares after a split nothing told of, at a price that a real move
// had brought back to one before it: only the split's data tells those apart, and it came later.
func (r *coursesRun) undone(i int, f courseFill) bool {
	c := r.courses[i]
	if f.side != SideSell || f.app || c.split == 0 || f.day < r.dates[i][c.split] || r.count(fmt.Sprintf(`trade_splits WHERE symbol = '%s' AND at <= %d`,
		r.symbols[i], f.at.UnixMilli())) > 0 {
		return false
	}
	if r.count(fmt.Sprintf(`trade_split_doubts WHERE symbol = '%s' AND outcome = 'released' AND closed_at <= %d`, r.symbols[i], f.at.UnixMilli())) > 0 {
		return false // the bot was wrong, which the data mends
	}
	for _, p := range c.prices[:c.split] {
		if math.Abs(math.Log(f.won/f.shares/c.fx()/(p[2]*c.base()))) < math.Log(1.45) {
			return true
		}
	}
	return false
}

// verify compares every day's rows of both books with the prices, the split and the fills.
func (r *coursesRun) verify() (wrong []string) {
	r.t.Helper()
	same := func(a, b float64) bool { return math.Abs(a-b) <= 1e-6*max(1, math.Abs(a), math.Abs(b)) }
	for b, book := range []BookID{BookA, BookB} {
		fail := func(format string, args ...any) {
			wrong = append(wrong, fmt.Sprintf("book %s ", book)+fmt.Sprintf(format, args...))
		}
		rows, err := r.db.Query(`SELECT i.symbol, i.side, i.created_at, e.at, e.filled_quantity, e.filled_quantity * e.avg_price * e.fx,
				json_extract(i.risk, '$.hand') IS NOT NULL
			FROM trade_order_events e JOIN trade_intents i ON i.id = e.intent_id WHERE i.book = ? AND e.kind = 'filled' ORDER BY e.id`, book)
		if err != nil {
			r.t.Fatal(err)
		}
		var fills []courseFill
		for rows.Next() {
			var f courseFill
			var ordered, booked int64
			if err := rows.Scan(&f.symbol, &f.side, &ordered, &booked, &f.shares, &f.won, &f.app); err != nil {
				r.t.Fatal(err)
			}
			f.at = time.UnixMilli(booked)
			f.day, f.booked = tradingDay(time.UnixMilli(ordered)), tradingDay(f.at)
			fills = append(fills, f)
		}
		rows.Close()
		slices.SortStableFunc(fills, func(a, b courseFill) int { return a.at.Compare(b.at) })
		if slices.ContainsFunc(fills, func(f courseFill) bool { return r.undone(slices.Index(r.symbols, f.symbol), f) }) {
			r.t.Logf("book %s sold after a split that a fall had undone", book)
			return wrong
		}
		bought := map[string]bool{}
		for _, f := range fills {
			bought[f.symbol] = bought[f.symbol] || f.side == SideBuy
		}
		if len(bought) != len(r.courses) {
			st, err := NewBookLedger(r.db, book).State(context.Background())
			if refused := r.count(`trade_intents WHERE state = 'rejected' AND side = 'buy' AND book = '` + string(book) + `'`); err != nil ||
				st.Halt == HaltActive && refused == 0 && (b == 0 || r.round == 0 || !r.roundAt.IsZero()) { // a round waits while book A is halted
				fail("bought %v only: %+v, %v", bought, st, err)
			}
		}
		round := "" // the trading day book B's second round starts in
		if b == 1 && !r.roundAt.IsZero() {
			round = tradingDay(r.roundAt)
		}
		l := NewBookLedger(r.db, book)
		days, err := l.PnL(context.Background(), BrokerPaper, "", allDays)
		if err != nil {
			r.t.Fatal(err)
		}
		if len(days) == 0 {
			fail("has no rows")
		}
		for _, row := range days {
			if row.Date < round && r.toldAfter(row.Date) {
				continue
			}
			held, err := l.Positions(context.Background(), row.Date, BrokerPaper)
			if err != nil {
				r.t.Fatal(err)
			}
			unrealized, realized, n := 0.0, 0.0, 0
			var late []float64
			for i, c := range r.courses {
				shares, cost, before, seen := 0.0, 0.0, 0.0, false
				split := func(day string) {
					if c.split == 0 || seen || day < r.dates[i][c.split] {
						return
					}
					shares, seen = shares*c.ratio, true
					// The part of a share is paid at the price the split was booked at.
					if part := shares - math.Floor(shares+1e-9); part > 1e-9 {
						var price, fx float64
						if err := r.db.QueryRow(`SELECT price, fx FROM trade_splits WHERE symbol = ?`, r.symbols[i]).Scan(&price, &fx); err != nil {
							r.t.Fatal(err)
						}
						if row.Date == r.dates[i][c.split] {
							realized += part * (price*fx - cost/shares)
						}
						shares, cost = shares-part, cost-cost/shares*part
					}
				}
				for _, f := range fills {
					if f.symbol != r.symbols[i] || f.day > row.Date || round != "" && (f.at.Before(r.roundAt)) != (row.Date < round) {
						continue
					}
					split(f.day)
					if f.side == SideBuy {
						shares, cost = shares+f.shares, cost+f.won
					} else {
						// Sold on the count before a split the bot had told to be none, it was no more than there were.
						sold := min(f.shares, shares)
						if sold <= 0 {
							continue
						}
						part := cost / shares * sold
						if f.booked == row.Date {
							realized += f.won*sold/f.shares - part
						}
						shares, cost = shares-sold, cost-part
					}
					if c.dividend > 0 && f.day < r.dates[i][c.dividend] {
						before = shares
						if c.split > 0 && c.split < c.dividend && !seen {
							before = math.Floor(before*c.ratio + 1e-9)
						}
					}
				}
				split(row.Date)
				if pay := r.dates[i][c.dividend+3]; c.dividend > 0 && before > 0 && row.Date >= pay {
					tax := map[string]float64{"KR": 0.154, "US": 0.15}[c.market]
					want := before * 0.02 * c.base() * (1 - tax) * c.fx()
					var net float64
					var at int64
					if err := r.db.QueryRow(`SELECT net, at FROM trade_dividends WHERE book = ? AND symbol = ?`, book, r.symbols[i]).
						Scan(&net, &at); err != nil || !same(net, want) {
						fail("%s: distribution of %g, want %g (%v)", r.symbols[i], net, want, err)
					}
					if row.Date == pay {
						realized += want
						if tradingDay(time.UnixMilli(at)) > pay {
							late = append(late, want)
						}
					}
				}
				if shares == 0 {
					continue
				}
				n++
				price := 0.0
				for k, p := range c.prices {
					if r.dates[i][k] <= row.Date {
						price = p[2] * c.base()
					}
				}
				unrealized += shares*price*c.fx() - cost
				if k := slices.IndexFunc(held, func(p Position) bool { return p.Symbol == r.symbols[i] }); k < 0 {
					fail("%s %s: no holding, want %g", row.Date, r.symbols[i], shares)
				} else if p := held[k]; !same(p.Quantity, shares) || !same(p.Close, price) || !same(p.Cost, cost) {
					fail("%s %s: %g at %.5g that cost %.0f, want %g at %.5g that cost %.0f", row.Date, r.symbols[i], p.Quantity, p.Close,
						p.Cost, shares, price, cost)
				}
			}
			// A distribution booked after its day was closed leaves the day's row, unless a doubt measured it anew.
			for mask := range 1 << len(late) {
				without := realized
				for k, v := range late {
					without -= v * float64(mask>>k&1)
				}
				if same(row.Realized, without) {
					realized = without
					break
				}
			}
			if len(held) != n || !same(row.Unrealized, unrealized) || !same(row.Realized, realized) {
				fail("%s: %d holdings, unrealized %.0f, realized %.0f; want %d, %.0f, %.0f", row.Date, len(held), row.Unrealized,
					row.Realized, n, unrealized, realized)
			}
		}
		// A book that bought after a jump knows the price of its shares.
		for i, symbol := range r.symbols {
			for _, date := range r.dates[i] {
				if r.count(fmt.Sprintf(`trade_day_doubts WHERE book = '%s' AND symbol = '%s' AND date = '%s'`, book, symbol, date)) > 0 &&
					!slices.ContainsFunc(fills, func(f courseFill) bool { return f.symbol == symbol && f.day < date }) {
					fail("%s: %s in doubt on the day it was bought", date, symbol)
				}
			}
		}
		if n := r.count(`trade_day_doubts WHERE settled_at IS NULL AND book = '` + string(book) + `'`); n != 0 {
			fail("ends with %d days in doubt", n)
		}
	}
	for _, e := range []*Engine{r.e, r.b} {
		if len(e.splits.holds) != 0 {
			wrong = append(wrong, fmt.Sprintf("book %s ends holding %v", e.Book(), e.splits.holds))
		}
	}
	return wrong
}

// namedCourses are courses whose days were once measured wrong.
var namedCourses = []struct {
	name     string
	course   course
	restarts int    // a restart before every nth check (0: none)
	round    string // when book B's next round is configured ("": never)
}{
	{"the bot tells a fall", course{prices: [][3]float64{{1, 1, 1}, {0.6, 0.6, 0.6}, {0.6, 0.6, 0.6}, {0.6, 0.6, 0.6}},
		toss: []int{0, 3, 2, 1}, yahoo: []int{0, 3, 2, 1}, bot: 3}, 4, ""},
	{"the bot takes a 2:1 split for a fall, its data comes two days later", course{prices: [][3]float64{{1, 1, 1}, {0.5, 0.5, 0.51}, {0.5, 0.49, 0.5},
		{0.5, 0.5, 0.5}}, toss: []int{0, 3, 3, 2}, yahoo: []int{0, 3, 3, 2}, split: 1, ratio: 2, data: 48 * time.Hour, bot: 2, dividend: 0}, 4, ""},
	{"book B's round ends while a fall is in doubt", course{prices: [][3]float64{{1, 1, 1}, {0.6, 0.6, 0.6}, {0.6, 0.6, 0.6}, {0.6, 0.6, 0.6}},
		toss: []int{0, 1, 0, 0}, yahoo: []int{0, 1, 0, 0}}, 0, "2026-12-23 07:01"},
	{"a distribution paid while a split is in doubt", course{prices: [][3]float64{{1, 1, 1}, {1, 1, 1}, {0.6, 0.6, 0.6}, {0.2, 0.2, 0.2},
		{0.2, 0.2, 0.2}, {0.2, 0.2, 0.2}}, toss: []int{0, 0, 3, 3, 2, 1}, yahoo: []int{0, 0, 3, 3, 2, 1}, split: 3, ratio: 3, data: 5 * time.Minute,
		dividend: 1}, 0, ""},
	{"shares sold in the app on the day of a fall, a 2:1 split the next", course{prices: [][3]float64{{1, 1, 1}, {0.6, 0.6, 0.6}, {0.3, 0.3, 0.3},
		{0.3, 0.3, 0.3}}, toss: []int{0, 1, 0, 0}, yahoo: []int{0, 1, 0, 0}, split: 2, ratio: 2, data: 5 * time.Minute, app: 1}, 0, ""},
	{"the bar of a fall is late and a 2:1 split follows", course{prices: [][3]float64{{1, 1, 1}, {0.6, 0.6, 0.6}, {0.3, 0.3, 0.3}, {0.3, 0.3, 0.3}},
		toss: []int{0, 1, 0, 0}, yahoo: []int{0, 1, 0, 0}, split: 2, ratio: 2, data: 5 * time.Minute}, 0, ""},
	{"a 1:2 reverse split that looks undone the next day", course{prices: [][3]float64{{0.9894, 0.9701, 0.9906}, {0.9716, 0.9641, 0.9398},
		{1.886, 1.889, 1.941}, {1.255, 1.269, 1.249}, {1.238, 1.244, 1.249}, {1.225, 1.195, 1.208}, {1.192, 1.179, 1.148}, {1.134, 1.156, 1.137}},
		toss: []int{1, 0, 2, 1, 0, 2, 1, 1}, yahoo: []int{0, 2, 1, 0, 1, 1, 0, 0}, split: 2, ratio: 0.5, data: 24 * time.Hour}, 0, ""},
	{"a fall, a 5:1 split the next day", course{prices: [][3]float64{{1.015, 0.989, 1.011}, {0.6765, 0.6633, 0.678},
		{0.1367, 0.1326, 0.133}, {0.1325, 0.1294, 0.1257}, {0.06948, 0.07126, 0.07079}, {0.07179, 0.07144, 0.07002}, {0.06921, 0.06784, 0.06861},
		{0.06745, 0.03036, 0.02969}}, toss: []int{0, 0, 1, 0, 1, 1, 0, 1}, yahoo: []int{2, 1, 1, 0, 2, 1, 2, 2}, split: 2, ratio: 5, data: 24 * time.Hour}, 0, ""},
	{"book A tells the fall as book B books the split", course{prices: [][3]float64{{1.017, 1.019, 0.9923}, {0.987, 0.9715, 0.9986},
		{0.9948, 0.9721, 0.9601}, {0.9733, 0.569, 0.5572}, {0.5503, 0.8242, 0.8433}, {0.4857, 0.4939, 0.4892}, {0.09693, 0.09423, 0.09546},
		{0.09675, 0.09654, 0.09582}}, toss: []int{0, 0, 0, 0, 0, 1, 1, 0}, yahoo: []int{0, 1, 0, 2, 1, 0, 2, 1}, split: 6, ratio: 5, data: 5 * time.Minute}, 6, ""},
	{"a rise, a 1:2 reverse split two days later", course{prices: [][3]float64{{1, 0.9991, 1.011}, {0.9914, 1.006, 1.004}, {0.9971, 1.016, 1.046},
		{1.064, 0.4942, 0.4795}, {1.086, 1.099, 1.069}, {1.055, 1.047, 1.044}, {2.1, 2.128, 2.114}, {2.112, 2.156, 2.205}},
		toss: []int{2, 1, 2, 1, 0, 0, 0, 0}, yahoo: []int{0, 0, 0, 0, 2, 1, 0, 0}, split: 6, ratio: 0.5, data: 48 * time.Hour}, 6, ""},
	{"a 1:2 reverse split and a fall that undoes it", course{prices: [][3]float64{{0.98, 0.9732, 0.9502}, {0.5085, 0.4953, 0.4908},
		{0.4828, 0.4741, 0.4671}, {0.4695, 0.4825, 0.4736}, {1.07, 1.042, 1.05}, {1.033, 1.023, 1.02}, {2.056, 2.06, 2.063}, {0.9532, 0.9622, 0.9639}},
		toss: []int{0, 1, 0, 2, 2, 1, 0, 0}, yahoo: []int{1, 0, 0, 0, 0, 0, 0, 0}, split: 6, ratio: 0.5, data: 3 * time.Hour, adjusts: true, sell: 2}, 0, ""},
	{"four falls and a 3:1 split", course{prices: [][3]float64{{0.9929, 0.9671, 0.9643}, {0.6353, 0.6297, 0.6193}, {0.3661, 0.3702, 0.3808},
		{0.162, 0.1643, 0.1655}, {0.1686, 0.1702, 0.1752}, {0.1053, 0.1037, 0.1011}, {0.03364, 0.03422, 0.03319}, {0.03303, 0.03324, 0.03304}},
		toss: []int{0, 0, 0, 0, 0, 2, 2, 1}, yahoo: []int{0, 0, 0, 0, 2, 1, 1, 0}, split: 6, ratio: 3, data: 24 * time.Hour, sell: 3}, 0, ""},
	{"a fall, a 5:1 split two days before its data", course{prices: [][3]float64{{0.9977, 0.9688, 0.9784}, {0.9923, 1.007, 1.019},
		{0.6694, 0.6495, 0.6686}, {0.134, 0.1314, 0.1328}, {0.1342, 0.1369, 0.1332}, {0.07041, 0.0696, 0.06813}, {0.0686, 0.0696, 0.07132},
		{0.07119, 0.09732, 0.09623}}, toss: []int{0, 0, 2, 1, 1, 1, 1, 2}, yahoo: []int{0, 0, 0, 0, 0, 0, 2, 1}, split: 3, ratio: 5, data: 48 * time.Hour,
		adjusts: true, sell: 1}, 0, ""},
	{"a fall sold into, a 5:1 split", course{prices: [][3]float64{{0.9929, 1, 0.9787}, {0.973, 0.9523, 0.9313}, {0.9202, 0.934, 0.9341},
		{0.9165, 0.944, 0.9344}, {0.4005, 0.3901, 0.3832}, {0.07699, 0.07786, 0.07703}, {0.07719, 0.07922, 0.07709}, {0.07616, 0.07752, 0.07678}},
		toss: []int{0, 2, 2, 1, 0, 0, 2, 1}, yahoo: []int{2, 1, 0, 2, 2, 1, 1, 0}, split: 5, ratio: 5, data: 5 * time.Minute, adjusts: true, sell: 4}, 0, ""},
	{"book B buys on the day of a 1:5 reverse split", course{prices: [][3]float64{{1.01, 1.008, 1.035}, {5.2, 5.1, 5.17}, {5.1, 5.2, 5.1},
		{5.1, 5, 5.05}}, toss: []int{0, 0, 0, 0}, yahoo: []int{0, 0, 0, 0}, split: 1, ratio: 0.2, data: 48 * time.Hour, buy: [2]int{0, 1}}, 0, ""},
	{"two falls, a 2:1 split known before its open", course{prices: [][3]float64{{0.9939, 0.9759, 0.9516}, {0.5752, 0.5914, 0.5946},
		{0.2617, 0.2636, 0.2671}, {0.1321, 0.1289, 0.1299}, {0.1299, 0.1576, 0.1611}, {0.1604, 0.1414, 0.1445}, {0.08445, 0.08409, 0.08647},
		{0.08677, 0.0864, 0.085}}, toss: []int{0, 0, 0, 1, 0, 0, 1, 0}, yahoo: []int{0, 2, 2, 1, 0, 2, 1, 1}, split: 3, ratio: 2, data: -time.Hour}, 6, ""},
	{"a fall, a 5:1 split four days before its data", course{prices: [][3]float64{{1.007, 0.9781, 0.9557}, {0.584, 0.5862, 0.5867},
		{0.117, 0.119, 0.1166}, {0.1156, 0.1187, 0.1222}, {0.1208, 0.1229, 0.1262}, {0.1252, 0.1258, 0.1278}, {0.1279, 0.1294, 0.1275},
		{0.1267, 0.1276, 0.1298}}, toss: []int{0, 0, 2, 2, 0, 0, 0, 0}, yahoo: []int{0, 1, 0, 0, 0, 2, 1, 0}, split: 2, ratio: 5, data: 96 * time.Hour}, 6, ""},
}

func TestDaysOfNamedCourses(t *testing.T) {
	for _, tc := range namedCourses {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.course.market = "US"
			run, n := newCoursesRun(t, []course{tc.course}), 0
			run.live(func() bool { n++; return tc.restarts > 0 && n%tc.restarts == 0 }, tc.round)
			if wrong := run.verify(); len(wrong) > 0 {
				t.Error(strings.Join(wrong, "\n"))
			}
		})
	}
}

// randomCourse is a course of a fall, a rise or a split here and there, more of them next to each other than
// a market has.
func randomCourse(r *rand.Rand, market string) course {
	u := func(a, b float64) float64 { return a + (b-a)*r.Float64() }
	c := course{market: market, buy: [2]int{r.IntN(3), r.IntN(3)}}
	if market == "KR" {
		// Within its price limit a KRX symbol jumps by a split alone.
		c.split = r.IntN(6)
	} else if r.IntN(4) > 0 {
		c.split = 1 + r.IntN(5)
	}
	if c.split > 0 {
		c.ratio = []float64{2, 3, 5, 0.5, 0.2, 0.1}[r.IntN(6)]
		c.data = []time.Duration{-time.Hour, 5 * time.Minute, 3 * time.Hour, 24 * time.Hour, 48 * time.Hour, 96 * time.Hour}[r.IntN(6)]
		c.adjusts = r.IntN(2) == 0
	}
	if r.IntN(2) == 0 {
		c.sell = 1 + r.IntN(6)
	}
	if r.IntN(2) == 0 {
		c.dividend = 1 + r.IntN(4)
	}
	if r.IntN(3) == 0 {
		c.app, c.appLate = 1+r.IntN(6), time.Duration(r.IntN(80))*time.Hour
	}
	if r.IntN(2) == 0 {
		c.bot = 1 + r.IntN(12)
	}
	last := 1.0
	late := func(of []int) int {
		days := []int{0, 0, 0, 1, 2, 3}[r.IntN(6)]
		if n := len(of); n > 0 {
			days = max(days, of[n-1]-1) // a source has its bars in order
		}
		return days
	}
	for k := range 7 {
		gap, middle := u(0.98, 1.02), u(0.97, 1.03)
		if near := c.split > 0 && k >= c.split-2 && k <= c.split+2; k > 0 && k != c.split {
			switch x := r.IntN(20); {
			case market == "KR" && x < 4:
				gap = u(0.72, 0.95)
			case market == "US" && (x < 3 || near && x < 8):
				gap = u(0.35, 0.68)
			case market == "US" && x == 19:
				gap = u(1.5, 2.4)
			case market == "US" && x == 18:
				middle = u(0.45, 1.6)
			}
		}
		if k == c.split && k > 0 {
			gap /= c.ratio
		}
		p := [3]float64{last * gap, last * gap * middle, last * gap * middle * u(0.97, 1.03)}
		last = p[2]
		c.prices = append(c.prices, p)
		c.toss, c.yahoo = append(c.toss, late(c.toss)), append(c.yahoo, late(c.yahoo))
	}
	return c
}

// TestDaysOfRandomCourses runs a few seeds. SPLIT_SEEDS=n and SPLIT_SEED=first run more of them.
func TestDaysOfRandomCourses(t *testing.T) {
	seeds, first := 12, 1
	if n, err := strconv.Atoi(os.Getenv("SPLIT_SEEDS")); err == nil {
		seeds = n
	}
	if n, err := strconv.Atoi(os.Getenv("SPLIT_SEED")); err == nil {
		first = n
	}
	for seed := first; seed < first+seeds; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewPCG(uint64(seed), 1))
			run := newCoursesRun(t, []course{randomCourse(r, "KR"), randomCourse(r, "US")})
			t.Logf("%+v", run.courses)
			round := ""
			if r.IntN(4) == 0 {
				round = fmt.Sprintf("2026-12-%d 07:01", 23+r.IntN(2))
			}
			every := r.IntN(8)
			run.live(func() bool { return every > 0 && r.IntN(every) == 0 }, round)
			t.Logf("%d verdicts", run.verdicts)
			if wrong := run.verify(); len(wrong) > 0 {
				t.Errorf("%s\n%+v\nround %q, restarts 1/%d", strings.Join(wrong, "\n"), run.courses, round, every)
			}
		})
	}
}
