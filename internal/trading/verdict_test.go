package trading

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"stocks/internal/brokerapi/toss/tosstest"
	"stocks/internal/shared"
)

const madeUpLink = "https://example.com/filing/1"

// verdictOn is the bot's verdict on d.
func verdictOn(d DoubtView) Verdict {
	return Verdict{Symbol: d.Symbol, Doubt: d.Doubt, Reason: "공시에 분할이 없음", Evidence: []string{madeUpLink}}
}

func doubtsOf(t *testing.T, e *Engine) []DoubtView {
	t.Helper()
	got, err := e.Doubts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// refusedWith checks that err is a refusal of status with words in it.
func refusedWith(t *testing.T, when string, err error, status int, words string) {
	t.Helper()
	var refused *releaseRefusal
	if !errors.As(err, &refused) || refused.status != status || !strings.Contains(refused.text, words) {
		t.Errorf("%s: %v, want %d %q", when, err, status, words)
	}
}

// verdictRig is two books that hold symbol since 2026-12-21, book B half as many shares.
type verdictRig struct {
	*booksRig
	store  *splitStore
	alerts *Alerts
	symbol string
	unit   float64
	core   []Sleeve
	half   *moveAdjust
	fx     float64
}

func newVerdictRig(t *testing.T, symbol string, weight float64) *verdictRig {
	t.Helper()
	r := &verdictRig{symbol: symbol, unit: 10_000, fx: 1, half: &moveAdjust{Adjustment{Multiplier: 0.5, Source: "test-v1", Key: "k1"}},
		core:   []Sleeve{{ID: "core", Weight: 0.5, PositionWeight: 1, Strategy: weigh(symbol, weight)}},
		alerts: NewAlerts(func(context.Context, []byte) error { return nil }, "")}
	if symbol == "ZZZZ" {
		r.unit, r.fx = 10, 1_400
	}
	r.booksRig = newBooksRig(t, r.core, r.core, r.half)
	r.store = &splitStore{now: func() time.Time { return r.clock }}
	r.store.wire(&r.cfg)
	r.cfg.Alerts = r.alerts
	r.cfg.Guard.PriceJump = 1
	r.restartBooks(r.core, r.half)
	r.trade(r.open("2026-12-21", 0), 1)
	if _, _, err := r.e.ApplyHalt(context.Background(), resume, r.clock); err != nil {
		t.Fatal(err)
	}
	r.trade(r.open("2026-12-21", time.Minute), 1)
	r.trade(r.open("2026-12-21", 2*time.Minute), 0.999)
	r.trade(r.open("2026-12-21", 5*time.Hour), 1)
	r.morning("2026-12-22")
	drain(r.alerts)
	return r
}

// open is after past the first orders of the session of date.
func (r *verdictRig) open(date string, after time.Duration) time.Time {
	market := "KR"
	if r.symbol == "ZZZZ" {
		market = "US"
	}
	s, ok := OrderSession(market, at(r.t, shared.MarketLocation(market), date+" 12:00:00"))
	if !ok {
		r.t.Fatalf("%s is no session", date)
	}
	return s.Open.Add(6*time.Minute + after)
}

// trade is a check at now with the symbol at price, in units of what it was bought at.
func (r *verdictRig) trade(now time.Time, price float64) {
	r.t.Helper()
	r.clock = now
	r.quote(r.symbol, price*r.unit, time.Second)
	if err := r.e.step(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

func (r *verdictRig) morning(date string) {
	r.t.Helper()
	r.at(date + " 07:00:00")
	if err := r.e.step(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

func (r *verdictRig) dayRow(l *Ledger, date string) (unrealized, closing float64) {
	r.t.Helper()
	rows, err := l.PnL(context.Background(), BrokerPaper, date, date)
	ps, err2 := l.Positions(context.Background(), date, BrokerPaper)
	if err != nil || err2 != nil || len(rows) != 1 || len(ps) != 1 {
		r.t.Fatalf("book %s %s: %+v, %+v (%v, %v)", l.Book(), date, rows, ps, err, err2)
	}
	return rows[0].Unrealized, ps[0].Close
}

// The bot tells that a jump is no split, on the day of it or after the next 07:00: both books count it once, on
// its day, their orders are free, and nothing is sent or resumed by the verdict itself. A restart and the bars that come later
// change nothing.
func TestVerdictFreesTheSymbolInBothBooks(t *testing.T) {
	for _, symbol := range []string{"A000001", "ZZZZ"} {
		for _, price := range []float64{0.6, 1.7} {
			for _, nextDay := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s to %g, the next day %v", symbol, price, nextDay), func(t *testing.T) {
					r := newVerdictRig(t, symbol, 0.08)
					ctx := context.Background()
					first := r.open("2026-12-22", 0)
					r.trade(first, price)
					if nextDay {
						r.trade(r.open("2026-12-22", 5*time.Hour), price)
						r.morning("2026-12-23")
					}
					a, b := held(t, r.e, symbol), held(t, r.b, symbol)
					list := doubtsOf(t, r.e)
					if len(list) != 1 {
						t.Fatalf("doubts = %+v", list)
					}
					d := list[0]
					change := (price - 1) * r.unit * r.fx
					if d.Symbol != symbol || d.Why != splitMissing || !d.Releasable || d.Blocked != "" || !d.Since.Equal(first) || d.Known == nil ||
						*d.Known != (DoubtPrice{"2026-12-21", r.unit}) || !near(d.Price, price*r.unit) || !near(d.Change, price-1) || d.Ratio != nearestRatio(1/price) ||
						len(d.Books) != 2 || len(d.Bars) != 2 {
						t.Fatalf("doubt = %+v", d)
					}
					for i, want := range []DoubtBook{{Book: BookA, Shares: a, Change: a * change}, {Book: BookB, Shares: b, Change: b * change}} {
						want.From, want.Halt, want.Expected = "2026-12-22", HaltActive, HaltActive
						if !nextDay {
							want.DayPnL = want.Change
						}
						if want.Change < 0 {
							want.Drawdown = -want.Change
						}
						if got := d.Books[i]; !near(got.Change, want.Change) || !near(got.DayPnL, want.DayPnL) || !near(got.Drawdown, want.Drawdown) || got.Shares != want.Shares ||
							got.From != want.From || got.Halt != want.Halt || got.Expected != want.Expected {
							t.Errorf("book %s = %+v, want %+v", want.Book, got, want)
						}
					}
					intents := len(r.intentsOf(r.ledger)) + len(r.intentsOf(r.lb))
					drain(r.alerts)
					if _, err := r.e.NotASplit(ctx, verdictOn(d)); err != nil {
						t.Fatal(err)
					}
					free := func(when string) {
						t.Helper()
						if r.e.waitsOnSplit(symbol) || r.b.waitsOnSplit(symbol) || len(doubtsOf(t, r.e)) != 0 {
							t.Fatalf("%s: still held", when)
						}
					}
					free("after the verdict")
					if n := len(r.intentsOf(r.ledger)) + len(r.intentsOf(r.lb)); n != intents || r.haltOf(r.ledger) != HaltActive || r.haltOf(r.lb) != HaltActive {
						t.Fatalf("the verdict made %d orders, states %s and %s", n-intents, r.haltOf(r.ledger), r.haltOf(r.lb))
					}
					if got := drain(r.alerts); len(got) != 1 || !strings.Contains(got[0], "봇") || !strings.Contains(got[0], madeUpLink) || !strings.Contains(got[0], "공시에 분할이 없음") {
						t.Fatalf("alerts = %q", got)
					}
					for _, l := range []*Ledger{r.ledger, r.lb} {
						audit, err := l.Audit(ctx, 1)
						if err != nil || len(audit) != 1 || audit[0].Action != AuditRelease || audit[0].Actor.Kind != ActorAuto {
							t.Fatalf("book %s's audit = %+v, %v", l.Book(), audit, err)
						}
						var got verdictDetail
						if err := json.Unmarshal(audit[0].Detail, &got); err != nil || got.By != "bot" || !got.NoSplit || got.Symbol != symbol || got.Reason != "공시에 분할이 없음" ||
							!slices.Equal(got.Evidence, []string{madeUpLink}) || got.Price != d.Price {
							t.Fatalf("detail = %s (%v)", audit[0].Detail, err)
						}
					}
					rows := func(when string) {
						t.Helper()
						for l, shares := range map[*Ledger]float64{r.ledger: a, r.lb: b} {
							if u, c := r.dayRow(l, "2026-12-22"); !near(u, shares*change) || !near(c, price*r.unit) {
								t.Errorf("%s: book %s's day of the jump = %v at %v, want %v", when, l.Book(), u, c, shares*change)
							}
						}
					}
					if nextDay {
						rows("at once")
					} else {
						r.trade(r.open("2026-12-22", 5*time.Hour), price)
						r.morning("2026-12-23")
					}
					rows("the next morning")
					r.restartBooks(r.core, r.half)
					r.morning("2026-12-23")
					free("after a restart")
					r.store.toss = []Close{{"2026-12-21", r.unit}, {"2026-12-22", price * r.unit}}
					r.store.yahoo = r.store.toss
					r.trade(r.open("2026-12-23", 0), price)
					free("after the bars")
					rows("after the bars")
					u, _ := r.dayRow(r.ledger, "2026-12-22")
					var day float64
					for _, v := range mustBooks(t, r.e) {
						for _, l := range v.lots {
							day += l.qty*price*r.unit*r.fx - l.cost
						}
					}
					if !near(day, u) {
						t.Errorf("the jump counts again the next day: %v after %v", day, u)
					}
				})
			}
		}
	}
}

func mustBooks(t *testing.T, e *Engine) map[string]*positions {
	t.Helper()
	books, err := e.books(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return books
}

// The loss the verdict counts reaches the daily loss limit: the list says so, and the next check that decides
// an order applies it, not the verdict.
func TestVerdictLeavesTheLimitsToTheNextCheck(t *testing.T) {
	r := newVerdictRig(t, "A000001", 0.19) // 47 shares
	r.trade(r.open("2026-12-22", 0), 0.5)
	d := doubtsOf(t, r.e)[0]
	if got := d.Books[0]; got.Expected != HaltReducing || got.Trigger != TriggerDailyLoss || got.Halt != HaltActive || r.haltOf(r.ledger) != HaltActive {
		t.Fatalf("book A = %+v", got)
	}
	if _, err := r.e.NotASplit(context.Background(), verdictOn(d)); err != nil || r.haltOf(r.ledger) != HaltActive {
		t.Fatalf("after the verdict: %s, %v", r.haltOf(r.ledger), err)
	}
	r.trade(r.open("2026-12-22", time.Minute), 0.5)
	if st, err := r.ledger.State(context.Background()); err != nil || st.Halt != HaltReducing || st.Reason != string(TriggerDailyLoss) {
		t.Fatalf("after the next check: %+v, %v", st, err)
	}
}

// A second jump after a verdict is a doubt of its own, which the first verdict's name does not end; without a
// verdict the bars do.
func TestVerdictIsOfOneDoubt(t *testing.T) {
	r := newVerdictRig(t, "A000001", 0.08)
	ctx := context.Background()
	r.trade(r.open("2026-12-22", 0), 0.6)
	first := doubtsOf(t, r.e)[0]
	if _, err := r.e.NotASplit(ctx, verdictOn(first)); err != nil {
		t.Fatal(err)
	}
	_, err := r.e.NotASplit(ctx, verdictOn(first))
	refusedWith(t, "the same again", err, http.StatusConflict, "이미 풀었습니다")
	r.trade(r.open("2026-12-22", 5*time.Hour), 0.6)
	r.morning("2026-12-23")
	r.trade(r.open("2026-12-23", 0), 0.3)
	second := doubtsOf(t, r.e)
	if len(second) != 1 || second[0].ID == first.ID || *second[0].Known != (DoubtPrice{"2026-12-22", 6_000}) || !r.e.waitsOnSplit("A000001") || !r.b.waitsOnSplit("A000001") {
		t.Fatalf("after the second jump: %+v", second)
	}
	_, err = r.e.NotASplit(ctx, verdictOn(first))
	refusedWith(t, "the first's name", err, http.StatusConflict, "이미 끝난 의심")
	other := verdictOn(second[0])
	other.Symbol = "A000002"
	_, err = r.e.NotASplit(ctx, other)
	refusedWith(t, "another symbol", err, http.StatusNotFound, "그런 의심이 없습니다")
	r.trade(r.open("2026-12-23", 5*time.Hour), 0.3)
	r.morning("2026-12-24")
	r.store.toss = []Close{{"2026-12-21", 10_000}, {"2026-12-22", 6_000}, {"2026-12-23", 3_000}}
	r.store.yahoo = r.store.toss
	r.trade(r.open("2026-12-24", 0), 0.3)
	if len(doubtsOf(t, r.e)) != 0 || r.e.waitsOnSplit("A000001") || r.b.waitsOnSplit("A000001") {
		t.Fatal("the bars did not end the doubt nobody released")
	}
	_, err = r.e.NotASplit(ctx, verdictOn(second[0]))
	refusedWith(t, "one the bars ended", err, http.StatusConflict, "저절로 풀렸습니다")
	if n := r.count(`trade_split_doubts WHERE outcome = 'released'`); n != 1 {
		t.Errorf("%d released", n)
	}
}

// Only what the server knows nothing against is released. Each refusal changes nothing.
func TestVerdictRefusals(t *testing.T) {
	doubted := func(t *testing.T) (*verdictRig, DoubtView) {
		t.Helper()
		r := newVerdictRig(t, "A000001", 0.08)
		r.trade(r.open("2026-12-22", 0), 0.5)
		return r, doubtsOf(t, r.e)[0]
	}
	still := func(t *testing.T, r *verdictRig) {
		t.Helper()
		if !r.e.waitsOnSplit("A000001") || !r.b.waitsOnSplit("A000001") || r.count(`trade_split_doubts WHERE closed_at IS NULL`) != 1 ||
			r.count(`trading_audit WHERE action = 'release'`) != 0 || r.count(`trade_marks WHERE jump IS NOT NULL`) != 1 {
			t.Fatal("a refusal changed something")
		}
	}
	for _, tc := range []struct {
		name   string
		before func(r *verdictRig, v *Verdict)
		status int
		words  string
	}{
		{"no reason", func(_ *verdictRig, v *Verdict) { v.Reason = " " }, 400, "사유"},
		{"a long reason", func(_ *verdictRig, v *Verdict) { v.Reason = strings.Repeat("가", 501) }, 400, "사유"},
		{"a reason of lines", func(_ *verdictRig, v *Verdict) { v.Reason = "a\nb" }, 400, "사유"},
		{"no evidence", func(_ *verdictRig, v *Verdict) { v.Evidence = nil }, 400, "근거"},
		{"evidence that is no link", func(_ *verdictRig, v *Verdict) { v.Evidence = []string{"file:///etc/passwd"} }, 400, "근거"},
		{"no doubt", func(_ *verdictRig, v *Verdict) { v.Doubt = "1" }, 400, "doubt"},
		{"another doubt", func(_ *verdictRig, v *Verdict) { v.Doubt = "99:5000" }, 404, "그런 의심이 없습니다"},
		{"the price has moved", func(r *verdictRig, _ *Verdict) { r.quote("A000001", 4_300, time.Second) }, 409, "크게 바뀌었습니다"},
		{"the price is back", func(r *verdictRig, _ *Verdict) { r.quote("A000001", 9_900, time.Second) }, 409, "이미 풀리는"},
		{"the prices do not read", func(r *verdictRig, _ *Verdict) { r.board.fail = errMadeUpRead }, 502, "시세"},
		{"no price of it", func(r *verdictRig, _ *Verdict) { delete(r.board.quotes, "A000001") }, 502, "시세"},
		{"a split is stored", func(r *verdictRig, _ *Verdict) { r.store.splits = []Split{{"A000001", "2026-12-22", 2, 1}} }, 409, "자료가 있습니다"},
		{"a split of tomorrow is stored", func(r *verdictRig, _ *Verdict) { r.store.splits = []Split{{"A000001", "2026-12-23", 2, 1}} }, 409, "자료가 있습니다"},
		{"a source has adjusted its bars", func(r *verdictRig, _ *Verdict) { r.store.yahoo = []Close{{"2026-12-21", 5_000}} }, 409, "이미 액면분할"},
		{"the bars tell a fall", func(r *verdictRig, _ *Verdict) {
			r.store.toss = []Close{{"2026-12-21", 10_000}, {"2026-12-22", 5_000}}
			r.store.yahoo = r.store.toss
		}, 409, "이미 풀리는"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, d := doubted(t)
			v := verdictOn(d)
			tc.before(r, &v)
			_, err := r.e.NotASplit(context.Background(), v)
			refusedWith(t, tc.name, err, tc.status, tc.words)
			still(t, r)
		})
	}

	t.Run("the splits do not read", func(t *testing.T) {
		r, d := doubted(t)
		read := false
		r.cfg.Splits = func(context.Context, []string, string) ([]Split, error) {
			if read {
				return nil, errMadeUpRead
			}
			return nil, nil
		}
		r.restartBooks(r.core, r.half)
		r.trade(r.open("2026-12-22", time.Minute), 0.5)
		read = true
		_, err := r.e.NotASplit(context.Background(), verdictOn(d))
		refusedWith(t, "unread", err, 502, "자료를 읽지 못했습니다")
		still(t, r)
	})

	// Data that disagrees with the price takes the doubt's place, and no verdict ends it.
	t.Run("the data disagrees", func(t *testing.T) {
		r, d := doubted(t)
		r.store.splits = []Split{{"A000001", "2026-12-22", 5, 1}}
		r.trade(r.open("2026-12-22", time.Minute), 0.5)
		list := doubtsOf(t, r.e)
		if len(list) != 1 || list[0].Why != splitMismatch || list[0].Releasable || list[0].ID == d.ID || len(list[0].Splits) != 1 {
			t.Fatalf("doubts = %+v", list)
		}
		_, err := r.e.NotASplit(context.Background(), verdictOn(d))
		refusedWith(t, "the doubt before", err, 409, "다른 의심으로 바뀌었습니다")
		_, err = r.e.NotASplit(context.Background(), verdictOn(list[0]))
		refusedWith(t, "the data's", err, 409, "자료가 있습니다")
	})
}

// The real account's shares: a verdict needs the broker to hold what the ledger counts, less what the owner
// sold in the app, and to answer.
func TestVerdictComparesTheBrokersShares(t *testing.T) {
	ctx := context.Background()
	doubted := func(t *testing.T) (*stopRig, DoubtView) {
		t.Helper()
		s, _, _ := stopDays(t)
		s.next("2026-12-22 09:06:00", 5_000)
		list := doubtsOf(t, s.e)
		if len(list) != 1 {
			t.Fatalf("doubts = %+v", list)
		}
		return s, list[0]
	}
	for _, tc := range []struct {
		name  string
		more  float64
		words string // "": released
	}{
		{"as many", 0, ""},
		{"three of the owner's own more", 3, ""},
		{"twice as many", 20, "증권사 보유(40주)가 원장(20주)과"},
		{"half as many", -10, "증권사 보유(10주)"},
		{"one fewer", -1, "증권사 보유(19주)"},
		{"none", -20, "증권사 보유(0주)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, d := doubted(t)
			if tc.more != 0 {
				s.fake.Hold("A000001", tc.more)
			}
			orders := s.fake.Count("POST", "/api/v1/orders")
			_, err := s.e.NotASplit(ctx, verdictOn(d))
			if tc.words == "" {
				if err != nil || s.e.waitsOnSplit("A000001") || s.fake.Count("POST", "/api/v1/orders") != orders {
					t.Fatalf("verdict: %v", err)
				}
				return
			}
			refusedWith(t, tc.name, err, 409, tc.words)
			if !s.e.waitsOnSplit("A000001") {
				t.Fatal("released")
			}
		})
	}
	t.Run("the broker does not answer", func(t *testing.T) {
		s, d := doubted(t)
		s.fake.Answer(func(r tosstest.Request) (int, string) {
			if r.Method == http.MethodGet {
				return http.StatusInternalServerError, "made-up"
			}
			return 0, ""
		})
		_, err := s.e.NotASplit(ctx, verdictOn(d))
		refusedWith(t, "unread", err, 502, "읽지 못해")
		s.fake.Answer(nil)
		if _, err := s.e.NotASplit(ctx, verdictOn(d)); err != nil {
			t.Fatal(err)
		}
	})
	// The owner sold 8 in the app during the doubt. The sale explains the shares; it is booked as ever once
	// the doubt has ended, and the days stay right.
	t.Run("the owner sold in the app", func(t *testing.T) {
		s, d := doubted(t)
		id := s.fake.PlaceInTheApp("A000001", "SELL", "8", "5000")
		s.fake.Fill(id, 8, 5_000)
		if _, err := s.e.NotASplit(ctx, verdictOn(d)); err != nil {
			t.Fatal(err)
		}
		sales, err := s.e.HandSales(ctx, s.clock)
		if err != nil || len(sales) != 1 || sales[0].Short != 8 || sales[0].Blocked != "" || len(sales[0].Sales) != 1 {
			t.Fatalf("sales = %+v, %v", sales, err)
		}
		if err := s.e.BookHandSale(ctx, HandSaleRequest{Actor: webActor, Symbol: "A000001", OrderID: sales[0].Sales[0].Order.ID,
			Parts: sales[0].Sales[0].Parts, Reason: "made-up", Confirmed: true}, s.clock); err != nil {
			t.Fatal(err)
		}
		s.next("2026-12-22 15:10:00", 5_000)
		s.morning("2026-12-23")
		if got := s.day("2026-12-22"); got != "12, -40000, -60000" {
			t.Fatalf("the day = %s", got)
		}
		// Booked, the ledger and the broker agree on the next doubt too.
		s.next("2026-12-23 09:06:00", 2_500)
		next := doubtsOf(t, s.e)
		if len(next) != 1 || !next[0].Releasable || next[0].Books[0].Shares != 12 {
			t.Fatalf("the next doubt = %+v", next)
		}
	})
}

// The bot was wrong: the split's data comes after its verdict, dated the day of the jump or the day after. The
// ledger takes it, the days are right and the owner is told; the orders between counted on the wrong shares.
func TestSplitDataAfterAWrongVerdict(t *testing.T) {
	for _, date := range []string{"2026-12-22", "2026-12-23"} {
		t.Run(date, func(t *testing.T) {
			r := newVerdictRig(t, "A000001", 0.08)
			r.core[0].Strategy = &fixedTargets{} // it orders nothing more
			r.restartBooks(r.core, r.half)
			r.trade(r.open("2026-12-22", 0), 0.5)
			if _, err := r.e.NotASplit(context.Background(), verdictOn(doubtsOf(t, r.e)[0])); err != nil {
				t.Fatal(err)
			}
			r.trade(r.open("2026-12-22", 5*time.Hour), 0.5)
			r.morning("2026-12-23")
			if u, _ := r.dayRow(r.ledger, "2026-12-22"); u != -100_000 {
				t.Fatalf("the day as the bot told it = %v", u)
			}
			drain(r.alerts)
			r.store.splits = []Split{{"A000001", date, 2, 1}}
			r.trade(r.open("2026-12-23", 0), 0.51)
			r.trade(r.open("2026-12-23", time.Minute), 0.51)
			if a, b := held(t, r.e, "A000001"), held(t, r.b, "A000001"); a != 40 || b != 20 {
				t.Fatalf("held %v and %v", a, b)
			}
			for _, l := range []*Ledger{r.ledger, r.lb} {
				if u, c := r.dayRow(l, "2026-12-22"); u != 0 || c != 5_000 {
					t.Errorf("book %s's day of the split = %v at %v", l.Book(), u, c)
				}
			}
			if got := drain(r.alerts); len(got) != 1 || !strings.Contains(got[0], "액면분할 반영") || !strings.Contains(got[0], "봇이 분할이 아니라고") {
				t.Errorf("alerts = %q", got)
			}
			if r.e.waitsOnSplit("A000001") || r.b.waitsOnSplit("A000001") || len(doubtsOf(t, r.e)) != 0 {
				t.Error("still held")
			}
		})
	}
}

// Told before the next session opens, the price before the jump stays the one of its own day, so that the
// data of a split at that session still fits.
func TestVerdictBeforeTheOpenKeepsTheKnownPrice(t *testing.T) {
	for _, tc := range []struct{ market, ref, at, want string }{
		{"KR", "2026-12-21", "2026-12-22 08:30:00", "2026-12-22"},
		{"KR", "2026-12-24", "2026-12-28 08:10:00", "2026-12-28"}, // over Christmas and a weekend
		{"KR", "2026-12-21", "2026-12-22 10:00:00", "2026-12-22"},
		{"US", "2026-12-21", "2026-12-22 11:00:00", "2026-12-22"}, // Monday evening in New York
		{"US", "2026-12-21", "2026-12-22 23:40:00", "2026-12-22"},
	} {
		if got := sharesDay(tc.market, tc.ref, at(t, shared.Seoul, tc.at)); got != tc.want {
			t.Errorf("%+v = %s", tc, got)
		}
	}
}

// One of many requests at once is taken, with a check in progress between them.
func TestVerdictsAtOnce(t *testing.T) {
	r := newVerdictRig(t, "A000001", 0.08)
	r.trade(r.open("2026-12-22", 0), 0.6)
	v := verdictOn(doubtsOf(t, r.e)[0])
	var taken, refused atomic.Int64
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			_, err := r.e.NotASplit(context.Background(), v)
			var no *releaseRefusal
			switch {
			case err == nil:
				taken.Add(1)
			case errors.As(err, &no) && no.status == http.StatusConflict:
				refused.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	wg.Go(func() {
		if err := r.e.step(context.Background()); err != nil {
			t.Error(err)
		}
	})
	wg.Wait()
	if taken.Load() != 1 || refused.Load() != 11 || r.count(`trading_audit WHERE action = 'release'`) != 2 {
		t.Fatalf("%d taken, %d refused, %d audit rows", taken.Load(), refused.Load(), r.count(`trading_audit WHERE action = 'release'`))
	}
}

// The bot's routes are the list and the verdict, and nothing of the owner's.
func TestSplitRoutes(t *testing.T) {
	r := newVerdictRig(t, "A000001", 0.08)
	r.trade(r.open("2026-12-22", 0), 0.6)
	api := NewAPI(r.db, r.e, nil, nil)
	h := api.SplitRoutes()
	ask := func(method, path, body string) (int, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec.Code, rec.Body.String()
	}
	owner := http.NewServeMux()
	api.Register(owner, func(func(http.ResponseWriter, *http.Request, int64)) http.HandlerFunc { return http.NotFound })
	for _, path := range []string{"/splits", "/splits/release"} {
		if _, pattern := owner.Handler(httptest.NewRequest("POST", path, nil)); pattern != "" {
			t.Errorf("the page serves %s", path)
		}
	}
	for _, path := range []string{"/", "/api/trading/status", "/api/trading/halt", "/api/trading/resume", "/api/trading/live", "/api/trading/release",
		"/api/trading/limits", "/api/trading/universe/reviews", "/api/trading/answers", "/api/trading/review-request",
		"/splits/hold", "/splits/release/x"} {
		for _, method := range []string{"GET", "POST", "PUT"} {
			if code, _ := ask(method, path, `{}`); code != http.StatusNotFound {
				t.Errorf("%s %s = %d", method, path, code)
			}
		}
	}
	if code, _ := ask("POST", "/splits", `{}`); code != http.StatusNotFound {
		t.Errorf("POST /splits = %d", code)
	}
	code, body := ask("GET", "/splits", "")
	var list struct{ Doubts []DoubtView }
	if err := json.Unmarshal([]byte(body), &list); code != 200 || err != nil || len(list.Doubts) != 1 {
		t.Fatalf("list = %d %s (%v)", code, body, err)
	}
	for _, bad := range []string{``, `{`, `{"symbol":"A000001","resume":true}`} {
		if code, _ := ask("POST", "/splits/release", bad); code != http.StatusBadRequest {
			t.Errorf("verdict %q = %d", bad, code)
		}
	}
	sent, _ := json.Marshal(verdictOn(list.Doubts[0]))
	if code, body = ask("POST", "/splits/release", string(sent)); code != 200 || !strings.Contains(body, `"released"`) {
		t.Fatalf("verdict = %d %s", code, body)
	}
	if code, body = ask("POST", "/splits/release", string(sent)); code != 409 || !strings.Contains(body, "이미 끝난 의심") {
		t.Fatalf("again = %d %s", code, body)
	}
	if code, body = ask("GET", "/splits", ""); code != 200 || strings.TrimSpace(body) != `{"doubts":[]}` {
		t.Fatalf("list after = %d %s", code, body)
	}
	off := NewAPI(r.db, nil, nil, nil).SplitRoutes()
	rec := httptest.NewRecorder()
	off.ServeHTTP(rec, httptest.NewRequest("GET", "/splits", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("without an engine = %d", rec.Code)
	}
}

// hookServer is the bot's address: it answers with answer and keeps what it got.
func hookServer(t *testing.T, answer func(n int, w http.ResponseWriter)) (string, func() []splitEvent) {
	t.Helper()
	var mu sync.Mutex
	var got []splitEvent
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var ev splitEvent
		if err := json.Unmarshal(body, &ev); err != nil {
			t.Errorf("message %q: %v", body, err)
		}
		mu.Lock()
		got = append(got, ev)
		n := len(got)
		mu.Unlock()
		answer(n, w)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/secret-path", func() []splitEvent {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out: %s", what)
		}
	}
}

// The bot is told once of each doubt that begins or ends, over checks, both books and a restart.
func TestSplitHookTellsOfEachDoubtOnce(t *testing.T) {
	url, got := hookServer(t, func(_ int, w http.ResponseWriter) { w.WriteHeader(http.StatusNoContent) })
	r := newVerdictRig(t, "A000001", 0.08)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	hook := NewSplitHook(url)
	go hook.Run(ctx)
	r.e.TellSplits(hook)
	r.trade(r.open("2026-12-22", 0), 0.6)
	r.trade(r.open("2026-12-22", time.Minute), 0.6)
	r.restartBooks(r.core, r.half)
	r.e.TellSplits(hook)
	r.trade(r.open("2026-12-22", 2*time.Minute), 0.6)
	first := doubtsOf(t, r.e)[0]
	if _, err := r.e.NotASplit(ctx, verdictOn(first)); err != nil {
		t.Fatal(err)
	}
	r.trade(r.open("2026-12-22", 5*time.Hour), 0.6)
	r.trade(r.open("2026-12-23", 0), 0.3)
	r.store.splits = []Split{{"A000001", "2026-12-23", 2, 1}}
	r.trade(r.open("2026-12-23", time.Minute), 0.3)
	r.trade(r.open("2026-12-23", 2*time.Minute), 0.3)
	waitFor(t, "four messages", func() bool { return len(got()) >= 4 })
	time.Sleep(50 * time.Millisecond)
	var told []string
	for _, ev := range got() {
		told = append(told, fmt.Sprintf("%s %d %s %s", ev.Event, ev.ID-first.ID, ev.Symbol, ev.Outcome))
	}
	if want := []string{"opened 0 A000001 ", "closed 0 A000001 released", "opened 1 A000001 ", "closed 1 A000001 split"}; !slices.Equal(told, want) {
		t.Fatalf("told %q, want %q", told, want)
	}
}

// An address that is empty, slow or failing holds up no check, is tried a few times, and is in no log.
func TestSplitHookThatFails(t *testing.T) {
	var logged bytes.Buffer
	var mu sync.Mutex
	was := log.Writer()
	log.SetOutput(writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return logged.Write(p) }))
	defer log.SetOutput(was)
	logs := func() string { mu.Lock(); defer mu.Unlock(); return logged.String() }
	ctx, stop := context.WithCancel(context.Background())
	defer stop()

	if NewSplitHook("") != nil {
		t.Fatal("a hook without an address")
	}
	NewSplitHook("").tell(splitEvent{})
	NewSplitHook("").Run(ctx)

	quick := func(url string) *SplitHook {
		h := NewSplitHook(url)
		h.pauses = []time.Duration{time.Millisecond, time.Millisecond}
		go h.Run(ctx)
		return h
	}
	url, got := hookServer(t, func(n int, w http.ResponseWriter) {
		if n < 3 {
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	quick(url).tell(splitEvent{Event: "opened", ID: 1})
	waitFor(t, "the third try", func() bool { return len(got()) == 3 })

	url, got = hookServer(t, func(_ int, w http.ResponseWriter) {
		w.Header().Set("Location", "https://example.com/elsewhere")
		w.WriteHeader(http.StatusFound)
	})
	quick(url).tell(splitEvent{Event: "opened", ID: 2})
	waitFor(t, "giving up", func() bool { return strings.Contains(logs(), "given up after 3 tries: it answered 302") })
	if n := len(got()); n != 3 {
		t.Errorf("%d tries", n)
	}

	release := make(chan struct{})
	slowURL, _ := hookServer(t, func(int, http.ResponseWriter) { <-release })
	defer close(release)
	slow := quick(slowURL)
	slow.client.Timeout = 20 * time.Millisecond
	r := newVerdictRig(t, "A000001", 0.08)
	r.e.TellSplits(slow)
	began := time.Now()
	r.trade(r.open("2026-12-22", 0), 0.6)
	if took := time.Since(began); took > 2*time.Second || !r.e.waitsOnSplit("A000001") {
		t.Errorf("the check took %v", took)
	}
	waitFor(t, "giving up the slow one", func() bool { return strings.Contains(logs(), "it did not answer") })

	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	quick(gone.URL + "/secret-path").tell(splitEvent{Event: "opened", ID: 3})
	waitFor(t, "nobody there", func() bool { return strings.Count(logs(), "it did not answer") >= 2 })

	full := NewSplitHook(gone.URL + "/secret-path")
	for range splitHookQueue + 1 {
		full.tell(splitEvent{})
	}
	if !strings.Contains(logs(), "the queue is full") {
		t.Error("a dropped message is not logged")
	}
	if l := logs(); strings.Contains(l, "secret-path") || strings.Contains(l, "127.0.0.1") {
		t.Errorf("the address is in the log: %s", l)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// A check that reads no price of a symbol in doubt keeps the doubt.
func TestDoubtOutlastsAMissingPrice(t *testing.T) {
	r := newVerdictRig(t, "A000001", 0.08)
	r.trade(r.open("2026-12-22", 0), 0.6)
	first := doubtsOf(t, r.e)[0]
	r.quote("A000002", 10_000, time.Second)
	delete(r.board.quotes, "A000001")
	r.clock = r.clock.Add(time.Minute)
	if err := r.e.step(context.Background()); err != nil {
		t.Fatal(err)
	}
	if list := doubtsOf(t, r.e); len(list) != 1 || list[0].ID != first.ID || list[0].Releasable || !r.e.waitsOnSplit("A000001") {
		t.Fatalf("without a price: %+v", list)
	}
	r.trade(r.open("2026-12-22", 2*time.Minute), 0.6)
	if list := doubtsOf(t, r.e); len(list) != 1 || list[0].ID != first.ID || !list[0].Releasable {
		t.Fatalf("with the price again: %+v", list)
	}
}
