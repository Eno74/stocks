package trading

import (
	"maps"
	"time"

	"stocks/internal/shared"
)

// The outlook (docs/trading.md 8 '화면 API'): what a book's latest check decided for each sleeve, for
// the home card's 다음 주문 and 쉬는 이유. It holds the strategy's reason to rest (Decision.Rest, the
// text the engine logs), its leftover, when its rule next wants more (scheduled), and the orders its
// targets still ask for with what holds each. It judges nothing of its own: an order its market's
// window holds is the one the same target asks for once the window opens (plan.target at that time).

// scheduled is a strategy whose rule changes what it wants at a known time without new data.
type scheduled interface {
	// due is when the rule next changes what it wants after s.Now; zero for never.
	due(s Snapshot) time.Time
}

// outlookDays bounds how far ahead nextOpen looks for an order window.
const outlookDays = 14

// Outlook is what a check decided at At under Halt, by sleeve in the configuration's order.
type Outlook struct {
	At      time.Time
	Halt    Halt
	Sleeves []SleeveOutlook
}

// SleeveOutlook is one sleeve of an Outlook: its strategy's Rest, Partial and Leftover (won) as decided,
// Waits when it did not decide (the sweep sleeve while another sleeve's decision was partial), Due the
// strategy's next scheduled change (zero for none), and the orders its targets still ask for.
type SleeveOutlook struct {
	ID       string
	Strategy string
	Rest     string
	Partial  bool
	Waits    bool
	Leftover float64
	Due      time.Time
	Orders   []PendingOrder
}

// PendingOrder is an order a target asks for that did not go to the broker at the check: Skip is the
// target record's reason (skipWindow while its market's order window is closed), Outcome the risk
// check's verdict when one ran, and At when it may go next (zero when nothing tells: a halt, a market
// check). Side is "" and Shares 0 when the record does not hold the order (a standing rejection).
type PendingOrder struct {
	Symbol  string
	Market  string
	Side    string
	Shares  float64
	Skip    string
	Outcome Outcome
	At      time.Time
}

// outlookOf is the outlook of the check at now of runs, after its orders: each target record's order that
// did not go out, and for one its window held, the order the same target asks for when the window
// opens. A sent order is not pending: the recent intents list it.
func (e *Engine) outlookOf(now time.Time, halt Halt, runs []ran, plans []plan, mkt market, account Limits) *Outlook {
	o := &Outlook{At: now, Halt: halt}
	byID := map[string]int{}
	for i, r := range runs {
		byID[r.sleeve.ID] = i
	}
	// The preview's adjustment must not pin a base the check itself did not.
	var pins map[sleeveSymbol]adjustPin
	for _, s := range e.cfg.Sleeves {
		if s.Strategy == nil {
			continue
		}
		ri, ok := byID[s.ID]
		if !ok {
			o.Sleeves = append(o.Sleeves, SleeveOutlook{ID: s.ID, Strategy: s.Strategy.Name(), Waits: true})
			continue
		}
		r := &runs[ri]
		so := SleeveOutlook{ID: s.ID, Strategy: s.Strategy.Name(), Rest: r.d.Rest, Partial: r.d.Partial, Leftover: r.d.Leftover}
		if sc, ok := s.Strategy.(scheduled); ok {
			so.Due = sc.due(r.snap)
		}
		for i, tr := range r.targets {
			var p PendingOrder
			switch {
			case tr.Skip == skipWindow || tr.Skip == skipBrokerHours:
				q := mkt.quotes[tr.Symbol]
				opens := nextOpen(q.Market, now, account)
				if opens.IsZero() {
					continue
				}
				if pins == nil {
					pins = maps.Clone(e.pins)
				}
				ahead := plans[ri]
				ahead.now = opens
				ahead.brokerOpen = func(string) bool { return true }
				ahead.adjust = func(symbol string, want, held float64) float64 {
					return adjustPinned(pins, r.adjust, s.ID, symbol, want, held)
				}
				then, _ := ahead.target(r.d.Targets[i])
				if then.Order == nil {
					continue
				}
				p = pendingOf(*then.Order, tr.Skip)
				if then.Skip != "" {
					p.Skip = then.Skip
				} else {
					p.At = opens
				}
			case tr.Skip == skipRejected:
				p = PendingOrder{Symbol: tr.Symbol, Market: mkt.quotes[tr.Symbol].Market, Skip: tr.Skip,
					At: tr.RejectedAt.Add(retryRejected)}
			case tr.Order == nil:
				// At its target, a duplicate, or nothing to measure it by.
				continue
			case tr.Verdict != nil && tr.Intent != 0 && tr.Verdict.Outcome == RiskPass:
				continue
			default:
				p = pendingOf(*tr.Order, tr.Skip)
				switch {
				case tr.Verdict != nil:
					p.Outcome = tr.Verdict.Outcome
					if p.Outcome == RiskReject {
						p.At = now.Add(retryRejected)
					} else {
						p.At = now.Add(tradeEvery)
					}
				case tr.Skip == skipBusy || tr.Skip == skipCash:
					p.At = now.Add(tradeEvery)
				}
			}
			so.Orders = append(so.Orders, p)
		}
		o.Sleeves = append(o.Sleeves, so)
	}
	return o
}

func pendingOf(o Order, skip string) PendingOrder {
	return PendingOrder{Symbol: o.Symbol, Market: o.Market, Side: o.Side, Shares: o.Quantity, Skip: skip}
}

// nextOpen is when market's order window next opens after now (now while it is open); zero when the
// holiday tables name no window within outlookDays.
func nextOpen(market string, now time.Time, account Limits) time.Time {
	loc := shared.MarketLocation(market)
	l := now.In(loc)
	for d := range outlookDays {
		day := time.Date(l.Year(), l.Month(), l.Day()+d, 12, 0, 0, 0, loc)
		if w, ok := OrderWindow(market, day, account); ok && now.Before(w.Close) {
			if w.Open.Before(now) {
				return now
			}
			return w.Open
		}
	}
	return time.Time{}
}

// outlookJSON is an Outlook as GET /api/trading/status shows it.
type outlookJSON struct {
	At      string              `json:"at"`
	Halt    Halt                `json:"halt"`
	Sleeves []sleeveOutlookJSON `json:"sleeves"`
}

type sleeveOutlookJSON struct {
	ID       string        `json:"id"`
	Strategy string        `json:"strategy"`
	Rest     string        `json:"rest"`
	Partial  bool          `json:"partial"`
	Waits    bool          `json:"waits"`
	Leftover float64       `json:"leftover"`
	Due      *string       `json:"due"`
	Orders   []pendingJSON `json:"orders"`
}

type pendingJSON struct {
	Symbol  string  `json:"symbol"`
	Market  string  `json:"market"`
	Side    string  `json:"side"`
	Shares  float64 `json:"shares"`
	Skip    string  `json:"skip"`
	Outcome Outcome `json:"outcome"`
	At      *string `json:"at"`
}

// outlookOut is the latest outlook of e; nil without an engine or before its first decision.
func outlookOut(e *Engine) *outlookJSON {
	if e == nil {
		return nil
	}
	o := e.next.Load()
	if o == nil {
		return nil
	}
	out := &outlookJSON{At: *stamp(o.At), Halt: o.Halt, Sleeves: make([]sleeveOutlookJSON, 0, len(o.Sleeves))}
	for _, s := range o.Sleeves {
		js := sleeveOutlookJSON{ID: s.ID, Strategy: s.Strategy, Rest: s.Rest, Partial: s.Partial, Waits: s.Waits,
			Leftover: s.Leftover, Due: stamp(s.Due), Orders: make([]pendingJSON, 0, len(s.Orders))}
		for _, p := range s.Orders {
			js.Orders = append(js.Orders, pendingJSON{Symbol: p.Symbol, Market: p.Market, Side: p.Side, Shares: p.Shares,
				Skip: p.Skip, Outcome: p.Outcome, At: stamp(p.At)})
		}
		out.Sleeves = append(out.Sleeves, js)
	}
	return out
}
