package trading

import (
	"testing"
	"time"

	"stocks/internal/shared"
)

// resting is a strategy that holds still for its reason, leaving leftover won.
type resting struct {
	rest     string
	leftover float64
}

func (resting) Name() string      { return "resting" }
func (resting) Version() int      { return 1 }
func (resting) Symbols() []string { return nil }
func (s resting) Decide(Snapshot) Decision {
	return Decision{Rest: s.rest, Leftover: s.leftover}
}

// The status shows each sleeve's latest decision: the order a closed window holds, with when the
// window opens, until the order goes out; and a resting sleeve's reason as its strategy logs it.
func TestAPIStatusShowsTheOutlook(t *testing.T) {
	rest := "1 of 1 candidates lack a fresh earnings report"
	a := newAPIRig(t, nil, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)},
		Sleeve{ID: "drift", Weight: 0.05, Strategy: resting{rest: rest, leftover: 12_000}}, Sleeve{ID: "cash", Weight: 0.1})
	if st := a.statusOf(); st.Outlook != nil || st.TrialOutlook != nil {
		t.Fatalf("outlook before a decision = %+v", st.Outlook)
	}

	a.at("2026-12-21 08:00:00")
	a.quote("A000001", 10_000, time.Second)
	a.tick()
	a.resume()
	a.at("2026-12-21 08:01:00")
	a.quote("A000001", 10_000, time.Second)
	a.tick()
	o := a.statusOf().Outlook
	opens := *stamp(at(t, shared.Seoul, "2026-12-21 09:05:00"))
	if o == nil || o.At != *stamp(a.clock) || o.Halt != HaltActive || len(o.Sleeves) != 2 {
		t.Fatalf("outlook = %+v", o)
	}
	core, drift := o.Sleeves[0], o.Sleeves[1]
	if core.ID != "core" || core.Strategy != "fixed" || core.Rest != "" || len(core.Orders) != 1 {
		t.Fatalf("core = %+v", core)
	}
	if p := core.Orders[0]; p.Symbol != "A000001" || p.Market != "KR" || p.Side != SideBuy || p.Shares != 20 ||
		p.Skip != skipWindow || p.At == nil || *p.At != opens {
		t.Fatalf("held by the window = %+v", p)
	}
	if drift.ID != "drift" || drift.Rest != rest || drift.Leftover != 12_000 || len(drift.Orders) != 0 || drift.Due != nil {
		t.Fatalf("drift = %+v", drift)
	}

	// The window opens: the order goes out and is no longer pending.
	a.at("2026-12-21 09:06:00")
	a.quote("A000001", 10_000, time.Second)
	a.tick()
	if in := a.intents(); len(in) != 1 || in[0].Quantity != 20 {
		t.Fatalf("intents = %+v", in)
	}
	if o := a.statusOf().Outlook; len(o.Sleeves[0].Orders) != 0 {
		t.Fatalf("pending after the order went out = %+v", o.Sleeves[0].Orders)
	}

	// Filled, the target is met: nothing pending, also after the close.
	a.at("2026-12-21 09:07:00")
	a.quote("A000001", 9_990, time.Second)
	a.tick()
	a.at("2026-12-21 18:00:00")
	a.quote("A000001", 9_990, time.Second)
	a.tick()
	if o := a.statusOf().Outlook; len(o.Sleeves[0].Orders) != 0 {
		t.Fatalf("pending at the target = %+v", o.Sleeves[0].Orders)
	}
}

func TestAccumulateDue(t *testing.T) {
	start, _ := parseYearMonth("2027-01")
	a := Accumulate{Symbol: "A000001", Day: 31, Months: 3, Start: start}
	for _, tc := range []struct{ now, want string }{
		{"2026-12-30 10:00:00", "2027-01-31 00:00:00"},
		{"2027-01-31 00:00:00", "2027-02-28 00:00:00"},
		{"2027-02-28 09:00:00", "2027-03-31 00:00:00"},
		{"2027-03-31 09:00:00", ""},
	} {
		got := a.due(Snapshot{Now: at(t, shared.Seoul, tc.now)})
		if tc.want == "" {
			if !got.IsZero() {
				t.Errorf("due at %s = %v, want none", tc.now, got)
			}
			continue
		}
		if want := at(t, shared.Seoul, tc.want); !got.Equal(want) {
			t.Errorf("due at %s = %v, want %v", tc.now, got, want)
		}
	}
	// Without a start of its own, the first installment is due when the engine first ran.
	started := at(t, shared.Seoul, "2027-01-15 10:00:00")
	b := Accumulate{Symbol: "A000001", Day: 1, Months: 12}
	if got := b.due(Snapshot{Now: started.Add(-time.Hour), Started: started}); !got.Equal(started) {
		t.Errorf("due before the start = %v", got)
	}
	if got := b.due(Snapshot{Now: started}); !got.IsZero() {
		t.Errorf("due without a start = %v", got)
	}
}
