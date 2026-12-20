package trading

import (
	"errors"
	"reflect"
	"testing"
)

func TestResolveLimits(t *testing.T) {
	caps := map[string]float64{LimitOrderAmountKRW: 500_000, LimitCooldownMin: 30, LimitDailyLoss: 0.02, "unknown": 1}
	saved := []Limit{
		{Key: LimitOrderAmountKRW, Value: 300_000}, // tighter: used
		{Key: LimitCooldownMin, Value: 10},         // looser wait: ignored
		{Key: LimitDailyLoss, Value: 0.05},         // looser: ignored
		{Key: LimitDrawdown, Value: 0.01},          // no cap: stays unset
		{Key: "unknown", Value: 0},
	}
	want := Limits{LimitOrderAmountKRW: 300_000, LimitCooldownMin: 30, LimitDailyLoss: 0.02}
	if got := ResolveLimits(caps, saved); !reflect.DeepEqual(got, want) {
		t.Fatalf("limits = %v, want %v", got, want)
	}
	saved[1].Value = 60 // a longer wait tightens
	if got := ResolveLimits(caps, saved); got[LimitCooldownMin] != 60 {
		t.Fatalf("cooldown = %v, want 60", got[LimitCooldownMin])
	}
	if got := ResolveLimits(nil, saved); len(got) != 0 {
		t.Fatalf("limits without caps = %v", got)
	}
}

func TestCheckLimit(t *testing.T) {
	caps := map[string]float64{LimitOrderAmountKRW: 500_000, LimitWindowOpenMin: 5, LimitMarketOrders: 0}
	for _, tc := range []struct {
		key   string
		value float64
		ok    bool
	}{
		{LimitOrderAmountKRW, 500_000, true},
		{LimitOrderAmountKRW, 100_000, true},
		{LimitOrderAmountKRW, 500_001, false},
		{LimitOrderAmountKRW, -1, false},
		{LimitWindowOpenMin, 10, true},
		{LimitWindowOpenMin, 4, false},
		{LimitMarketOrders, 1, false}, // the web cannot allow what the cap forbids
		{LimitDrawdown, 0.01, false},  // no cap
		{"unknown", 0, false},
	} {
		err := CheckLimit(tc.key, tc.value, caps)
		if (err == nil) != tc.ok || err != nil && !errors.Is(err, ErrLimit) {
			t.Errorf("%s %v: err = %v, want ok %v", tc.key, tc.value, err, tc.ok)
		}
	}
}
