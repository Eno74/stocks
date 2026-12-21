package stocks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"slices"
	"time"

	"stocks/internal/shared"
)

// Broker consensus: once a day the server asks the configured consensus provider for the investment
// opinion, broker target prices and 12-month forward EPS estimate of every tracked symbol (the union of
// every stocks account's watchlist) and grade universe stock (collectedSymbols),
// stores the snapshot in stock_consensus and records what
// moved since the previous snapshot in stock_consensus_changes. The snapshots are shared market data, but
// GET /api/stocks/consensus answers only for symbols the session account tracks itself, so it never tells
// one account what another one watches.
//
// The provider is KIS (stock_consensus_kis.go), set in newStocksService when the KIS key is
// configured; without it the collector does not run and GET /api/stocks/consensus answers
// configured=false. The Toss Securities Open API has no opinion, target price or estimate endpoint.

const (
	// consensusRunHour (Seoul) is the daily run, after the domestic morning reports are out. A snapshot
	// taken before it belongs to the previous day's slot.
	consensusRunHour = 8
	// consensusGap spaces provider calls so the stocks page keeps the broker's rate headroom.
	consensusGap = 200 * time.Millisecond
	// consensusRetry is the wait before a run with failed symbols is repeated.
	consensusRetry = 30 * time.Minute
	// consensusHistoryDays is the span of the EPS history and change list of the API.
	consensusHistoryDays = 92
	maxConsensusChanges  = 30
	maxConsensusBrokers  = 60
)

// stockOpinions is the normalized opinion scale, most negative first.
var stockOpinions = []string{"strong-sell", "sell", "hold", "buy", "strong-buy"}

// consensusProvider is one source of broker consensus.
type consensusProvider interface {
	// name is stored as the snapshot source, such as "kis".
	name() string
	// covers reports whether the source has consensus for symbol's market at all. The collector asks
	// consensus only for covered symbols.
	covers(symbol string) bool
	// consensus returns the current consensus of a covered symbol with Date and Source left empty; a
	// stock the source has nothing on is a snapshot of nulls without brokers. Opinions are
	// stockOpinions values; TargetPrice is the mean broker target; prices and EPS are in the symbol's
	// currency.
	consensus(ctx context.Context, symbol string) (*ConsensusSnapshot, error)
	// consensusAsOf rebuilds the consensus of a covered symbol as it stood at the end of day (Seoul)
	// from the source's dated reports, the same way consensus does now; EPS12M is nil because no
	// source keeps past estimates.
	consensusAsOf(ctx context.Context, symbol string, day time.Time) (*ConsensusSnapshot, error)
}

// BrokerConsensus is one broker's latest opinion and target price. ReportDate (YYYY-MM-DD) is the date
// of the report they come from; nil when the source gives none or the row predates the column.
type BrokerConsensus struct {
	Broker      string   `json:"broker"`
	Opinion     *string  `json:"opinion"`
	TargetPrice *float64 `json:"targetPrice"`
	ReportDate  *string  `json:"reportDate"`
}

// ConsensusSnapshot is the consensus of one symbol on one Seoul date.
type ConsensusSnapshot struct {
	Date        string            `json:"date"`
	Source      string            `json:"source"`
	Opinion     *string           `json:"opinion"`
	TargetPrice *float64          `json:"targetPrice"`
	EPS12M      *float64          `json:"eps12m"`
	Brokers     []BrokerConsensus `json:"brokers"`
}

// ConsensusPoint is one stored 12-month forward EPS estimate.
type ConsensusPoint struct {
	Date  string  `json:"date"`
	Value float64 `json:"value"`
}

// ConsensusChange is one move against the previous snapshot. Broker nil is the consensus itself.
// From and To are opinion strings for field "opinion" and numbers for "target" and "eps".
type ConsensusChange struct {
	Date      string  `json:"date"`
	Broker    *string `json:"broker"`
	Field     string  `json:"field"`
	Direction string  `json:"direction"`
	From      any     `json:"from"`
	To        any     `json:"to"`
}

// StockConsensus is the answer of GET /api/stocks/consensus. Covered: the provider serves the
// symbol's market (false without a provider).
type StockConsensus struct {
	Symbol     string             `json:"symbol"`
	Currency   string             `json:"currency"`
	Configured bool               `json:"configured"`
	Covered    bool               `json:"covered"`
	Latest     *ConsensusSnapshot `json:"latest"`
	EPSHistory []ConsensusPoint   `json:"epsHistory"`
	Changes    []ConsensusChange  `json:"changes"`
}

// consensusDate is the Seoul date of the newest run slot at or before now.
func consensusDate(now time.Time) string {
	local := now.In(shared.Seoul)
	y, m, d := local.Date()
	if local.Hour() < consensusRunHour {
		return time.Date(y, m, d-1, 0, 0, 0, 0, shared.Seoul).Format(shared.DateLayout)
	}
	return local.Format(shared.DateLayout)
}

// nextConsensusRun is the first run slot after now.
func nextConsensusRun(now time.Time) time.Time {
	y, m, d := now.In(shared.Seoul).Date()
	t := time.Date(y, m, d, consensusRunHour, 0, 0, 0, shared.Seoul)
	if !t.After(now) {
		t = time.Date(y, m, d+1, consensusRunHour, 0, 0, 0, shared.Seoul)
	}
	return t
}

type consensusCollector struct {
	s   *Server
	p   consensusProvider
	gap time.Duration
}

func newConsensusCollector(s *Server) *consensusCollector {
	return &consensusCollector{s: s, p: s.stocks.consensus, gap: consensusGap}
}

// run fills the current slot once and then each daily slot. A run with failures (such as KIS
// refusing calls over its rate) is repeated after consensusRetry for the symbols still missing.
func (c *consensusCollector) run(ctx context.Context) {
	for {
		wait := time.Until(nextConsensusRun(time.Now()))
		if c.collect(ctx, time.Now()) > 0 {
			wait = min(wait, consensusRetry)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// collect stores the snapshot of every collected symbol the provider covers that has none for the slot
// of now and, for one without a snapshot of the source revisionDays to revisionMaxDays old, the
// consensus rebuilt as of revisionDays ago (consensusAsOf), so the revision factor has its month-old
// comparison from the first day. It grades again when it stored anything and returns how many calls
// failed. Symbols stay out of the log: they reveal holdings.
func (c *consensusCollector) collect(ctx context.Context, now time.Time) int {
	date := consensusDate(now)
	var symbols []string
	for _, market := range []string{"KR", "US"} {
		got, err := c.s.collectedSymbols(ctx, market)
		if err != nil {
			log.Printf("consensus: tracked symbols: %v", err)
			return 1
		}
		symbols = append(symbols, got...)
	}
	monthAgo, err := time.ParseInLocation(shared.DateLayout, shiftDate(date, -revisionDays), shared.Seoul)
	if err != nil {
		log.Printf("consensus: %v", err)
		return 1
	}
	stored, had, empty, backfilled, uncovered, failed := 0, 0, 0, 0, 0, 0
	var last time.Time
	exists := func(sym, from, to string) (bool, error) {
		var have bool
		err := c.s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM stock_consensus
			WHERE symbol = ? AND source = ? AND date BETWEEN ? AND ?)`, sym, c.p.name(), from, to).Scan(&have)
		return have, err
	}
	for _, sym := range symbols {
		if !c.p.covers(sym) {
			uncovered++
			continue
		}
		have, err := exists(sym, date, date)
		if err != nil {
			log.Printf("consensus: read: %v", err)
			return failed + 1
		}
		if !have {
			if err := shared.Sleep(ctx, time.Until(last.Add(c.gap))); err != nil {
				return failed
			}
			snap, err := c.p.consensus(ctx, sym)
			last = time.Now()
			if err != nil {
				failed++
				continue
			}
			snap.Date, snap.Source = date, c.p.name()
			if err := c.s.storeConsensus(ctx, sym, snap); err != nil {
				log.Printf("consensus: store: %v", err)
				failed++
				continue
			}
			stored++
			if len(snap.Brokers) == 0 && snap.EPS12M == nil {
				empty++
			}
		} else {
			had++
		}
		then := monthAgo.Format(shared.DateLayout)
		if have, err = exists(sym, shiftDate(date, -revisionMaxDays), then); err != nil {
			log.Printf("consensus: read: %v", err)
			return failed + 1
		}
		if have {
			continue
		}
		if err := shared.Sleep(ctx, time.Until(last.Add(c.gap))); err != nil {
			return failed
		}
		snap, err := c.p.consensusAsOf(ctx, sym, monthAgo)
		last = time.Now()
		if err != nil {
			failed++
			continue
		}
		snap.Date, snap.Source = then, c.p.name()
		if err := c.s.storeConsensus(ctx, sym, snap); err != nil {
			log.Printf("consensus: store: %v", err)
			failed++
			continue
		}
		backfilled++
	}
	// A run after a restart finds the slot filled: those count as had, not as stored. The symbols the
	// provider does not cover (US for KIS) take their estimates from Alpha Vantage (refreshEstimates).
	log.Printf("consensus %s: %d symbols, %d stored (%d without reports or estimate), %d had the slot already, %d rebuilt a month back, %d not covered by %s, %d failed",
		date, len(symbols), stored, empty, had, backfilled, uncovered, c.p.name(), failed)
	if stored+backfilled > 0 {
		c.s.updateGrades(ctx, now)
	}
	return failed
}

func validOpinion(o *string) bool {
	return o == nil || slices.Contains(stockOpinions, *o)
}

func finiteOrNil(v *float64) bool {
	return v == nil || !math.IsNaN(*v) && !math.IsInf(*v, 0)
}

// checkConsensus rejects provider output the tables cannot hold faithfully.
func checkConsensus(snap *ConsensusSnapshot) error {
	if !validOpinion(snap.Opinion) || !finiteOrNil(snap.TargetPrice) || !finiteOrNil(snap.EPS12M) {
		return errors.New("invalid consensus values")
	}
	if len(snap.Brokers) > maxConsensusBrokers {
		return errors.New("too many brokers")
	}
	seen := make(map[string]bool, len(snap.Brokers))
	for _, b := range snap.Brokers {
		if b.Broker == "" || seen[b.Broker] || !validOpinion(b.Opinion) || !finiteOrNil(b.TargetPrice) {
			return errors.New("invalid broker consensus")
		}
		seen[b.Broker] = true
	}
	return nil
}

// storeConsensus writes snap with the changes against the previous snapshot of the same source.
func (s *Server) storeConsensus(ctx context.Context, symbol string, snap *ConsensusSnapshot) error {
	if err := checkConsensus(snap); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	prev, err := latestConsensus(ctx, tx, symbol, snap.Date)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO stock_consensus (symbol, date, source, opinion, target_price, eps_12m)
		VALUES (?, ?, ?, ?, ?, ?)`, symbol, snap.Date, snap.Source, snap.Opinion, snap.TargetPrice, snap.EPS12M); err != nil {
		return err
	}
	for _, b := range snap.Brokers {
		if _, err := tx.ExecContext(ctx, `INSERT INTO stock_consensus_brokers (symbol, date, broker, opinion, target_price, report_date)
			VALUES (?, ?, ?, ?, ?, ?)`, symbol, snap.Date, b.Broker, b.Opinion, b.TargetPrice, b.ReportDate); err != nil {
			return err
		}
	}
	if prev != nil && prev.Source == snap.Source {
		for _, ch := range diffConsensus(prev, snap) {
			broker := ""
			if ch.Broker != nil {
				broker = *ch.Broker
			}
			var fromOpinion, toOpinion, fromValue, toValue any
			if ch.Field == "opinion" {
				fromOpinion, toOpinion = ch.From, ch.To
			} else {
				fromValue, toValue = ch.From, ch.To
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO stock_consensus_changes
				(symbol, date, broker, field, direction, from_opinion, to_opinion, from_value, to_value)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				symbol, snap.Date, broker, ch.Field, ch.Direction, fromOpinion, toOpinion, fromValue, toValue); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// diffConsensus lists what moved from prev to next: the consensus opinion, mean target and EPS, then the
// opinion and target of each broker present in both. A value missing on either side is no change.
func diffConsensus(prev, next *ConsensusSnapshot) []ConsensusChange {
	var out []ConsensusChange
	add := func(broker *string, field string, from, to any, up bool) {
		dir := "down"
		if up {
			dir = "up"
		}
		out = append(out, ConsensusChange{Date: next.Date, Broker: broker, Field: field, Direction: dir, From: from, To: to})
	}
	opinion := func(broker *string, from, to *string) {
		if from != nil && to != nil && *from != *to {
			add(broker, "opinion", *from, *to, slices.Index(stockOpinions, *to) > slices.Index(stockOpinions, *from))
		}
	}
	value := func(broker *string, field string, from, to *float64) {
		if from != nil && to != nil && *from != *to {
			add(broker, field, *from, *to, *to > *from)
		}
	}
	opinion(nil, prev.Opinion, next.Opinion)
	value(nil, "target", prev.TargetPrice, next.TargetPrice)
	value(nil, "eps", prev.EPS12M, next.EPS12M)
	before := make(map[string]BrokerConsensus, len(prev.Brokers))
	for _, b := range prev.Brokers {
		before[b.Broker] = b
	}
	for _, b := range next.Brokers {
		p, ok := before[b.Broker]
		if !ok {
			continue
		}
		opinion(&b.Broker, p.Opinion, b.Opinion)
		value(&b.Broker, "target", p.TargetPrice, b.TargetPrice)
	}
	return out
}

// latestConsensus reads the newest snapshot of symbol dated before `before` ("" for no bound), or nil.
func latestConsensus(ctx context.Context, q queryer, symbol, before string) (*ConsensusSnapshot, error) {
	if before == "" {
		before = "9999-12-31"
	}
	snap := &ConsensusSnapshot{Brokers: []BrokerConsensus{}}
	err := q.QueryRowContext(ctx, `SELECT date, source, opinion, target_price, eps_12m FROM stock_consensus
		WHERE symbol = ? AND date < ? ORDER BY date DESC LIMIT 1`, symbol, before).
		Scan(&snap.Date, &snap.Source, &snap.Opinion, &snap.TargetPrice, &snap.EPS12M)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT broker, opinion, target_price, report_date FROM stock_consensus_brokers
		WHERE symbol = ? AND date = ? ORDER BY broker`, symbol, snap.Date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var b BrokerConsensus
		if err := rows.Scan(&b.Broker, &b.Opinion, &b.TargetPrice, &b.ReportDate); err != nil {
			return nil, err
		}
		snap.Brokers = append(snap.Brokers, b)
	}
	return snap, rows.Err()
}

// consensusSince reads the EPS history (oldest first) and changes (newest first) of source since date.
func consensusSince(ctx context.Context, q queryer, symbol, source, since string) ([]ConsensusPoint, []ConsensusChange, error) {
	points := []ConsensusPoint{}
	rows, err := q.QueryContext(ctx, `SELECT date, eps_12m FROM stock_consensus
		WHERE symbol = ? AND source = ? AND date >= ? AND eps_12m IS NOT NULL ORDER BY date`, symbol, source, since)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p ConsensusPoint
		if err := rows.Scan(&p.Date, &p.Value); err != nil {
			return nil, nil, err
		}
		points = append(points, p)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	changes := []ConsensusChange{}
	rows, err = q.QueryContext(ctx, `SELECT c.date, c.broker, c.field, c.direction, c.from_opinion, c.to_opinion, c.from_value, c.to_value
		FROM stock_consensus_changes c JOIN stock_consensus s ON s.symbol = c.symbol AND s.date = c.date
		WHERE c.symbol = ? AND s.source = ? AND c.date >= ? ORDER BY c.date DESC, c.broker, c.field LIMIT ?`,
		symbol, source, since, maxConsensusChanges)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ch ConsensusChange
		var broker string
		var fromOpinion, toOpinion sql.NullString
		var fromValue, toValue sql.NullFloat64
		if err := rows.Scan(&ch.Date, &broker, &ch.Field, &ch.Direction, &fromOpinion, &toOpinion, &fromValue, &toValue); err != nil {
			return nil, nil, err
		}
		if broker != "" {
			ch.Broker = &broker
		}
		if ch.Field == "opinion" {
			if !fromOpinion.Valid || !toOpinion.Valid {
				return nil, nil, fmt.Errorf("opinion change without opinions")
			}
			ch.From, ch.To = fromOpinion.String, toOpinion.String
		} else {
			if !fromValue.Valid || !toValue.Valid {
				return nil, nil, fmt.Errorf("%s change without values", ch.Field)
			}
			ch.From, ch.To = fromValue.Float64, toValue.Float64
		}
		changes = append(changes, ch)
	}
	return points, changes, rows.Err()
}

// getStockConsensus answers from the stored snapshots only; it never calls a provider. A symbol the
// account does not track answers latest null, as if nothing were stored.
func (s *Server) getStockConsensus(w http.ResponseWriter, r *http.Request, uid int64) {
	symbol := r.URL.Query().Get("symbol")
	if !stockSymbolRe.MatchString(symbol) {
		http.Error(w, "invalid symbol", http.StatusBadRequest)
		return
	}
	tracked, err := s.userTrackedSymbols(r.Context(), uid, stockMarketOf(symbol))
	if err != nil {
		shared.InternalError(w, "read tracked symbols", err)
		return
	}
	out := StockConsensus{
		Symbol:     symbol,
		Currency:   stockCurrencyOf(symbol),
		Configured: s.stocks.consensus != nil,
		Covered:    s.stocks.consensus != nil && s.stocks.consensus.covers(symbol),
		EPSHistory: []ConsensusPoint{},
		Changes:    []ConsensusChange{},
	}
	if !slices.Contains(tracked, symbol) {
		shared.WriteJSON(w, http.StatusOK, out)
		return
	}
	latest, err := latestConsensus(r.Context(), s.db, symbol, "")
	if err != nil {
		shared.InternalError(w, "read consensus", err)
		return
	}
	if latest != nil {
		day, err := time.Parse(shared.DateLayout, latest.Date)
		if err != nil {
			shared.InternalError(w, "read consensus", err)
			return
		}
		since := day.AddDate(0, 0, -consensusHistoryDays).Format(shared.DateLayout)
		out.Latest = latest
		out.EPSHistory, out.Changes, err = consensusSince(r.Context(), s.db, symbol, latest.Source, since)
		if err != nil {
			shared.InternalError(w, "read consensus", err)
			return
		}
	}
	shared.WriteJSON(w, http.StatusOK, out)
}
