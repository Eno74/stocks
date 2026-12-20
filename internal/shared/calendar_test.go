package shared

import (
	"testing"
	"time"
)

func TestMarketDay(t *testing.T) {
	t.Cleanup(func() { SetFetched("KR", Fetched{}); SetFetched("US", Fetched{}) })
	regular, exam := Day{Open: true, Hours: KRXHours}, Day{Open: true, Hours: Hours{10 * 60, 16*60 + 30}}
	SetFetched("KR", Fetched{Source: "toss", At: time.Now(), Days: map[string]Day{
		"2026-12-21": {},                                              // a closure the table does not have
		"2026-12-25": regular,                                         // a table holiday the source has open
		"2027-11-18": regular,                                         // the exam day at regular hours
		"2027-01-04": {Open: true, Hours: Hours{10*60 + 30, 15 * 60}}, // stricter than the table both ways
		"2028-03-02": regular,                                         // a year the table lacks
	}})
	for _, tc := range []struct {
		name, market, date string
		want               Day
		known              bool
	}{
		{"table day", "KR", "2026-12-22", regular, true},
		{"table holiday", "KR", "2026-12-31", Day{}, true},
		{"table exam day 2027", "KR", "2027-11-17", regular, true},
		{"fetched closure wins", "KR", "2026-12-21", Day{}, true},
		{"table closure wins", "KR", "2026-12-25", Day{}, true},
		{"later open and earlier close", "KR", "2027-11-18", Day{Open: true, Hours: Hours{10 * 60, 15*60 + 30}}, true},
		{"stricter both ways", "KR", "2027-01-04", Day{Open: true, Hours: Hours{10*60 + 30, 15 * 60}}, true},
		{"fetched beyond the table", "KR", "2028-03-02", regular, true},
		{"neither covers", "KR", "2028-03-03", Day{}, false},
		{"weekend", "KR", "2028-03-04", Day{}, true},
		{"NYSE early close", "US", "2027-11-26", Day{Open: true, Hours: Hours{9*60 + 30, 13 * 60}}, true},
		{"NYSE Juneteenth observed", "US", "2027-06-18", Day{}, true},
		{"unknown market", "JP", "2026-12-22", Day{}, false},
	} {
		loc := MarketLocation(tc.market)
		if loc == nil {
			loc = time.UTC
		}
		d, err := time.ParseInLocation(DateLayout, tc.date, loc)
		if err != nil {
			t.Fatal(err)
		}
		if got, known := MarketDay(tc.market, d.Add(12*time.Hour)); got != tc.want || known != tc.known {
			t.Errorf("%s: %+v known %v, want %+v known %v", tc.name, got, known, tc.want, tc.known)
		}
	}
	// The Seoul date decides: 16:00 UTC on 2027-11-17 is the exam day in Seoul.
	if day, _ := MarketDay("KR", time.Date(2027, 11, 17, 16, 0, 0, 0, time.UTC)); day != (Day{Open: true, Hours: Hours{10 * 60, 15*60 + 30}}) {
		t.Errorf("exam day by a UTC time = %+v", day)
	}
	SetFetched("KR", Fetched{})
	if _, ok := FetchedOf("KR"); ok {
		t.Error("a calendar without days is kept")
	}
	if day, _ := MarketDay("KR", time.Date(2027, 11, 18, 12, 0, 0, 0, Seoul)); day != exam {
		t.Errorf("exam day from the table alone = %+v", day)
	}
}
