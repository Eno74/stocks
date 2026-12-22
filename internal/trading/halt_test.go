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
		// Stored daily bars that fell behind and an earlier version's stale quotes lift by themselves; every
		// other halt is the owner's.
		if got := trigger.SelfClearing(); got != (trigger == TriggerDailyStale || trigger == TriggerStaleQuotes) {
			t.Errorf("%s self-clearing = %v", trigger, got)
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

// liftHalt returns the state to the one before the server's own daily_stale halt, and only while that
// halt is the newest change of the state: another cause or the owner's halt on it takes its place.
func TestLiftHalt(t *testing.T) {
	ctx := context.Background()
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	auto := func(trigger HaltTrigger) HaltRequest {
		return HaltRequest{Actor: autoActor, To: trigger.Halt(), Reason: string(trigger)}
	}
	owner := func(actor Actor) HaltRequest {
		return HaltRequest{Actor: actor, To: HaltHalted, Reason: "made-up reason"}
	}
	same := func(a, b State) bool {
		return a.Mode == b.Mode && a.Halt == b.Halt && a.Reason == b.Reason && a.ChangedBy == b.ChangedBy && a.ChangedAt.Equal(b.ChangedAt)
	}
	for _, tc := range []struct {
		name   string
		before State         // the state before the halt
		halt   HaltTrigger   // the server's halt
		then   []HaltRequest // what comes on the halt
		lifted bool
		want   State    // halt, reason and actor after the lift
		audit  []string // newest first, down to the halt
	}{
		{name: "from active", before: State{Halt: HaltActive, Reason: "checked"}, halt: TriggerDailyStale, lifted: true,
			want: State{Halt: HaltActive, Reason: "daily_stale_cleared", ChangedBy: ActorAuto}, audit: []string{"auto resume", "auto halt"}},
		{name: "from reducing", before: State{Halt: HaltReducing, Reason: "daily_loss"}, halt: TriggerDailyStale, lifted: true,
			want: State{Halt: HaltReducing, Reason: "daily_loss", ChangedBy: ActorAuto}, audit: []string{"auto resume", "auto halt"}},
		{name: "the same trigger and a looser one on it write nothing", before: State{Halt: HaltActive}, halt: TriggerDailyStale,
			then: []HaltRequest{auto(TriggerDailyStale), auto(TriggerDailyLoss)}, lifted: true,
			want: State{Halt: HaltActive, Reason: "daily_stale_cleared", ChangedBy: ActorAuto}, audit: []string{"auto resume", "auto halt"}},
		{name: "another cause on it", before: State{Halt: HaltActive}, halt: TriggerDailyStale, then: []HaltRequest{auto(TriggerMismatch)},
			want: State{Halt: HaltHalted, Reason: "reconcile_mismatch", ChangedBy: ActorAuto}, audit: []string{"auto halt", "auto halt"}},
		{name: "the web's halt on it", before: State{Halt: HaltActive}, halt: TriggerDailyStale, then: []HaltRequest{owner(webActor)},
			want: State{Halt: HaltHalted, Reason: "made-up reason", ChangedBy: ActorWeb}, audit: []string{"web halt", "auto halt"}},
		{name: "Discord's halt on it", before: State{Halt: HaltActive}, halt: TriggerDailyStale, then: []HaltRequest{owner(discordActor)},
			want: State{Halt: HaltHalted, Reason: "made-up reason", ChangedBy: ActorDiscord}, audit: []string{"discord halt", "auto halt"}},
		{name: "a halt on the halt that took its place writes nothing", before: State{Halt: HaltActive}, halt: TriggerDailyStale,
			then: []HaltRequest{auto(TriggerMismatch), owner(webActor), auto(TriggerDailyStale)},
			want: State{Halt: HaltHalted, Reason: "reconcile_mismatch", ChangedBy: ActorAuto}, audit: []string{"auto halt", "auto halt"}},
		{name: "another halt is the owner's", before: State{Halt: HaltActive}, halt: TriggerPriceJump,
			want: State{Halt: HaltHalted, Reason: "price_jump", ChangedBy: ActorAuto}, audit: []string{"auto halt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, db := newLedger(t)
			tc.before.Mode = ModePaper
			if err := l.SetState(ctx, tc.before, webActor, AuditResume, at(0)); err != nil {
				t.Fatal(err)
			}
			if _, changed, err := l.ApplyHalt(ctx, auto(tc.halt), at(1)); err != nil || !changed {
				t.Fatalf("halt: %v, %v", changed, err)
			}
			for _, r := range tc.then {
				if _, _, err := l.ApplyHalt(ctx, r, at(2)); err != nil && !errors.Is(err, ErrHalt) {
					t.Fatal(err)
				}
			}
			st, lifted, err := l.liftHalt(ctx, TriggerDailyStale, at(3))
			if err != nil || lifted != tc.lifted {
				t.Fatalf("lift = %+v, %v, %v, want lifted %v", st, lifted, err, tc.lifted)
			}
			saved, err := l.State(ctx)
			if err != nil || saved.Mode != ModePaper || saved.Halt != tc.want.Halt || saved.Reason != tc.want.Reason ||
				saved.ChangedBy != tc.want.ChangedBy || !same(saved, st) || tc.lifted != saved.ChangedAt.Equal(at(3)) {
				t.Fatalf("state = %+v (returned %+v), %v, want %+v", saved, st, err, tc.want)
			}
			audit, err := l.Audit(ctx, len(tc.audit))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, e := range audit {
				got = append(got, string(e.Actor.Kind)+" "+string(e.Action))
			}
			var rows int
			if err := db.QueryRow(`SELECT count(*) FROM trading_audit`).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.audit) || rows != len(tc.audit)+1 {
				t.Fatalf("audit = %v of %d rows, want %v after the first", got, rows, tc.audit)
			}
			// A second lift finds nothing to lift.
			if again, lifted, err := l.liftHalt(ctx, TriggerDailyStale, at(4)); err != nil || lifted || !same(again, saved) {
				t.Fatalf("second lift = %+v, %v, %v", again, lifted, err)
			}
		})
	}
}
