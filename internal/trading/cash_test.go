package trading

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"stocks/internal/brokerapi/toss/tosstest"
)

const cashPath = "/api/v1/buying-power"

// dollarRig is a live engine whose sleeves buy in New York, allowed, reconciled and resumed on Monday
// 2026-12-21 at 10:00 there, with its alerts kept. ZZZZ and YYYY trade at 100 dollars.
func dollarRig(t *testing.T, cash DollarCash, sleeves ...Sleeve) (*liveRig, *Alerts) {
	t.Helper()
	l := newLiveRig(t, sleeves...)
	alerts := NewAlerts(func(context.Context, []byte) error { return nil }, "")
	l.cfg.Alerts, l.cfg.Dollars = alerts, cash
	l.cfg.Universe["YYYY"] = true
	l.restart()
	l.minute(0)
	l.allow()
	l.step()
	l.resume()
	drain(alerts)
	return l, alerts
}

// minute moves the clock to n minutes after 10:00 in New York with fresh trades of both symbols.
func (l *liveRig) minute(n int) {
	l.atNY("2026-12-21 10:00:00")
	l.clock = l.clock.Add(time.Duration(n) * time.Minute)
	for _, symbol := range []string{"ZZZZ", "YYYY"} {
		l.board.quotes[symbol] = Quote{Market: "US", Currency: "USD", Price: 100, At: l.clock.Add(-time.Second)}
	}
}

// waits are the skips of the orders the latest check left waiting, by symbol.
func (l *liveRig) waits() map[string]string {
	out := map[string]string{}
	if o := l.e.next.Load(); o != nil {
		for _, s := range o.Sleeves {
			for _, p := range s.Orders {
				out[p.Symbol] = p.Skip
			}
		}
	}
	return out
}

var dollarSleeve = Sleeve{ID: "us", Weight: 0.5, Strategy: hold("ZZZZ", 3)}

// A dollar buy goes to Toss when the account's dollars cover it, after one read of them.
func TestLiveDollarBuyIsSentWhenTheDollarsCoverIt(t *testing.T) {
	l, alerts := dollarRig(t, DollarCash{}, dollarSleeve)
	l.fake.Cash("USD", "300")
	l.step()
	got := l.intents()
	if len(got) != 1 || got[0].State != StateAccepted || got[0].Quantity != 3 || l.fake.Count(http.MethodPost, "/api/v1/orders") != 1 {
		t.Fatalf("intents = %+v", got)
	}
	if n := l.fake.Count(http.MethodGet, cashPath); n != 1 {
		t.Fatalf("%d reads of the buying power", n)
	}
	for _, r := range l.fake.Requests() {
		if r.Path == cashPath && r.Query != "currency=USD" {
			t.Fatalf("the buying power was read with %q", r.Query)
		}
	}
	if got := drain(alerts); len(got) != 0 {
		t.Fatalf("alerts = %q", got)
	}
}

// A dollar buy the account's dollars do not cover is not sent, whole or in part: the owner is told
// which order and how much is short once a trading day, and the order goes out by itself once the
// dollars are there.
func TestLiveDollarBuyWaitsForDollars(t *testing.T) {
	l, alerts := dollarRig(t, DollarCash{}, dollarSleeve)
	l.fake.Cash("USD", "250.5")
	l.step()
	if len(l.intents()) != 0 || l.fake.Count(http.MethodPost, "/api/v1/orders") != 0 || l.state().Halt != HaltActive {
		t.Fatalf("intents = %+v, state %+v", l.intents(), l.state())
	}
	if got := l.waits(); got["ZZZZ"] != skipCash {
		t.Fatalf("waiting orders = %v", got)
	}
	got := drain(alerts)
	if len(got) != 1 || !strings.HasPrefix(got[0], "달러 예수금 부족: 매수 보류: **ZZZZ** 매수 3주 @ $100.00 · 묶음 us\n필요 $300.00 · 부족 $49.50\n") {
		t.Fatalf("alerts = %q", got)
	}
	// Still short a minute later: read again, nothing sent, nothing alerted again.
	l.minute(1)
	l.step()
	if len(l.intents()) != 0 || l.fake.Count(http.MethodGet, cashPath) != 2 {
		t.Fatalf("intents = %+v, %d reads", l.intents(), l.fake.Count(http.MethodGet, cashPath))
	}
	if got := drain(alerts); len(got) != 0 {
		t.Fatalf("alerts of the second check = %q", got)
	}
	// The owner changed won into dollars: the whole order goes.
	l.fake.Cash("USD", "300.00")
	l.minute(2)
	l.step()
	if got := l.intents(); len(got) != 1 || got[0].State != StateAccepted || got[0].Quantity != 3 {
		t.Fatalf("intents once the dollars are there = %+v", got)
	}
	if got := drain(alerts); len(got) != 0 {
		t.Fatalf("alerts of the order = %q", got)
	}
}

// While the buying power does not read, no dollar buy is sent: alerted once, and ordered once it reads.
func TestLiveDollarBuyWaitsWhileTheDollarsDoNotRead(t *testing.T) {
	wants := hold("ZZZZ", 3)
	l, alerts := dollarRig(t, DollarCash{}, Sleeve{ID: "us", Weight: 0.5, Strategy: wants})
	l.fake.Answer(func(r tosstest.Request) (int, string) {
		if r.Path == cashPath {
			return http.StatusInternalServerError, "internal-error"
		}
		return 0, ""
	})
	for n := range 2 {
		l.minute(n)
		l.step()
		if len(l.intents()) != 0 || l.fake.Count(http.MethodPost, "/api/v1/orders") != 0 || l.state().Halt != HaltActive {
			t.Fatalf("check %d: intents = %+v, state %+v", n, l.intents(), l.state())
		}
		if got := l.waits(); got["ZZZZ"] != skipCash {
			t.Fatalf("check %d: waiting orders = %v", n, got)
		}
	}
	if got := drain(alerts); len(got) != 1 || !strings.HasPrefix(got[0], "달러 예수금 조회 실패: 매수 보류: ") {
		t.Fatalf("alerts = %q", got)
	}
	l.fake.Answer(nil)
	l.minute(2)
	l.step()
	if got := l.intents(); len(got) != 1 || got[0].State != StateAccepted {
		t.Fatalf("intents once the dollars read = %+v", got)
	}
	// A later failure is told again.
	l.fake.Answer(func(r tosstest.Request) (int, string) {
		if r.Path == cashPath {
			return http.StatusInternalServerError, "internal-error"
		}
		return 0, ""
	})
	wants.targets = hold("YYYY", 1).targets
	l.minute(3)
	l.step()
	if got := drain(alerts); len(got) != 1 || !strings.HasPrefix(got[0], "달러 예수금 조회 실패") {
		t.Fatalf("alerts of the later failure = %q", got)
	}
}

// The dollars are read once a check and counted down by the buys sent in it: the buy they no longer
// cover waits while the others go.
func TestLiveDollarBuysShareOneRead(t *testing.T) {
	l, alerts := dollarRig(t, DollarCash{}, dollarSleeve, Sleeve{ID: "more", Weight: 0.25, Strategy: hold("YYYY", 2)})
	l.fake.Cash("USD", "400")
	l.step()
	got := l.intents()
	if len(got) != 1 || got[0].Symbol != "YYYY" || got[0].State != StateAccepted || l.fake.Count(http.MethodGet, cashPath) != 1 {
		t.Fatalf("intents = %+v, %d reads", got, l.fake.Count(http.MethodGet, cashPath))
	}
	if a := drain(alerts); len(a) != 1 || !strings.Contains(a[0], "**ZZZZ** 매수 3주") || !strings.Contains(a[0], "필요 $300.00 · 부족 $100.00") {
		t.Fatalf("alerts = %q", a)
	}
}

// With the check off a dollar buy goes out without a read: Toss decides.
func TestLiveDollarBuyUnchecked(t *testing.T) {
	l, _ := dollarRig(t, DollarCash{Unchecked: true}, dollarSleeve)
	l.fake.Cash("USD", "0")
	l.step()
	if got := l.intents(); len(got) != 1 || got[0].State != StateAccepted || l.fake.Count(http.MethodGet, cashPath) != 0 {
		t.Fatalf("intents = %+v, %d reads", got, l.fake.Count(http.MethodGet, cashPath))
	}
}

// Won orders and the paper books never read the dollars: a paper engine orders dollars as before.
func TestOnlyLiveDollarBuysReadTheDollars(t *testing.T) {
	l := newLiveRig(t, core)
	l.cfg.Dollars = DollarCash{Monthly: 1_000, Days: 31}
	l.restart()
	l.fake.Cash("USD", "0")
	l.start()
	if n := l.fake.Count(http.MethodGet, cashPath); n != 1 {
		t.Fatalf("%d reads of the buying power for a won order and the day's target", n)
	}

	r := newRig(t, dollarSleeve)
	r.cfg.Dollars = DollarCash{Monthly: 1_000, Days: 31}
	r.restart()
	if r.e.casher() != nil {
		t.Fatal("the paper broker tells its cash")
	}
	r.atNY("2026-12-21 10:00:00")
	r.quote("ZZZZ", 100, time.Second)
	r.tick()
	r.resume()
	r.atNY("2026-12-21 10:01:00")
	r.quote("ZZZZ", 100, time.Second)
	r.tick()
	if got := r.intents(); len(got) != 1 || got[0].State != StateAccepted || got[0].Quantity != 3 {
		t.Fatalf("the paper engine's intents = %+v", got)
	}
}

// The owner is reminded once a day, from 09:00 Seoul in the days before the next month's first day,
// while the account's dollars are under the target; a read that fails is tried again later.
func TestLiveEngineRemindsOfTheDollarTarget(t *testing.T) {
	l := newLiveRig(t)
	alerts := NewAlerts(func(context.Context, []byte) error { return nil }, "")
	l.cfg.Alerts, l.cfg.Dollars = alerts, DollarCash{Monthly: 1_000, Buffer: 0.1, Days: 5}
	l.restart()
	l.fake.Cash("USD", "800")
	l.at("2026-12-26 12:00:00")
	l.allow()
	drain(alerts)
	reads := func() int { return l.fake.Count(http.MethodGet, cashPath) }
	step := func(at string, wantReads, wantAlerts int) []string {
		t.Helper()
		l.at(at)
		l.step()
		got := drain(alerts)
		if reads() != wantReads || len(got) != wantAlerts {
			t.Fatalf("%s: %d reads, alerts %q", at, reads(), got)
		}
		return got
	}
	step("2026-12-26 12:00:00", 0, 0) // six days before the first: too early
	step("2026-12-27 08:59:00", 0, 0) // in the days, before the hour
	got := step("2026-12-27 09:00:00", 1, 1)
	if got[0] != "달러 예수금 목표 미달: 목표 $1,100.00(다음 달 예정 미국 매수 $1,000.00 + 여유 10%) · 부족 $300.00\n"+
		"1월 1일까지 5일 남았습니다. 토스 Open API는 자동 환전을 하지 않습니다: 그 전에 환전해 두지 않으면 미국 종목 매수가 보류됩니다. "+
		"목표를 채울 때까지 하루 한 번 알립니다." {
		t.Fatalf("the reminder = %q", got[0])
	}
	step("2026-12-27 15:00:00", 1, 0) // once a day
	// The next day's read fails: tried again ten minutes later.
	l.fake.Answer(func(r tosstest.Request) (int, string) {
		if r.Path == cashPath {
			return http.StatusInternalServerError, "internal-error"
		}
		return 0, ""
	})
	step("2026-12-28 09:00:00", 2, 0)
	step("2026-12-28 09:05:00", 2, 0)
	l.fake.Answer(nil)
	step("2026-12-28 09:10:00", 3, 1)
	// At the target nothing is sent, and the days end with the month.
	l.fake.Cash("USD", "1100")
	step("2026-12-29 09:00:00", 4, 0)
	l.fake.Cash("USD", "0")
	step("2027-01-01 09:00:00", 4, 0)
}

func TestDollarCashFromEnv(t *testing.T) {
	for _, c := range []struct {
		check, monthly, buffer, days string
		want                         DollarCash
		problems                     int
	}{
		{want: DollarCash{}},
		{check: "on", want: DollarCash{}},
		{check: "OFF", want: DollarCash{Unchecked: true}},
		{check: "no", want: DollarCash{}, problems: 1},
		{buffer: "0.1", days: "5", want: DollarCash{}},
		{monthly: "1000", want: DollarCash{}, problems: 1},
		{monthly: "1000", days: "5", want: DollarCash{Monthly: 1_000, Days: 5}},
		{check: "off", monthly: "1000.5", buffer: "0.1", days: "31", want: DollarCash{Unchecked: true, Monthly: 1_000.5, Buffer: 0.1, Days: 31}},
		{monthly: "0", days: "5", want: DollarCash{}, problems: 1},
		{monthly: "many", days: "5", want: DollarCash{}, problems: 1},
		{monthly: "1000", buffer: "-0.1", days: "5", want: DollarCash{}, problems: 1},
		{monthly: "1000", days: "0", want: DollarCash{}, problems: 1},
		{monthly: "1000", days: "32", want: DollarCash{}, problems: 1},
	} {
		t.Setenv("STOCKS_TRADING_USD_CHECK", c.check)
		t.Setenv("STOCKS_TRADING_USD_MONTHLY", c.monthly)
		t.Setenv("STOCKS_TRADING_USD_BUFFER", c.buffer)
		t.Setenv("STOCKS_TRADING_USD_ALERT_DAYS", c.days)
		got, problems := DollarCashFromEnv()
		if got != c.want || len(problems) != c.problems {
			t.Errorf("%+v: %+v, %v", c, got, problems)
		}
		if (got.Target() > 0) != (c.want.Days > 0) {
			t.Errorf("%+v: target %v", c, got.Target())
		}
		for _, p := range problems {
			if strings.ContainsAny(p, "=") || !strings.HasPrefix(p, "STOCKS_TRADING_USD_") {
				t.Errorf("problem %q does not name its variable alone", p)
			}
		}
	}
}
