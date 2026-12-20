package trading

import (
	"testing"
	"time"

	"stocks/internal/shared"
)

func TestOrderSession(t *testing.T) {
	for _, tc := range []struct {
		name, market, at string // at in the market's own zone
		open, close      string // "" when closed
	}{
		{"KRX day", "KR", "2026-12-21 08:00", "09:00", "15:20"},
		{"KRX exam day", "KR", "2026-11-19 12:00", "10:00", "16:20"},
		{"KRX first session of 2027", "KR", "2027-01-04 12:00", "10:00", "15:20"},
		{"KRX exam day 2027", "KR", "2027-11-18 12:00", "10:00", "16:20"},
		{"KRX Labor Day substitute 2027", "KR", "2027-05-03 12:00", "", ""},
		{"KRX holiday", "KR", "2026-12-25 12:00", "", ""},
		{"KRX year-end closure", "KR", "2026-12-31 12:00", "", ""},
		{"KRX Saturday", "KR", "2026-12-26 12:00", "", ""},
		{"KRX year without a list", "KR", "2028-03-02 12:00", "", ""},
		{"NYSE day", "US", "2026-12-21 08:00", "09:30", "16:00"},
		{"NYSE early close", "US", "2026-11-27 12:00", "09:30", "13:00"},
		{"NYSE Christmas Eve 2026", "US", "2026-12-24 12:00", "09:30", "13:00"},
		{"NYSE Christmas Eve 2027 holiday", "US", "2027-12-24 12:00", "", ""},
		{"NYSE after the DST switch", "US", "2027-03-15 12:00", "09:30", "16:00"},
		{"NYSE year without a list", "US", "2028-03-02 12:00", "", ""},
		{"unknown market", "JP", "2026-12-21 12:00", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loc := shared.Seoul
			if tc.market != "KR" {
				loc = shared.NewYork
			}
			at, err := time.ParseInLocation("2006-01-02 15:04", tc.at, loc)
			if err != nil {
				t.Fatal(err)
			}
			s, ok := OrderSession(tc.market, at)
			if tc.open == "" {
				if ok {
					t.Fatalf("open %v", s)
				}
				return
			}
			day := at.Format(shared.DateLayout)
			if !ok || s.Open.In(loc).Format("2006-01-02 15:04") != day+" "+tc.open || s.Close.In(loc).Format("2006-01-02 15:04") != day+" "+tc.close {
				t.Fatalf("session %v–%v ok %v, want %s–%s", s.Open.In(loc), s.Close.In(loc), ok, tc.open, tc.close)
			}
		})
	}
	// The market's own date decides: 2026-12-24 23:30 UTC is Christmas morning in Seoul.
	if _, ok := OrderSession("KR", time.Date(2026, 12, 24, 23, 30, 0, 0, time.UTC)); ok {
		t.Error("Christmas in Seoul has a session")
	}
	// 14:30 UTC on 2027-03-15 is 10:30 in New York (EDT), inside the session.
	if s, ok := OrderSession("US", time.Date(2027, 3, 15, 14, 30, 0, 0, time.UTC)); !ok || !s.Open.Equal(time.Date(2027, 3, 15, 13, 30, 0, 0, time.UTC)) {
		t.Errorf("EDT session %v, %v", s, ok)
	}
}

func TestOrderWindow(t *testing.T) {
	at := time.Date(2026, 12, 21, 12, 0, 0, 0, shared.Seoul)
	for _, tc := range []struct {
		name        string
		lim         Limits
		open, close string
	}{
		{"margins", Limits{LimitWindowOpenMin: 5, LimitWindowCloseMin: 5}, "09:05", "15:15"},
		{"zero margins", Limits{LimitWindowOpenMin: 0, LimitWindowCloseMin: 0}, "09:00", "15:20"},
		{"unset open margin", Limits{LimitWindowCloseMin: 5}, "", ""},
		{"unset close margin", Limits{LimitWindowOpenMin: 5}, "", ""},
		{"margins leave nothing", Limits{LimitWindowOpenMin: 200, LimitWindowCloseMin: 180}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, ok := OrderWindow("KR", at, tc.lim)
			if tc.open == "" {
				if ok {
					t.Fatalf("open %v", s)
				}
				return
			}
			if !ok || s.Open.In(shared.Seoul).Format("15:04") != tc.open || s.Close.In(shared.Seoul).Format("15:04") != tc.close {
				t.Fatalf("window %v–%v ok %v, want %s–%s", s.Open, s.Close, ok, tc.open, tc.close)
			}
		})
	}
}
