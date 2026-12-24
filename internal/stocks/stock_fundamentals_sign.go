package stocks

import (
	"context"
	"log"
	"math"
	"strings"
	"sync"
	"time"

	"stocks/internal/shared"
)

// The sign of a US stock's EPS. KIS quotes US EPS without its minus: a stock that lost 2.39 dollars a
// share reads 2.39, and so gets a PER, a positive ROE and a place among the cheap stocks. The amount
// stays KIS's; whether it is a loss comes from the net income of the last four quarters in the
// company's SEC filings. Only a net loss changes the EPS, and only to minus the same amount, so a stock
// with a profit is never turned into one with a loss. A stock whose last four quarters SEC does not
// have keeps the KIS figure and says so (FundamentalsSnapshot.IncomeEnd nil).

const (
	// incomeTTL is how long an answer about the same EPS is used; a new amount is asked about at once.
	incomeTTL = 7 * 24 * time.Hour
	// incomeFreshDays is the age up to which a period end counts as the last quarter's: an annual report
	// is due up to 90 days after a quarter that itself followed the last reported one by 91.
	incomeFreshDays = 190
)

// incomeConcepts are the us-gaap names of net income, asked in turn until one has the last four quarters.
var incomeConcepts = []string{"NetIncomeLoss", "ProfitLoss", "NetIncomeLossAvailableToCommonStockholdersBasic"}

// prospectusIncome is the four quarters' net income of companies too newly listed to have filed a 10-Q
// or 10-K, which SEC therefore has only as prose, by symbol. An entry is used while SEC's data has no
// figure and its period is the last quarter's, so it runs out once the first annual report is due.
var prospectusIncome = map[string]struct {
	end    string
	income float64
}{
	// Anthropic, 424B4 of 2026-11-18: net loss of 2025 plus nine months of 2026 less nine months of 2025.
	"ANT": {"2026-09-30", -120_897e6},
}

// incomeSource reads net income from SEC EDGAR. Its lock keeps the ticker list of a grade preview and
// the collector's runs apart, and their requests one at a time.
type incomeSource struct {
	mu    sync.Mutex
	edgar *edgarSource
}

// lastFourQuarters is the net income of symbol over the four quarters to end; end is "" when SEC has
// no such figure as of now.
func (s *incomeSource) lastFourQuarters(ctx context.Context, symbol string, now time.Time) (income float64, end string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.edgar.loadTickers(ctx, now); err != nil {
		return 0, "", err
	}
	oldest := now.In(newYork).AddDate(0, 0, -incomeFreshDays).Format(shared.DateLayout)
	if cik, ok := s.edgar.ciks[strings.ReplaceAll(symbol, ".", "-")]; ok {
		for _, name := range incomeConcepts {
			facts, err := s.edgar.edgarConcept(ctx, cik, name, "USD")
			if err != nil {
				return 0, "", err
			}
			series := edgarMerge(map[string][]edgarFact{name: facts}, []string{name}, nil)
			last := ""
			for e := range series {
				last = max(last, e)
			}
			if last < oldest {
				continue
			}
			if v, _, ok := series.ttm(last); ok {
				return v, last, nil
			}
		}
	}
	if p, ok := prospectusIncome[symbol]; ok && p.end >= oldest {
		return p.income, p.end, nil
	}
	return 0, "", nil
}

// signDue reports a US EPS whose sign was never answered for, or not within incomeTTL.
func (c *fundamentalsCollector) signDue(snap *FundamentalsSnapshot, now time.Time) bool {
	return c.income != nil && snap.Currency == "USD" && snap.EPS != nil &&
		(snap.incomeAt == nil || now.Sub(time.Unix(*snap.incomeAt, 0)) >= incomeTTL)
}

// signEPS gives snap's EPS, as KIS quotes it, the sign of the last four quarters' net income: the
// answer prev holds for the same amount, else SEC's. When SEC does not answer, prev's sign stays and the
// next run asks again.
func (c *fundamentalsCollector) signEPS(ctx context.Context, symbol string, snap, prev *FundamentalsSnapshot, now time.Time) {
	if c.income == nil || snap.EPS == nil {
		return
	}
	loss := false
	if prev != nil && prev.EPS != nil {
		loss = prev.IncomeEnd != nil && *prev.EPS < 0
		snap.IncomeEnd = prev.IncomeEnd
		if math.Abs(*prev.EPS) == math.Abs(*snap.EPS) {
			snap.incomeAt = prev.incomeAt
		}
	}
	if c.signDue(snap, now) {
		income, end, err := c.income.lastFourQuarters(ctx, symbol, now)
		if err != nil {
			log.Printf("fundamentals: net income: %v", err)
		} else {
			loss, snap.IncomeEnd, snap.incomeAt = income < 0, nil, new(now.Unix())
			if end != "" {
				snap.IncomeEnd = &end
			}
		}
	}
	if loss {
		snap.EPS = new(-math.Abs(*snap.EPS))
	}
}
