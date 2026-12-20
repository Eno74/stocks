package trading

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"stocks/internal/brokerapi/toss"
	"stocks/internal/shared"
	"stocks/internal/store"
)

// TossCalendarDay has a day's regular session in market minutes, KRX up to the end of its closing
// auction, and tells a closed day from one it could not read.
func TestTossCalendarDay(t *testing.T) {
	answers := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/token" {
			fmt.Fprint(w, `{"access_token":"made-up","expires_in":3600}`)
			return
		}
		answer, ok := answers[r.URL.Path+"?"+r.URL.RawQuery]
		if !ok {
			http.Error(w, `{"error":{"code":"internal-error"}}`, http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, answer)
	}))
	t.Cleanup(srv.Close)
	read := TossCalendarDay(toss.New("made-up-id", "made-up-secret", srv.URL).Market())
	kr := func(date, regular string) string {
		return `{"result":{"today":{"date":"` + date + `","integrated":` + regular + `}}}`
	}
	answers["/api/v1/market-calendar/KR?date=2027-11-18"] = kr("2027-11-18", `{"regularMarket":{"startTime":"2027-11-18T10:00:00+09:00",
		"singlePriceAuctionStartTime":"2027-11-18T16:20:00+09:00","endTime":"2027-11-18T16:30:00+09:00"}}`)
	answers["/api/v1/market-calendar/KR?date=2027-11-19"] = kr("2027-11-19", `{"regularMarket":{"startTime":"2027-11-19T09:00:30+09:00",
		"singlePriceAuctionStartTime":"2027-11-19T15:20:00+09:00","endTime":"2027-11-19T20:00:00+09:00"}}`)
	answers["/api/v1/market-calendar/KR?date=2027-12-27"] = kr("2027-12-27", `null`)
	answers["/api/v1/market-calendar/KR?date=2027-12-28"] = kr("2027-12-28", `{"regularMarket":{"startTime":"2027-12-28T09:00:00+09:00",
		"singlePriceAuctionStartTime":null,"endTime":"2027-12-28T15:20:00+09:00"}}`)
	answers["/api/v1/market-calendar/KR?date=2027-12-29"] = kr("2027-12-28", `null`)
	answers["/api/v1/market-calendar/US?date=2027-11-26"] = `{"result":{"today":{"date":"2027-11-26","dayMarket":null,"preMarket":null,
		"regularMarket":{"startTime":"2027-11-26T23:30:00+09:00","endTime":"2027-11-27T03:00:00+09:00"},"afterMarket":null}}}`
	answers["/api/v1/market-calendar/US?date=2027-11-25"] = `{"result":{"today":{"date":"2027-11-25","dayMarket":null,"preMarket":null,
		"regularMarket":null,"afterMarket":null}}}`
	answers["/api/v1/market-calendar/US?date=2027-11-24"] = `{"result":{"today":{"date":"2027-11-24",
		"regularMarket":{"startTime":"2027-11-25T23:30:00+09:00","endTime":"2027-11-26T06:00:00+09:00"}}}}`
	ctx := context.Background()
	for _, tc := range []struct {
		name, market, date string
		want               shared.Day
	}{
		{"exam day", "KR", "2027-11-18", shared.Day{Open: true, Hours: shared.Hours{Open: 10 * 60, Close: 16*60 + 30}}},
		// The KRX close is the auction's end, not the integrated session's; seconds round the open up.
		{"NXT runs later", "KR", "2027-11-19", shared.Day{Open: true, Hours: shared.Hours{Open: 9*60 + 1, Close: 15*60 + 30}}},
		{"holiday", "KR", "2027-12-27", shared.Day{}},
		{"only NXT trades", "KR", "2027-12-28", shared.Day{}},
		{"early close", "US", "2027-11-26", shared.Day{Open: true, Hours: shared.Hours{Open: 9*60 + 30, Close: 13 * 60}}},
		{"US holiday", "US", "2027-11-25", shared.Day{}},
	} {
		if got, err := read(ctx, tc.market, tc.date); err != nil || got != tc.want {
			t.Errorf("%s: %+v, %v; want %+v", tc.name, got, err, tc.want)
		}
	}
	for _, tc := range []struct{ name, market, date string }{
		{"another date's answer", "KR", "2027-12-29"},
		{"a session on another date", "US", "2027-11-24"},
		{"no answer", "KR", "2027-12-30"},
		{"unknown market", "JP", "2027-12-30"},
	} {
		if got, err := read(ctx, tc.market, tc.date); err == nil {
			t.Errorf("%s: %+v without an error", tc.name, got)
		}
	}
}

// calendarRig is a refresher of a made-up broker calendar that answers the built-in tables except for
// the days set in differ, fails on the days in fail, and answers a day of a year the tables lack with
// unlisted (fails without one).
type calendarRig struct {
	t        *testing.T
	c        *CalendarRefresher
	alerts   *Alerts
	differ   map[string]shared.Day // by market and date, "KR 2027-11-18"
	fail     map[string]bool
	unlisted *shared.Day
	reads    int
}

func newCalendarRig(t *testing.T) *calendarRig {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	t.Cleanup(func() {
		for _, m := range calendarMarkets {
			shared.SetFetched(m, shared.Fetched{})
		}
	})
	r := &calendarRig{t: t, alerts: NewAlerts(func(context.Context, []byte) error { return nil }, ""),
		differ: map[string]shared.Day{}, fail: map[string]bool{}}
	r.c = NewCalendarRefresher(db, r.read, CalendarSourceToss, r.alerts)
	r.c.pace = 0
	return r
}

func (r *calendarRig) read(_ context.Context, market, date string) (shared.Day, error) {
	r.reads++
	key := market + " " + date
	if r.fail[key] {
		return shared.Day{}, errors.New("made-up failure")
	}
	if d, ok := r.differ[key]; ok {
		return d, nil
	}
	d, _ := time.ParseInLocation(shared.DateLayout, date, shared.MarketLocation(market))
	day, listed := shared.TableDay(market, d)
	switch {
	case listed:
		return day, nil
	case r.unlisted != nil:
		return *r.unlisted, nil
	}
	return shared.Day{}, errors.New("made-up calendar without the year")
}

func TestCalendarRefresher(t *testing.T) {
	r := newCalendarRig(t)
	ctx := context.Background()
	now := at(t, shared.Seoul, "2027-11-01 07:00:00")
	r.differ["KR 2027-11-18"] = shared.Day{Open: true, Hours: shared.KRXHours}
	r.differ["US 2027-11-23"] = shared.Day{}
	r.fail["US 2027-11-10"] = true

	if r.c.Refresh(ctx, now) {
		t.Fatal("a refresh with a failed read reports no problem")
	}
	// 2027-11-01..12-15: 33 weekdays in Seoul, and in New York from its 2027-10-31 (a Sunday).
	if r.reads != 33+32 {
		t.Errorf("%d reads", r.reads)
	}
	got := drain(r.alerts)
	if len(got) != 2 || !strings.HasPrefix(got[0], "휴장일 표 불일치: ") || !strings.HasPrefix(got[1], "휴장일 표 갱신 실패: ") {
		t.Fatalf("alerts %q", got)
	}
	for _, want := range []string{"KR 2027-11-18: toss 09:00–15:30, 내장 표 10:00–16:30 → 10:00–15:30", "US 2027-11-23: toss 휴장, 내장 표 09:30–16:00 → 휴장"} {
		if !strings.Contains(got[0], want) {
			t.Errorf("disagreement alert %q lacks %q", got[0], want)
		}
	}
	for _, want := range []string{"US 1일을 읽지 못했습니다.", "US 다음 30일 가운데 평일 1일은 받은 표가 없어 내장 표로만 판단합니다."} {
		if !strings.Contains(got[1], want) {
			t.Errorf("failure alert %q lacks %q", got[1], want)
		}
	}
	// The stricter answer holds where they differ; the table answers the day that failed.
	if s, ok := OrderSession("KR", at(t, shared.Seoul, "2027-11-18 12:00:00")); !ok ||
		s.Open.In(shared.Seoul).Format("15:04") != "10:00" || s.Close.In(shared.Seoul).Format("15:04") != "15:20" {
		t.Errorf("exam day session %v, %v", s, ok)
	}
	if _, ok := OrderSession("US", at(t, shared.NewYork, "2027-11-23 12:00:00")); ok {
		t.Error("a day the broker closes is open")
	}
	if _, ok := OrderSession("US", at(t, shared.NewYork, "2027-11-10 12:00:00")); !ok {
		t.Error("the table does not answer a day the broker did not")
	}
	if f, ok := shared.FetchedOf("KR"); !ok || f.Source != CalendarSourceToss || !f.At.Equal(now.Truncate(time.Millisecond)) {
		t.Errorf("fetched KR %+v, %v", f, ok)
	}
	var rows, open int
	if err := r.c.db.QueryRow(`SELECT count(*), count(*) FILTER (WHERE open = 1) FROM market_calendar WHERE source = 'toss' AND fetched_at = ?`,
		now.UnixMilli()).Scan(&rows, &open); err != nil || rows != 33+31 || open != 33+31-2 {
		t.Errorf("stored %d rows, %d open: %v", rows, open, err) // closed: US 11-23 (made up) and 11-25
	}

	// A clean refresh says so once; a disagreement already told is not told again.
	delete(r.fail, "US 2027-11-10")
	if !r.c.Refresh(ctx, now.Add(time.Hour)) {
		t.Fatal("a clean refresh reports a problem")
	}
	if got := drain(r.alerts); !slices.Equal(got, []string{"휴장일 표 갱신 복구: 증권사 장 운영 캘린더를 다시 받았습니다."}) {
		t.Fatalf("alerts %q", got)
	}
	if !r.c.Refresh(ctx, now.Add(2*time.Hour)) || len(drain(r.alerts)) != 0 {
		t.Fatal("a second clean refresh alerts")
	}

	// A restart loads the stored days; after a week without a refresh they are too old to use.
	fresh := NewCalendarRefresher(r.c.db, r.read, CalendarSourceToss, nil)
	if last, err := fresh.Load(ctx, now.Add(3*time.Hour)); err != nil || !last.Equal(now.Add(2*time.Hour).Truncate(time.Millisecond)) {
		t.Fatalf("load: %v, %v", last, err)
	}
	if _, ok := OrderSession("US", at(t, shared.NewYork, "2027-11-23 12:00:00")); ok {
		t.Error("the stored closure is not used after a restart")
	}
	if _, err := fresh.Load(ctx, now.Add(2*time.Hour+calendarFresh+time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, ok := shared.FetchedOf("US"); ok {
		t.Error("a calendar older than a week is used")
	}
	if _, ok := OrderSession("US", at(t, shared.NewYork, "2027-11-23 12:00:00")); !ok {
		t.Error("the table does not answer once the stored days are old")
	}
}

// With no answer from the broker the tables answer alone: a year they list trades on, a year they
// lack stays closed, and the owner is told once.
func TestCalendarRefresherFallsBackToTheTables(t *testing.T) {
	r := newCalendarRig(t)
	r.c.read = func(context.Context, string, string) (shared.Day, error) {
		return shared.Day{}, errors.New("made-up failure")
	}
	now := at(t, shared.Seoul, "2027-12-20 07:00:00")
	if r.c.Refresh(context.Background(), now) {
		t.Fatal("a refresh without answers reports no problem")
	}
	got := drain(r.alerts)
	if len(got) != 1 || !strings.Contains(got[0], "KR 다음 30일 가운데 평일 22일은 받은 표가 없어") {
		t.Fatalf("alerts %q", got)
	}
	if r.c.Refresh(context.Background(), now.Add(time.Hour)) || len(drain(r.alerts)) != 0 {
		t.Fatal("a failure is told twice")
	}
	if _, ok := OrderSession("KR", at(t, shared.Seoul, "2027-12-28 12:00:00")); !ok {
		t.Error("a table trading day is closed")
	}
	if _, ok := OrderSession("KR", at(t, shared.Seoul, "2028-01-05 12:00:00")); ok {
		t.Error("a day of a year without a table is open")
	}

	// Once the broker answers, a year the table lacks trades on its answer.
	r.c.read = r.read
	r.unlisted = &shared.Day{Open: true, Hours: shared.KRXHours}
	r.differ["KR 2028-01-03"] = shared.Day{Open: true, Hours: shared.Hours{Open: 10 * 60, Close: 15*60 + 30}}
	if !r.c.Refresh(context.Background(), now.Add(2*time.Hour)) {
		t.Fatal("a refresh with every answer reports a problem")
	}
	if got := drain(r.alerts); len(got) != 1 || !strings.HasPrefix(got[0], "휴장일 표 갱신 복구") {
		t.Fatalf("alerts %q", got)
	}
	if s, ok := OrderSession("KR", at(t, shared.Seoul, "2028-01-03 12:00:00")); !ok || s.Open.In(shared.Seoul).Format("15:04") != "10:00" {
		t.Errorf("the first session of 2028: %v, %v", s, ok)
	}
}
