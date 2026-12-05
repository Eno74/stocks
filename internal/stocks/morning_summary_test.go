package stocks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"stocks/internal/shared"
	"stocks/internal/testutil"
)

func seoulAt(t *testing.T, v string) time.Time {
	t.Helper()
	at, err := time.ParseInLocation("2006-01-02 15:04", v, shared.Seoul)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// morningPosts is a fake Discord: it keeps every message posted, or fails with err.
type morningPosts struct {
	sent []discordMessage
	err  error
}

func (p *morningPosts) post(_ context.Context, body []byte) error {
	if p.err != nil {
		return p.err
	}
	var m discordMessage
	if err := json.Unmarshal(body, &m); err != nil {
		return err
	}
	p.sent = append(p.sent, m)
	return nil
}

func newMorningRun(s *Server, p *morningPosts) *morningRun {
	at, _ := ParseMorningTime("")
	return &morningRun{s: s, at: at, link: "https://stocks.test", post: p.post}
}

func addDisclosures(t *testing.T, db *sql.DB, symbol string, fetched time.Time, items ...StockDisclosure) {
	t.Helper()
	data, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO stock_disclosure_fetches (symbol, fetched_at, filer, items) VALUES (?, ?, 1, ?)
		ON CONFLICT (symbol) DO UPDATE SET fetched_at = excluded.fetched_at, items = excluded.items`, symbol, fetched.Unix(), string(data)); err != nil {
		t.Fatal(err)
	}
}

// addThesis stores a thesis of uid as judged: status with the deciding close (date "" for none).
func addThesis(t *testing.T, db *sql.DB, uid int64, symbol, name, status string, target float64, deadline, date string, price float64) {
	t.Helper()
	var resolvedDate, resolvedPrice any
	if date != "" {
		resolvedDate, resolvedPrice = date, price
	}
	if _, err := db.Exec(`INSERT INTO stock_theses (user_id, symbol, name, currency, direction, start_price, start_date, start_at,
		target_price, deadline, note, created_at, updated_at, status, resolved_date, resolved_price)
		VALUES (?, ?, ?, ?, 'up', 100, '2026-10-01', 0, ?, ?, '', 0, 0, ?, ?, ?)`,
		uid, symbol, name, stockCurrencyOf(symbol), target, deadline, status, resolvedDate, resolvedPrice); err != nil {
		t.Fatal(err)
	}
}

func TestKrxTradingDays(t *testing.T) {
	for date, want := range map[string]bool{
		"2026-12-03": true,  // Thursday
		"2026-12-05": false, // Saturday
		"2026-12-06": false, // Sunday
		"2026-12-25": false, // Christmas
		"2026-12-31": false, // year-end closure
		"2026-06-03": false, // local elections
		"2027-01-04": true,  // the first session of 2027
		"2027-02-09": false, // Seollal substitute
		"2028-03-02": true,  // a weekday of a year without a list
		"2028-03-04": false, // a Saturday of it
	} {
		if got := krxTradingDay(seoulAt(t, date+" 08:30")); got != want {
			t.Errorf("%s trading = %v, want %v", date, got, want)
		}
	}
	// The Seoul date decides, not the instant's UTC date: 2026-12-24 23:30 UTC is Christmas in Seoul.
	if krxTradingDay(time.Date(2026, 12, 24, 23, 30, 0, 0, time.UTC)) {
		t.Error("Christmas morning in Seoul counted as a trading day")
	}
}

func TestParseMorningTime(t *testing.T) {
	for in, want := range map[string]string{"": "08:30", " 07:05 ": "07:05", "9:00": "09:00", "23:59": "23:59", "00:00": "00:00"} {
		if got, err := ParseMorningTime(in); err != nil || got.String() != want {
			t.Errorf("ParseMorningTime(%q) = %v, %v, want %s", in, got, err, want)
		}
	}
	for _, in := range []string{"24:00", "08:60", "8:3", "0830", "08:30:00", "+8:30", "8am", "08:30 KST"} {
		if _, err := ParseMorningTime(in); err == nil || err.Error() != "STOCKS_DISCORD_SUMMARY_TIME is not HH:MM" {
			t.Errorf("ParseMorningTime(%q) = %v, want an error naming the variable", in, err)
		}
	}
}

func TestMorningSummaryOncePerTradingDayWithinItsHour(t *testing.T) {
	s, owner := summaryTestServer(t)
	setWatchlist(t, s.db, owner, "005930")
	addClose(t, s.db, "005930", "2026-12-01", 100000)
	addClose(t, s.db, "005930", "2026-12-02", 101500)
	p := &morningPosts{}
	r := newMorningRun(s, p)
	ctx := context.Background()

	for _, at := range []string{
		"2026-12-25 08:30", // holiday
		"2026-12-05 08:30", // Saturday
		"2026-12-03 08:29", // before its time
		"2026-12-03 09:30", // past its hour
	} {
		r.tick(ctx, seoulAt(t, at))
		if len(p.sent) != 0 {
			t.Fatalf("sent at %s", at)
		}
	}
	r = newMorningRun(s, p)
	r.tick(ctx, seoulAt(t, "2026-12-03 08:30"))
	r.tick(ctx, seoulAt(t, "2026-12-03 08:31"))
	if len(p.sent) != 1 {
		t.Fatalf("sent %d on 2026-12-03, want 1", len(p.sent))
	}
	// A restart (a new loop over the same database) does not send the day again.
	newMorningRun(s, p).tick(ctx, seoulAt(t, "2026-12-03 08:45"))
	if len(p.sent) != 1 {
		t.Fatalf("sent %d after a restart, want 1", len(p.sent))
	}
	r.tick(ctx, seoulAt(t, "2026-12-04 09:10"))
	if len(p.sent) != 2 {
		t.Fatalf("sent %d by 2026-12-04, want 2", len(p.sent))
	}
	var dates []string
	rows, err := s.db.Query(`SELECT date FROM discord_summaries ORDER BY date`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var d string
		_ = rows.Scan(&d)
		dates = append(dates, d)
	}
	if strings.Join(dates, ",") != "2026-12-03,2026-12-04" {
		t.Fatalf("recorded dates = %v", dates)
	}

	m := p.sent[0]
	if len(m.Embeds) != 1 || m.AllowedMentions.Parse == nil || len(m.AllowedMentions.Parse) != 0 {
		t.Fatalf("message = %+v", m)
	}
	e := m.Embeds[0]
	if e.Title != "아침 요약 · 12월 3일 (목)" || e.URL != "https://stocks.test" || e.Timestamp != "2026-12-02T23:30:00Z" {
		t.Fatalf("embed = %+v", e)
	}
	// The stored close of 12-02 against the one before: 100000 to 101500 is +1.50%.
	if e.Description != "**005930** 101,500원 🔺1.50%" || e.Footer == nil || e.Footer.Text != "가격 기준 12월 2일 15:30 (서울)" {
		t.Fatalf("description = %q, footer = %+v", e.Description, e.Footer)
	}
}

func TestMorningSummaryFailedSendIsNotRecorded(t *testing.T) {
	s, _ := summaryTestServer(t)
	p := &morningPosts{err: errors.New("discord: status 503 (code 0)")}
	r := newMorningRun(s, p)
	ctx := context.Background()
	r.tick(ctx, seoulAt(t, "2026-12-03 08:30"))
	p.err = nil
	// The same process does not try again that day.
	r.tick(ctx, seoulAt(t, "2026-12-03 08:31"))
	if len(p.sent) != 0 {
		t.Fatal("a failed day was sent again by the same process")
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM discord_summaries`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("recorded %d after a failed send (%v)", n, err)
	}
	// A restart within the hour sends it.
	newMorningRun(s, p).tick(ctx, seoulAt(t, "2026-12-03 08:50"))
	if len(p.sent) != 1 {
		t.Fatalf("sent %d after a restart, want 1", len(p.sent))
	}
}

func TestMorningSummaryWithoutData(t *testing.T) {
	s, _ := summaryTestServer(t) // the owner has no watchlist, theses or filings
	p := &morningPosts{}
	newMorningRun(s, p).tick(context.Background(), seoulAt(t, "2026-12-03 08:30"))
	if len(p.sent) != 1 {
		t.Fatalf("sent %d, want 1", len(p.sent))
	}
	m := p.sent[0]
	if len(m.Embeds) != 1 || m.Embeds[0].Description != "관심 종목이 없습니다." || m.Embeds[0].Footer != nil {
		t.Fatalf("empty summary = %+v", m)
	}
}

func TestMorningSummaryStatus(t *testing.T) {
	s, owner := summaryTestServer(t)
	h := testutil.AsUser(s.routes(), owner)
	get := func() MorningSummaryStatus {
		t.Helper()
		var out MorningSummaryStatus
		getStocksJSON(t, h, "/api/stocks/morning-summary", &out)
		return out
	}
	if got := get(); got.On || got.Time != nil || got.SentAt != nil {
		t.Fatalf("before the loop %+v", got)
	}
	at, _ := ParseMorningTime("7:45")
	s.morningAt.Store(&at) // as RunMorningSummary does when it starts
	sent := seoulAt(t, "2026-12-03 08:30")
	for _, row := range []struct {
		date string
		at   time.Time
	}{{"2026-12-02", sent.AddDate(0, 0, -1)}, {"2026-12-03", sent}} {
		if _, err := s.db.Exec(`INSERT INTO discord_summaries (date, sent_at) VALUES (?, ?)`, row.date, row.at.UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	if got := get(); !got.On || got.Time == nil || *got.Time != "07:45" || got.SentAt == nil || *got.SentAt != "2026-12-02T23:30:00Z" {
		t.Fatalf("after a summary %+v", got)
	}
}

func TestMorningSummaryReportsNewFilingsAndVerdictsOnce(t *testing.T) {
	t.Setenv("DART_API_KEY", "test-key") // made up; tests fetch nothing
	s, owner := summaryTestServer(t)
	setWatchlist(t, s.db, owner, "005930", "AAPL")
	fetched := seoulAt(t, "2026-12-03 08:00")
	addDisclosures(t, s.db, "005930", fetched,
		StockDisclosure{ID: "k1", Date: "2026-12-01", Kind: disclosureCurrent, Title: "older", URL: new("https://dart.test/1"), Source: "dart"},
		StockDisclosure{ID: "k2", Date: "2026-12-02", Kind: disclosureCurrent, Title: "단일판매·공급계약체결", URL: new("https://dart.test/2"), Source: "dart"},
		StockDisclosure{ID: "k3", Date: "2026-12-03", Kind: disclosureCurrent, Title: "today", Source: "dart"},
		StockDisclosure{ID: "dart:2026-12-02", Date: "2026-12-02", Kind: disclosureEarnings, Title: "projected", Estimated: true, Source: "dart"},
	)
	addDisclosures(t, s.db, "AAPL", fetched,
		// Accepted 06:00 in Seoul on 12-03: after the previous trading day's summary time.
		StockDisclosure{ID: "a1", Date: "2026-12-02", At: new("2026-12-02T21:00:00Z"), Kind: disclosureCurrent, Form: "8-K", Title: "*Results* [Q4](x)", Source: "edgar"},
		// 05:00 in Seoul on 12-02: before it.
		StockDisclosure{ID: "a0", Date: "2026-12-01", At: new("2026-12-01T20:00:00Z"), Kind: disclosureCurrent, Form: "4", Title: "stale", Source: "edgar"},
	)
	addThesis(t, s.db, owner, "005930", "삼성전자", thesisAchieved, 120000, "2027-01-29", "2026-12-02", 121000)
	// Decided long before the first summary: recorded as reported, never shown.
	addThesis(t, s.db, owner, "AAPL", "Apple", thesisExpired, 250, "2026-11-20", "2026-11-20", 230)
	addThesis(t, s.db, owner, "AAPL", "Apple", thesisOpen, 300, "2027-06-30", "", 0)
	other := addOtherOwnerThesis(t, s)

	p := &morningPosts{}
	r := newMorningRun(s, p)
	r.tick(context.Background(), seoulAt(t, "2026-12-03 08:30"))
	if len(p.sent) != 1 || len(p.sent[0].Embeds) != 3 {
		t.Fatalf("first summary = %+v", p.sent)
	}
	filings, verdicts := p.sent[0].Embeds[1], p.sent[0].Embeds[2]
	// Newest date first, the watchlist's order within a date.
	wantFilings := "**005930** 12/02 [단일판매·공급계약체결](https://dart.test/2)\n**AAPL** 12/02 8-K \\*Results\\* \\[Q4\\]\\(x\\)"
	if filings.Title != "새 공시 2건" || filings.Description != wantFilings {
		t.Fatalf("filings = %q %q", filings.Title, filings.Description)
	}
	if verdicts.Title != "가설 판정 1건" || verdicts.Description != "**삼성전자** 상승 목표 120,000원 — ✅ 12/02 종가 121,000원에 달성" {
		t.Fatalf("verdicts = %q %q", verdicts.Title, verdicts.Description)
	}
	// The scorecard counts every judged thesis of the owner, the unshown one too; no index closes are stored.
	if verdicts.Footer == nil || verdicts.Footer.Text != "누적 적중 1/2건 (50%) · 평균 +60515.0%" {
		t.Fatalf("verdicts footer = %+v", verdicts.Footer)
	}
	if strings.Contains(fmt.Sprint(p.sent[0]), other) {
		t.Fatal("another account's thesis was reported")
	}

	// The next day: today's filing of yesterday and a thesis decided since, nothing reported before.
	addThesis(t, s.db, owner, "AAPL", "Apple", thesisExpired, 260, "2026-12-03", "", 0)
	r.tick(context.Background(), seoulAt(t, "2026-12-04 08:30"))
	if len(p.sent) != 2 || len(p.sent[1].Embeds) != 3 {
		t.Fatalf("second summary = %+v", p.sent)
	}
	filings, verdicts = p.sent[1].Embeds[1], p.sent[1].Embeds[2]
	if filings.Description != "**005930** 12/03 today" {
		t.Fatalf("second filings = %q", filings.Description)
	}
	if verdicts.Description != "**Apple** 상승 목표 $260.00 — ⌛ 기한 2026-12-03까지 거래일 없이 만료" {
		t.Fatalf("second verdicts = %q", verdicts.Description)
	}
	if verdicts.Footer == nil || verdicts.Footer.Text != "누적 적중 1/3건 (33%) · 평균 +60515.0%" {
		t.Fatalf("second verdicts footer = %+v", verdicts.Footer)
	}
}

// addOtherOwnerThesis stores an achieved thesis of another account and returns its name.
func addOtherOwnerThesis(t *testing.T, s *Server) string {
	t.Helper()
	res, err := s.db.Exec(`INSERT INTO users (google_sub, email, created_at) VALUES ('sub-b', 'b@example.com', 0)`)
	if err != nil {
		t.Fatal(err)
	}
	uid, _ := res.LastInsertId()
	addThesis(t, s.db, uid, "TSLA", "Other account", thesisAchieved, 500, "2027-01-29", "2026-12-02", 510)
	return "Other account"
}

func TestMorningMessageStaysWithinDiscordLimits(t *testing.T) {
	m := morning{now: seoulAt(t, "2026-12-03 08:30"), summary: Summary{Items: []SummaryItem{}}}
	long := strings.Repeat("가", 300)
	price, rate, grade := 123456.0, -2.345, -1
	for i := range 20 {
		m.summary.Items = append(m.summary.Items, SummaryItem{Symbol: fmt.Sprintf("%06d", i), Name: long, Currency: "KRW", Price: &price, ChangeRate: &rate, Grade: &grade})
	}
	for i := range 200 {
		m.disclosures = append(m.disclosures, morningDisclosure{name: long, item: StockDisclosure{Date: "2026-12-02", Title: long, URL: new(fmt.Sprintf("https://dart.test/%d", i))}})
	}
	for range 100 {
		m.theses = append(m.theses, morningThesis{name: long, currency: "USD", direction: "down", status: thesisExpired, deadline: "2026-12-02", target: 1234.5})
	}
	msg := morningMessage(m, "")
	total := 0
	for _, e := range msg.Embeds {
		n := utf8.RuneCountInString(e.Description)
		if n > 4096 {
			t.Errorf("%s: %d characters", e.Title, n)
		}
		total += n + utf8.RuneCountInString(e.Title)
		if e.Footer != nil {
			total += utf8.RuneCountInString(e.Footer.Text)
		}
	}
	if total > 6000 {
		t.Fatalf("message = %d characters, Discord allows 6000", total)
	}
	if !strings.Contains(msg.Embeds[1].Description, "\n외 ") || !strings.HasSuffix(msg.Embeds[1].Description, "건") {
		t.Fatalf("cut filings do not say how many were left out: %q", msg.Embeds[1].Description[len(msg.Embeds[1].Description)-40:])
	}
	if !strings.Contains(msg.Embeds[0].Description, "🔻2.35% · 등급 −1") || !strings.Contains(msg.Embeds[0].Description, "123,456원") {
		t.Fatalf("item line = %q", strings.SplitN(msg.Embeds[0].Description, "\n", 2)[0])
	}
	if !strings.Contains(msg.Embeds[2].Description, "하락 목표 $1,234.50") {
		t.Fatalf("thesis line = %q", strings.SplitN(msg.Embeds[2].Description, "\n", 2)[0])
	}
}
