package stocks

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"stocks/internal/shared"
)

// SEC EDGAR (keyless, official): US earnings dates estimated from past 8-K Item 2.02 ("Results of
// Operations and Financial Condition") filings. SEC asks for a User-Agent with a contact address and at
// most 10 requests per second; the stocks owner's email is the contact.

const (
	edgarTTL       = 24 * time.Hour
	edgarTickerTTL = 7 * 24 * time.Hour
	edgarGap       = 200 * time.Millisecond
)

// secSpacer spaces the requests of every edgarSource of the server (events, fundamentals,
// disclosures) so that together they stay under SEC's limit: one start per gap.
var secSpacer struct {
	mu   sync.Mutex
	last time.Time
}

type edgarSource struct {
	www, data, agent string
	gap              time.Duration
	ciks             map[string]int // ticker (SEC form, "BRK-B") -> CIK; collector goroutine only
	ciksAt           time.Time
}

func newEdgarSource(owner string) *edgarSource {
	return &edgarSource{
		www:   shared.EnvOr("SEC_BASE_URL", "https://www.sec.gov"),
		data:  shared.EnvOr("SEC_DATA_BASE_URL", "https://data.sec.gov"),
		agent: "stocks " + owner,
		gap:   edgarGap,
	}
}

func (e *edgarSource) id() string       { return "edgar" }
func (e *edgarSource) configured() bool { return true }

func (e *edgarSource) get(ctx context.Context, target string, out any) error {
	data, err := e.body(ctx, target)
	if err != nil {
		return err
	}
	if json.Unmarshal(data, out) != nil {
		return fmt.Errorf("%w: malformed response", errStockEventUpstream)
	}
	return nil
}

// body fetches target once secSpacer allows, with the User-Agent SEC asks for.
func (e *edgarSource) body(ctx context.Context, target string) ([]byte, error) {
	secSpacer.mu.Lock()
	err := shared.Sleep(ctx, time.Until(secSpacer.last.Add(e.gap)))
	secSpacer.last = time.Now()
	secSpacer.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return fetchStockEventBody(ctx, stockEventsClient, target, http.Header{"User-Agent": {e.agent}})
}

func (e *edgarSource) loadTickers(ctx context.Context, now time.Time) error {
	if e.ciks != nil && now.Sub(e.ciksAt) < edgarTickerTTL {
		return nil
	}
	var rows map[string]struct {
		CIK    int    `json:"cik_str"`
		Ticker string `json:"ticker"`
	}
	if err := e.get(ctx, e.www+"/files/company_tickers.json", &rows); err != nil {
		return err
	}
	if len(rows) == 0 {
		return fmt.Errorf("%w: empty ticker list", errStockEventUpstream)
	}
	e.ciks = make(map[string]int, len(rows))
	for _, r := range rows {
		e.ciks[strings.ToUpper(r.Ticker)] = r.CIK
	}
	e.ciksAt = now
	return nil
}

type edgarSubmissions struct {
	Filings struct {
		Recent struct {
			Form       []string `json:"form"`
			Items      []string `json:"items"`
			FilingDate []string `json:"filingDate"`
			Accepted   []string `json:"acceptanceDateTime"`
			// Accession, ReportDate and Document locate and describe a filing for the disclosure timeline.
			Accession  []string `json:"accessionNumber"`
			ReportDate []string `json:"reportDate"`
			Document   []string `json:"primaryDocument"`
		} `json:"recent"`
	} `json:"filings"`
}

// edgarEarnings projects the next earnings dates of symbol from its recent 8-K Item 2.02 filings.
// The timing comes from the acceptance time of the filing it projects.
func edgarEarnings(symbol string, sub edgarSubmissions, today string) []StockEvent {
	r := sub.Filings.Recent
	var dates []string
	var timings []*string
	for i, form := range r.Form {
		if form != "8-K" || i >= len(r.Items) || i >= len(r.FilingDate) || !strings.Contains(r.Items[i], "2.02") {
			continue
		}
		dates = append(dates, r.FilingDate[i])
		var timing *string
		if i < len(r.Accepted) {
			if t, err := time.Parse(time.RFC3339, r.Accepted[i]); err == nil {
				timing = edgarTiming(t)
			}
		}
		timings = append(timings, timing)
	}
	idx, next := projectReports(dates, today)
	out := make([]StockEvent, len(idx))
	for k, i := range idx {
		out[k] = StockEvent{Symbol: symbol, Kind: "earnings", Date: next[k], Estimated: true, Timing: timings[i], Source: "edgar"}
	}
	return out
}

// edgarTiming is "pre" for a filing accepted before the New York open (9:30), "post" for one at or
// after the close (16:00), and nil during the session.
func edgarTiming(accepted time.Time) *string {
	ny := accepted.In(newYork)
	switch minutes := ny.Hour()*60 + ny.Minute(); {
	case minutes < 9*60+30:
		return new("pre")
	case minutes >= 16*60:
		return new("post")
	}
	return nil
}

func (e *edgarSource) refresh(ctx context.Context, c *eventCollector, _, us []string, now time.Time) error {
	fetched, failed := 0, 0
	for _, sym := range us {
		if !c.due(ctx, "edgar", sym, edgarTTL, now) {
			continue
		}
		if err := e.loadTickers(ctx, now); err != nil {
			return err
		}
		var events []StockEvent
		// ETFs and foreign filers without an SEC ticker have no 8-K earnings.
		if cik, ok := e.ciks[strings.ReplaceAll(sym, ".", "-")]; ok {
			var sub edgarSubmissions
			if err := e.get(ctx, fmt.Sprintf("%s/submissions/CIK%010d.json", e.data, cik), &sub); err != nil {
				c.fail("edgar", sym, now)
				failed++
				continue
			}
			events = edgarEarnings(sym, sub, marketToday(sym, now))
		}
		if err := c.save(ctx, "edgar", sym, events, now); err != nil {
			return err
		}
		fetched++
	}
	if fetched+failed > 0 {
		log.Printf("stock events edgar: %d symbols fetched, %d failed", fetched, failed)
	}
	return nil
}
