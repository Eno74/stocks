package trading

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"stocks/internal/shared"
)

// The replay of decision records (docs/trading.md 13 '재생'): each record's inputs go through the same
// code again (the strategy built from its recorded parameters, the order a target asks for, the risk
// and quote book checks on the recorded books) and what comes out is compared with what was recorded.
// A what-if replay does the same with another configuration. Nothing is written: no signal, intent or
// record, so replaying twice changes nothing.

// ErrReplay refuses a replay's selection.
var ErrReplay = errors.New("trading: replay")

// skipUnchecked marks, in a what-if replay, an order whose symbol has no recorded risk check to run.
const skipUnchecked = "unchecked"

// ReplaySelect chooses the records a replay reads: those of the check of record ID, or those decided
// on the Seoul dates From to To ('YYYY-MM-DD', inclusive), one sleeve's when Sleeve is set.
type ReplaySelect struct {
	ID       int64
	From, To string
	Sleeve   string
}

// ReplayOptions chooses how a replay runs the records again.
type ReplayOptions struct {
	// WhatIf is the configuration to replay with instead of each record's own (nil: its own): the
	// sleeves, strategies, caps, symbols and quote book thresholds of another environment, over the same
	// recorded inputs. Its limits without a cap take the defaults of the first record's configuration.
	WhatIf *Config
	// Raw replays without the recorded adjustment of new buys.
	Raw bool
}

// ReplayResult is one decision record run again. Code is the decision code version of its
// configuration; Error says why it could not run; Differs names what came out other than recorded
// ("strategy" built at another version, "capital", "decision", "target SYMBOL"); Leaks names what of its
// inputs was not stored by its decision (DecisionRecord.Leaks); Orders are the targets whose order or
// checks came out other than recorded.
type ReplayResult struct {
	ID      int64         `json:"id"`
	At      time.Time     `json:"at"`
	Sleeve  string        `json:"sleeve"`
	Code    int           `json:"code"`
	Error   string        `json:"error,omitempty"`
	Differs []string      `json:"differs,omitempty"`
	Leaks   []string      `json:"leaks,omitempty"`
	Orders  []ReplayOrder `json:"orders,omitempty"`
}

// ReplayOrder is a target whose order or checks came out other than recorded.
type ReplayOrder struct {
	Symbol   string    `json:"symbol"`
	Recorded OrderPlan `json:"recorded"`
	Replayed OrderPlan `json:"replayed"`
}

// OrderPlan is what came of a target: its order's side and shares, why it asked for none or was not
// checked, and the outcome of the risk and quote book checks ("" when it was not checked).
type OrderPlan struct {
	Side     string  `json:"side,omitempty"`
	Quantity float64 `json:"quantity,omitempty"`
	Skip     string  `json:"skip,omitempty"`
	Outcome  Outcome `json:"outcome,omitempty"`
}

func planOf(t TargetRecord) OrderPlan {
	var p OrderPlan
	if t.Order != nil {
		p.Side, p.Quantity = t.Order.Side, t.Order.Quantity
	}
	p.Skip = t.Skip
	if t.Verdict != nil {
		p.Outcome = t.Verdict.Outcome
	}
	return p
}

// ReplayConfig is a configuration of a replay: its hash, decision code version, environment hash and
// build, and how many of the records it decided.
type ReplayConfig struct {
	Hash    string `json:"hash"`
	Code    int    `json:"code"`
	EnvHash string `json:"envHash,omitempty"`
	Build   string `json:"build,omitempty"`
	Records int    `json:"records,omitempty"`
}

// ReplayReport is a replay of decision records: how many checks they span and when the first and last
// were decided, the configurations they were decided with, the what-if configuration (nil for none),
// and each record's result.
type ReplayReport struct {
	Checks  int            `json:"checks"`
	First   time.Time      `json:"first"`
	Last    time.Time      `json:"last"`
	Configs []ReplayConfig `json:"configs"`
	WhatIf  *ReplayConfig  `json:"whatIf,omitempty"`
	Results []ReplayResult `json:"results"`
}

// Replay reads the records sel chooses with their inputs and configurations and runs them again
// (ReplayDecisions). With sel.ID the record's whole check runs and its result alone is reported.
func (l *Ledger) Replay(ctx context.Context, sel ReplaySelect, opt ReplayOptions) (ReplayReport, error) {
	var records []DecisionRecord
	var err error
	if sel.ID > 0 {
		records, err = l.DecisionCheck(ctx, sel.ID)
	} else {
		from, err1 := time.ParseInLocation(shared.DateLayout, sel.From, shared.Seoul)
		to, err2 := time.ParseInLocation(shared.DateLayout, sel.To, shared.Seoul)
		if err1 != nil || err2 != nil || to.Before(from) {
			return ReplayReport{}, errors.Join(ErrReplay, errors.New("from and to are Seoul dates YYYY-MM-DD, from first"))
		}
		records, err = l.Decisions(ctx, from, to.AddDate(0, 0, 1), sel.Sleeve)
	}
	if err != nil || len(records) == 0 {
		return ReplayReport{}, err
	}
	var hashes, configHashes []string
	for _, r := range records {
		hashes, configHashes = append(hashes, r.Inputs), append(configHashes, r.Config)
	}
	inputs, err := l.DecisionInputs(ctx, hashes)
	if err != nil {
		return ReplayReport{}, err
	}
	configs, err := l.DecisionConfigs(ctx, configHashes)
	if err != nil {
		return ReplayReport{}, err
	}
	report := ReplayReport{First: records[0].At, Last: records[len(records)-1].At}
	var whatIf *DecisionConfig
	if opt.WhatIf != nil {
		dc := DecisionConfigOf(*opt.WhatIf, configs[records[0].Config].Defaults)
		doc, err := hashJSON(dc)
		if err != nil {
			return ReplayReport{}, err
		}
		whatIf = &dc
		report.WhatIf = &ReplayConfig{Hash: doc.hash, Code: dc.Code, EnvHash: dc.EnvHash, Build: dc.Build}
	}
	seen := map[string]int{}
	for _, r := range records {
		i, ok := seen[r.Config]
		if !ok {
			c := configs[r.Config]
			i = len(report.Configs)
			seen[r.Config] = i
			report.Configs = append(report.Configs, ReplayConfig{Hash: r.Config, Code: c.Code, EnvHash: c.EnvHash, Build: c.Build})
		}
		report.Configs[i].Records++
	}
	report.Checks = len(checksOf(records))
	report.Results = ReplayDecisions(records, inputs, configs, whatIf, opt.Raw)
	if sel.ID > 0 {
		report.Results = slices.DeleteFunc(report.Results, func(r ReplayResult) bool { return r.ID != sel.ID })
	}
	return report, nil
}

// checksOf splits records (in id order) into the records of each check: one broker's records of one
// check time.
func checksOf(records []DecisionRecord) [][]DecisionRecord {
	var out [][]DecisionRecord
	for start := 0; start < len(records); {
		end := start + 1
		for end < len(records) && records[end].Broker == records[start].Broker &&
			records[end].Snapshot.Now.Equal(records[start].Snapshot.Now) {
			end++
		}
		out = append(out, records[start:end])
		start = end
	}
	return out
}

// ReplayDecisions runs records (in id order) again, check by check, with inputs and configs by hash:
// each with its own configuration, or with whatIf's when it is not nil; raw leaves the recorded
// adjustment of new buys out. It writes nothing.
func ReplayDecisions(records []DecisionRecord, inputs map[string]DecisionInputs, configs map[string]DecisionConfig,
	whatIf *DecisionConfig, raw bool) []ReplayResult {
	out := make([]ReplayResult, 0, len(records))
	for _, check := range checksOf(records) {
		out = append(out, replayCheck(check, inputs, configs, whatIf, raw)...)
	}
	return out
}

// replayCheck runs the records of one check again. They read the check's quotes, all of which the
// records keep between them; a what-if strategy also reads the stored inputs of every sleeve of the
// check. The sweep sleeve's capital takes the leftovers the replayed sleeves leave, and the recorded
// ones of sleeves without a record.
func replayCheck(check []DecisionRecord, inputs map[string]DecisionInputs, configs map[string]DecisionConfig,
	whatIf *DecisionConfig, raw bool) []ReplayResult {
	quotes := map[string]Quote{}
	for _, r := range check {
		for symbol, q := range r.Snapshot.Quotes {
			quotes[symbol] = q
		}
		for _, t := range r.Output.Targets {
			if t.Quote != nil {
				quotes[t.Symbol] = *t.Quote
			}
		}
	}
	var pooled DecisionInputs
	if whatIf != nil {
		pooled = poolInputs(check, inputs)
	}
	replayed := map[string]float64{}
	out := make([]ReplayResult, 0, len(check))
	for _, r := range check {
		cfg, own := configs[r.Config], inputs[r.Inputs]
		res := ReplayResult{ID: r.ID, At: r.At, Sleeve: r.Sleeve, Code: cfg.Code, Leaks: r.Leaks(own)}
		in := &own
		if whatIf != nil {
			cfg, in = *whatIf, nil
		}
		if d, sweep, ok := replayRecord(&res, r, cfg, quotes, in, pooled, replayed, raw); ok && !sweep {
			replayed[r.Sleeve] = d.Leftover
		}
		out = append(out, res)
	}
	return out
}

// poolInputs are the stored inputs of every record of a check together.
func poolInputs(check []DecisionRecord, inputs map[string]DecisionInputs) DecisionInputs {
	out := DecisionInputs{Daily: map[string][]Close{}, Grades: map[string][]Grade{}, Filings: map[string]FilingCover{}}
	seen := map[string]bool{}
	for _, r := range check {
		in := inputs[r.Inputs]
		if seen[r.Inputs] {
			continue
		}
		seen[r.Inputs] = true
		for s, c := range in.Daily {
			out.Daily[s] = c
		}
		for s, g := range in.Grades {
			out.Grades[s] = g
		}
		for s, f := range in.Filings {
			out.Filings[s] = f
		}
		for _, e := range in.Earnings {
			if !slices.Contains(out.Earnings, e) {
				out.Earnings = append(out.Earnings, e)
			}
		}
		for _, n := range in.Notices {
			if !slices.Contains(out.Notices, n) {
				out.Notices = append(out.Notices, n)
			}
		}
		if out.HighYield == nil {
			out.HighYield = in.HighYield
		}
	}
	return out
}

// replayRecord runs record r again with configuration cfg into res, on the check's quotes and the
// stored inputs in (nil: those of pooled that name the strategy's symbols). replayed are the leftovers
// of the sleeves replayed before it in the check. It returns the replayed decision, whether r is the
// sweep sleeve's, and whether it ran.
func replayRecord(res *ReplayResult, r DecisionRecord, cfg DecisionConfig, quotes map[string]Quote, in *DecisionInputs,
	pooled DecisionInputs, replayed map[string]float64, raw bool) (Decision, bool, bool) {
	sc, ok := cfg.sleeve(r.Sleeve)
	if !ok {
		res.Error = "the configuration has no sleeve " + r.Sleeve
		return Decision{}, false, false
	}
	st, err := StrategyFrom(sc)
	if err != nil {
		res.Error = err.Error()
		return Decision{}, sc.Sweep, false
	}
	if st.Name() != r.Strategy || st.Version() != r.Version {
		res.Differs = append(res.Differs, "strategy")
	}
	s := r.Snapshot
	if in == nil {
		own := inputsFor(st.Symbols(), pooled.Daily, pooled.Earnings, pooled.Grades, pooled.Notices, pooled.Filings, pooled.HighYield)
		in = &own
	}
	var leftovers map[string]float64
	if sc.Sweep {
		leftovers = map[string]float64{}
		for id, v := range s.Leftovers {
			leftovers[id] = v
		}
		for id, v := range replayed {
			leftovers[id] = v
		}
	}
	account := ResolveLimits(cfg.Caps, cfg.Defaults, s.Limits)
	limits := sleeveLimits(sc, cfg.order(), leftovers, account, s.Limits)
	holdings, cost := orEmpty(s.Holdings), orEmpty(s.Cost)
	if s.Compound != nil {
		// A compounding book's money comes of its whole record: it is replayed as it was.
		limits, account = compoundLimits(limits, s.Capital), accountLimits(account, s.Compound.AccountCapital)
	}
	snap := snapshotOf(st.Symbols(), s.Now, quotes, s.USDKRW, holdings, cost, limits, s.Started, *in)
	if s.Compound != nil {
		snap.Equity = s.Compound.Equity
	}
	if snap.Capital != s.Capital || snap.PositionWeight != s.PositionWeight {
		res.Differs = append(res.Differs, "capital")
	}
	d := decideOn(st, snap)
	if !sameJSON(d, r.Output.Decision) {
		res.Differs = append(res.Differs, "decision")
	}
	adjust := r.Output.Adjust
	if raw {
		adjust = nil
	}
	// The gates the engine keeps are the recorded ones of the symbol.
	recorded := map[string]TargetRecord{}
	closed := map[string]bool{}
	for _, t := range r.Output.Targets {
		if _, ok := recorded[t.Symbol]; t.Skip == skipDuplicate || ok {
			continue
		}
		recorded[t.Symbol] = t
		if q, ok := quotes[t.Symbol]; ok && t.Skip == skipBrokerHours {
			closed[q.Market] = true
		}
	}
	p := plan{now: s.Now, halt: s.Halt, quotes: quotes, usdkrw: s.USDKRW, holdings: holdings, limits: limits, account: account,
		rejected:   func(symbol string) time.Time { return recorded[symbol].RejectedAt },
		brokerOpen: func(market string) bool { return !closed[market] },
		stopped: func(symbol, _, side string) bool {
			t := recorded[symbol]
			return t.Stopped && t.Order != nil && t.Order.Side == side
		},
		adjust: func(symbol string, want, held float64) float64 {
			if !adjust.cuts() || want <= held {
				return want
			}
			base, ok := adjust.Pins[symbol]
			if !ok {
				base = held
			}
			return adjustShares(want, held, adjust.Multiplier, base)
		}}
	guard, universe := Guard{SpreadBp: cfg.SpreadBp, DepthRatio: cfg.DepthRatio}, cfg.universe()
	targets := map[string]TargetRecord{}
	var symbols []string
	for _, t := range d.Targets {
		if _, ok := targets[t.Symbol]; ok {
			continue
		}
		tr, closes := p.target(t)
		if tr.Order != nil && tr.Skip == "" {
			// The line and the books of the check decided as recorded.
			switch was := recorded[t.Symbol]; {
			case was.Skip == skipBusy || was.Skip == skipUnmeasured || was.Skip == skipHalted || was.Skip == skipCash:
				tr.Skip, tr.Reprice = was.Skip, was.Reprice
			case was.Check == nil:
				tr.Skip = skipUnchecked
			default:
				if r := was.Reprice; r != nil {
					q := quotes[t.Symbol]
					o, _ := reprice(*tr.Order, r.First, q, was.Check.Orderbook, s.Now, wonPer(q.Currency, s.USDKRW), limits, account)
					tr.Order, tr.Reprice = &o, r
				}
				v := recheck(*tr.Order, *was.Check, limits, account, universe, quotes[t.Symbol], s.Now, closes, guard, was.Verdict)
				tr.Check, tr.Verdict = was.Check, &v
			}
		}
		targets[t.Symbol] = tr
		symbols = append(symbols, t.Symbol)
	}
	for symbol := range recorded {
		if _, ok := targets[symbol]; !ok {
			symbols = append(symbols, symbol)
		}
	}
	for _, symbol := range symbols {
		was, now := recorded[symbol], targets[symbol]
		if !sameJSON(targetView(was), targetView(now)) {
			res.Differs = append(res.Differs, "target "+symbol)
		}
		if a, b := planOf(was), planOf(now); a != b {
			res.Orders = append(res.Orders, ReplayOrder{Symbol: symbol, Recorded: a, Replayed: b})
		}
	}
	return d, sc.Sweep, true
}

// recheck runs the risk and quote book checks of o again on c, the books and the quote book the
// engine recorded, with the limits of the replay: the hold of a buy the engine kept is was's.
func recheck(o Order, c CheckRecord, limits, account Limits, universe map[string]bool, q Quote, now, closes time.Time, g Guard,
	was *RiskVerdict) RiskVerdict {
	sleeve, whole := c.Sleeve, c.Account
	sleeve.Universe, whole.Universe = universe, universe
	v := CheckSleeveOrder(o, sleeve, limits, whole, account)
	if v.Outcome == RiskPass && c.Book {
		o.Quantity = v.Quantity
		b := CheckBook(o, c.Orderbook, q.ETF, now, g, !now.Add(tradeEvery).Before(closes))
		if b.Outcome != RiskWait && was != nil && was.Book != nil {
			b.Held = was.Book.Held
		}
		v.Book = &b
		if b.Outcome != RiskPass {
			v.Outcome, v.Quantity = b.Outcome, 0
		}
	}
	return v
}

// targetView is what a replay compares of a target's record: all but the quote kept with it and the
// intent written.
func targetView(t TargetRecord) TargetRecord {
	t.Quote, t.Check, t.Intent = nil, nil, 0
	return t
}

// order is the ids of c's sleeves in order.
func (c DecisionConfig) order() []string {
	out := make([]string, len(c.Sleeves))
	for i, s := range c.Sleeves {
		out[i] = s.ID
	}
	return out
}

func orEmpty(m map[string]float64) map[string]float64 {
	if m == nil {
		return map[string]float64{}
	}
	return m
}

// sameJSON reports whether a and b encode alike.
func sameJSON(a, b any) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(x, y)
}
