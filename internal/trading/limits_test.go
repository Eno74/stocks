package trading

import (
	"errors"
	"reflect"
	"testing"
)

func TestResolveLimits(t *testing.T) {
	caps := map[string]float64{LimitOrderAmountKRW: 500_000, LimitCooldownMin: 30, LimitDailyLoss: 0.02, "unknown": 1}
	saved := []Limit{
		{Key: LimitOrderAmountKRW, Value: 300_000},            // tighter: used
		{Key: LimitCooldownMin, Value: 10},                    // looser wait: ignored
		{Key: LimitDailyLoss, Value: 0.05},                    // looser: ignored
		{Key: LimitDrawdown, Value: 0.01},                     // no cap and no default: stays unset
		{Sleeve: "swing", Key: LimitOrderAmountKRW, Value: 1}, // a sleeve's row is not the account's
		{Key: "unknown", Value: 0},
	}
	want := Limits{LimitOrderAmountKRW: 300_000, LimitCooldownMin: 30, LimitDailyLoss: 0.02}
	if got := ResolveLimits(caps, nil, saved); !reflect.DeepEqual(got, want) {
		t.Fatalf("limits = %v, want %v", got, want)
	}
	saved[1].Value = 60 // a longer wait tightens
	if got := ResolveLimits(caps, nil, saved); got[LimitCooldownMin] != 60 {
		t.Fatalf("cooldown = %v, want 60", got[LimitCooldownMin])
	}
	if got := ResolveLimits(nil, nil, saved); len(got) != 0 {
		t.Fatalf("limits without caps or defaults = %v", got)
	}

	// The paper defaults fill the keys without a cap, and the owner's rows replace them either way; a cap
	// still only tightens.
	got := ResolveLimits(map[string]float64{LimitDailyLoss: 0.01}, PaperDefaults, []Limit{
		{Key: LimitDrawdown, Value: 0.12},  // looser than the default: used
		{Key: LimitDailyOrders, Value: 5},  // tighter than the default: used
		{Key: LimitDailyLoss, Value: 0.03}, // looser than the cap: ignored
	})
	if got[LimitCapitalKRW] != 5_000_000 || got[LimitOrderAmountKRW] != 500_000 || got[LimitDrawdown] != 0.12 ||
		got[LimitDailyOrders] != 5 || got[LimitDailyLoss] != 0.01 || got[LimitWindowCloseMin] != 15 || len(got) != len(PaperDefaults) {
		t.Fatalf("paper limits = %v", got)
	}
}

func TestSleeveLimits(t *testing.T) {
	account := Limits{LimitCapitalKRW: 5_000_000, LimitOrderAmountKRW: 500_000, LimitCooldownMin: 30, LimitDailyLoss: 0.02}
	saved := []Limit{
		{Sleeve: "swing", Key: LimitOrderAmountKRW, Value: 100_000}, // tighter: used
		{Sleeve: "swing", Key: LimitDailyLoss, Value: 0.05},         // looser than the account: ignored
		{Sleeve: "swing", Key: LimitCooldownMin, Value: 60},         // a longer wait tightens
		{Sleeve: "swing", Key: LimitDrawdown, Value: 0.01},          // the account has none: stays unset
		{Sleeve: "dca", Key: LimitOrderAmountKRW, Value: 1},         // another sleeve's
		{Key: LimitOrderAmountKRW, Value: 1},                        // the account's
	}
	want := Limits{LimitCapitalKRW: 750_000, LimitOrderAmountKRW: 100_000, LimitCooldownMin: 60, LimitDailyLoss: 0.02}
	if got := SleeveLimits(account, "swing", 0.15, 0, saved); !reflect.DeepEqual(got, want) {
		t.Fatalf("sleeve limits = %v, want %v", got, want)
	}
	if account[LimitCapitalKRW] != 5_000_000 {
		t.Fatalf("the account's limits changed: %v", account)
	}
}

func TestCheckLimit(t *testing.T) {
	caps := map[string]float64{LimitOrderAmountKRW: 500_000, LimitWindowOpenMin: 5, LimitMarketOrders: 0}
	defaults := map[string]float64{LimitOrderAmountKRW: 100_000, LimitDailyLoss: 0.02}
	for _, tc := range []struct {
		key   string
		value float64
		ok    bool
	}{
		{LimitOrderAmountKRW, 500_000, true},
		{LimitOrderAmountKRW, 100_000, true},
		{LimitOrderAmountKRW, 500_001, false}, // the cap wins over the default
		{LimitOrderAmountKRW, -1, false},
		{LimitWindowOpenMin, 10, true},
		{LimitWindowOpenMin, 4, false},
		{LimitMarketOrders, 1, false}, // the web cannot allow what the cap forbids
		{LimitDailyLoss, 0.05, true},  // a default moves either way
		{LimitDailyLoss, -0.01, false},
		{LimitDrawdown, 0.01, false}, // no cap or default
		{"unknown", 0, false},
	} {
		err := CheckLimit(tc.key, tc.value, caps, defaults)
		if (err == nil) != tc.ok || err != nil && !errors.Is(err, ErrLimit) {
			t.Errorf("%s %v: err = %v, want ok %v", tc.key, tc.value, err, tc.ok)
		}
	}
}
