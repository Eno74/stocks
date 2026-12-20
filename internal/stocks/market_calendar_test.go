package stocks

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"stocks/internal/shared"
)

func TestGetMarketCalendar(t *testing.T) {
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "t.db"))
	enableStocks(t, s)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stocks/market-calendar", nil))
	var got MarketCalendar
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.Markets) != 2 ||
		got.Markets[0].Market != "KR" || got.Markets[1].Market != "US" {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body)
	}
}

// The calendar answer lists the closed weekdays and the days of special hours the order sessions use,
// through the built-in table's last year or the fetched calendar when it reaches further.
func TestMarketCalendarAnswer(t *testing.T) {
	t.Cleanup(func() { shared.SetFetched("KR", shared.Fetched{}) })
	kr := marketCalendar("KR", time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC))
	if kr.From != "2026-10-20" || kr.To != "2027-12-31" || kr.Source != nil || kr.FetchedAt != nil {
		t.Errorf("KR %s..%s source %v at %v", kr.From, kr.To, kr.Source, kr.FetchedAt)
	}
	for _, d := range []string{"2026-12-25", "2026-12-31", "2027-05-03", "2027-07-19", "2027-12-27", "2027-12-31"} {
		if !slices.Contains(kr.Closed, d) {
			t.Errorf("KR %s is not closed", d)
		}
	}
	for _, want := range []MarketSpecialHour{{"2026-11-19", "10:00", "16:30"}, {"2027-01-04", "10:00", "15:30"}, {"2027-11-18", "10:00", "16:30"}} {
		if !slices.Contains(kr.Hours, want) {
			t.Errorf("KR lacks %+v: %+v", want, kr.Hours)
		}
	}
	us := marketCalendar("US", time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC))
	if us.From != "2026-10-19" || !slices.Contains(us.Closed, "2027-12-24") || slices.Contains(us.Closed, "2027-12-31") ||
		!slices.Contains(us.Hours, MarketSpecialHour{"2027-11-26", "09:30", "13:00"}) {
		t.Errorf("US %+v", us)
	}

	at := time.Date(2027, 12, 20, 3, 0, 0, 0, time.UTC)
	shared.SetFetched("KR", shared.Fetched{Source: "toss", At: at, Days: map[string]shared.Day{
		"2027-12-28": {},
		"2028-01-03": {Open: true, Hours: shared.Hours{Open: 10 * 60, Close: 15*60 + 30}},
		"2028-01-04": {Open: true, Hours: shared.KRXHours},
	}})
	kr = marketCalendar("KR", at)
	if kr.To != "2028-01-04" || kr.Source == nil || *kr.Source != "toss" || kr.FetchedAt == nil || *kr.FetchedAt != "2027-12-20T03:00:00Z" ||
		!slices.Contains(kr.Closed, "2027-12-28") || !slices.Contains(kr.Hours, MarketSpecialHour{"2028-01-03", "10:00", "15:30"}) {
		t.Errorf("KR with a fetched calendar %+v", kr)
	}
}
