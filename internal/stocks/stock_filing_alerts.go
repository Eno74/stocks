package stocks

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"stocks/internal/shared"
)

// Discord alerts for important filings (#15): a filing of the watchlist that dartImportant or
// edgarImportant marks goes to the morning summary's channel within about filingCheckEvery of the
// disclosure fetch that finds it, instead of waiting for the next summary, which still lists it.
//
// The alerts read the stored disclosure copies (stock_disclosure_fetches), whichever path fetched
// them: the stock tab, the morning summary or this loop. During each source's filing hours
// (filingHours) the loop keeps the copies of the watchlist's head (the summary's symbols) fresh
// through disclosureService.fetch: a US copy is fetched again every check (one EDGAR request); for
// a domestic one the loop first asks DART for the company's filings of yesterday and today (one
// request) and fetches the timeline (one request per type) only when that lists a receipt the copy
// lacks.
//
// A filing alerts once: what was sent is stored (discord_filing_alerts), so a restart never repeats
// one. Only filings public within filingLookback count, so a symbol new to the watchlist or the
// first run does not post years of filings. A failed send records nothing and pauses the loop for
// alertFailPause. Symbols and titles stay out of the log.

const (
	filingCheckEvery = 10 * time.Minute
	// filingLookback is how long after it became public a filing still alerts.
	filingLookback = 24 * time.Hour
	// filingAlertKeep is how long a sent alert is remembered; past filingLookback it cannot repeat.
	filingAlertKeep = 7 * 24 * time.Hour
	// filingRefreshBudget bounds the fetches of one check.
	filingRefreshBudget = 5 * time.Minute
	filingAlertsBudget  = 3500
)

// FilingAlerts returns the loop of the filing alerts, which posts with post (the JSON of a Discord
// create-message request) until ctx ends; link is the page the message title links to. dart is
// false without DART_API_KEY: domestic filings are then not fetched, as on the timeline.
func (s *Server) FilingAlerts(link string, post func(context.Context, []byte) error) (loop func(context.Context), dart bool) {
	r := &filingRun{s: s, link: link, post: post, probed: map[string]string{}}
	return func(ctx context.Context) {
		ticker := time.NewTicker(filingCheckEvery)
		defer ticker.Stop()
		for {
			r.tick(ctx, time.Now())
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}, s.disclosures.dart.configured()
}

// filingRun is the filing alert loop of one process.
type filingRun struct {
	s    *Server
	link string
	post func(context.Context, []byte) error
	// paused is the end of the wait after a failed send.
	paused time.Time
	// probed are DART receipts ("<symbol> <receipt>" -> receipt date) a fetch did not add to the copy
	// (types the timeline does not ask), so they do not start another fetch.
	probed map[string]string
}

// firedFiling is a filing a check found that no alert has reported.
type firedFiling struct {
	symbol string
	morningDisclosure
}

// tick refreshes the watchlist's copies within their filing hours and posts the important filings
// not alerted yet.
func (r *filingRun) tick(ctx context.Context, now time.Time) {
	if now.Before(r.paused) {
		return
	}
	symbols, err := r.s.filingSymbols(ctx)
	if err != nil {
		log.Printf("filing alerts: %v", err)
		return
	}
	if len(symbols) == 0 {
		return
	}
	r.refresh(ctx, symbols, now)
	fired, err := r.s.newFilings(ctx, symbols, now)
	if err != nil {
		log.Printf("filing alerts: %v", err)
		return
	}
	if len(fired) == 0 {
		return
	}
	var named []string
	for _, f := range fired {
		named = append(named, f.symbol)
	}
	names := r.s.stocks.stockNames(ctx, uniqueSymbols(named))
	for i := range fired {
		fired[i].name = nameOr(names[fired[i].symbol], fired[i].symbol)
	}
	body, err := json.Marshal(filingAlertMessage(now, r.link, fired))
	if err != nil {
		log.Printf("filing alerts: %v", err)
		return
	}
	if err := r.post(ctx, body); err != nil {
		r.paused = now.Add(alertFailPause)
		log.Printf("filing alerts not sent: %v", err)
		return
	}
	if err := r.s.recordFilings(ctx, now, fired); err != nil {
		// Unrecorded alerts would go out again on the next check; wait as after a failed send.
		r.paused = now.Add(alertFailPause)
		log.Printf("filing alerts sent, not recorded: %v", err)
		return
	}
	log.Printf("filing alerts sent: %d", len(fired))
}

// filingSymbols are the symbols the morning summary reports: the head of the owner's watchlist.
func (s *Server) filingSymbols(ctx context.Context) ([]string, error) {
	uid, found, err := s.ownerID(ctx)
	if err != nil || !found {
		return nil, err
	}
	symbols, err := s.watchlistOf(ctx, uid)
	return symbols[:min(len(symbols), summaryMaxItems)], err
}

// filingHours reports whether now is within the hours symbol's source takes filings, Monday to
// Friday: DART 07:00–19:00 Seoul, EDGAR 06:00–22:00 New York.
func filingHours(symbol string, now time.Time) bool {
	local := now.In(stockLocation(symbol))
	if wd := local.Weekday(); wd == time.Saturday || wd == time.Sunday {
		return false
	}
	from, to := 6, 22
	if stockMarketOf(symbol) == "KR" {
		from, to = 7, 19
	}
	return local.Hour() >= from && local.Hour() < to
}

// refresh fetches the copies of symbols in their filing hours that may miss a filing: US copies
// older than half a check, domestic ones without a copy or whose DART probe lists a new receipt.
func (r *filingRun) refresh(ctx context.Context, symbols []string, now time.Time) {
	d := r.s.disclosures
	if !d.autoRefresh {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, filingRefreshBudget)
	defer cancel()
	yesterday := now.In(shared.Seoul).AddDate(0, 0, -1).Format(shared.DateLayout)
	for key, date := range r.probed {
		if date < yesterday {
			delete(r.probed, key)
		}
	}
	dartDown := false
	for _, symbol := range symbols {
		kr := stockMarketOf(symbol) == "KR"
		if ctx.Err() != nil || !filingHours(symbol, now) || d.recentlyFailed(symbol, now) || (kr && (dartDown || !d.dart.configured())) {
			continue
		}
		st, err := d.load(ctx, symbol)
		if err != nil {
			log.Printf("filing alerts: %v", err)
			return
		}
		var news []dartFiling
		switch {
		case st == nil:
		case kr:
			if news, err = r.dartNews(ctx, symbol, st, now); err != nil {
				// One failed probe stands for DART; the other domestic symbols wait for the next check.
				dartDown = true
				log.Printf("filing alerts: dart probe: %v", err)
				continue
			}
			if len(news) == 0 {
				continue
			}
		case now.Sub(st.fetchedAt) < filingCheckEvery/2:
			continue
		}
		if d.fetch(ctx, symbol, now) != nil || len(news) == 0 {
			continue
		}
		st, err = d.load(ctx, symbol)
		if err != nil || st == nil {
			continue
		}
		have := disclosureIDs(st)
		for _, f := range news {
			if !have[f.receipt] {
				r.probed[symbol+" "+f.receipt] = f.date
			}
		}
	}
}

// dartNews are the receipts DART lists for symbol's company yesterday and today that the copy st
// lacks and no earlier fetch failed to add.
func (r *filingRun) dartNews(ctx context.Context, symbol string, st *storedDisclosures, now time.Time) ([]dartFiling, error) {
	dart := r.s.disclosures.dart
	corp, ok, err := dart.corpCode(ctx, symbol, now)
	if err != nil || !ok {
		return nil, err
	}
	to := now.In(shared.Seoul)
	list, err := dart.reports(ctx, corp, "", to.AddDate(0, 0, -1), to)
	if err != nil {
		return nil, err
	}
	have := disclosureIDs(st)
	var out []dartFiling
	for _, f := range list {
		if f.receipt != "" && !have[f.receipt] && r.probed[symbol+" "+f.receipt] == "" {
			out = append(out, f)
		}
	}
	return out, nil
}

func disclosureIDs(st *storedDisclosures) map[string]bool {
	out := make(map[string]bool, len(st.items))
	for _, x := range st.items {
		out[x.ID] = true
	}
	return out
}

// newFilings are the important filings of symbols' stored copies that became public within
// filingLookback of now and no alert has reported, newest first.
func (s *Server) newFilings(ctx context.Context, symbols []string, now time.Time) ([]firedFiling, error) {
	from := now.Add(-filingLookback)
	var out []firedFiling
	for _, symbol := range symbols {
		st, err := s.disclosures.load(ctx, symbol)
		if err != nil {
			return nil, err
		}
		if st == nil {
			continue
		}
		fromDay, today := marketToday(symbol, from), marketToday(symbol, now)
		for _, x := range st.items {
			if !x.Important || x.Estimated || !filedWithin(x, from, now, fromDay, today) {
				continue
			}
			var sent int
			if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM discord_filing_alerts WHERE symbol = ? AND filing_id = ?`,
				symbol, x.ID).Scan(&sent); err != nil {
				return nil, err
			}
			if sent == 0 {
				out = append(out, firedFiling{symbol, morningDisclosure{item: x}})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b firedFiling) int { return strings.Compare(b.item.Date, a.item.Date) })
	return out, nil
}

// filedWithin reports whether a filing became public in [from, now]: by its acceptance time when the
// source gives one, else by its market-local date in [fromDay, today].
func filedWithin(x StockDisclosure, from, now time.Time, fromDay, today string) bool {
	if x.At != nil {
		if at, err := time.Parse(time.RFC3339, *x.At); err == nil {
			return !at.Before(from) && !at.After(now)
		}
	}
	return x.Date >= fromDay && x.Date <= today
}

// recordFilings stores the sent alerts, together, and forgets those older than filingAlertKeep.
func (s *Server) recordFilings(ctx context.Context, now time.Time, fired []firedFiling) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, f := range fired {
		if _, err := tx.ExecContext(ctx, `INSERT INTO discord_filing_alerts (symbol, filing_id, sent_at) VALUES (?, ?, ?)
			ON CONFLICT (symbol, filing_id) DO NOTHING`, f.symbol, f.item.ID, now.UnixMilli()); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM discord_filing_alerts WHERE sent_at < ?`, now.Add(-filingAlertKeep).UnixMilli()); err != nil {
		return err
	}
	return tx.Commit()
}

// filingAlertMessage is the Discord message of one check: one embed with every filing, written as
// the morning summary writes them.
func filingAlertMessage(now time.Time, link string, fired []firedFiling) discordMessage {
	lines := make([]string, 0, len(fired))
	for _, f := range fired {
		lines = append(lines, morningDisclosureLine(f.morningDisclosure))
	}
	out := discordMessage{Embeds: []discordEmbed{{
		Title:       fmt.Sprintf("중요 공시 %d건", len(fired)),
		URL:         link,
		Description: fitLines(nil, lines, filingAlertsBudget, "건"),
		Color:       0xef4444,
		Timestamp:   now.UTC().Format(time.RFC3339),
	}}}
	out.AllowedMentions.Parse = []string{}
	return out
}
