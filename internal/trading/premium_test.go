package trading

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"stocks/internal/shared"
)

// premiums is a made-up premium read by symbol; a symbol without one fails its read.
type premiums map[string]Premium

func (p premiums) read(_ context.Context, symbol string) (Premium, error) {
	if v, ok := p[symbol]; ok {
		return v, nil
	}
	return Premium{}, errors.New("no NAV")
}

// The premium read right before a KRX ETF order is kept in its verdict and decides nothing, even far
// beyond its alert limit; a read that fails is recorded as none, a stock order reads none, and the
// status shows the latest read on the holding.
func TestEngineRecordsTheETFPremium(t *testing.T) {
	core := hold("A000001", 20)
	a := newAPIRig(t, nil, Sleeve{ID: "core", Weight: 0.5, Strategy: core})
	reads := premiums{}
	a.e.cfg.Premiums = NewPremiumWatch(reads.read, nil, PremiumLimits{Domestic: 1, Overseas: 2}, nil)
	etf := func(when string, price float64) {
		a.at(when)
		a.quote("A000001", price, time.Second)
		q := a.board.quotes["A000001"]
		q.ETF = true
		a.board.quotes["A000001"] = q
		a.tick()
	}
	verdict := func(in Intent) RiskVerdict {
		t.Helper()
		var v RiskVerdict
		if err := json.Unmarshal(in.Risk, &v); err != nil {
			t.Fatalf("risk = %s, %v", in.Risk, err)
		}
		return v
	}
	readAt := at(t, shared.Seoul, "2026-12-21 10:00:30")
	reads["A000001"] = Premium{At: readAt, Intraday: true, Price: 10_000, NAV: 9_700, Premium: 3.0928, TrackingError: new(0.15)}
	etf("2026-12-21 10:00:00", 10_000)
	a.resume()
	etf("2026-12-21 10:01:00", 10_000)
	got := a.intents()
	if len(got) != 1 || !got[0].RiskPassed {
		t.Fatalf("a premium beyond its limit held the order: %+v", got)
	}
	p := verdict(got[0]).Premium
	if p == nil || p.State != PremiumOK || p.NAVKind != NAVIntraday || p.Price != 10_000 || p.NAV != 9_700 || *p.Premium != 3.0928 ||
		*p.TrackingError != 0.15 || !p.At.Equal(readAt) || p.Limit != 1 || p.Overseas || !p.Over() {
		t.Fatalf("premium = %+v", p)
	}
	etf("2026-12-21 10:02:00", 9_990)
	st := a.statusOf()
	if h := st.Sleeves[0].Holdings; len(h) != 1 || h[0].Premium == nil || *h[0].Premium.Premium != 3.0928 {
		t.Fatalf("holdings = %+v", h)
	}

	// The next buy finds no NAV: recorded as none, sent all the same.
	delete(reads, "A000001")
	core.targets[0].Value = 30
	etf("2026-12-21 10:40:00", 10_000)
	got = a.intents()
	if len(got) != 2 || !got[1].RiskPassed || verdict(got[1]).Premium == nil || verdict(got[1]).Premium.State != PremiumNone {
		t.Fatalf("intents = %+v", got)
	}
	etf("2026-12-21 10:41:00", 9_990)

	// A stock order reads no premium.
	core.targets[0].Value = 40
	a.at("2026-12-21 11:20:00")
	a.quote("A000001", 10_000, time.Second)
	a.tick()
	got = a.intents()
	if len(got) != 3 || !got[2].RiskPassed || verdict(got[2]).Premium != nil {
		t.Fatalf("stock order = %+v", got)
	}
}

// The watch reads the sleeves' KRX ETFs once each, alerts an intraday premium beyond the ETF's limit
// (the overseas one for an ETF whose holdings trade abroad) once a trading day, and never a latest NAV.
func TestPremiumWatchAlertsOnceADay(t *testing.T) {
	sleeves := []Sleeve{
		{ID: "dca", Strategy: Accumulate{Symbol: "360750", Day: 1, Months: 12}},
		{ID: "cash", Strategy: Park{Symbol: "153130"}},
		{ID: "momentum", Strategy: DualMomentum{Candidates: []string{"069500", "379800"}, Cash: "153130", Months: 12, Top: 1}},
		{ID: "drift", Strategy: EarningsDrift{Candidates: []string{"AAPL", "005930"}, Hold: 20, Entry: 2}},
	}
	alerts := NewAlerts(func(context.Context, []byte) error { return nil }, "")
	at := time.Date(2026, 12, 21, 10, 0, 0, 0, shared.Seoul)
	reads := premiums{
		"360750": {At: at, Intraday: true, Price: 20_400, NAV: 20_000, Premium: 2.0},      // at the overseas limit
		"379800": {At: at, Intraday: true, Price: 19_000, NAV: 19_500, Premium: -2.5641},  // beyond it, a discount
		"069500": {At: at, Intraday: false, Price: 40_000, NAV: 39_000, Premium: 2.5641},  // a latest NAV
		"153130": {At: at, Intraday: true, Price: 106_000, NAV: 104_900, Premium: 1.0486}, // beyond the domestic limit
	}
	w := NewPremiumWatch(reads.read, sleeves, PremiumLimits{Domestic: 1, Overseas: 2}, alerts)
	w.now = func() time.Time { return at }
	if !slices.Equal(w.symbols, []string{"069500", "153130", "360750", "379800"}) {
		t.Fatalf("symbols = %v", w.symbols)
	}
	w.poll(context.Background())
	msgs := drain(alerts)
	if len(msgs) != 2 || msgs[0] != "ETF 괴리율 경고: **153130** 괴리율 +1.05% (할증, 기준 ±1% 국내형)\n시장가 106,000원 · iNAV 104,900원\n"+
		"기록만 합니다: 주문은 막지 않습니다." || !strings.HasPrefix(msgs[1], "ETF 괴리율 경고: **379800** 괴리율 -2.56% (할인, 기준 ±2% 해외형)") {
		t.Fatalf("alerts = %q", msgs)
	}
	if l := w.Latest("069500"); l == nil || l.NAVKind != NAVLatest || l.Limit != 1 || w.Latest("360750").Limit != 2 || !w.Latest("360750").Overseas {
		t.Fatalf("latest = %+v", l)
	}
	w.poll(context.Background())
	if msgs := drain(alerts); len(msgs) != 0 {
		t.Fatalf("alerted again the same day: %q", msgs)
	}
	w.now = func() time.Time { return at.AddDate(0, 0, 1) }
	w.poll(context.Background())
	if msgs := drain(alerts); len(msgs) != 2 {
		t.Fatalf("next day alerts = %q", msgs)
	}
	var none *PremiumWatch
	if none.Read(context.Background(), "069500") != nil || none.Latest("069500") != nil {
		t.Fatal("a nil watch read")
	}
}

func TestPremiumLimitsFromEnv(t *testing.T) {
	t.Setenv(premiumDomesticEnv, "")
	t.Setenv(premiumOverseasEnv, "")
	if l, problems := PremiumLimitsFromEnv(); l != (PremiumLimits{Domestic: 1, Overseas: 2}) || len(problems) != 0 {
		t.Fatalf("defaults = %+v %v", l, problems)
	}
	t.Setenv(premiumDomesticEnv, "0.5")
	t.Setenv(premiumOverseasEnv, "lots")
	if l, problems := PremiumLimitsFromEnv(); l != (PremiumLimits{Domestic: 0.5, Overseas: 2}) || len(problems) != 1 ||
		!strings.HasPrefix(problems[0], premiumOverseasEnv) {
		t.Fatalf("set = %+v %v", l, problems)
	}
}
