package trading

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"time"

	"stocks/internal/shared"
)

// The decision ledger (docs/trading.md 13): each check, every sleeve whose market has its order window
// open gets a record of its decision. The record holds what the strategy and the order checks read
// (the snapshot, with when each input was stored, and the stored inputs by their hash), the
// configuration and code it decided with (by hash), the strategy's targets, the adjustment of new
// buys, and for each target the order it asked for and the risk and quote book checks of that order.
// ReplayDecisions runs records again with the same code, or with another configuration (what-if).

// DecisionCode is the version of the engine's decision code a record was written by: the order a target
// asks for (plan.target), the adjustment of new buys and what the records keep. It goes up whenever
// they change, so a replay tells a record of other code.
const DecisionCode = 4

// The retention of the decision ledger by default: about 1 MB a day with the default sleeves.
const (
	defaultDecisionDays  = 90
	defaultDecisionBytes = 256 << 20
	// pruneEvery is how often the engine prunes the decision ledger.
	pruneEvery = time.Hour
)

// DecisionRetention is how much of the decision ledger the engine keeps: the records of the last Days
// days (0: defaultDecisionDays) within MaxBytes bytes (0: defaultDecisionBytes), the oldest going first.
// Off records nothing and prunes every record.
type DecisionRetention struct {
	Off      bool
	Days     int
	MaxBytes int64
}

func (r DecisionRetention) days() int {
	if r.Days > 0 {
		return r.Days
	}
	return defaultDecisionDays
}

func (r DecisionRetention) maxBytes() int64 {
	if r.MaxBytes > 0 {
		return r.MaxBytes
	}
	return defaultDecisionBytes
}

// DecisionRetentionFromEnv reads STOCKS_TRADING_DECISIONS_DAYS (0 to 3650, 0 records nothing) and
// STOCKS_TRADING_DECISIONS_MB (1 to 1,000,000). An empty variable keeps the default; one that does not
// read keeps it too and is a problem named by variable.
func DecisionRetentionFromEnv() (DecisionRetention, []string) {
	var r DecisionRetention
	var problems []string
	if days, ok := envInt("STOCKS_TRADING_DECISIONS_DAYS", defaultDecisionDays, 0, 3650); !ok {
		problems = append(problems, "STOCKS_TRADING_DECISIONS_DAYS is not 0 to 3650: the default is kept")
	} else if days == 0 {
		r.Off = true
	} else {
		r.Days = days
	}
	if mb, ok := envInt("STOCKS_TRADING_DECISIONS_MB", defaultDecisionBytes>>20, 1, 1_000_000); !ok {
		problems = append(problems, "STOCKS_TRADING_DECISIONS_MB is not 1 to 1000000: the default is kept")
	} else {
		r.MaxBytes = int64(mb) << 20
	}
	return r, problems
}

// envHash is the SHA-256 (hex) of the non-empty STOCKS_TRADING_* variables of environ but
// STOCKS_TRADING_LIVE_ACK (a date the owner renews, no setting of a decision), as sorted NAME=value
// lines: the environment a decision configuration came from.
func envHash(environ []string) string {
	var lines []string
	for _, kv := range environ {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || !strings.HasPrefix(name, "STOCKS_TRADING_") || name == "STOCKS_TRADING_LIVE_ACK" || strings.TrimSpace(value) == "" {
			continue
		}
		lines = append(lines, name+"="+value)
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

// buildRevision is the VCS revision the binary was built from ("" when it was not stamped), "+dirty"
// for a build of a modified tree.
func buildRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	var rev string
	dirty := false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev != "" && dirty {
		rev += "+dirty"
	}
	return rev
}

// DecisionConfig is what an engine decides with beyond a record's inputs (docs/trading.md 13): the
// sleeves and their strategies' parameters, the caps of the limits and the defaults of the mode, the
// symbols it may trade and the thresholds of the quote book check; with the decision code version, the
// binary's revision and the hash of the environment it came from. Its hash names it in a record.
type DecisionConfig struct {
	Code       int                `json:"code"`
	Build      string             `json:"build,omitempty"`
	EnvHash    string             `json:"envHash,omitempty"`
	Sleeves    []SleeveConfig     `json:"sleeves"`
	Caps       map[string]float64 `json:"caps,omitempty"`
	Defaults   map[string]float64 `json:"defaults,omitempty"`
	Universe   []string           `json:"universe,omitempty"`
	SpreadBp   float64            `json:"spreadBp"`
	DepthRatio float64            `json:"depthRatio"`
	Compound   bool               `json:"compound,omitempty"`
}

// SleeveConfig is one sleeve of a DecisionConfig: Strategy names its strategy (Strategy.Name, "" for
// none), Version its version and Params its parameters, from which StrategyFrom builds it again.
type SleeveConfig struct {
	ID             string          `json:"id"`
	Weight         float64         `json:"weight"`
	PositionWeight float64         `json:"positionWeight,omitempty"`
	Sweep          bool            `json:"sweep,omitempty"`
	Strategy       string          `json:"strategy,omitempty"`
	Version        int             `json:"version,omitempty"`
	Params         json.RawMessage `json:"params,omitempty"`
}

// DecisionConfigOf is the decision configuration of an engine of cfg whose limits without a cap take
// defaults.
func DecisionConfigOf(cfg Config, defaults map[string]float64) DecisionConfig {
	guard := cfg.Guard.withDefaults()
	dc := DecisionConfig{Code: DecisionCode, Build: buildRevision(), EnvHash: cfg.EnvHash, Caps: cfg.Caps, Defaults: defaults,
		SpreadBp: guard.SpreadBp, DepthRatio: guard.DepthRatio, Compound: cfg.Compound}
	for _, s := range cfg.Sleeves {
		sc := SleeveConfig{ID: s.ID, Weight: s.Weight, PositionWeight: s.PositionWeight, Sweep: s.Sweep}
		if s.Strategy != nil {
			sc.Strategy, sc.Version = s.Strategy.Name(), s.Strategy.Version()
			// A strategy whose parameters do not encode is recorded without them: a replay cannot build it.
			if params, err := json.Marshal(s.Strategy); err == nil {
				sc.Params = params
			}
		}
		dc.Sleeves = append(dc.Sleeves, sc)
	}
	for symbol, ok := range cfg.Universe {
		if ok {
			dc.Universe = append(dc.Universe, symbol)
		}
	}
	sort.Strings(dc.Universe)
	return dc
}

// sleeve is the sleeve id of c; ok is false without one.
func (c DecisionConfig) sleeve(id string) (SleeveConfig, bool) {
	for _, s := range c.Sleeves {
		if s.ID == id {
			return s, true
		}
	}
	return SleeveConfig{}, false
}

// universe is c's symbols as a set.
func (c DecisionConfig) universe() map[string]bool {
	out := make(map[string]bool, len(c.Universe))
	for _, s := range c.Universe {
		out[s] = true
	}
	return out
}

// strategyKinds build each strategy of the sleeve mix from its recorded parameters, by name.
var strategyKinds = map[string]func([]byte) (Strategy, error){
	Accumulate{}.Name():    decodeStrategy[Accumulate],
	Park{}.Name():          decodeStrategy[Park],
	DualMomentum{}.Name():  decodeStrategy[DualMomentum],
	EarningsDrift{}.Name(): decodeStrategy[EarningsDrift],
	Stocks{}.Name():        decodeStrategy[Stocks],
}

func decodeStrategy[S Strategy](params []byte) (Strategy, error) {
	var s S
	if err := json.Unmarshal(params, &s); err != nil {
		return nil, err
	}
	return s, nil
}

// StrategyFrom builds the strategy of a recorded sleeve again from its name and parameters.
func StrategyFrom(s SleeveConfig) (Strategy, error) {
	build, ok := strategyKinds[s.Strategy]
	if !ok || len(s.Params) == 0 {
		return nil, fmt.Errorf("trading: strategy %q of sleeve %s cannot be built from a record", s.Strategy, s.ID)
	}
	return build(s.Params)
}

// DecisionInputs are the stored inputs of a sleeve's snapshot, the part of what the engine read at most
// every inputsEvery that names the sleeve's strategy's symbols (Snapshot): kept once by their hash, as
// they change about once a day.
type DecisionInputs struct {
	Daily     map[string][]Close     `json:"daily,omitempty"`
	Earnings  []Earnings             `json:"earnings,omitempty"`
	Grades    map[string][]Grade     `json:"grades,omitempty"`
	Notices   []Notice               `json:"notices,omitempty"`
	Filings   map[string]FilingCover `json:"filings,omitempty"`
	HighYield []Observation          `json:"highYield,omitempty"`
}

// inputsFor is the part of the inputs read that names symbols, the high-yield spread whole.
func inputsFor(symbols []string, daily map[string][]Close, earnings []Earnings, grades map[string][]Grade, notices []Notice,
	filings map[string]FilingCover, spread []Observation) DecisionInputs {
	in := DecisionInputs{HighYield: spread}
	named := make(map[string]bool, len(symbols))
	for _, s := range symbols {
		named[s] = true
		if c, ok := daily[s]; ok {
			if in.Daily == nil {
				in.Daily = map[string][]Close{}
			}
			in.Daily[s] = c
		}
		if g, ok := grades[s]; ok {
			if in.Grades == nil {
				in.Grades = map[string][]Grade{}
			}
			in.Grades[s] = g
		}
		if f, ok := filings[s]; ok {
			if in.Filings == nil {
				in.Filings = map[string]FilingCover{}
			}
			in.Filings[s] = f
		}
	}
	for _, e := range earnings {
		if named[e.Symbol] {
			in.Earnings = append(in.Earnings, e)
		}
	}
	for _, n := range notices {
		if named[n.Symbol] {
			in.Notices = append(in.Notices, n)
		}
	}
	return in
}

// DecisionSnapshot is the rest of a sleeve's snapshot, read each check, and what the order checks read
// beyond it: when the quotes were read, the newest fill the holdings count, when the stored inputs
// were read, the leftovers of the other sleeves the sweep sleeve's capital took (by sleeve), the halt
// state, and the owner's limits of the account and the sleeve.
type DecisionSnapshot struct {
	Now            time.Time          `json:"now"`
	Quotes         map[string]Quote   `json:"quotes,omitempty"`
	QuotesAt       time.Time          `json:"quotesAt"`
	USDKRW         float64            `json:"usdkrw,omitempty"`
	Holdings       map[string]float64 `json:"holdings,omitempty"`
	Cost           map[string]float64 `json:"cost,omitempty"`
	FillsAt        time.Time          `json:"fillsAt,omitzero"`
	Capital        float64            `json:"capital"`
	PositionWeight float64            `json:"positionWeight"`
	Leftovers      map[string]float64 `json:"leftovers,omitempty"`
	Started        time.Time          `json:"started,omitzero"`
	InputsAt       time.Time          `json:"inputsAt,omitzero"`
	Halt           Halt               `json:"halt"`
	Limits         []Limit            `json:"limits,omitempty"`
	// Compound is the money of a compounding book, which Capital is then the sleeve's part of.
	Compound *CompoundSnapshot `json:"compound,omitempty"`
}

// The reasons a target asks for no order (TargetRecord.Skip).
const (
	skipDuplicate   = "duplicate"    // the strategy named the symbol before
	skipQuote       = "quote"        // no quote of a trade, or no USD/KRW rate for a dollar symbol
	skipRejected    = "rejected"     // the risk check rejected the sleeve's symbol within retryRejected
	skipWindow      = "window"       // its market's order window is closed
	skipBrokerHours = "broker_hours" // the broker's market hours are closed (live)
	skipTarget      = "target"       // the target's shares cannot be measured
	skipAtTarget    = "at_target"    // the holding is the target
	skipHalt        = "halt"         // the halt state refuses its side
	skipStopped     = "stopped"      // the market checks stop its side of the symbol
	skipBusy        = "busy"         // another intent of the symbol is in flight or ahead in line
	skipUnmeasured  = "unmeasured"   // a book's profit cannot be measured
	skipHalted      = "halted"       // a halt came during the check: an earlier order's, or the owner's
	skipCash        = "cash"         // the account's dollars do not cover the buy, or did not read (live)
)

// TargetRecord is one target of a decision and the order it asked for: the whole shares it asks for
// (Want) and after the adjustment of new buys (Shares), the sleeve's holding, the order (also when a
// halt or a market check refused it), why no order went to the risk check (Skip), the gates the engine
// keeps (a standing risk rejection, the broker's hours, the market checks), the risk check's books
// (Check) and verdict, the unfilled orders it goes on from (Reprice), and the intent written (0 for
// none). Quote is the target's quote when its
// symbol is no symbol of the strategy's.
type TargetRecord struct {
	Symbol     string         `json:"symbol"`
	Want       float64        `json:"want"`
	Shares     float64        `json:"shares"`
	Held       float64        `json:"held,omitempty"`
	Quote      *Quote         `json:"quote,omitempty"`
	Order      *Order         `json:"order,omitempty"`
	Skip       string         `json:"skip,omitempty"`
	RejectedAt time.Time      `json:"rejectedAt,omitzero"`
	Stopped    bool           `json:"stopped,omitempty"`
	Check      *CheckRecord   `json:"check,omitempty"`
	Verdict    *RiskVerdict   `json:"verdict,omitempty"`
	Reprice    *RepriceRecord `json:"reprice,omitempty"`
	Intent     int64          `json:"intent,omitempty"`
}

// CheckRecord is what the risk check of an order read: the sleeve's and the account's books (their
// limits are the configuration's), and the top of the symbol's quote book when it was read (Book; a
// nil Orderbook is a read that failed) with when the read ended.
type CheckRecord struct {
	Sleeve    Book       `json:"sleeve"`
	Account   Book       `json:"account"`
	Book      bool       `json:"book,omitempty"`
	Orderbook *Orderbook `json:"orderbook,omitempty"`
	BookAt    time.Time  `json:"bookAt,omitzero"`
}

// DecisionOutput is what a sleeve decided: its strategy's decision, the adjustment of its new buys
// (nil for none), and each target's order and checks.
type DecisionOutput struct {
	Decision Decision       `json:"decision"`
	Adjust   *AdjustRecord  `json:"adjust,omitempty"`
	Targets  []TargetRecord `json:"targets"`
}

// DecisionRecord is one sleeve's decision at one check (trade_decisions). At is when the check had
// decided: every input it read was stored by then (Leaks). Config and Inputs are the hashes of its
// configuration and stored inputs.
type DecisionRecord struct {
	ID       int64            `json:"id"`
	At       time.Time        `json:"at"`
	Broker   Broker           `json:"broker"`
	Mode     Mode             `json:"mode"`
	Sleeve   string           `json:"sleeve"`
	Strategy string           `json:"strategy"`
	Version  int              `json:"version"`
	Config   string           `json:"config"`
	Inputs   string           `json:"inputs"`
	Snapshot DecisionSnapshot `json:"snapshot"`
	Output   DecisionOutput   `json:"output"`
}

// intents counts the intents r wrote.
func (r DecisionRecord) intents() int {
	n := 0
	for _, t := range r.Output.Targets {
		if t.Intent != 0 {
			n++
		}
	}
	return n
}

// Leaks names what of r's inputs was not stored by the time it was decided: a read, a booked fill, a
// check or an earnings estimate's fetch after At, or a dated value after At's Seoul date (a daily
// close, grade, earnings report, spread reading, or a notice but an announced earnings date) of in, r's
// stored inputs. A record the engine writes has none. An estimate fetched on or after its release day
// is no leak: the drift does not measure against it (estimateKnown).
func (r DecisionRecord) Leaks(in DecisionInputs) []string {
	var out []string
	after := func(name string, t time.Time) {
		if t.After(r.At) {
			out = append(out, name)
		}
	}
	s := r.Snapshot
	after("now", s.Now)
	after("quotes", s.QuotesAt)
	after("fills", s.FillsAt)
	after("inputs", s.InputsAt)
	after("started", s.Started)
	for _, t := range r.Output.Targets {
		if c := t.Check; c != nil {
			after("book check "+t.Symbol, c.Sleeve.Now)
			after("book check "+t.Symbol, c.Account.Now)
			after("orderbook "+t.Symbol, c.BookAt)
		}
	}
	day := r.At.In(shared.Seoul).Format(shared.DateLayout)
	for symbol, closes := range in.Daily {
		if len(closes) > 0 && closes[len(closes)-1].Date > day {
			out = append(out, "daily "+symbol)
		}
	}
	for symbol, grades := range in.Grades {
		if len(grades) > 0 && grades[len(grades)-1].Date > day {
			out = append(out, "grades "+symbol)
		}
	}
	for _, e := range in.Earnings {
		if e.Date > day {
			out = append(out, "earnings "+e.Symbol)
		}
		after("earnings estimate "+e.Symbol, e.EstimateAt)
	}
	for _, n := range in.Notices {
		if n.Kind != NoticeEarningsDue && n.Date > day {
			out = append(out, "notice "+n.Symbol)
		}
	}
	for symbol, f := range in.Filings {
		after("filings "+symbol, f.ReadAt)
	}
	if n := len(in.HighYield); n > 0 && in.HighYield[n-1].Date > day {
		out = append(out, "high-yield spread")
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// hashed is a JSON document and its SHA-256 (hex).
type hashed struct {
	hash string
	data []byte
}

func hashJSON(v any) (hashed, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return hashed{}, err
	}
	sum := sha256.Sum256(data)
	return hashed{hash: hex.EncodeToString(sum[:]), data: data}, nil
}

// decisionRow is a record to write, with the document of its stored inputs when the ledger may not
// have it yet (nil otherwise).
type decisionRow struct {
	rec    DecisionRecord
	inputs *hashed
}

// recordDecisions writes rows, decided at at, in one transaction, with the document of their
// configuration (of the environment of hash envHash; nil when the ledger has it) and of the stored
// inputs they name, each unless the ledger has it.
func (l *Ledger) recordDecisions(ctx context.Context, at time.Time, envHash string, config *hashed, rows []decisionRow) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if config != nil {
		if _, err := tx.ExecContext(ctx, `INSERT INTO trade_decision_configs (hash, config, env_hash, code, created_at)
			VALUES (?, ?, ?, ?, ?) ON CONFLICT (hash) DO NOTHING`, config.hash, string(config.data), envHash, DecisionCode,
			at.UnixMilli()); err != nil {
			return err
		}
	}
	for _, row := range rows {
		r := row.rec
		if in := row.inputs; in != nil {
			if _, err := tx.ExecContext(ctx, `INSERT INTO trade_decision_inputs (hash, inputs, bytes, created_at)
				VALUES (?, ?, ?, ?) ON CONFLICT (hash) DO NOTHING`, in.hash, string(in.data), len(in.data), at.UnixMilli()); err != nil {
				return err
			}
		}
		snapshot, err := json.Marshal(r.Snapshot)
		if err != nil {
			return err
		}
		output, err := json.Marshal(r.Output)
		if err != nil {
			return err
		}
		multiplier, source := 1.0, ""
		if a := r.Output.Adjust; a != nil {
			multiplier, source = a.Multiplier, a.Source
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO trade_decisions (at, now, broker, mode, sleeve, strategy, version, config,
				inputs, multiplier, adjust_source, intents, snapshot, output, bytes, book)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.At.UnixMilli(), r.Snapshot.Now.UnixMilli(), r.Broker, r.Mode, r.Sleeve, r.Strategy, r.Version, r.Config,
			r.Inputs, multiplier, source, r.intents(), string(snapshot), string(output), len(snapshot)+len(output), l.book); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// pruneDecisions deletes the decision records of every book decided before cutoff, then the oldest until the
// records and their stored inputs take at most maxBytes (down to nine tenths of it), and the stored
// inputs no record names any more. It reports how many records it deleted.
func (l *Ledger) pruneDecisions(ctx context.Context, cutoff time.Time, maxBytes int64) (int64, error) {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM trade_decisions WHERE at < ?`, cutoff.UnixMilli())
	if err != nil {
		return 0, err
	}
	deleted, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	var records, inputs int64
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(sum(bytes), 0) FROM trade_decisions`).Scan(&records); err != nil {
		return 0, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(sum(bytes), 0) FROM trade_decision_inputs`).Scan(&inputs); err != nil {
		return 0, err
	}
	if records+inputs > maxBytes {
		// The oldest records whose bytes add up to what is over nine tenths of the cap go; all of them
		// when that is more than the records take.
		over := records + inputs - maxBytes/10*9
		var last sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT min(id) FROM (SELECT id, sum(bytes) OVER (ORDER BY id) AS run FROM trade_decisions)
			WHERE run >= ?`, over).Scan(&last); err != nil {
			return 0, err
		}
		query, args := `DELETE FROM trade_decisions`, []any{}
		if last.Valid {
			query, args = query+` WHERE id <= ?`, append(args, last.Int64)
		}
		if res, err = tx.ExecContext(ctx, query, args...); err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		deleted += n
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM trade_decision_inputs WHERE hash NOT IN (SELECT inputs FROM trade_decisions)`); err != nil {
		return 0, err
	}
	return deleted, tx.Commit()
}

// lastAdjust is the adjustment of the newest decision record of broker's sleeve that has one; nil for
// none. at is when the record was written.
func (l *Ledger) lastAdjust(ctx context.Context, broker Broker, sleeve string) (a *AdjustRecord, at time.Time, err error) {
	var output []byte
	var written int64
	err = l.db.QueryRowContext(ctx, `SELECT output, at FROM trade_decisions WHERE book = ? AND broker = ? AND sleeve = ?
		AND adjust_source <> '' AND at >= ? ORDER BY id DESC LIMIT 1`, l.book, broker, sleeve, l.since.Load()).Scan(&output, &written)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	var out DecisionOutput
	if err := json.Unmarshal(output, &out); err != nil {
		return nil, time.Time{}, err
	}
	return out.Adjust, time.UnixMilli(written), nil
}

const decisionColumns = `id, at, broker, mode, sleeve, strategy, version, config, inputs, snapshot, output`

func (l *Ledger) decisions(ctx context.Context, where string, args ...any) ([]DecisionRecord, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT `+decisionColumns+` FROM trade_decisions WHERE book = ? AND `+where+` ORDER BY id`,
		append([]any{l.book}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DecisionRecord
	for rows.Next() {
		var r DecisionRecord
		var at int64
		var snapshot, output []byte
		if err := rows.Scan(&r.ID, &at, &r.Broker, &r.Mode, &r.Sleeve, &r.Strategy, &r.Version, &r.Config, &r.Inputs,
			&snapshot, &output); err != nil {
			return nil, err
		}
		r.At = time.UnixMilli(at)
		if err := json.Unmarshal(snapshot, &r.Snapshot); err != nil {
			return nil, fmt.Errorf("decision %d: %w", r.ID, err)
		}
		if err := json.Unmarshal(output, &r.Output); err != nil {
			return nil, fmt.Errorf("decision %d: %w", r.ID, err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Decisions reads the decision records decided in [from, to), one sleeve's unless sleeve is "", oldest
// first.
func (l *Ledger) Decisions(ctx context.Context, from, to time.Time, sleeve string) ([]DecisionRecord, error) {
	return l.decisions(ctx, `at >= ? AND at < ? AND (? = '' OR sleeve = ?)`, from.UnixMilli(), to.UnixMilli(), sleeve, sleeve)
}

// DecisionCheck reads the records of the check decision record id belongs to; none when there is no
// such record.
func (l *Ledger) DecisionCheck(ctx context.Context, id int64) ([]DecisionRecord, error) {
	return l.decisions(ctx, `(book, broker, now) = (SELECT book, broker, now FROM trade_decisions WHERE id = ?)`, id)
}

// DecisionInputs reads the stored inputs of hashes, by hash.
func (l *Ledger) DecisionInputs(ctx context.Context, hashes []string) (map[string]DecisionInputs, error) {
	out := map[string]DecisionInputs{}
	for _, h := range hashes {
		if _, ok := out[h]; ok {
			continue
		}
		var data []byte
		if err := l.db.QueryRowContext(ctx, `SELECT inputs FROM trade_decision_inputs WHERE hash = ?`, h).Scan(&data); err != nil {
			return nil, fmt.Errorf("decision inputs %s: %w", h, err)
		}
		var in DecisionInputs
		if err := json.Unmarshal(data, &in); err != nil {
			return nil, fmt.Errorf("decision inputs %s: %w", h, err)
		}
		out[h] = in
	}
	return out, nil
}

// DecisionConfigs reads the decision configurations of hashes, by hash.
func (l *Ledger) DecisionConfigs(ctx context.Context, hashes []string) (map[string]DecisionConfig, error) {
	out := map[string]DecisionConfig{}
	for _, h := range hashes {
		if _, ok := out[h]; ok {
			continue
		}
		var data []byte
		if err := l.db.QueryRowContext(ctx, `SELECT config FROM trade_decision_configs WHERE hash = ?`, h).Scan(&data); err != nil {
			return nil, fmt.Errorf("decision config %s: %w", h, err)
		}
		var c DecisionConfig
		if err := json.Unmarshal(data, &c); err != nil {
			return nil, fmt.Errorf("decision config %s: %w", h, err)
		}
		out[h] = c
	}
	return out, nil
}

// sweepExtra adds up the leftovers of the sleeves in the order the configuration names them: the won
// the sweep sleeve's capital takes (docs/trading.md 5).
func sweepExtra(order []string, leftovers map[string]float64) float64 {
	extra := 0.0
	for _, id := range order {
		extra += math.Max(0, leftovers[id])
	}
	return extra
}
