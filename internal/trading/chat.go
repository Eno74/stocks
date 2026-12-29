package trading

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"stocks/internal/shared"
)

// chatListMax bounds each list of a chat reply; the rest is counted.
const chatListMax = 10

// Chat answers the owner's chat commands, the Discord slash commands of docs/trading.md 6: a halt, the
// trading state and today's log, as text. It reads what the screen API reads and changes the halt
// state only by tightening it, as ActorDiscord, which NextHalt allows to halt and nothing else.
// Resuming stays on the web, behind the owner's confirmation there.
type Chat struct {
	api  *API
	link string // the page the owner resumes on; "" for none
}

// Chat is the chat commands of a's ledger and engine; link is the web page the replies point to for a
// resume.
func (a *API) Chat(link string) *Chat { return &Chat{api: a, link: link} }

// resumeLine points to the web for a resume.
func (c *Chat) resumeLine() string {
	if c.link == "" {
		return "재개는 웹에서만 합니다(확인창에 사유를 적고 확인)."
	}
	return "재개는 웹에서만 합니다(확인창에 사유를 적고 확인): " + c.link
}

// Halt halts trading for the owner's reason (cut to maxReason), waiting for an engine check in
// progress like the web's halt, and says what happened. A change is audited and alerted to the trading
// channel as a halt from Discord.
func (c *Chat) Halt(ctx context.Context, reason string) string {
	if r := []rune(reason); len(r) > maxReason {
		reason = string(r[:maxReason])
	}
	st, action, err := c.api.changeHalt(ctx, HaltRequest{Actor: Actor{Kind: ActorDiscord}, To: HaltHalted, Reason: reason}, tightenOnly)
	if err != nil {
		log.Printf("trading: a halt from Discord: %v", err)
		return "정지하지 못했습니다(서버 오류). 웹의 '긴급 정지'를 쓰세요."
	}
	if action == "" {
		return "이미 " + haltText[st.Halt] + " 상태입니다." + reasonText(st) + "\n" + c.resumeLine()
	}
	return "정지했습니다(" + haltText[st.Halt] + "). 새 주문을 내지 않고, 진행 중인 주문은 다음 확인(1분 안)부터 취소를 요청합니다. " +
		"거래 채널에 알림이 갑니다.\n" + c.resumeLine()
}

// reasonText is " 이유: …, 주체 …, 시각" of the saved state, "" before one was saved.
func reasonText(st State) string {
	if st.ChangedAt.IsZero() {
		return ""
	}
	parts := []string{}
	if st.Reason != "" {
		reason := st.Reason
		if t, ok := triggerText[reason]; ok && st.ChangedBy == ActorAuto {
			reason = t
		}
		parts = append(parts, "이유 "+reason)
	}
	if t, ok := actorText[st.ChangedBy]; ok {
		parts = append(parts, t)
	}
	parts = append(parts, clock(st.ChangedAt))
	return " (" + strings.Join(parts, " · ") + ")"
}

// clock is t in Seoul as "12-21 14:03".
func clock(t time.Time) string { return t.In(shared.Seoul).Format("01-02 15:04") }

// wonText is whole won with separators; signed adds "+" to a gain.
func wonText(v float64, signed bool) string {
	s := priceText(v, "KRW")
	if signed && math.Round(v) > 0 {
		s = "+" + s
	}
	return s
}

// optionalWon is wonText of *v, "시세 없음" for nil.
func optionalWon(v *float64, signed bool) string {
	if v == nil {
		return "시세 없음"
	}
	return wonText(*v, signed)
}

// modeText says what the engine of this process may do.
func modeText(out statusJSON) string {
	switch {
	case !out.Running:
		return "꺼짐(이 서버에서 엔진이 돌지 않습니다)"
	case out.EngineMode == ModeLive && out.Mode != ModeLive:
		return "실주문 엔진 · 웹의 실주문 허용 전(주문 권한 없음)"
	case out.EngineMode == ModeLive:
		return "실주문(live)"
	case out.EngineMode == ModePaper:
		return "페이퍼(서버 안의 가상 계좌) · 실주문 잠김"
	}
	return string(out.EngineMode)
}

var stateText = map[IntentState]string{
	StateSubmitting: "보내는 중", StateAccepted: "접수", StatePartiallyFilled: "부분 체결", StateFilled: "체결",
	StateCanceled: "취소", StateRejected: "거절", StateUnknown: "결과 모름", StateStuck: "막힘(stuck)",
}

// listLines writes up to chatListMax of lines under title, and how many more there are.
func listLines(b *strings.Builder, title string, lines []string) {
	if len(lines) == 0 {
		return
	}
	fmt.Fprintf(b, "**%s** %d건\n", title, len(lines))
	for i, l := range lines {
		if i == chatListMax {
			fmt.Fprintf(b, "- … 외 %d건\n", len(lines)-chatListMax)
			break
		}
		b.WriteString("- " + l + "\n")
	}
}

// Status is the trading state as text: the engine's mode and the live lock, the halt state and why,
// the reconciliation, each sleeve's value and profit today, the account's, the orders in flight, the
// latest quotes, what the data and market checks watch and the alerts.
func (c *Chat) Status(ctx context.Context) string {
	out, open, err := c.api.status(ctx)
	if err != nil {
		log.Printf("trading: the status for Discord: %v", err)
		return "상태를 읽지 못했습니다(서버 오류)."
	}
	now := c.api.now()
	var b strings.Builder
	fmt.Fprintf(&b, "**자동투자 상태** · %s 기준 (거래일 %s)\n", clock(now), out.TradingDay)
	b.WriteString("모드: " + modeText(out) + "\n")
	st := State{Mode: out.Mode, Halt: out.Halt, Reason: out.Reason, ChangedBy: out.ChangedBy}
	if out.ChangedAt != nil {
		st.ChangedAt, _ = time.Parse(time.RFC3339, *out.ChangedAt)
	}
	b.WriteString("정지 상태: " + haltText[out.Halt] + reasonText(st) + "\n")
	switch {
	case !out.Running:
	case out.Reconciled:
		b.WriteString("대사: 통과\n")
	default:
		b.WriteString("대사: 기다리는 중(통과해야 재개할 수 있습니다)\n")
	}
	if out.QuotesAt != nil {
		at, _ := time.Parse(time.RFC3339, *out.QuotesAt)
		b.WriteString("마지막 시세: " + clock(at) + "\n")
	} else {
		b.WriteString("마지막 시세: 아직 없음\n")
	}

	b.WriteString("**묶음** 평가액 · 오늘 손익 · 오늘 주문\n")
	for _, s := range out.Sleeves {
		name := s.ID
		if s.Weight != nil {
			name += fmt.Sprintf("(%s%%)", strconv.FormatFloat(*s.Weight*100, 'f', -1, 64))
		}
		fmt.Fprintf(&b, "- %s: %s · %s · %d건\n", name, optionalWon(s.Value, false), optionalWon(s.DayPnL, true), s.OrdersToday)
	}
	fmt.Fprintf(&b, "- 계좌: %s · %s · %d건\n", optionalWon(out.Account.Value, false), optionalWon(out.Account.DayPnL, true),
		out.Account.OrdersToday)
	b.WriteString(sp500Line(out.SP500))

	pending := make([]string, 0, len(open))
	for _, in := range open {
		pending = append(pending, orderLine(in, in.Quantity)+" · "+stateText[in.State]+" · "+clock(in.CreatedAt))
	}
	if len(pending) == 0 {
		b.WriteString("미체결: 없음\n")
	}
	listLines(&b, "미체결", pending)

	if e := c.api.engine; e != nil {
		b.WriteString(watchText(e))
	}
	switch {
	case !out.Alerts.On:
		b.WriteString("거래 알림: 꺼짐\n")
	case out.Alerts.HaltFailures > 0:
		fmt.Fprintf(&b, "거래 알림: 정지 알림이 %d번 연속 실패\n", out.Alerts.HaltFailures)
	}
	if out.Halt != HaltActive {
		b.WriteString(c.resumeLine())
	}
	return labelStocks(ctx, c.api.Names, b.String())
}

// sp500Line is the account's S&P 500 exposure as one line, each listing's part after it (the index
// named when it is not the S&P 500 itself); "" while the account holds none and has no capital.
func sp500Line(e exposureJSON) string {
	pct := func(v *float64) string {
		if v == nil {
			return "시세 없음"
		}
		return strconv.FormatFloat(*v*100, 'f', 1, 64) + "%"
	}
	if e.Weight == nil && len(e.Parts) == 0 {
		return ""
	}
	parts := make([]string, 0, len(e.Parts))
	for _, p := range e.Parts {
		name := stockMark(p.Symbol)
		if p.Index != "S&P 500" {
			name += " " + p.Index
		}
		parts = append(parts, name+" "+pct(p.Weight))
	}
	line := "S&P 500 노출: " + pct(e.Weight)
	if e.Weight != nil {
		line = "S&P 500 노출: 계좌의 " + pct(e.Weight)
	}
	if len(parts) > 0 {
		line += " (" + strings.Join(parts, " · ") + ")"
	}
	return line + "\n"
}

// watchText is what the data and market checks of e watch after its latest tick (guard.go).
func watchText(e *Engine) string {
	var b strings.Builder
	w := e.watched()
	if w == nil {
		return "**자동 정지 감시**: 첫 확인 전\n"
	}
	fmt.Fprintf(&b, "**자동 정지 감시** (%s 확인)\n", clock(w.at))
	g := e.cfg.Guard
	limits := map[HaltTrigger]float64{TriggerFeedDown: g.FeedDownMin, TriggerNoFX: g.FXMissingMin}
	triggers := make([]string, 0, len(w.failing))
	for t := range w.failing {
		triggers = append(triggers, string(t))
	}
	sort.Strings(triggers)
	quiet := true
	for _, t := range triggers {
		since := w.failing[HaltTrigger(t)]
		line := fmt.Sprintf("- %s: %s부터 실패", triggerText[t], clock(since))
		if m, ok := limits[HaltTrigger(t)]; ok {
			line += fmt.Sprintf("(장중 %s분 이어지면 정지)", strconv.FormatFloat(m, 'f', -1, 64))
		}
		b.WriteString(line + "\n")
		quiet = false
	}
	for _, m := range []string{"KR", "US"} {
		switch w.held[m] {
		case "":
		case "sidecar":
			b.WriteString("- " + m + " 신규 매수 보류: 사이드카 추정\n")
			quiet = false
		default:
			b.WriteString("- " + m + " 신규 매수 보류: 지수를 읽지 못함\n")
			quiet = false
		}
	}
	symbols := make([]string, 0, len(w.flagged))
	for s := range w.flagged {
		symbols = append(symbols, s)
	}
	sort.Strings(symbols)
	for _, s := range symbols {
		b.WriteString("- **" + stockMark(s) + "** 주문 막음: " + flagsText(w.flagged[s]) + "\n")
		quiet = false
	}
	if quiet {
		b.WriteString("- 이상 없음: 시세·환율 읽기 정상, 보류·금지 종목 없음\n")
	}
	var off []string
	if e.cfg.Indices == nil {
		off = append(off, "서킷브레이커·사이드카")
	}
	if e.cfg.Warnings == nil {
		off = append(off, "토스 매수 유의사항")
	}
	if e.cfg.Status == nil {
		off = append(off, "관리종목(KIS 키 없음)")
	}
	if e.cfg.Collected == nil {
		off = append(off, "일봉 수집 밀림")
	}
	if len(off) > 0 {
		b.WriteString("- 꺼진 확인: " + strings.Join(off, ", ") + "\n")
	}
	return b.String()
}

// Today is today's trading day as text: the strategies' signals by sleeve, and the intents created
// today by outcome, with their fills, rejections and the ones still in flight.
func (c *Chat) Today(ctx context.Context) string {
	text, err := c.today(ctx)
	if err != nil {
		log.Printf("trading: today's log for Discord: %v", err)
		return "오늘 기록을 읽지 못했습니다(서버 오류)."
	}
	return text
}

func (c *Chat) today(ctx context.Context) (string, error) {
	now := c.api.now()
	from := dayStart(now)
	to := from.AddDate(0, 0, 1)
	signals, err := c.api.ledger.Signals(ctx, from, to)
	if err != nil {
		return "", err
	}
	intents, err := c.api.ledger.Intents(ctx, from, to)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**오늘** 거래일 %s · %s 기준\n", tradingDay(now), clock(now))

	bySleeve := map[string]int{}
	for _, s := range signals {
		bySleeve[s.Sleeve]++
	}
	fmt.Fprintf(&b, "판단(전략 신호): %d건", len(signals))
	if len(bySleeve) > 0 {
		b.WriteString(" — " + countsText(bySleeve))
	}
	b.WriteString("\n")

	var fills, hands, rejected, pending, canceled []string
	byState := map[string]int{}
	for _, in := range intents {
		if handSold(in) {
			if line, ok := c.fillLine(ctx, in); ok {
				hands = append(hands, line)
			}
			continue
		}
		byState[stateText[in.State]]++
		switch in.State {
		case StateRejected:
			rejected = append(rejected, c.rejectLine(ctx, in))
		case StateCanceled:
			canceled = append(canceled, orderLine(in, in.Quantity)+" · "+clock(in.UpdatedAt))
		}
		if !in.State.Final() {
			pending = append(pending, orderLine(in, in.Quantity)+" · "+stateText[in.State])
		}
		if line, ok := c.fillLine(ctx, in); ok {
			fills = append(fills, line)
		}
	}
	fmt.Fprintf(&b, "주문 의도: %d건", len(intents)-len(hands))
	if len(byState) > 0 {
		b.WriteString(" — " + countsText(byState))
	}
	b.WriteString("\n")
	listLines(&b, "체결", fills)
	listLines(&b, "앱에서 직접 판매", hands)
	listLines(&b, "거절", rejected)
	listLines(&b, "취소", canceled)
	listLines(&b, "진행 중", pending)
	return labelStocks(ctx, c.api.Names, b.String()), nil
}

// countsText is "a 2 · b 1", sorted by name.
func countsText(counts map[string]int) string {
	names := make([]string, 0, len(counts))
	for n := range counts {
		names = append(names, n)
	}
	sort.Strings(names)
	parts := make([]string, len(names))
	for i, n := range names {
		parts[i] = n + " " + strconv.Itoa(counts[n])
	}
	return strings.Join(parts, " · ")
}

// fillLine is the fills of in so far, from its newest event with fills; false without any.
func (c *Chat) fillLine(ctx context.Context, in Intent) (string, bool) {
	if in.State != StateFilled && in.State != StatePartiallyFilled && in.State != StateCanceled {
		return "", false
	}
	events, err := c.api.ledger.Events(ctx, in.ID)
	if err != nil {
		log.Printf("trading: the events of intent %d: %v", in.ID, err)
		return "", false
	}
	for i := len(events) - 1; i >= 0; i-- {
		if e := events[i]; e.FilledQuantity > 0 {
			line := orderLine(in, e.FilledQuantity) + " @ " + priceText(e.AvgPrice, in.Currency)
			if e.FilledQuantity < in.Quantity {
				line += fmt.Sprintf(" (주문 %s주 중)", strconv.FormatFloat(in.Quantity, 'f', -1, 64))
			}
			return line, true
		}
	}
	return "", false
}

// rejectLine is a rejected intent with why: the risk check's failed checks, or the broker's error code.
func (c *Chat) rejectLine(ctx context.Context, in Intent) string {
	line := orderLine(in, in.Quantity)
	if !in.RiskPassed {
		var v RiskVerdict
		if json.Unmarshal(in.Risk, &v) == nil {
			if failed := failedChecks(v); failed != "" {
				return line + " — 위험 검사: " + failed
			}
		}
		return line + " — 위험 검사"
	}
	events, err := c.api.ledger.Events(ctx, in.ID)
	if err == nil {
		for i := len(events) - 1; i >= 0; i-- {
			if code := events[i].ErrorCode; code != "" && utf8.ValidString(code) {
				return line + " — 증권사: " + code
			}
		}
	}
	return line + " — 증권사"
}
