package stocks

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"stocks/internal/shared"
)

// The dated market events the server makes from a source and keeps in market_events, the way the
// holiday calendar keeps market_calendar: each row names its source and when it was made, a refresh
// replaces the source's rows, and the market calendar answer (GET /api/stocks/market-calendar) and the
// weekly review read them beside the built-in tables (market_schedule.go). Today one source: the
// distribution ex-dates (분배락) of the auto-trading sleeves' KRX ETFs, projected from the
// distributions Yahoo lists for them (stock_dividends). A KRX ETF's distribution record date is the
// last trading day of its distribution month and the ex-date the trading day before it (T+2
// settlement); the months are the ones it distributed in over the last year. The manager announces the
// actual record date and amount only days before, so every projected row is estimated.

const (
	// EventDistribution is the kind of a distribution ex-date.
	EventDistribution = "distribution"
	// marketEventsYahoo names the projection from the Yahoo distribution history.
	marketEventsYahoo = "yahoo"
	// distributionHistory is how far back the distribution months are read; distributionAhead how many
	// months, the current one first, are projected.
	distributionHistory = 13
	distributionAhead   = 12
	// marketEventsEvery is how often the events are made again; marketEventsDelay lets the first
	// collections of a start run before the first.
	marketEventsEvery = 24 * time.Hour
	marketEventsDelay = 10 * time.Minute
)

// MarketEvent is one stored market event: Date is the market's local date, Kind EventDistribution,
// Symbol its listing, Estimated set for a projected date; Source and FetchedAt (RFC 3339) name the
// refresh that made it.
type MarketEvent struct {
	Date      string `json:"date"`
	Market    string `json:"market"`
	Kind      string `json:"kind"`
	Symbol    string `json:"symbol"`
	Title     string `json:"title"`
	Detail    string `json:"detail"`
	Estimated bool   `json:"estimated"`
	Source    string `json:"source"`
	FetchedAt string `json:"fetchedAt"`
}

// distributionDate is a projected distribution: its record date and ex-date.
type distributionDate struct{ record, ex string }

// projectDistributions are the distributions of a KRX ETF projected from its past ex-dates (any order)
// as of today, a Seoul date: in each of the distributionAhead months from today's whose month of the
// year it distributed in within the last distributionHistory months, the record date is the month's
// last KRX trading day and the ex-date the trading day before; ex-dates before today are left out.
// months lists those months of the year in order.
func projectDistributions(past []string, today string) (dates []distributionDate, months []int) {
	t, err := time.Parse(shared.DateLayout, today)
	if err != nil {
		return nil, nil
	}
	since := t.AddDate(0, -distributionHistory, 0).Format(shared.DateLayout)
	seen := map[time.Month]bool{}
	for _, d := range past {
		day, err := time.Parse(shared.DateLayout, d)
		if err == nil && d >= since && d <= today {
			seen[day.Month()] = true
		}
	}
	for m := time.January; m <= time.December; m++ {
		if seen[m] {
			months = append(months, int(m))
		}
	}
	krOpen := func(d time.Time) bool { return openOn("KR", d) }
	for i := range distributionAhead {
		first := time.Date(t.Year(), t.Month()+time.Month(i), 1, 12, 0, 0, 0, time.UTC)
		if !seen[first.Month()] {
			continue
		}
		record := openOnOrBefore(first.AddDate(0, 1, -1), krOpen)
		ex := openOnOrBefore(record.AddDate(0, 0, -1), krOpen).Format(shared.DateLayout)
		if ex >= today {
			dates = append(dates, distributionDate{record: record.Format(shared.DateLayout), ex: ex})
		}
	}
	return dates, months
}

// monthsText is "1·4·7·10월".
func monthsText(months []int) string {
	parts := make([]string, len(months))
	for i, m := range months {
		parts[i] = fmt.Sprint(m)
	}
	return strings.Join(parts, "·") + "월"
}

// refreshMarketEvents makes the projected distribution ex-dates of the KRX ETFs among the
// auto-trading symbols (CollectAlso) at now and replaces the stored ones. Without an answer from Toss
// for any of them, which tells the ETFs apart, the stored rows stay.
func (s *Server) refreshMarketEvents(ctx context.Context, now time.Time) error {
	symbols := s.tradingSymbols("KR")
	infos := s.stocks.stockInfosOf(ctx, symbols)
	if len(symbols) > 0 && len(infos) == 0 {
		return fmt.Errorf("toss stock infos: none of %d symbols", len(symbols))
	}
	var etfs []string
	for _, sym := range symbols {
		if infos[sym].SecurityType == tossETF {
			etfs = append(etfs, sym)
		}
	}
	today := now.In(shared.Seoul).Format(shared.DateLayout)
	list, err := json.Marshal(etfs)
	if err != nil {
		return err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT symbol, date FROM stock_dividends
		WHERE symbol IN (SELECT value FROM json_each(?)) AND date >= ? ORDER BY symbol, date`,
		string(list), addDate(today, -31*(distributionHistory+1)))
	if err != nil {
		return err
	}
	past := map[string][]string{}
	for rows.Next() {
		var symbol, date string
		if err := rows.Scan(&symbol, &date); err != nil {
			rows.Close()
			return err
		}
		past[symbol] = append(past[symbol], date)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var events []MarketEvent
	for _, sym := range etfs {
		events = append(events, distributionEvents(sym, nameOr(infos[sym].Name, sym), past[sym], today)...)
	}
	if err := s.replaceMarketEvents(ctx, marketEventsYahoo, events, now); err != nil {
		return err
	}
	log.Printf("market events: %d distribution ex-dates of %d ETFs", len(events), len(etfs))
	return nil
}

// distributionEvents are the projected distribution ex-dates (projectDistributions) of the KRX ETF
// symbol, named name, from its past ex-dates as of today.
func distributionEvents(symbol, name string, past []string, today string) []MarketEvent {
	dates, months := projectDistributions(past, today)
	events := make([]MarketEvent, 0, len(dates))
	for _, d := range dates {
		events = append(events, MarketEvent{Date: d.ex, Market: "KR", Kind: EventDistribution, Symbol: symbol, Title: name + " 분배락",
			Estimated: true, Detail: fmt.Sprintf("기준일 %s · 지난 1년 %s 분배로 추정", shortDate(d.record), monthsText(months))})
	}
	return events
}

// replaceMarketEvents replaces the stored market events of source with events, made at now.
func (s *Server) replaceMarketEvents(ctx context.Context, source string, events []MarketEvent, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM market_events WHERE source = ?`, source); err != nil {
		return err
	}
	for _, e := range events {
		if _, err := tx.ExecContext(ctx, `INSERT INTO market_events (source, kind, market, date, symbol, title, detail, estimated, fetched_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, source, e.Kind, e.Market, e.Date, e.Symbol, e.Title, e.Detail, e.Estimated,
			now.UnixMilli()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// runMarketEvents refreshes the stored market events marketEventsDelay after the start and then every
// marketEventsEvery until ctx ends.
func (s *Server) runMarketEvents(ctx context.Context) {
	wait := marketEventsDelay
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if err := s.refreshMarketEvents(ctx, time.Now()); err != nil && ctx.Err() == nil {
			log.Printf("market events: %v", err)
		}
		wait = marketEventsEvery
	}
}

// storedMarketEvents are the stored market events dated from through to, by date.
func (s *Server) storedMarketEvents(ctx context.Context, from, to string) ([]MarketEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT date, market, kind, symbol, title, detail, estimated, source, fetched_at
		FROM market_events WHERE date >= ? AND date <= ? ORDER BY date, market, symbol`, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MarketEvent{}
	for rows.Next() {
		var e MarketEvent
		var at int64
		if err := rows.Scan(&e.Date, &e.Market, &e.Kind, &e.Symbol, &e.Title, &e.Detail, &e.Estimated, &e.Source, &at); err != nil {
			return nil, err
		}
		e.FetchedAt = time.UnixMilli(at).UTC().Format(time.RFC3339)
		out = append(out, e)
	}
	return out, rows.Err()
}

// distributionSchedule are the stored distribution ex-dates from through to as weekly review items.
func (s *Server) distributionSchedule(ctx context.Context, from, to string) ([]ScheduleEvent, error) {
	events, err := s.storedMarketEvents(ctx, from, to)
	if err != nil {
		return nil, err
	}
	out := []ScheduleEvent{}
	for _, e := range events {
		if e.Kind == EventDistribution {
			out = append(out, ScheduleEvent{Date: e.Date, Market: e.Market, Title: e.Title, Symbol: new(e.Symbol), Estimated: e.Estimated})
		}
	}
	return out, nil
}
