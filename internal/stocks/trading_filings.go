package stocks

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"time"
)

// The filings side of the auto-trading inputs (docs/trading.md 9): the judgment sleeve vetoes entries on
// the adverse filings and the earnings releases of its candidates. Both are read out of the stored
// disclosure copies (stock_disclosure_fetches), which KeepFilings keeps fresh for those symbols; the
// reader itself calls no upstream.

// The kinds of a FilingNotice.
const (
	// NoticeEarnings is a results release that came out; NoticeEarningsDue one announced for its date.
	NoticeEarnings    = "earnings"
	NoticeEarningsDue = "earnings_due"
	// The adverse kinds (dartAdverse, edgarAdverse): a paid-in capital increase or an unregistered sale
	// of shares, an audit opinion or restatement warning, a trading halt, a listing warning.
	NoticeOffering    = "offering"
	NoticeAudit       = "audit"
	NoticeHalt        = "trading_halt"
	NoticeDesignation = "designation"
)

const (
	// filingKeepEvery is how often the kept filings are checked, and filingKeepAge how old a copy gets
	// before it is fetched again: a filing shows up in the veto within about that long.
	filingKeepEvery = 30 * time.Minute
	filingKeepAge   = 3 * time.Hour
)

// FilingNotice is one dated event of a symbol out of its stored filings: the market-local date it
// became public (for NoticeEarningsDue the date the release is announced for) and its kind.
type FilingNotice struct {
	Symbol string
	Date   string
	Kind   string
}

// FilingCover is how far the stored filings of a symbol reach: from the market-local date From up to
// the fetch at ReadAt. Company is whether the source lists a company under the symbol and the copy
// holds a periodic report of it (사업·반기·분기보고서; 10-K, 10-Q, 20-F, 40-F): false for what DART
// and the SEC's company list do not carry (domestic ETFs, preferred shares, most US funds) and for a
// US ETF registered as a trust, which files fund reports instead. A commodity or currency trust that
// files a 10-K counts as a company.
type FilingCover struct {
	From    string
	ReadAt  time.Time
	Company bool
}

// adverseFiling is the adverse kind of a stored filing, "" for none.
func adverseFiling(x StockDisclosure) string {
	switch {
	case x.Estimated:
	case x.Source == "dart":
		return dartAdverse(x.Title)
	case x.Source == "edgar":
		return edgarAdverse(x.Form, x.Title)
	}
	return ""
}

// FilingNotices reads the notices dated from on of symbols out of their stored filings, sorted by
// symbol and date, and how far each symbol's stored filings reach (a symbol without a stored copy is
// missing). The releases are the ones the stock events project from: a domestic quarter's first
// preliminary results or else its periodic report (dartReleaseDates), a US 8-K with Item 2.02. The
// announced dates are Alpha Vantage's stored earnings calendar (US).
func (s *Server) FilingNotices(ctx context.Context, symbols []string, from string) ([]FilingNotice, map[string]FilingCover, error) {
	covers := map[string]FilingCover{}
	var out []FilingNotice
	add := func(symbol, date, kind string) {
		if date >= from {
			out = append(out, FilingNotice{symbol, date, kind})
		}
	}
	wanted := map[string]bool{}
	for _, symbol := range uniqueSymbols(symbols) {
		wanted[symbol] = true
		st, err := loadDisclosures(ctx, s.db, symbol)
		if err != nil {
			return nil, nil, err
		}
		if st == nil {
			continue
		}
		cover := FilingCover{From: disclosureWindow(symbol, st.fetchedAt), ReadAt: st.fetchedAt}
		var results, periodic []dartFiling
		filed, oldest := 0, ""
		for _, x := range st.items {
			if x.Estimated {
				continue
			}
			filed++
			if oldest == "" || x.Date < oldest {
				oldest = x.Date
			}
			cover.Company = cover.Company || st.filer && x.Kind == disclosurePeriodic
			if kind := adverseFiling(x); kind != "" {
				add(symbol, x.Date, kind)
			}
			switch {
			case x.Source == "dart" && x.Kind == disclosureEarnings:
				results = append(results, dartFiling{name: x.Title, date: x.Date})
			case x.Source == "dart" && x.Kind == disclosurePeriodic:
				periodic = append(periodic, dartFiling{name: x.Title, date: x.Date})
			case x.Source == "edgar" && x.Kind == disclosureEarnings && x.Form == "8-K":
				add(symbol, x.Date, NoticeEarnings)
			}
		}
		for _, date := range dartReleaseDates(results, periodic) {
			add(symbol, date, NoticeEarnings)
		}
		if disclosureSourceOf(symbol) == "edgar" && filed >= edgarRecentFilings && oldest > cover.From {
			cover.From = oldest
		}
		covers[symbol] = cover
	}

	var data string
	switch err := s.db.QueryRowContext(ctx, `SELECT events FROM stock_event_fetches WHERE source = 'alphavantage' AND key = '*'`).Scan(&data); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return nil, nil, err
	default:
		var events []StockEvent
		if err := json.Unmarshal([]byte(data), &events); err != nil {
			return nil, nil, err
		}
		for _, e := range events {
			if wanted[e.Symbol] && e.Kind == "earnings" && !e.Estimated {
				add(e.Symbol, e.Date, NoticeEarningsDue)
			}
		}
	}
	slices.SortFunc(out, func(a, b FilingNotice) int {
		return cmp.Or(strings.Compare(a.Symbol, b.Symbol), strings.Compare(a.Date, b.Date), strings.Compare(a.Kind, b.Kind))
	})
	return out, covers, nil
}

// KeepFilings keeps the stored filings of symbols no older than about filingKeepAge, for the
// auto-trading strategies that veto on them. Call it before Start.
func (s *Server) KeepFilings(symbols []string) {
	s.filings = uniqueSymbols(append(slices.Clone(s.filings), symbols...))
}

// KeepFilingsOf keeps fresh, beside those of KeepFilings, the stored filings of the symbols more names
// at each refresh (a failed read keeps only KeepFilings' this time). Call it before Start.
func (s *Server) KeepFilingsOf(more func(context.Context) ([]string, error)) { s.moreFilings = more }

// keepFilings refreshes the kept filings now and every filingKeepEvery until ctx ends.
func (s *Server) keepFilings(ctx context.Context) {
	ticker := time.NewTicker(filingKeepEvery)
	defer ticker.Stop()
	for {
		s.refreshFilings(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// refreshFilings fetches the kept symbols' filings that have no stored copy or one older than
// filingKeepAge: domestic ones only with a DART key, and none within disclosureRetry of a failed fetch.
// Symbols stay out of the log.
func (s *Server) refreshFilings(ctx context.Context, now time.Time) {
	d := s.disclosures
	symbols := s.filings
	if s.moreFilings != nil {
		more, err := s.moreFilings(ctx)
		if err != nil {
			log.Printf("trading filings: %v", err)
		}
		symbols = uniqueSymbols(append(slices.Clone(symbols), more...))
	}
	for _, symbol := range symbols {
		if ctx.Err() != nil {
			return
		}
		if d.recentlyFailed(symbol, now) || (stockMarketOf(symbol) == "KR" && !d.dart.configured()) {
			continue
		}
		st, err := d.load(ctx, symbol)
		if err != nil {
			log.Printf("trading filings: %v", err)
			return
		}
		if st == nil || now.Sub(st.fetchedAt) >= filingKeepAge {
			// fetch logs its own failure.
			_ = d.fetch(ctx, symbol, now)
		}
	}
}
