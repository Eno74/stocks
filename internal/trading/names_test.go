package trading

import (
	"context"
	"testing"
	"time"
)

// Made-up symbols and names.
func TestAlertsNameStocksWhenSent(t *testing.T) {
	a := NewAlerts(func(context.Context, []byte) error { return nil }, "")
	var asked []string
	a.Names = func(_ context.Context, symbols []string) map[string]string {
		asked = append(asked, symbols...)
		return map[string]string{"0DTF01": "가람 미국대형주"}
	}
	now := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
	a.symbolFlagged("0DTF01", nil, now)
	a.symbolFlagged("0DTF09", nil, now)
	if len(asked) != 0 {
		t.Fatalf("names asked before the send: %v", asked)
	}
	got := drain(a)
	if len(got) != 2 || got[0] != "종목 주문 금지 해제: **가람 미국대형주(0DTF01)**: 조건이 풀려 다시 주문할 수 있습니다." ||
		got[1] != "종목 주문 금지 해제: **0DTF09**: 조건이 풀려 다시 주문할 수 있습니다." {
		t.Fatalf("alerts = %q", got)
	}
}
