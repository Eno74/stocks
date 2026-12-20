package trading

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestChatHaltsButNeverResumes(t *testing.T) {
	ctx := context.Background()
	alerts := NewAlerts(func(context.Context, []byte) error { return nil }, "")
	a := newAPIRig(t, alerts, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)})
	a.startAndFill()
	drain(alerts)
	chat := a.api.Chat("https://stocks.example.org/#trading")

	got := chat.Halt(ctx, "확인할 것이 있음")
	if st := a.state(); st.Halt != HaltHalted || st.ChangedBy != ActorDiscord || st.Reason != "확인할 것이 있음" {
		t.Fatalf("state after a Discord halt = %+v", st)
	}
	if !strings.Contains(got, "정지했습니다") || !strings.Contains(got, "https://stocks.example.org/#trading") {
		t.Fatalf("halt reply = %q", got)
	}
	if sent := drain(alerts); len(sent) != 1 || !strings.Contains(sent[0], "주체: 디스코드 · 이유: 확인할 것이 있음") {
		t.Fatalf("alerts = %q", sent)
	}
	var audit struct {
		Entries []map[string]any `json:"entries"`
	}
	a.call("GET", "/api/trading/audit", "", http.StatusOK, &audit)
	if len(audit.Entries) == 0 || audit.Entries[0]["action"] != "halt" || audit.Entries[0]["actor"] != "discord" {
		t.Fatalf("audit = %+v", audit.Entries)
	}

	// Halting again changes nothing and says so.
	if got := chat.Halt(ctx, "again"); !strings.Contains(got, "이미 정지(HALTED) 상태입니다") || !strings.Contains(got, "이유 확인할 것이 있음") {
		t.Fatalf("second halt reply = %q", got)
	}
	if sent := drain(alerts); len(sent) != 0 {
		t.Fatalf("a halt that changed nothing alerted %q", sent)
	}

	// Discord has no way to resume, and the rules refuse it if one tried.
	if _, _, err := a.e.ApplyHalt(ctx, HaltRequest{Actor: Actor{Kind: ActorDiscord}, To: HaltActive, RecentLogin: true}, a.clock); err == nil {
		t.Fatal("a resume from Discord was allowed")
	}
	// The web resumes only from a recent sign-in.
	a.recent = false
	a.call("POST", "/api/trading/resume", `{}`, http.StatusForbidden, nil)
	a.recent = true
	a.call("POST", "/api/trading/resume", `{"reason":"checked"}`, http.StatusOK, nil)
	if st := a.state(); st.Halt != HaltActive || st.ChangedBy != ActorWeb {
		t.Fatalf("state after the web resume = %+v", st)
	}

	// A halt from Discord tightens a reducing state too.
	a.call("POST", "/api/trading/halt", `{"to":"reducing"}`, http.StatusOK, nil)
	chat.Halt(ctx, strings.Repeat("가", maxReason+10))
	if st := a.state(); st.Halt != HaltHalted || len([]rune(st.Reason)) != maxReason {
		t.Fatalf("state after halting a reducing state = %+v", st)
	}
}

func TestChatHaltWithoutAnEngineSavesTheState(t *testing.T) {
	l, db := newLedger(t)
	api := NewAPI(db, nil, nil, func(*http.Request) WebSession { return WebSession{} })
	if got := api.Chat("").Halt(context.Background(), ""); !strings.Contains(got, "이미 정지(HALTED) 상태입니다") {
		t.Fatalf("reply before any saved state = %q", got)
	}
	web := HaltRequest{Actor: Actor{Kind: ActorWeb, UserID: 7, Session: SessionRef([]byte("made-up"))}, To: HaltActive, RecentLogin: true, Reconciled: true}
	if _, _, err := l.ApplyHalt(context.Background(), web, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := api.Chat("").Halt(context.Background(), ""); !strings.Contains(got, "정지했습니다") || !strings.Contains(got, "재개는 웹에서만") {
		t.Fatalf("reply = %q", got)
	}
	if st, err := l.State(context.Background()); err != nil || st.Halt != HaltHalted || st.ChangedBy != ActorDiscord {
		t.Fatalf("state = %+v, %v", st, err)
	}
	if got := api.Chat("").Status(context.Background()); !strings.Contains(got, "모드: 꺼짐") || strings.Contains(got, "자동 정지 감시") {
		t.Fatalf("status without an engine = %q", got)
	}
}

func TestChatStatusAndToday(t *testing.T) {
	ctx := context.Background()
	a := newAPIRig(t, nil, Sleeve{ID: "core", Weight: 0.5, Strategy: hold("A000001", 20)}, Sleeve{ID: "cash", Weight: 0.25})
	a.startAndFill()
	chat := a.api.Chat("https://stocks.example.org/#trading")

	// A rejected order of each kind and one still in flight, all made up.
	verdict, _ := json.Marshal(RiskVerdict{Outcome: RiskReject, Sleeve: RiskResult{Checks: []RiskCheck{{Check: "position_weight", OK: false}}}})
	if _, err := a.ledger.RecordIntent(ctx, Intent{ClientOrderID: "r-1", Sleeve: "core", Broker: BrokerPaper, Mode: ModePaper,
		Symbol: "A000002", Market: "KR", Currency: "KRW", Side: SideBuy, OrderType: OrderLimit, Quantity: 5, LimitPrice: 1_000,
		Risk: verdict, CreatedAt: a.clock}); err != nil {
		t.Fatal(err)
	}
	sent, err := a.ledger.RecordIntent(ctx, Intent{ClientOrderID: "r-2", Sleeve: "core", Broker: BrokerPaper, Mode: ModePaper,
		Symbol: "A000003", Market: "KR", Currency: "KRW", Side: SideSell, OrderType: OrderLimit, Quantity: 2, LimitPrice: 1_000,
		RiskPassed: true, Risk: []byte("{}"), CreatedAt: a.clock})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.ledger.AppendEvent(ctx, OrderEvent{IntentID: sent, At: a.clock, Kind: EventRejected, ErrorCode: "made-up-code"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ledger.RecordIntent(ctx, Intent{ClientOrderID: "r-3", Sleeve: "core", Broker: BrokerPaper, Mode: ModePaper,
		Symbol: "A000004", Market: "KR", Currency: "KRW", Side: SideBuy, OrderType: OrderLimit, Quantity: 1, LimitPrice: 1_000,
		RiskPassed: true, Risk: []byte("{}"), CreatedAt: a.clock}); err != nil {
		t.Fatal(err)
	}

	a.at("2026-12-21 10:04:00")
	a.e.failing[TriggerFeedDown] = a.clock.Add(-3 * time.Minute)
	a.e.held["KR"] = "sidecar"
	a.e.flagged["A000005"] = flagged{market: "KR", flags: []string{FlagVI}}
	a.e.publishWatch()
	a.e.cfg.SP500 = map[string]string{"A000001": "NASDAQ-100"}

	status := chat.Status(ctx)
	for _, want := range []string{
		"모드: 페이퍼(서버 안의 가상 계좌) · 실주문 잠김", "정지 상태: 정상(ACTIVE)", "대사: 통과", "마지막 시세: 12-21 10:02",
		"- core(50%): 199,800원 · -200원 · 3건", "- cash(25%): 0원 · 0원 · 0건", "**미체결** 1건", "**A000004** 매수 1주 · 묶음 core · 보내는 중",
		"- 시세 연결 끊김: 12-21 10:01부터 실패(장중 5분 이어지면 정지)", "- KR 신규 매수 보류: 사이드카 추정",
		"- **A000005** 주문 막음: VI 발동", "거래 알림: 꺼짐", "S&P 500 노출: 계좌의 4.0% (A000001 NASDAQ-100 4.0%)",
	} {
		if !strings.Contains(status, want) {
			t.Errorf("status lacks %q:\n%s", want, status)
		}
	}
	if strings.Contains(status, "재개는 웹에서만") {
		t.Errorf("an active state points to a resume:\n%s", status)
	}

	today := chat.Today(ctx)
	for _, want := range []string{
		"거래일 2026-12-21", "판단(전략 신호): 1건 — core 1", "주문 의도: 4건 — 거절 2 · 보내는 중 1 · 체결 1",
		"**체결** 1건\n- **A000001** 매수 20주 · 묶음 core @ 10,000원", "**거절** 2건",
		"**A000002** 매수 5주 · 묶음 core — 위험 검사: 묶음 position_weight", "**A000003** 매도 2주 · 묶음 core — 증권사: made-up-code",
		"**진행 중** 1건\n- **A000004** 매수 1주 · 묶음 core · 보내는 중",
	} {
		if !strings.Contains(today, want) {
			t.Errorf("today lacks %q:\n%s", want, today)
		}
	}
	// The next trading day starts empty.
	a.at("2026-12-22 08:00:00")
	if got := chat.Today(ctx); !strings.Contains(got, "판단(전략 신호): 0건") || !strings.Contains(got, "주문 의도: 0건") {
		t.Fatalf("the next day = %q", got)
	}
}
