package trading

import (
	"context"
	"fmt"
	"log"
	"math"
	"slices"
	"strconv"
	"sync"
	"time"
)

// The ETF premium record (docs/trading.md 7 'ETF 괴리율 기록'): a KRX ETF's market price against its
// net asset value per share, read from KIS through internal/stocks (cmd/server hands the reader in).
// It is recorded and shown, never checked: no risk check and no book check reads it. The engine keeps
// the premium read right before an ETF order is sent in its intent's risk verdict ("premium"); the
// watch reads the sleeves' KRX ETFs every premiumEvery while KRX's order session is open, once at the
// start, keeps the latest for the account screen, and alerts the trading channel once a trading day for
// an ETF whose premium or discount against the intraday NAV goes beyond its limit: Domestic for an ETF
// whose holdings trade in Seoul, Overseas for one whose holdings trade abroad (overseasListings), where
// the intraday NAV leans on futures and the exchange rate while the holdings' market is shut.

// Premium is one read of an ETF's premium: At when read; Intraday when its NAV is the exchange's
// intraday estimate (iNAV, read in the KRX regular session), else the latest NAV; Premium is
// (Price ÷ NAV − 1) × 100. PrevNAV is the previous trading day's final NAV and TrackingError the
// tracking error rate in percent, nil when unknown.
type Premium struct {
	At                     time.Time
	Intraday               bool
	Price, NAV, Premium    float64
	PrevNAV, TrackingError *float64
}

// PremiumFunc reads the premium of a KRX ETF.
type PremiumFunc func(ctx context.Context, symbol string) (Premium, error)

// The NAV kinds of a PremiumRecord.
const (
	NAVIntraday = "inav"
	NAVLatest   = "nav"
)

// PremiumRecord is a premium as an intent's risk verdict keeps it ("premium") and the status shows it
// on a holding: State "ok" with the read, or "none" when it could not be read. Premium and
// TrackingError are in percent; Limit is the alert limit of the ETF in percent (0: no alerts) and
// Overseas whether its holdings trade abroad.
type PremiumRecord struct {
	State         string     `json:"state"`
	At            *time.Time `json:"at,omitempty"`
	NAVKind       string     `json:"navKind,omitempty"`
	Price         float64    `json:"price,omitempty"`
	NAV           float64    `json:"nav,omitempty"`
	Premium       *float64   `json:"premium,omitempty"`
	PrevNAV       *float64   `json:"prevNav,omitempty"`
	TrackingError *float64   `json:"trackingError,omitempty"`
	Limit         float64    `json:"limit"`
	Overseas      bool       `json:"overseas,omitempty"`
}

// The states of a PremiumRecord.
const (
	PremiumOK   = "ok"
	PremiumNone = "none"
)

// Over reports whether r is an intraday premium beyond its limit, either way.
func (r PremiumRecord) Over() bool {
	return r.State == PremiumOK && r.NAVKind == NAVIntraday && r.Limit > 0 && r.Premium != nil && math.Abs(*r.Premium) > r.Limit
}

const (
	// premiumEvery is how often the watch reads the ETFs while KRX's order session is open.
	premiumEvery = 10 * time.Minute
	// The default alert limits in percent: example values, not measured (docs/trading.md 7 'ETF 괴리율 기록').
	defaultPremiumDomestic = 1
	defaultPremiumOverseas = 2
	premiumDomesticEnv     = "STOCKS_TRADING_PREMIUM_ALERT_DOMESTIC"
	premiumOverseasEnv     = "STOCKS_TRADING_PREMIUM_ALERT_OVERSEAS"
)

// PremiumLimits are the premium alert limits in percent: Domestic for an ETF whose holdings trade in
// Seoul, Overseas for one whose holdings trade abroad. 0 sends no alert.
type PremiumLimits struct{ Domestic, Overseas float64 }

// PremiumLimitsFromEnv reads the alert limits from STOCKS_TRADING_PREMIUM_ALERT_DOMESTIC and
// _OVERSEAS (percent, 0 to 50; empty: 1 and 2). A value that does not read keeps the default and is a
// problem named by variable.
func PremiumLimitsFromEnv() (PremiumLimits, []string) {
	var problems []string
	read := func(name string, fallback float64) float64 {
		v, ok := envFloat(name, fallback, 0, 50)
		if !ok {
			problems = append(problems, name+" is not a percentage from 0 to 50: the default is kept")
			return fallback
		}
		return v
	}
	return PremiumLimits{Domestic: read(premiumDomesticEnv, defaultPremiumDomestic),
		Overseas: read(premiumOverseasEnv, defaultPremiumOverseas)}, problems
}

// PremiumWatch reads the premiums of a set of KRX ETFs, keeps the latest of each and alerts the ones
// beyond their limit. A nil *PremiumWatch reads nothing.
type PremiumWatch struct {
	read     PremiumFunc
	symbols  []string
	limits   PremiumLimits
	overseas map[string]bool
	alerts   *Alerts
	now      func() time.Time

	mu      sync.Mutex
	latest  map[string]PremiumRecord
	alerted map[string]string // the trading day each symbol was last alerted
}

// NewPremiumWatch watches the KRX ETFs of the sleeves of ETF kinds (ETFSymbols) through read, with the
// alert limits and alerts (nil: none).
func NewPremiumWatch(read PremiumFunc, sleeves []Sleeve, limits PremiumLimits, alerts *Alerts) *PremiumWatch {
	var symbols []string
	for _, s := range ETFSymbols(sleeves) {
		if krxCode(s) && !slices.Contains(symbols, s) {
			symbols = append(symbols, s)
		}
	}
	slices.Sort(symbols)
	return &PremiumWatch{read: read, symbols: symbols, limits: limits, overseas: overseasListings, alerts: alerts, now: time.Now,
		latest: map[string]PremiumRecord{}, alerted: map[string]string{}}
}

// krxCode reports whether symbol is a KRX short code: six characters, a digit first.
func krxCode(symbol string) bool { return len(symbol) == 6 && symbol[0] >= '0' && symbol[0] <= '9' }

// record is symbol's premium as read now: its read and its limit, or PremiumNone.
func (w *PremiumWatch) record(ctx context.Context, symbol string) PremiumRecord {
	r := PremiumRecord{State: PremiumNone, Overseas: w.overseas[symbol], Limit: w.limits.Domestic}
	if r.Overseas {
		r.Limit = w.limits.Overseas
	}
	p, err := w.read(ctx, symbol)
	if err != nil {
		log.Printf("trading: ETF premium: %v", err)
		return r
	}
	if !(p.Price > 0) || !(p.NAV > 0) || p.At.IsZero() {
		return r
	}
	at := p.At
	r.State, r.At, r.Price, r.NAV, r.PrevNAV, r.TrackingError = PremiumOK, &at, p.Price, p.NAV, p.PrevNAV, p.TrackingError
	r.Premium = new(p.Premium)
	r.NAVKind = NAVLatest
	if p.Intraday {
		r.NAVKind = NAVIntraday
	}
	return r
}

// Read is symbol's premium read now, kept as its latest; nil without a watch. The engine records it
// on an ETF order.
func (w *PremiumWatch) Read(ctx context.Context, symbol string) *PremiumRecord {
	if w == nil {
		return nil
	}
	r := w.record(ctx, symbol)
	if r.State == PremiumOK {
		w.mu.Lock()
		w.latest[symbol] = r
		w.mu.Unlock()
	}
	return &r
}

// Latest is the latest premium read of symbol; nil before one or without a watch.
func (w *PremiumWatch) Latest(symbol string) *PremiumRecord {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	r, ok := w.latest[symbol]
	if !ok {
		return nil
	}
	return &r
}

// poll reads every watched ETF and alerts those beyond their limit, once a trading day each.
func (w *PremiumWatch) poll(ctx context.Context) {
	for _, symbol := range w.symbols {
		if ctx.Err() != nil {
			return
		}
		r := w.Read(ctx, symbol)
		if !r.Over() {
			continue
		}
		now := w.now()
		day := tradingDay(now)
		w.mu.Lock()
		first := w.alerted[symbol] != day
		w.alerted[symbol] = day
		w.mu.Unlock()
		if first {
			w.alerts.premiumOver(symbol, *r, now)
		}
	}
}

// Run polls once, then every premiumEvery while KRX's order session is open, until ctx ends.
func (w *PremiumWatch) Run(ctx context.Context) {
	if w == nil || len(w.symbols) == 0 {
		return
	}
	w.poll(ctx)
	ticker := time.NewTicker(premiumEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if s, ok := OrderSession("KR", w.now()); ok && s.Contains(w.now()) {
			w.poll(ctx)
		}
	}
}

// percentText is a percentage with two decimals and its sign: +1.24%.
func percentText(v float64) string {
	return fmt.Sprintf("%+.2f%%", v)
}

// premiumOver alerts that symbol's intraday premium r is beyond its limit: it is recorded, and no
// order is held for it.
func (a *Alerts) premiumOver(symbol string, r PremiumRecord, now time.Time) {
	kind := "국내형"
	if r.Overseas {
		kind = "해외형"
	}
	word := "할증"
	if *r.Premium < 0 {
		word = "할인"
	}
	a.send("ETF 괴리율 경고", fmt.Sprintf("**%s** 괴리율 %s (%s, 기준 ±%s%% %s)\n시장가 %s · iNAV %s\n기록만 합니다: 주문은 막지 않습니다.",
		stockMark(symbol), percentText(*r.Premium), word, strconv.FormatFloat(r.Limit, 'f', -1, 64), kind,
		priceText(r.Price, "KRW"), priceText(r.NAV, "KRW")), colorReject, now, false)
}
