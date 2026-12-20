package stocks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"stocks/internal/testutil"
)

func TestRegularSession(t *testing.T) {
	newYorkAt := func(v string) time.Time {
		at, err := time.ParseInLocation("2006-01-02 15:04", v, newYork)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	for _, tc := range []struct {
		market string
		at     time.Time
		want   bool
	}{
		{"KR", seoulAt(t, "2026-12-03 08:59"), false}, // NXT pre-market
		{"KR", seoulAt(t, "2026-12-03 09:00"), true},
		{"KR", seoulAt(t, "2026-12-03 15:29"), true},
		{"KR", seoulAt(t, "2026-12-03 15:30"), false}, // closing auction over, after-hours
		{"KR", seoulAt(t, "2026-12-05 10:00"), false}, // Saturday
		{"KR", seoulAt(t, "2026-12-25 10:00"), false}, // KRX holiday
		{"US", newYorkAt("2026-12-03 09:29"), false},
		{"US", newYorkAt("2026-12-03 09:30"), true},
		{"US", newYorkAt("2026-12-03 15:59"), true},
		{"US", newYorkAt("2026-12-03 16:00"), false},
		{"US", newYorkAt("2026-11-26 11:00"), false}, // Thanksgiving
		{"US", newYorkAt("2027-03-26 11:00"), false}, // Good Friday
		{"US", newYorkAt("2026-11-27 12:59"), true},  // early close at 13:00
		{"US", newYorkAt("2026-11-27 13:00"), false},
		{"KR", seoulAt(t, "2026-11-19 09:30"), false}, // the exam day opens at 10:00
		{"KR", seoulAt(t, "2026-11-19 16:29"), true},  // and closes at 16:30
		{"US", newYorkAt("2026-12-25 11:00"), false},
		// The New York date decides: 23:30 Seoul on a Seoul holiday is a US session.
		{"US", seoulAt(t, "2026-12-31 23:30"), true},
		{"KR", seoulAt(t, "2026-12-31 10:00"), false},
	} {
		if got := regularSession(tc.market, tc.at); got != tc.want {
			t.Errorf("%s at %s: session = %v, want %v", tc.market, tc.at, got, tc.want)
		}
	}
}

func TestAlertSteps(t *testing.T) {
	for _, tc := range []struct {
		direction   string
		price       float64
		armed       bool
		fire, rearm bool
		level       float64
		description string
	}{
		{"above", 99.9, true, false, false, 100, "below the level"},
		{"above", 100, true, true, false, 100, "at the level"},
		{"above", 100, false, false, false, 100, "fired, still there"},
		{"above", 99.5, false, false, false, 100, "fired, back within the band"},
		{"above", 98.9, false, false, true, 100, "fired, back past the band"},
		{"below", 100.1, true, false, false, 100, "above the level"},
		{"below", 99, true, true, false, 100, "through the level"},
		{"below", 100.5, false, false, false, 100, "fired, back within the band"},
		{"below", 101.1, false, false, true, 100, "fired, back past the band"},
	} {
		fire, rearm := priceAlertStep(tc.direction, tc.level, tc.price, tc.armed)
		if fire != tc.fire || rearm != tc.rearm {
			t.Errorf("%s %s: fire %v rearm %v, want %v %v", tc.direction, tc.description, fire, rearm, tc.fire, tc.rearm)
		}
	}
	if d := thesisDistance("up", 110, 100); d < 0.0999 || d > 0.1001 {
		t.Errorf("up distance = %v", d)
	}
	if d := thesisDistance("down", 90, 100); d < 0.0999 || d > 0.1001 {
		t.Errorf("down distance = %v", d)
	}
	if d := thesisDistance("down", 90, 89); d >= 0 {
		t.Errorf("down distance beyond the target = %v", d)
	}
}

// fakeQuotes answers the alert loop's quotes from prices, recording what it was asked.
type fakeQuotes struct {
	prices map[string]float64
	asked  [][]string
}

func (f *fakeQuotes) quotes(_ context.Context, symbols []string) (map[string]StockQuote, error) {
	f.asked = append(f.asked, slices.Clone(symbols))
	out := map[string]StockQuote{}
	for _, symbol := range symbols {
		if p, ok := f.prices[symbol]; ok {
			out[symbol] = StockQuote{Symbol: symbol, Price: p}
		}
	}
	return out, nil
}

func addPriceAlert(t *testing.T, db *sql.DB, uid int64, symbol, name, direction string, level float64) int64 {
	t.Helper()
	var id int64
	if err := db.QueryRow(`INSERT INTO stock_price_alerts (user_id, symbol, name, currency, direction, price, created_at, armed)
		VALUES (?, ?, ?, ?, ?, ?, 0, 1) RETURNING id`, uid, symbol, name, stockCurrencyOf(symbol), direction, level).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func newAlertRun(s *Server, p *morningPosts, q *fakeQuotes) *alertRun {
	return &alertRun{s: s, link: "https://stocks.test", post: p.post, quotes: q.quotes}
}

func TestPriceAlertFiresOncePerCrossing(t *testing.T) {
	s, owner := summaryTestServer(t)
	addPriceAlert(t, s.db, owner, "005930", "삼성전자", "above", 70000)
	addPriceAlert(t, s.db, owner, "AAPL", "애플", "below", 180)
	p, q := &morningPosts{}, &fakeQuotes{prices: map[string]float64{"005930": 69000, "AAPL": 170}}
	r := newAlertRun(s, p, q)
	ctx := context.Background()

	// Outside the regular session nothing is quoted, whatever the price.
	r.tick(ctx, seoulAt(t, "2026-12-03 08:59"))
	r.tick(ctx, seoulAt(t, "2026-12-05 10:00"))
	if len(q.asked) != 0 || len(p.sent) != 0 {
		t.Fatalf("checked outside the session: asked %v, sent %d", q.asked, len(p.sent))
	}
	// The KRX session quotes the domestic symbol only; the US alert waits for its own session.
	r.tick(ctx, seoulAt(t, "2026-12-03 10:00"))
	if len(q.asked) != 1 || !slices.Equal(q.asked[0], []string{"005930"}) || len(p.sent) != 0 {
		t.Fatalf("asked %v, sent %d", q.asked, len(p.sent))
	}

	sent := func(at string, price float64, want int) {
		t.Helper()
		q.prices["005930"] = price
		r.tick(ctx, seoulAt(t, at))
		if len(p.sent) != want {
			t.Fatalf("%s at %v: %d messages, want %d", at, price, len(p.sent), want)
		}
	}
	sent("2026-12-03 10:01", 70000, 1) // reaches the level
	sent("2026-12-03 10:02", 70500, 1) // stays above: no repeat
	sent("2026-12-03 10:03", 69500, 1) // back below, but within the 1% band
	sent("2026-12-03 10:04", 70100, 1)
	// A restart over the same database does not repeat it either.
	r = newAlertRun(s, p, q)
	sent("2026-12-03 10:05", 70200, 1)
	sent("2026-12-03 10:06", 69200, 1) // back past the band: armed again
	sent("2026-12-03 10:07", 70000, 2) // a new crossing

	m := p.sent[0]
	if len(m.Embeds) != 1 || m.AllowedMentions.Parse == nil || len(m.AllowedMentions.Parse) != 0 {
		t.Fatalf("message = %+v", m)
	}
	e := m.Embeds[0]
	if e.Title != "가격 알림 1건" || e.URL != "https://stocks.test" || e.Timestamp != "2026-12-03T01:01:00Z" ||
		e.Description != "**삼성전자** 70,000원 — 70,000원 상향 돌파" {
		t.Fatalf("embed = %+v", e)
	}
	var armed bool
	var firedAt, firedPrice float64
	if err := s.db.QueryRow(`SELECT armed, fired_at, fired_price FROM stock_price_alerts WHERE symbol = '005930'`).Scan(&armed, &firedAt, &firedPrice); err != nil {
		t.Fatal(err)
	}
	if armed || int64(firedAt) != seoulAt(t, "2026-12-03 10:07").UnixMilli() || firedPrice != 70000 {
		t.Fatalf("stored armed %v fired %v at %v", armed, firedAt, firedPrice)
	}

	// 23:30 Seoul is 09:30 in New York: the US alert is checked, and 170 is already under 180.
	r.tick(ctx, seoulAt(t, "2026-12-03 23:30"))
	if last := q.asked[len(q.asked)-1]; !slices.Equal(last, []string{"AAPL"}) || len(p.sent) != 3 ||
		p.sent[2].Embeds[0].Description != "**애플** $170.00 — $180.00 하향 이탈" {
		t.Fatalf("asked %v, messages %+v", last, p.sent[len(p.sent)-1])
	}
}

func TestThesisNearAlert(t *testing.T) {
	s, owner := summaryTestServer(t)
	addThesis(t, s.db, owner, "005930", "삼성전자", thesisOpen, 80000, "2027-06-30", "", 0)
	p, q := &morningPosts{}, &fakeQuotes{prices: map[string]float64{"005930": 77000}}
	r := newAlertRun(s, p, q)
	ctx := context.Background()
	sent := func(at string, price float64, want int) {
		t.Helper()
		q.prices["005930"] = price
		r.tick(ctx, seoulAt(t, at))
		if len(p.sent) != want {
			t.Fatalf("%s at %v: %d messages, want %d", at, price, len(p.sent), want)
		}
	}
	sent("2026-12-03 10:00", 77000, 0) // 3.9% to go, the default is 3%
	sent("2026-12-03 10:01", 77700, 1) // 2.96%
	sent("2026-12-03 10:02", 78500, 1)
	sent("2026-12-03 10:03", 77000, 1) // out of 3%, but not of 3% + the band
	sent("2026-12-03 10:04", 76000, 1) // 5.3%: armed again
	sent("2026-12-03 10:05", 80500, 2) // beyond the target

	e := p.sent[0].Embeds[0]
	if e.Title != "가설 목표 근접 1건" || e.Description != "**삼성전자** 상승 목표 80,000원까지 3.0% (지금 77,700원)" || e.Footer == nil {
		t.Fatalf("embed = %+v", e)
	}
	if got := p.sent[1].Embeds[0].Description; got != "**삼성전자** 상승 목표 80,000원 넘음 (지금 80,500원)" {
		t.Fatalf("beyond = %q", got)
	}

	// The owner turns thesis alerts off: open theses are not even quoted.
	if _, err := s.db.Exec(`INSERT INTO stock_alert_settings (user_id, thesis_near) VALUES (?, 0)`, owner); err != nil {
		t.Fatal(err)
	}
	asked := len(q.asked)
	sent("2026-12-03 10:06", 70000, 2)
	sent("2026-12-03 10:07", 79900, 2)
	if len(q.asked) != asked {
		t.Fatalf("quoted %v with thesis alerts off", q.asked[asked:])
	}
}

func TestThesisNearAlertOnTheThesisBasis(t *testing.T) {
	s, owner := summaryTestServer(t)
	addThesis(t, s.db, owner, "005930", "삼성전자", thesisOpen, 80000, "2027-06-30", "", 0)
	// The first judgement saw 100,000 on 10-01; a 2:1 split since halved the stored series.
	if _, err := s.db.Exec(`UPDATE stock_theses SET anchor_date = '2026-10-01', anchor_close = 100000`); err != nil {
		t.Fatal(err)
	}
	addClose(t, s.db, "005930", "2026-10-01", 50000)
	p, q := &morningPosts{}, &fakeQuotes{prices: map[string]float64{"005930": 39000}}
	newAlertRun(s, p, q).tick(context.Background(), seoulAt(t, "2026-12-03 10:00"))
	if len(p.sent) != 1 || p.sent[0].Embeds[0].Description != "**삼성전자** 상승 목표 80,000원까지 2.6% (지금 78,000원)" {
		t.Fatalf("messages = %+v", p.sent)
	}
}

func TestThesisNearAlertBeforeTheFirstJudgement(t *testing.T) {
	s, owner := summaryTestServer(t)
	addThesis(t, s.db, owner, "005930", "삼성전자", thesisOpen, 80000, "2027-06-30", "", 0)
	// No anchor yet; a 2:1 split after the start date puts today's quote on half the start's basis.
	if _, err := s.db.Exec(`INSERT INTO stock_splits (symbol, date, numerator, denominator) VALUES ('005930', '2026-11-02', 2, 1)`); err != nil {
		t.Fatal(err)
	}
	p, q := &morningPosts{}, &fakeQuotes{prices: map[string]float64{"005930": 39000}}
	newAlertRun(s, p, q).tick(context.Background(), seoulAt(t, "2026-12-03 10:00"))
	if len(p.sent) != 1 || p.sent[0].Embeds[0].Description != "**삼성전자** 상승 목표 80,000원까지 2.6% (지금 78,000원)" {
		t.Fatalf("messages = %+v", p.sent)
	}
}

func TestAlertFailedSendIsNotRecorded(t *testing.T) {
	s, owner := summaryTestServer(t)
	addPriceAlert(t, s.db, owner, "005930", "삼성전자", "below", 70000)
	p := &morningPosts{err: errors.New("discord: status 403 (code 50013)")}
	q := &fakeQuotes{prices: map[string]float64{"005930": 69000}}
	r := newAlertRun(s, p, q)
	ctx := context.Background()
	r.tick(ctx, seoulAt(t, "2026-12-03 10:00"))
	p.err = nil
	// The loop waits after a failure instead of trying every minute.
	r.tick(ctx, seoulAt(t, "2026-12-03 10:01"))
	if len(p.sent) != 0 || len(q.asked) != 1 {
		t.Fatalf("sent %d, asked %d during the pause", len(p.sent), len(q.asked))
	}
	var armed bool
	if err := s.db.QueryRow(`SELECT armed FROM stock_price_alerts`).Scan(&armed); err != nil || !armed {
		t.Fatalf("armed = %v (%v) after a failed send", armed, err)
	}
	r.tick(ctx, seoulAt(t, "2026-12-03 10:15"))
	if len(p.sent) != 1 {
		t.Fatalf("sent %d after the pause, want 1", len(p.sent))
	}
}

func TestAlertMessageStaysWithinDiscordLimits(t *testing.T) {
	var prices []firedPrice
	var theses []firedThesis
	long := strings.Repeat("가", 200)
	for range 300 {
		prices = append(prices, firedPrice{priceAlertRow{name: long, currency: "KRW", direction: "above", level: 1}, 2})
		theses = append(theses, firedThesis{thesisAlertRow{name: long, currency: "USD", terms: thesisTerms{direction: "up", target: 3}}, 2, 0.5})
	}
	m := alertMessage(seoulAt(t, "2026-12-03 10:00"), "", prices, theses)
	total := 0
	for _, e := range m.Embeds {
		n := len([]rune(e.Description))
		if n > 4096 {
			t.Fatalf("embed of %d characters", n)
		}
		total += n + len([]rune(e.Title))
		if e.Footer != nil {
			total += len([]rune(e.Footer.Text))
		}
	}
	if total > 6000 {
		t.Fatalf("message of %d characters", total)
	}
	if !strings.HasSuffix(m.Embeds[0].Description, "건") {
		t.Fatalf("no overflow line: %q", m.Embeds[0].Description[len(m.Embeds[0].Description)-40:])
	}
}

func postAlert(t *testing.T, h http.Handler, body string, status int) PriceAlert {
	t.Helper()
	rec := testutil.Do(h, http.MethodPost, "/api/stocks/alerts", body)
	testutil.Expect(t, rec, status)
	var out PriceAlert
	if status < 300 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func TestPriceAlertRoutes(t *testing.T) {
	s, h, _, _ := stocksTestServer(t, true, false)
	var got StockAlerts
	getStocksJSON(t, h, "/api/stocks/alerts", &got)
	if got.Delivery || got.ThesisNear != defaultThesisNear || got.Alerts == nil || len(got.Alerts) != 0 {
		t.Fatalf("empty alerts = %+v", got)
	}

	// The fake quote of 005930 is 71,200: a level over it waits for a rise, one under it for a fall.
	up := postAlert(t, h, `{"symbol":"005930","price":75000}`, http.StatusCreated)
	if up.Direction != "above" || up.Name != "삼성전자" || up.Currency != "KRW" || !up.Armed || up.FiredAt != nil || up.Price != 75000 {
		t.Fatalf("alert = %+v", up)
	}
	down := postAlert(t, h, `{"symbol":"005930","price":65000.5}`, http.StatusCreated)
	if down.Direction != "below" {
		t.Fatalf("alert = %+v", down)
	}
	postAlert(t, h, `{"symbol":"AAPL","price":200}`, http.StatusCreated)
	for _, body := range []string{
		`{"symbol":"005930","price":71200}`, // the current price itself
		`{"symbol":"005930","price":0}`,
		`{"symbol":"005930","price":-1}`,
		`{"symbol":"005930"}`,
		`{"symbol":"x","price":1}`,
		`{"symbol":"005930","price":75000,"direction":"below"}`,
		`{"symbol":"005930","price":75000} {}`,
	} {
		postAlert(t, h, body, http.StatusBadRequest)
	}
	postAlert(t, h, `{"symbol":"ZZZZ","price":1}`, http.StatusNotFound)

	getStocksJSON(t, h, "/api/stocks/alerts?symbol=005930", &got)
	if len(got.Alerts) != 2 || got.Alerts[0].ID != down.ID || got.Alerts[1].ID != up.ID {
		t.Fatalf("alerts of 005930 = %+v", got.Alerts)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/alerts?symbol=aapl", ""), http.StatusBadRequest)

	for body, status := range map[string]int{
		`{"thesisNear":5}`: http.StatusNoContent, `{"thesisNear":0}`: http.StatusNoContent, `{"thesisNear":21}`: http.StatusBadRequest,
		`{"thesisNear":-1}`: http.StatusBadRequest, `{}`: http.StatusBadRequest, `{"thesisNear":"5"}`: http.StatusBadRequest,
	} {
		testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/alerts/settings", body), status)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/alerts/settings", `{"thesisNear":2.5}`), http.StatusNoContent)
	getStocksJSON(t, h, "/api/stocks/alerts", &got)
	if got.ThesisNear != 2.5 || len(got.Alerts) != 3 {
		t.Fatalf("alerts = %+v", got)
	}

	// Another account's alert does not exist for this one.
	other := testutil.AddUser(t, s.db, "sub-z", "z@example.com")
	theirs := addPriceAlert(t, s.db, other, "005930", "삼성전자", "above", 90000)
	testutil.Expect(t, testutil.Do(h, http.MethodDelete, "/api/stocks/alerts/"+itoa(theirs), ""), http.StatusNotFound)
	testutil.Expect(t, testutil.Do(h, http.MethodDelete, "/api/stocks/alerts/"+itoa(up.ID), ""), http.StatusNoContent)
	testutil.Expect(t, testutil.Do(h, http.MethodDelete, "/api/stocks/alerts/"+itoa(up.ID), ""), http.StatusNotFound)
	testutil.Expect(t, testutil.Do(h, http.MethodDelete, "/api/stocks/alerts/x", ""), http.StatusNotFound)
	getStocksJSON(t, h, "/api/stocks/alerts", &got)
	if len(got.Alerts) != 2 {
		t.Fatalf("alerts after delete = %+v", got.Alerts)
	}

	// At most maxPriceAlerts per account.
	for i := len(got.Alerts); i < maxPriceAlerts; i++ {
		addPriceAlert(t, s.db, ownerUID(t, s), "AAPL", "애플", "above", float64(300+i))
	}
	postAlert(t, h, `{"symbol":"005930","price":75000}`, http.StatusBadRequest)

	// Delivery is on once the loop is set up.
	if _, err := s.PriceAlerts("", func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	getStocksJSON(t, h, "/api/stocks/alerts?symbol=005930", &got)
	if !got.Delivery {
		t.Fatal("delivery off after PriceAlerts")
	}
}

func TestPriceAlertsNeedToss(t *testing.T) {
	s, _ := summaryTestServer(t)
	if loop, err := s.PriceAlerts("", nil); err == nil || loop != nil || s.alertsOn.Load() {
		t.Fatalf("alerts on without Toss: %v", err)
	}
}
