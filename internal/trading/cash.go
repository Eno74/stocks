package trading

import (
	"context"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"stocks/internal/shared"
)

// Casher is an Adapter whose broker tells the cash its account can buy with (Toss in live mode). The
// paper broker keeps no cash, so the paper books never ask.
type Casher interface {
	// BuyingPower reads the cash the account can buy with in currency ("KRW" or "USD"), without margin.
	BuyingPower(ctx context.Context, currency string) (float64, error)
}

// DollarCash is how the live engine minds the dollars of its account (docs/trading.md 16): Toss's Open
// API changes no won into dollars, so a dollar buy needs dollars that are there already.
//
// Before a dollar buy that passed its risk check is sent, the engine reads the account's dollar buying
// power and sends the order only when it covers the whole order; Unchecked (STOCKS_TRADING_USD_CHECK
// off) sends such buys without the read. The target is apart from that and off by default: with
// Monthly (the dollars the next month's US buys are expected to take) and Days set, the engine reminds
// the owner once a day, in the Days days before each month's first day, while the account holds less
// than Monthly and its Buffer (a fraction of Monthly).
type DollarCash struct {
	Unchecked bool
	Monthly   float64
	Buffer    float64
	Days      int
}

// Target is the dollars the reminder asks for: the month's expected buys and the buffer on top. 0
// without a target.
func (d DollarCash) Target() float64 {
	if d.Days <= 0 {
		return 0
	}
	return d.Monthly * (1 + d.Buffer)
}

const (
	// remindHour is the Seoul hour from which a day's reminder of the dollar target is sent.
	remindHour = 9
	// cashRetry is how long after a read of the dollars for the reminder failed it is tried again.
	cashRetry = 10 * time.Minute
	// cashSlack keeps a rounding error of the cost from holding an order the cash covers.
	cashSlack = 1e-6
)

// DollarCashFromEnv reads how the dollars are minded: STOCKS_TRADING_USD_CHECK (off sends dollar buys
// without reading the account's dollars; on or empty reads them), STOCKS_TRADING_USD_MONTHLY (the
// dollars a month's US buys are expected to take; empty: no target), STOCKS_TRADING_USD_BUFFER (the
// margin on top as a fraction of it, 0 to 5, default 0) and STOCKS_TRADING_USD_ALERT_DAYS (1 to 31
// days before a month's first day from which the reminder is sent; it has no default, so the target
// stays off without it). A value that does not read is a problem, named by variable only.
func DollarCashFromEnv() (DollarCash, []string) {
	var cash DollarCash
	var problems []string
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv("STOCKS_TRADING_USD_CHECK"))); v {
	case "", "on":
	case "off":
		cash.Unchecked = true
	default:
		problems = append(problems, "STOCKS_TRADING_USD_CHECK is neither on nor off: the dollars are read before a dollar buy")
	}
	if strings.TrimSpace(os.Getenv("STOCKS_TRADING_USD_MONTHLY")) == "" {
		return cash, problems
	}
	monthly, ok := envFloat("STOCKS_TRADING_USD_MONTHLY", 0, 1, 1e8)
	if !ok {
		return cash, append(problems, "STOCKS_TRADING_USD_MONTHLY is not an amount of dollars from 1: the dollar target is off")
	}
	buffer, ok := envFloat("STOCKS_TRADING_USD_BUFFER", 0, 0, 5)
	if !ok {
		return cash, append(problems, "STOCKS_TRADING_USD_BUFFER is not a fraction from 0 to 5: the dollar target is off")
	}
	days, ok := envInt("STOCKS_TRADING_USD_ALERT_DAYS", 0, 1, 31)
	if !ok || days == 0 {
		return cash, append(problems, "STOCKS_TRADING_USD_ALERT_DAYS is empty or not 1 to 31: the dollar target is off")
	}
	cash.Monthly, cash.Buffer, cash.Days = monthly, buffer, days
	return cash, problems
}

// casher is the engine's broker as the keeper of its account's cash: nil for a broker that keeps none
// (the paper broker) and before a live engine is armed.
func (e *Engine) casher() Casher {
	c, _ := e.broker.(Casher)
	return c
}

// dollars is the account's dollar buying power within one check: read once, at the first dollar buy
// that passed its risk check, and counted down by the dollar buys sent since.
type dollars struct {
	asked bool
	left  float64
	err   error
}

// funded reports whether the account's dollars cover c's buy of shares at its quote's price, which
// costs cost dollars (docs/trading.md 16). A broker that tells no cash, or a check that is off, covers
// every order. The dollars are read once a check (d). While they do not read, no dollar buy is sent:
// the first failure is logged and alerted, until a read succeeds. An order they do not cover is not
// sent in part: it waits, alerted once a trading day for the sleeve's symbol, and goes out at the
// first check that finds the dollars there.
func (e *Engine) funded(ctx context.Context, now time.Time, c candidate, shares, cost float64, d *dollars) bool {
	cs := e.casher()
	if cs == nil || e.cfg.Dollars.Unchecked {
		return true
	}
	if !d.asked {
		d.asked = true
		d.left, d.err = cs.BuyingPower(ctx, "USD")
		switch {
		case d.err != nil && !e.cashDown:
			e.cashDown = true
			log.Printf("trading: the dollar buying power does not read: no dollar buy is sent until it does: %v", d.err)
			e.cfg.Alerts.dollarsUnread(now)
		case d.err == nil && e.cashDown:
			e.cashDown = false
			log.Print("trading: the dollar buying power reads again")
		}
	}
	if d.err != nil {
		return false
	}
	key := sleeveSymbol{c.sleeve.ID, c.target.Symbol}
	if cost <= d.left+cashSlack {
		delete(e.cashShort, key)
		return true
	}
	if day := tradingDay(now); e.cashShort[key] != day {
		e.cashShort[key] = day
		log.Printf("trading: sleeve %s: the account's dollars do not cover a buy: it is not sent", c.sleeve.ID)
		e.cfg.Alerts.dollarsShort(c, shares, cost, cost-max(d.left, 0), now)
	}
	return false
}

// remindDollars reminds the owner, once a Seoul day from remindHour on in the Days days before the
// first day of the next month, that the account holds fewer dollars than the target (docs/trading.md
// 16). Only a broker that tells its cash is asked, and only with a target set. A read that fails is
// tried again after cashRetry and never stops the check.
func (e *Engine) remindDollars(ctx context.Context, now time.Time) {
	rule := e.cfg.Dollars
	target := rule.Target()
	cs := e.casher()
	if cs == nil || !(target > 0) || now.Before(e.remindAt) {
		return
	}
	local := now.In(shared.Seoul)
	if local.Hour() < remindHour {
		return
	}
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, shared.Seoul)
	due := time.Date(local.Year(), local.Month()+1, 1, 0, 0, 0, 0, shared.Seoul)
	left := int(due.Sub(today) / (24 * time.Hour))
	tomorrow := today.AddDate(0, 0, 1).Add(remindHour * time.Hour)
	if left > rule.Days {
		e.remindAt = tomorrow
		return
	}
	cash, err := cs.BuyingPower(ctx, "USD")
	if err != nil {
		e.remindAt = now.Add(cashRetry)
		log.Printf("trading: the dollar buying power does not read for the day's target check: %v", err)
		return
	}
	e.remindAt = tomorrow
	if cash+cashSlack < target {
		log.Print("trading: the account's dollars are under their target: reminded")
		e.cfg.Alerts.dollarsUnderTarget(rule, target-max(cash, 0), left, due, now)
	}
}

// dollarText is an amount of dollars with separators: "$1,234.50".
func dollarText(v float64) string {
	s := fmt.Sprintf("%.2f", v)
	whole, cents, _ := strings.Cut(s, ".")
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	return "$" + whole + "." + cents
}

// dollarsShort alerts a dollar buy the engine did not send: the account's dollars leave short dollars
// of the cost dollars it takes.
func (a *Alerts) dollarsShort(c candidate, shares, cost, short float64, now time.Time) {
	a.send("달러 예수금 부족: 매수 보류", fmt.Sprintf("**%s** 매수 %s주 @ %s · 묶음 %s\n필요 %s · 부족 %s\n"+
		"토스 Open API는 자동 환전을 하지 않아 주문을 보내지 않았습니다(일부만 사지 않습니다). 달러를 채우면 다음 확인(1분)부터 주문이 나갑니다. "+
		"이 주문은 거래일에 한 번만 알립니다.", stockMark(c.target.Symbol), strconv.FormatFloat(shares, 'f', -1, 64), priceText(c.quote.Price, "USD"),
		c.sleeve.ID, dollarText(cost), dollarText(short)), colorReject, now, false)
}

// dollarsUnread alerts that the account's dollars did not read, so the dollar buys of the check were
// not sent.
func (a *Alerts) dollarsUnread(now time.Time) {
	a.send("달러 예수금 조회 실패: 매수 보류", "증권사의 달러 매수 가능 금액을 읽지 못해 미국 종목 매수를 보내지 않았습니다. "+
		"읽히면 다음 확인부터 다시 주문합니다. 읽힐 때까지 다시 알리지 않습니다.", colorReject, now, false)
}

// dollarsUnderTarget alerts that the account holds short dollars less than rule's target, left days
// before due, the first day of the next month.
func (a *Alerts) dollarsUnderTarget(rule DollarCash, short float64, left int, due, now time.Time) {
	a.send("달러 예수금 목표 미달", fmt.Sprintf("목표 %s(다음 달 예정 미국 매수 %s + 여유 %s%%) · 부족 %s\n"+
		"%d월 %d일까지 %d일 남았습니다. 토스 Open API는 자동 환전을 하지 않습니다: 그 전에 환전해 두지 않으면 미국 종목 매수가 보류됩니다. "+
		"목표를 채울 때까지 하루 한 번 알립니다.", dollarText(rule.Target()), dollarText(rule.Monthly), strconv.FormatFloat(round(rule.Buffer*100, 2), 'f', -1, 64),
		dollarText(short), int(due.Month()), due.Day(), left), colorReject, now, false)
}
