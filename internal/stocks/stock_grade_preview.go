package stocks

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"stocks/internal/shared"
)

// Grade previews: GET /api/stocks/grades/symbol answers the grade of any symbol. One the account
// tracks answers its newest stored row. Any other is graded on request against the account's tracked
// symbols as of its newest settled trading day. Its inputs are the stored ones when another account
// tracks it (the collectors keep them current); otherwise they are fetched for it alone, Toss daily
// candles and today's KIS consensus, fundamentals and investor flows, and kept in memory only, so
// nothing about the symbol is stored and no collector starts fetching it.
//
// Without a stored past a preview has no hysteresis (its grade is the band of its score), no month-ago
// grade and no history. Its revision needs a consensus a month old, which only a symbol tracked within
// revisionMaxDays has stored; otherwise revision waits like a newly tracked symbol's.

const (
	// gradePreviewTTL is how long a computed preview is reused: the inputs change once a day.
	gradePreviewTTL = 30 * time.Minute
	// gradePreviewMax bounds the cache; the oldest entry goes first.
	gradePreviewMax = 64
)

type gradePreviewEntry struct {
	at    time.Time
	grade *StockGrade // nil: not gradable (too few candles or none)
}

// gradePreviews caches previews by account and symbol. mu is held for a whole computation, so
// concurrent requests for one symbol fetch once and the brokers see one preview at a time.
type gradePreviews struct {
	mu      sync.Mutex
	entries map[string]gradePreviewEntry
}

// StockGradeOne is the answer of GET /api/stocks/grades/symbol; Grade is nil when the symbol has no
// grade yet (a tracked one before its candles are collected, any other with too short a history).
type StockGradeOne struct {
	Symbol string      `json:"symbol"`
	Grade  *StockGrade `json:"grade"`
}

// gradeUpstreamError marks a failed market-data fetch of a preview, answered like the other stock
// market errors.
type gradeUpstreamError struct{ err error }

func (e gradeUpstreamError) Error() string { return "grade preview: " + e.err.Error() }
func (e gradeUpstreamError) Unwrap() error { return e.err }

// getStockGrade answers the stored grade of a tracked symbol or the preview of any other.
func (s *Server) getStockGrade(w http.ResponseWriter, r *http.Request, uid int64) {
	symbol := r.URL.Query().Get("symbol")
	if !stockSymbolRe.MatchString(symbol) {
		http.Error(w, "invalid symbol", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	tracked, err := s.userTrackedSymbols(ctx, uid, stockMarketOf(symbol))
	if err != nil {
		shared.InternalError(w, "read tracked symbols", err)
		return
	}
	out := StockGradeOne{Symbol: symbol}
	if slices.Contains(tracked, symbol) {
		out.Grade, err = latestGrade(ctx, s.db, uid, symbol)
	} else {
		out.Grade, err = s.previewGrade(ctx, uid, symbol, time.Now())
	}
	var up gradeUpstreamError
	switch {
	case errors.As(err, &up):
		stockMarketError(w, up.err)
		return
	case err != nil:
		shared.InternalError(w, "grade preview", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

// previewGrade grades symbol, which uid does not track, against uid's tracked symbols, from the cache
// when it is fresh.
func (s *Server) previewGrade(ctx context.Context, uid int64, symbol string, now time.Time) (*StockGrade, error) {
	p := &s.gradePreviews
	p.mu.Lock()
	defer p.mu.Unlock()
	key := strconv.FormatInt(uid, 10) + "|" + symbol
	if e, ok := p.entries[key]; ok && now.Sub(e.at) < gradePreviewTTL {
		return e.grade, nil
	}
	grade, err := s.computePreview(ctx, uid, symbol, now)
	if err != nil {
		return nil, err
	}
	if p.entries == nil {
		p.entries = map[string]gradePreviewEntry{}
	}
	for k, e := range p.entries {
		if now.Sub(e.at) >= gradePreviewTTL {
			delete(p.entries, k)
		}
	}
	if len(p.entries) >= gradePreviewMax {
		oldest := ""
		for k, e := range p.entries {
			if oldest == "" || e.at.Before(p.entries[oldest].at) {
				oldest = k
			}
		}
		delete(p.entries, oldest)
	}
	p.entries[key] = gradePreviewEntry{at: now, grade: grade}
	return grade, nil
}

func (s *Server) computePreview(ctx context.Context, uid int64, symbol string, now time.Time) (*StockGrade, error) {
	loadFrom := now.In(shared.Seoul).AddDate(0, 0, -gradeCandleDays).Format(shared.DateLayout)
	se, err := s.previewSeries(ctx, symbol, loadFrom, now)
	if err != nil || len(se.days) == 0 {
		return nil, err
	}
	symbols, err := s.accountSymbols(ctx, uid)
	if err != nil {
		return nil, err
	}
	own := make([]*gradeSeries, 0, len(symbols)+1)
	for _, sym := range symbols {
		peer, err := loadGradeSeries(ctx, s.db, sym, loadFrom)
		if err != nil {
			return nil, err
		}
		own = append(own, peer)
	}
	// The same comparison set as the account's own grades: its list, or under gradeMinPeers symbols
	// the universe of the symbol's market with the account's symbols there.
	var universe []*gradeSeries
	if len(symbols) < gradeMinPeers {
		exclude := []string{symbol}
		for _, sym := range symbols {
			if stockMarketOf(sym) == stockMarketOf(symbol) {
				exclude = append(exclude, sym)
			}
		}
		if universe, err = s.loadUniverse(ctx, exclude, loadFrom); err != nil {
			return nil, err
		}
	}
	return previewOf(append(own, se), universe, se), nil
}

// previewOf scores se, the last of own, on its newest day in the groups of own and universe
// (gradeGroups), without hysteresis; nil when that day has no score.
func previewOf(own, universe []*gradeSeries, se *gradeSeries) *StockGrade {
	i := len(se.days) - 1
	groups, inUniverse := gradeGroups(own, universe)
	r, ok := scoreGroups(groups, inUniverse, []*gradeSeries{se}, se.days[i])[se]
	if !ok {
		return nil
	}
	g := bandGrade(r.score)
	out := &StockGrade{Symbol: se.symbol, Date: se.dates[i], Grade: g, Score: r.score, Basis: r.basis, Count: r.count,
		Factors: r.factors, Strong: gradeStrong(se.symbol, r.score), Preview: true}
	if r.rank > 0 {
		out.Rank = &r.rank
	}
	if g < gradeTop {
		v := gradeLowerBound(g + 1)
		out.NextUp = &v
	}
	if g > -gradeTop {
		// Without hysteresis the grade drops as soon as the score leaves its band.
		v := gradeLowerBound(g)
		out.FallBelow = &v
	}
	return out
}

// previewSeries is symbol's grade series: the stored one when an account tracks it or it is a US
// universe stock (FINRA short volume is stored for those), the stored candles, consensus and
// fundamentals with flows fetched now for a domestic universe stock (its flows are not collected), else
// one from inputs fetched now.
func (s *Server) previewSeries(ctx context.Context, symbol, from string, now time.Time) (*gradeSeries, error) {
	market := stockMarketOf(symbol)
	tracked, err := s.trackedSymbols(ctx, market)
	if err != nil {
		return nil, err
	}
	if slices.Contains(tracked, symbol) || market == "US" && slices.Contains(s.universe[market], symbol) {
		return loadGradeSeries(ctx, s.db, symbol, from)
	}
	if slices.Contains(s.universe[market], symbol) {
		in, err := loadGradeInputs(ctx, s.db, symbol, from)
		if err != nil {
			return nil, err
		}
		if in.flows, err = s.previewFlows(ctx, symbol, now); err != nil {
			return nil, err
		}
		return newGradeSeries(symbol, in.candles, in.cons, in.fund, in.flows)
	}
	candles, err := s.previewCandles(ctx, symbol, now)
	if err != nil {
		return nil, gradeUpstreamError{err}
	}
	if len(candles) == 0 {
		return newGradeSeries(symbol, nil, nil, nil, nil)
	}
	// The snapshots fetched now count as of the graded day, the newest settled one: a tracked symbol's
	// row for that day reads the snapshot its collector took the same morning.
	asOf := candles[len(candles)-1].date
	cons, err := s.previewConsensus(ctx, symbol, from, asOf)
	if err != nil {
		return nil, err
	}
	fund, err := s.previewFundamentals(ctx, symbol, asOf, now)
	if err != nil {
		return nil, err
	}
	flows, err := s.previewFlows(ctx, symbol, now)
	if err != nil {
		return nil, err
	}
	return newGradeSeries(symbol, candles, cons, fund, flows)
}

// previewCandles fetches symbol's settled daily candles back to gradeCandleDays, oldest first, paced
// like the candle collector and under marketMu like the page's own candle requests.
func (s *Server) previewCandles(ctx context.Context, symbol string, now time.Time) ([]gradeCandle, error) {
	st := s.stocks
	if st.toss == nil {
		return nil, errStockNotConfigured
	}
	loc := stockLocation(symbol)
	settled := settledDate(loc, now)
	cutoff := now.In(loc).AddDate(0, 0, -gradeCandleDays).Format(shared.DateLayout)
	st.marketMu.Lock()
	defer st.marketMu.Unlock()
	var out []gradeCandle // newest first
	before := ""
	for page := range candleMaxPages {
		if page > 0 {
			if err := shared.Sleep(ctx, candleStockGap); err != nil {
				return nil, err
			}
		}
		got, next, err := st.toss.dailyCandles(ctx, symbol, candlePageSize, before)
		if err != nil {
			return nil, err
		}
		done := next == "" || len(got) == 0
		for _, k := range got {
			d := k.At.In(loc).Format(shared.DateLayout)
			if d < cutoff {
				done = true
				break
			}
			if d <= settled {
				out = append(out, gradeCandle{date: d, high: k.High, close: k.Close, volume: k.Volume})
			}
		}
		if done {
			break
		}
		before = next
	}
	slices.Reverse(out)
	return out, nil
}

// previewConsensus is symbol's stored consensus since from plus, when the provider covers it, a
// snapshot fetched now and dated asOf (unless one is stored for asOf or later) and, like the collector's
// backfill, the consensus rebuilt as of revisionDays before asOf (unless the source has one
// revisionDays to revisionMaxDays old). A failed fetch leaves revision and the forward value without it.
func (s *Server) previewConsensus(ctx context.Context, symbol, from, asOf string) ([]gradeConsensus, error) {
	cons, err := loadGradeConsensus(ctx, s.db, symbol, from)
	if err != nil {
		return nil, err
	}
	p := s.stocks.consensus
	if p == nil || !p.covers(symbol) {
		return cons, nil
	}
	day, err := dayNumber(asOf)
	if err != nil {
		return nil, err
	}
	if len(cons) == 0 || cons[len(cons)-1].day < day {
		snap, err := p.consensus(ctx, symbol)
		if err == nil {
			err = checkConsensus(snap)
		}
		if err != nil {
			log.Printf("grade preview: consensus: %v", err)
		} else {
			cons = append(cons, gradeConsensus{day: day, source: p.name(), target: snap.TargetPrice, eps: snap.EPS12M})
		}
	}
	if slices.ContainsFunc(cons, func(c gradeConsensus) bool {
		return c.source == p.name() && c.day >= day-revisionMaxDays && c.day <= day-revisionDays
	}) {
		return cons, nil
	}
	then, err := time.ParseInLocation(shared.DateLayout, shiftDate(asOf, -revisionDays), shared.Seoul)
	if err != nil {
		return nil, err
	}
	snap, err := p.consensusAsOf(ctx, symbol, then)
	if err == nil {
		err = checkConsensus(snap)
	}
	if err != nil {
		log.Printf("grade preview: consensus a month back: %v", err)
		return cons, nil
	}
	cons = append(cons, gradeConsensus{day: day - revisionDays, source: p.name(), target: snap.TargetPrice})
	slices.SortStableFunc(cons, func(a, b gradeConsensus) int { return a.day - b.day })
	return cons, nil
}

// previewFundamentals is a fundamentals snapshot of symbol fetched now and dated asOf; none without
// the collector or when the fetch fails.
func (s *Server) previewFundamentals(ctx context.Context, symbol, asOf string, now time.Time) ([]gradeFundamentals, error) {
	if s.fundamentals == nil {
		return nil, nil
	}
	snap, err := s.fundamentals.snapshot(ctx, symbol, asOf, nil, now)
	if err != nil {
		log.Printf("grade preview: fundamentals: %v", err)
		return nil, nil
	}
	snap.derive()
	return gradeFundamentalsOf([]FundamentalsSnapshot{*snap})
}

// previewFlows are the investor flows of a domestic symbol over the KIS page before flowEnd(now); none
// for US stocks, without KIS, or when the fetch fails.
func (s *Server) previewFlows(ctx context.Context, symbol string, now time.Time) ([]gradeFlow, error) {
	kis := s.stocks.kis
	if kis == nil || stockMarketOf(symbol) != "KR" {
		return nil, nil
	}
	rows, err := kis.investorFlows(ctx, symbol, flowEnd(now))
	if err != nil {
		log.Printf("grade preview: flows: %v", err)
		return nil, nil
	}
	slices.SortFunc(rows, func(a, b flowRow) int { return strings.Compare(a.date, b.date) })
	return gradeFlowsOf(rows)
}
