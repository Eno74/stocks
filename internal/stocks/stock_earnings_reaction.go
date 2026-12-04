package stocks

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"stocks/internal/shared"
)

// Post-earnings price reaction (#14): GET /api/stocks/earnings-reaction?symbol= measures how the price
// moved over 1, 5 and 20 trading days after each past earnings release of the symbol's disclosure
// timeline (stock_disclosures.go: DART preliminary results or periodic reports, EDGAR 8-K Item 2.02,
// an Alpha Vantage date of today), next to the market index over the same sessions. Closes come from
// the stored Yahoo history (adjusted for splits and dividends) and otherwise from stock_daily_candles.
// It calls no upstream beyond the timeline's own fetch and stores nothing.

// reactionHorizons are the measured trading days after a release, in display order.
var reactionHorizons = []int{1, 5, 20}

const (
	// reactionMaxReleases caps the releases answered, newest first: about three years of quarters.
	reactionMaxReleases = 12
	// reactionMaxGap is how many calendar days the base close may lie before a release, and the first
	// session after it; a longer gap (a halt, a series that starts later) leaves the release unmeasured.
	reactionMaxGap = 10
)

// ReactionMove is the price move from a release's base close to the close of one horizon's session.
type ReactionMove struct {
	Date   string   `json:"date"`   // date of the horizon's close
	Change float64  `json:"change"` // close / base close - 1 (0.012 = 1.2%)
	Index  *float64 `json:"index"`  // the index over the same two dates; nil without both index closes
	Excess *float64 `json:"excess"` // Change - Index
}

// EarningsReaction is one past release. A release before the open or during the session (or at an
// unknown time: DART gives dates only) is first traded on its own date; one after the close on the next
// session. The base is the last close before that first session.
type EarningsReaction struct {
	Date   string  `json:"date"`
	Timing *string `json:"timing"` // "pre", "post", or nil (during the session or unknown)
	Source string  `json:"source"` // where the date comes from: "dart", "edgar", "alphavantage"
	Base   *string `json:"base"`   // date of the base close; nil: no stored close close enough to the release
	// Prices: the measured series, "yahoo" (adjusted close) or "toss" (stock_daily_candles); nil with Base.
	Prices *string `json:"prices"`
	// Moves has one entry per horizon; nil until that session's close is stored.
	Moves []*ReactionMove `json:"moves"`
}

// ReactionStat sums up one horizon over the measured releases.
type ReactionStat struct {
	Days    int      `json:"days"`
	Count   int      `json:"count"` // releases with this horizon measured
	Up      int      `json:"up"`    // of them, those that closed higher
	Mean    *float64 `json:"mean"`
	Median  *float64 `json:"median"`
	MeanAbs *float64 `json:"meanAbs"` // mean size of the move, either way
	// ExcessCount releases have the index move too; Beat of them moved more than the index.
	ExcessCount int      `json:"excessCount"`
	Beat        int      `json:"beat"`
	MeanExcess  *float64 `json:"meanExcess"`
}

// StockEarningsReactions answers GET /api/stocks/earnings-reaction. Source and Status are those of the
// disclosure timeline the release dates come from.
type StockEarningsReactions struct {
	Symbol   string             `json:"symbol"`
	Source   string             `json:"source"`
	Status   string             `json:"status"`
	Index    string             `json:"index"` // the compared index: KOSPI, KOSDAQ or SPX
	Horizons []int              `json:"horizons"`
	Releases []EarningsReaction `json:"releases"` // newest first
	Stats    []ReactionStat     `json:"stats"`    // one per horizon
}

// earningsRelease is one past release date of the timeline.
type earningsRelease struct {
	date   string
	timing *string
	source string
}

// earningsReleases picks the past releases of a timeline, newest first: for DART one per fiscal quarter
// (dartReleaseDates; quarters that ended before since are left out, their preliminary results may be
// older than the timeline), for EDGAR the 8-K Item 2.02 filings, and Alpha Vantage's date of today.
// An EDGAR or Alpha Vantage release closer than stockEventEstimateGap days to an earlier one belongs to
// it (an 8-K filed again, the EDGAR filing of an Alpha Vantage date).
func earningsReleases(items []StockDisclosure, since, today string) []earningsRelease {
	var exchange, periodic []dartFiling
	var out []earningsRelease
	for _, it := range items {
		if it.Estimated || it.Date > today {
			continue
		}
		switch {
		case it.Source == "dart" && it.Kind == disclosureEarnings:
			exchange = append(exchange, dartFiling{name: it.Title, date: it.Date})
		case it.Source == "dart" && it.Kind == disclosurePeriodic:
			periodic = append(periodic, dartFiling{name: it.Title, date: it.Date})
		case it.Source == "edgar" && it.Kind == disclosureEarnings && it.Form == "8-K":
			var timing *string
			if it.At != nil {
				if at, err := time.Parse(time.RFC3339, *it.At); err == nil {
					timing = edgarTiming(at)
				}
			}
			out = append(out, earningsRelease{it.Date, timing, "edgar"})
		case it.Source == "alphavantage" && it.Kind == disclosureEarnings:
			out = append(out, earningsRelease{it.Date, it.Timing, "alphavantage"})
		}
	}
	for quarter, date := range dartReleaseDates(exchange, periodic) {
		if quarter >= since {
			out = append(out, earningsRelease{date, nil, "dart"})
		}
	}
	// Oldest first, a filed date before an announced one of the same day.
	slices.SortFunc(out, func(a, b earningsRelease) int {
		if c := strings.Compare(a.date, b.date); c != 0 {
			return c
		}
		return strings.Compare(b.source, a.source)
	})
	var kept []earningsRelease
	for _, r := range out {
		if n := len(kept); n > 0 && r.source != "dart" && dayDiff(kept[n-1].date, r.date) <= stockEventEstimateGap {
			continue
		}
		kept = append(kept, r)
	}
	slices.Reverse(kept)
	if len(kept) > reactionMaxReleases {
		kept = kept[:reactionMaxReleases]
	}
	return kept
}

// measureReaction measures r on closes (oldest first, one per date) against the index closes by date.
// n is the number of horizons measured; base is nil when the release falls outside closes.
func measureReaction(closes []dailyClose, index map[string]float64, r earningsRelease) (base *dailyClose, moves []*ReactionMove, n int) {
	moves = make([]*ReactionMove, len(reactionHorizons))
	first := r.date
	if r.timing != nil && *r.timing == "post" {
		first = addDate(r.date, 1)
	}
	j := sort.Search(len(closes), func(i int) bool { return closes[i].date >= first })
	if j == 0 || dayDiff(closes[j-1].date, r.date) > reactionMaxGap || closes[j-1].close <= 0 {
		return nil, moves, 0
	}
	if j < len(closes) && dayDiff(first, closes[j].date) > reactionMaxGap {
		return nil, moves, 0
	}
	b := closes[j-1]
	for h, days := range reactionHorizons {
		k := j + days - 1
		if k >= len(closes) {
			break
		}
		m := &ReactionMove{Date: closes[k].date, Change: closes[k].close/b.close - 1}
		if ib, ik := index[b.date], index[closes[k].date]; ib > 0 && ik > 0 {
			idx := ik/ib - 1
			m.Index, m.Excess = &idx, new(m.Change-idx)
		}
		moves[h] = m
		n++
	}
	return &b, moves, n
}

// reactionStats sums up each horizon over releases.
func reactionStats(releases []EarningsReaction) []ReactionStat {
	out := make([]ReactionStat, len(reactionHorizons))
	for h, days := range reactionHorizons {
		st := ReactionStat{Days: days}
		var changes []float64
		var sum, abs, excess float64
		for _, r := range releases {
			m := r.Moves[h]
			if m == nil {
				continue
			}
			changes = append(changes, m.Change)
			sum += m.Change
			abs += max(m.Change, -m.Change)
			if m.Change > 0 {
				st.Up++
			}
			if m.Excess != nil {
				st.ExcessCount++
				excess += *m.Excess
				if *m.Excess > 0 {
					st.Beat++
				}
			}
		}
		if st.Count = len(changes); st.Count > 0 {
			n := float64(st.Count)
			st.Mean, st.MeanAbs = new(sum/n), new(abs/n)
			slices.Sort(changes)
			mid := st.Count / 2
			median := changes[mid]
			if st.Count%2 == 0 {
				median = (changes[mid-1] + changes[mid]) / 2
			}
			st.Median = &median
		}
		if st.ExcessCount > 0 {
			st.MeanExcess = new(excess / float64(st.ExcessCount))
		}
		out[h] = st
	}
	return out
}

// reactionIndex is the index a symbol is compared with: SPX for US symbols, KOSDAQ for a KOSDAQ
// listing (its Toss market) and KOSPI for other domestic ones.
func reactionIndex(symbol, market string) string {
	switch {
	case stockMarketOf(symbol) == "US":
		return "SPX"
	case market == "KOSDAQ":
		return "KOSDAQ"
	}
	return "KOSPI"
}

// loadDailyCloses reads one stored series from since on, oldest first.
func loadDailyCloses(ctx context.Context, q queryer, query, symbol, since string) ([]dailyClose, error) {
	rows, err := q.QueryContext(ctx, query, symbol, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []dailyClose
	for rows.Next() {
		var c dailyClose
		if err := rows.Scan(&c.date, &c.close); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

const (
	yahooClosesQuery = `SELECT date, adj_close FROM stock_yahoo_candles WHERE symbol = ? AND date >= ? ORDER BY date`
	tossClosesQuery  = `SELECT date, close FROM stock_daily_candles WHERE kind = 'stock' AND symbol = ? AND date >= ? ORDER BY date`
	indexClosesQuery = `SELECT date, close FROM stock_daily_candles WHERE kind = 'index' AND symbol = ? AND date >= ? ORDER BY date`
)

// earningsReactions measures the past releases of list. Each release is measured on the Yahoo adjusted
// closes unless the Toss closes reach more of its horizons (Yahoo is collected for tracked symbols only
// and may be failing).
func (s *Server) earningsReactions(ctx context.Context, list StockDisclosureList, market string, now time.Time) (StockEarningsReactions, error) {
	symbol := list.Symbol
	out := StockEarningsReactions{
		Symbol: symbol, Source: list.Source, Status: list.Status, Index: reactionIndex(symbol, market),
		Horizons: reactionHorizons, Releases: []EarningsReaction{}, Stats: reactionStats(nil),
	}
	releases := earningsReleases(list.Items, disclosureWindow(symbol, now), marketToday(symbol, now))
	if len(releases) == 0 {
		return out, nil
	}
	since := addDate(releases[len(releases)-1].date, -reactionMaxGap)
	yahoo, err := loadDailyCloses(ctx, s.db, yahooClosesQuery, symbol, since)
	if err != nil {
		return out, err
	}
	toss, err := loadDailyCloses(ctx, s.db, tossClosesQuery, symbol, since)
	if err != nil {
		return out, err
	}
	indexCloses, err := loadDailyCloses(ctx, s.db, indexClosesQuery, out.Index, since)
	if err != nil {
		return out, err
	}
	index := make(map[string]float64, len(indexCloses))
	for _, c := range indexCloses {
		index[c.date] = c.close
	}
	for _, r := range releases {
		row := EarningsReaction{Date: r.date, Timing: r.timing, Source: r.source}
		base, moves, n := measureReaction(yahoo, index, r)
		prices := "yahoo"
		if tb, tm, tn := measureReaction(toss, index, r); tb != nil && (base == nil || tn > n) {
			base, moves, prices = tb, tm, "toss"
		}
		row.Moves = moves
		if base != nil {
			row.Base, row.Prices = &base.date, &prices
		}
		out.Releases = append(out.Releases, row)
	}
	out.Stats = reactionStats(out.Releases)
	return out, nil
}

// getStockEarningsReaction serves GET /api/stocks/earnings-reaction?symbol=.
func (s *Server) getStockEarningsReaction(w http.ResponseWriter, r *http.Request, _ int64) {
	symbol := r.URL.Query().Get("symbol")
	if !stockSymbolRe.MatchString(symbol) {
		http.Error(w, "invalid symbol", http.StatusBadRequest)
		return
	}
	now := time.Now()
	// As the timeline: a closed request must not cut the first fetch short.
	ctx := context.WithoutCancel(r.Context())
	list, err := s.disclosures.list(ctx, symbol, now)
	if errors.Is(err, errDisclosuresUnavailable) {
		http.Error(w, "disclosures upstream failed", http.StatusBadGateway)
		return
	}
	if err != nil {
		shared.InternalError(w, "stock earnings reaction: list", err)
		return
	}
	var market string
	if stockMarketOf(symbol) == "KR" {
		market = s.stocks.stockInfosOf(ctx, []string{symbol})[symbol].Market
	}
	out, err := s.earningsReactions(ctx, list, market, now)
	if err != nil {
		shared.InternalError(w, "stock earnings reaction", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}
