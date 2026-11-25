package stocks

import (
	"context"
	"slices"
	"time"
)

// Minute charts: Toss one-minute candles, kept per symbol in memory and grown back on demand, merged
// into 5- and 15-minute bars. Bars are grouped by trading date (stockTradingDate): a KR date is the
// KRX and NXT day (08:00–20:00 KST), a US date runs from 20:00 New York time the day before, so it
// holds the Korean day-time session, the pre-market, the regular session and the after-market.

const (
	minuteTTL = 30 * time.Second // the newest page is fetched again after this
	// minuteMaxDays is the most trading dates one request may ask for: about 19 pages for KR and 35
	// for US at 200 bars a page.
	minuteMaxDays = 5
	// minuteMaxPages bounds the upstream pages one request fetches, under the chart group's 20/s.
	minuteMaxPages   = 50
	minuteMaxSymbols = 20 // series kept in memory; the least recently used goes first
)

// minuteIntervals are the minute chart intervals and their bar length in minutes.
var minuteIntervals = map[string]int{"1m": 1, "5m": 5, "15m": 15}

// minuteSeries is the cached one-minute history of one symbol.
type minuteSeries struct {
	fetched time.Time    // when the newest page was fetched
	used    time.Time    // last request, for eviction
	bars    []tossCandle // oldest first
	older   string       // cursor of the page before bars[0]; "" once Toss has no older bars
}

// minuteCandles returns symbol's bars of minutes length over its newest days trading dates, oldest
// first. Callers check that Toss is configured.
func (st *stocksService) minuteCandles(ctx context.Context, symbol string, minutes, days int) ([]StockCandle, error) {
	st.minuteMu.Lock()
	defer st.minuteMu.Unlock()
	now := time.Now()
	se := st.minutes[symbol]
	budget := minuteMaxPages
	if se == nil || now.Sub(se.fetched) >= minuteTTL {
		fresh, err := st.refreshMinutes(ctx, symbol, se, &budget)
		if err != nil {
			return nil, err
		}
		se = fresh
		st.minutes[symbol] = se
	}
	se.used = now
	for se.older != "" && budget > 0 && tradingDateCount(symbol, se.bars) <= days {
		page, next, err := st.toss.minuteCandles(ctx, symbol, se.older)
		budget--
		if err != nil {
			return nil, err
		}
		var older []tossCandle
		for i := len(page) - 1; i >= 0; i-- {
			if len(se.bars) == 0 || page[i].At.Before(se.bars[0].At) {
				older = append(older, page[i])
			}
		}
		se.bars = append(older, se.bars...)
		se.older = next
		if len(older) == 0 {
			se.older = ""
		}
	}
	st.evictMinutes()
	return minuteBars(symbol, se.bars, minutes, days), nil
}

// refreshMinutes fetches the newest page and merges it into old (nil: nothing cached), paging back
// until the fetched bars reach the newest cached one. A gap it cannot close within budget starts the
// series over from the fetched pages.
func (st *stocksService) refreshMinutes(ctx context.Context, symbol string, old *minuteSeries, budget *int) (*minuteSeries, error) {
	fresh, next, err := st.toss.minuteCandles(ctx, symbol, "")
	*budget--
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if old == nil || len(old.bars) == 0 || len(fresh) == 0 {
		return &minuteSeries{fetched: now, bars: reversed(fresh), older: next}, nil
	}
	newest := old.bars[len(old.bars)-1].At
	for fresh[len(fresh)-1].At.After(newest) && next != "" && *budget > 0 {
		page, cursor, err := st.toss.minuteCandles(ctx, symbol, next)
		*budget--
		if err != nil {
			return nil, err
		}
		if len(page) == 0 {
			next = ""
			break
		}
		fresh, next = append(fresh, page...), cursor
	}
	cut := fresh[len(fresh)-1].At
	if cut.After(newest) {
		return &minuteSeries{fetched: now, bars: reversed(fresh), older: next}, nil
	}
	keep := len(old.bars)
	for keep > 0 && !old.bars[keep-1].At.Before(cut) {
		keep--
	}
	bars := append(slices.Clone(old.bars[:keep]), reversed(fresh)...)
	return &minuteSeries{fetched: now, bars: bars, older: old.older}, nil
}

// evictMinutes drops the least recently used series beyond minuteMaxSymbols.
func (st *stocksService) evictMinutes() {
	for len(st.minutes) > minuteMaxSymbols {
		oldest := ""
		for sym, se := range st.minutes {
			if oldest == "" || se.used.Before(st.minutes[oldest].used) {
				oldest = sym
			}
		}
		delete(st.minutes, oldest)
	}
}

func reversed(candles []tossCandle) []tossCandle {
	out := slices.Clone(candles)
	slices.Reverse(out)
	return out
}

// tradingDateCount is the number of trading dates among oldest-first bars.
func tradingDateCount(symbol string, bars []tossCandle) int {
	n, last := 0, ""
	for _, b := range bars {
		if d := stockTradingDate(symbol, b.At); d != last {
			n, last = n+1, d
		}
	}
	return n
}

// minuteBars merges the oldest-first one-minute bars of the newest days trading dates into bars of
// minutes length. A bar starts on a multiple of its length (KST and New York offsets are whole hours,
// so this is also local :00, :05, :15 …) and never spans two trading dates.
func minuteBars(symbol string, bars []tossCandle, minutes, days int) []StockCandle {
	start, seen, last := len(bars), 0, ""
	for start > 0 {
		d := stockTradingDate(symbol, bars[start-1].At)
		if d != last {
			if seen == days {
				break
			}
			seen, last = seen+1, d
		}
		start--
	}
	loc := stockLocation(symbol)
	size := int64(minutes) * 60
	out := make([]StockCandle, 0, (len(bars)-start)/minutes+1)
	lastKey, lastDate := int64(-1), ""
	for _, b := range bars[start:] {
		key := b.At.Unix() / size
		date := stockTradingDate(symbol, b.At)
		if len(out) > 0 && key == lastKey && date == lastDate {
			g := &out[len(out)-1]
			g.High = max(g.High, b.High)
			g.Low = min(g.Low, b.Low)
			g.Close = b.Close
			g.Volume += b.Volume
			continue
		}
		at := time.Unix(key*size, 0).In(loc).Format(time.RFC3339)
		out = append(out, StockCandle{Date: date, At: at, Open: b.Open, High: b.High, Low: b.Low, Close: b.Close, Volume: b.Volume})
		lastKey, lastDate = key, date
	}
	return out
}
