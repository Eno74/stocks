package trading

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

var (
	webActor     = Actor{Kind: ActorWeb, UserID: 3, Session: IdentityRef("owner@example.com")}
	autoActor    = Actor{Kind: ActorAuto}
	discordActor = Actor{Kind: ActorDiscord}
)

func TestNextHalt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		from   Halt
		req    HaltRequest
		to     Halt
		action AuditAction // "" for no change
		denied bool
	}{
		{"web halts", HaltActive, HaltRequest{Actor: webActor, To: HaltHalted}, HaltHalted, AuditHalt, false},
		{"web reduces", HaltActive, HaltRequest{Actor: webActor, To: HaltReducing}, HaltReducing, AuditReduce, false},
		{"auto reduces", HaltActive, HaltRequest{Actor: autoActor, To: TriggerDailyLoss.Halt()}, HaltReducing, AuditReduce, false},
		{"auto halts from reducing", HaltReducing, HaltRequest{Actor: autoActor, To: TriggerDrawdown.Halt()}, HaltHalted, AuditHalt, false},
		{"auto never loosens", HaltHalted, HaltRequest{Actor: autoActor, To: HaltReducing, Reconciled: true}, HaltHalted, "", true},
		{"same state is no change", HaltReducing, HaltRequest{Actor: autoActor, To: HaltReducing}, HaltReducing, "", false},
		{"discord halts", HaltActive, HaltRequest{Actor: discordActor, To: HaltHalted}, HaltHalted, AuditHalt, false},
		{"discord cannot reduce", HaltActive, HaltRequest{Actor: discordActor, To: HaltReducing}, HaltActive, "", true},
		{"discord cannot resume", HaltHalted, HaltRequest{Actor: discordActor, To: HaltActive, Confirmed: true, Reconciled: true}, HaltHalted, "", true},
		{"web resumes", HaltHalted, HaltRequest{Actor: webActor, To: HaltActive, Confirmed: true, Reconciled: true}, HaltActive, AuditResume, false},
		{"web resumes to reducing", HaltHalted, HaltRequest{Actor: webActor, To: HaltReducing, Confirmed: true, Reconciled: true}, HaltReducing, AuditResume, false},
		{"resume needs the owner's confirmation", HaltReducing, HaltRequest{Actor: webActor, To: HaltActive, Reconciled: true}, HaltReducing, "", true},
		{"resume needs a reconciliation", HaltHalted, HaltRequest{Actor: webActor, To: HaltActive, Confirmed: true}, HaltHalted, "", true},
		{"unknown target", HaltActive, HaltRequest{Actor: webActor, To: "paused"}, HaltActive, "", true},
		{"unknown actor", HaltActive, HaltRequest{Actor: Actor{Kind: "cron"}, To: HaltHalted}, HaltActive, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			to, action, err := NextHalt(tc.from, tc.req)
			if to != tc.to || action != tc.action || (err != nil) != tc.denied || err != nil && !errors.Is(err, ErrHalt) {
				t.Fatalf("got %s %q %v, want %s %q denied %v", to, action, err, tc.to, tc.action, tc.denied)
			}
		})
	}
}

func TestHaltTriggers(t *testing.T) {
	for trigger, want := range map[HaltTrigger]Halt{
		TriggerDailyLoss: HaltReducing, TriggerDailyOrders: HaltReducing, TriggerStaleQuotes: HaltReducing,
		TriggerDrawdown: HaltHalted, TriggerMismatch: HaltHalted, TriggerUnknownOrder: HaltHalted,
		TriggerBrokerErrors: HaltHalted, TriggerTokenRevoked: HaltHalted, TriggerClockSkew: HaltHalted,
		TriggerFeedDown: HaltHalted, TriggerQuoteStall: HaltHalted, TriggerPriceJump: HaltHalted, TriggerBadPrice: HaltHalted,
		TriggerNoFX: HaltHalted, TriggerDailyStale: HaltHalted, TriggerKRBreaker: HaltHalted, TriggerUSBreaker: HaltHalted,
	} {
		if got := trigger.Halt(); got != want {
			t.Errorf("%s calls for %s, want %s", trigger, got, want)
		}
	}
	for _, tc := range []struct {
		halt             Halt
		buy, sell, short bool
	}{
		{HaltActive, true, true, false},
		{HaltReducing, false, true, false},
		{HaltHalted, false, false, false},
	} {
		if tc.halt.Allows(SideBuy) != tc.buy || tc.halt.Allows(SideSell) != tc.sell || tc.halt.Allows("short") != tc.short {
			t.Errorf("%s allows buy %v sell %v", tc.halt, tc.halt.Allows(SideBuy), tc.halt.Allows(SideSell))
		}
	}
}

func TestStartupHalt(t *testing.T) {
	for _, tc := range []struct {
		saved      Halt
		reconciled bool
		want       Halt
	}{
		{HaltActive, false, HaltHalted},
		{HaltActive, true, HaltActive},
		{HaltReducing, true, HaltReducing},
		{HaltHalted, true, HaltHalted},
		{"", true, HaltHalted},
	} {
		if got := StartupHalt(tc.saved, tc.reconciled); got != tc.want {
			t.Errorf("StartupHalt(%q, %v) = %s, want %s", tc.saved, tc.reconciled, got, tc.want)
		}
	}
}

func TestApplyHalt(t *testing.T) {
	ctx := context.Background()
	l, _ := newLedger(t)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	if err := l.SetState(ctx, State{Mode: ModePaper, Halt: HaltActive}, webActor, AuditResume, at(0)); err != nil {
		t.Fatal(err)
	}

	st, changed, err := l.ApplyHalt(ctx, HaltRequest{Actor: autoActor, To: TriggerDailyLoss.Halt(), Reason: string(TriggerDailyLoss)}, at(1))
	if err != nil || !changed || st.Halt != HaltReducing || st.Mode != ModePaper || st.Reason != "daily_loss" {
		t.Fatalf("auto reduce = %+v %v %v", st, changed, err)
	}
	// The same trigger again changes nothing and writes no audit row.
	if st, changed, err := l.ApplyHalt(ctx, HaltRequest{Actor: autoActor, To: HaltReducing, Reason: "stale_quotes"}, at(2)); err != nil || changed || st.Reason != "daily_loss" {
		t.Fatalf("repeat = %+v %v %v", st, changed, err)
	}
	if _, _, err := l.ApplyHalt(ctx, HaltRequest{Actor: webActor, To: HaltActive, Reconciled: true}, at(3)); !errors.Is(err, ErrHalt) {
		t.Fatalf("resume without the owner's confirmation: %v", err)
	}
	if _, changed, err := l.ApplyHalt(ctx, HaltRequest{Actor: discordActor, To: HaltHalted, Reason: "owner"}, at(4)); err != nil || !changed {
		t.Fatalf("discord halt: %v %v", changed, err)
	}
	if _, changed, err := l.ApplyHalt(ctx, HaltRequest{Actor: webActor, To: HaltActive, Reason: "checked", Confirmed: true, Reconciled: true}, at(5)); err != nil || !changed {
		t.Fatalf("web resume: %v %v", changed, err)
	}

	st, err = l.State(ctx)
	if err != nil || st.Halt != HaltActive || st.Mode != ModePaper || st.ChangedBy != ActorWeb || !st.ChangedAt.Equal(at(5)) {
		t.Fatalf("state = %+v, %v", st, err)
	}
	audit, err := l.Audit(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range audit {
		got = append(got, string(e.Actor.Kind)+" "+string(e.Action))
	}
	want := []string{"web resume", "discord halt", "auto reduce", "web resume"}
	if !slices.Equal(got, want) {
		t.Fatalf("audit = %v, want %v", got, want)
	}
}
