package trading

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// alertQueue bounds the alerts waiting to be sent; an alert past it is dropped and logged. Sending
// never holds up the engine or a request, and a failed alert stops no order (docs/trading.md 8).
const alertQueue = 64

// Alerts sends the trading alerts (docs/trading.md 8) to the Discord trading channel through post, one
// at a time in the background (Run): fills, rejections (the broker's and the risk check's), orders
// whose outcome could not be settled, halt state changes and reconciliation mismatches. Messages name
// symbols, sleeves, sides, shares and prices; never an account or a won total. A nil *Alerts sends
// nothing.
type Alerts struct {
	post  func(context.Context, []byte) error
	link  string
	queue chan alert
	// Names labels the stocks of the messages (nil: symbols alone); set before Run.
	Names NameFunc
	// haltFailures counts the halt state alerts that failed in a row; the status shows it.
	haltFailures atomic.Int64
}

// alert is a queued message; its stocks are named when it is sent (labelStocks).
type alert struct {
	msg  alertMessage
	halt bool
}

// NewAlerts sends through post, the Discord client's Send of the trading channel; link (the public
// URL, may be empty) heads each message.
func NewAlerts(post func(context.Context, []byte) error, link string) *Alerts {
	return &Alerts{post: post, link: link, queue: make(chan alert, alertQueue)}
}

// Run sends the queued alerts until ctx ends.
func (a *Alerts) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case m := <-a.queue:
			err := a.post(ctx, a.body(ctx, m.msg))
			if m.halt {
				if err != nil {
					a.haltFailures.Add(1)
				} else {
					a.haltFailures.Store(0)
				}
			}
			if err != nil && ctx.Err() == nil {
				log.Printf("trading: alert: %v", err)
			}
		}
	}
}

// body is msg with its stocks named, as Discord's request body; a message that cannot be encoded
// (none can) goes empty and fails at Discord.
func (a *Alerts) body(ctx context.Context, msg alertMessage) []byte {
	for i := range msg.Embeds {
		msg.Embeds[i].Title = labelStocks(ctx, a.Names, msg.Embeds[i].Title)
		msg.Embeds[i].Description = labelStocks(ctx, a.Names, msg.Embeds[i].Description)
	}
	body, err := json.Marshal(msg)
	if err != nil {
		log.Printf("trading: alert: %v", err)
	}
	return body
}

// HaltFailures is how many halt state alerts in a row failed to send; 0 without alerts.
func (a *Alerts) HaltFailures() int {
	if a == nil {
		return 0
	}
	return int(a.haltFailures.Load())
}

// alertMessage is Discord's create-message request: one embed, and no mention pings anyone.
type alertMessage struct {
	Embeds          []alertEmbed `json:"embeds"`
	AllowedMentions struct {
		Parse []string `json:"parse"`
	} `json:"allowed_mentions"`
}

type alertEmbed struct {
	Title       string `json:"title"`
	URL         string `json:"url,omitempty"`
	Description string `json:"description"`
	Color       int    `json:"color"`
	Timestamp   string `json:"timestamp"`
}

const (
	colorFill   = 0x10b981
	colorReject = 0xf59e0b
	colorHalt   = 0xef4444
	colorResume = 0x3b82f6
)

// send queues one message; halt marks a halt state alert.
func (a *Alerts) send(title, description string, color int, now time.Time, halt bool) {
	if a == nil {
		return
	}
	m := alertMessage{Embeds: []alertEmbed{{Title: title, URL: a.link, Description: description, Color: color,
		Timestamp: now.UTC().Format(time.RFC3339)}}}
	m.AllowedMentions.Parse = []string{}
	select {
	case a.queue <- alert{msg: m, halt: halt}:
	default:
		log.Print("trading: alert dropped: the queue is full")
		if halt {
			a.haltFailures.Add(1)
		}
	}
}

var sideText = map[string]string{SideBuy: "매수", SideSell: "매도"}

var haltText = map[Halt]string{HaltActive: "정상(ACTIVE)", HaltReducing: "신규 매수 정지(REDUCING)", HaltHalted: "정지(HALTED)"}

var actorText = map[ActorKind]string{ActorWeb: "웹", ActorAuto: "자동", ActorDiscord: "디스코드"}

var triggerText = map[string]string{
	string(TriggerDailyLoss): "일 손실 한도", string(TriggerDailyOrders): "일 주문 수 상한", string(TriggerStaleQuotes): "시세 오래됨",
	string(TriggerDrawdown): "기간 손실 한도", string(TriggerMismatch): "대사 불일치", string(TriggerOversold): "봇 보유보다 많이 팔림", string(TriggerUnknownOrder): "결과 모르는 주문",
	string(TriggerBrokerErrors): "증권사 오류 연속", string(TriggerTokenRevoked): "토큰 폐기 반복", string(TriggerClockSkew): "시계 어긋남",
	string(TriggerFeedDown): "시세 연결 끊김", string(TriggerQuoteStall): "시세 멈춤", string(TriggerPriceJump): "가격 급변",
	string(TriggerBadPrice): "가격 이상(0원 이하)", string(TriggerNoFX): "환율 누락", string(TriggerDailyStale): "일봉 수집 밀림",
	string(TriggerKRBreaker): "국내 서킷브레이커(지수 급락 추정)", string(TriggerUSBreaker): "미국 서킷브레이커(SPY 급락 추정)",
	// The reason of the state the server returned to by itself (Ledger.liftHalt).
	TriggerDailyStale.cleared():  "일봉 수집 회복(자동 해제)",
	TriggerStaleQuotes.cleared(): "시세 오래됨 해제(자동)",
}

// priceText is a price in its currency: whole won with separators, or dollars and cents.
func priceText(v float64, currency string) string {
	if currency == "USD" {
		return "$" + strconv.FormatFloat(v, 'f', 2, 64)
	}
	s := strconv.FormatInt(int64(math.Round(v)), 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if neg {
		s = "-" + s
	}
	return s + "원"
}

// orderLine is "**name(symbol)** 매수 3주 · 묶음 dca", the stock marked for labelStocks.
func orderLine(in Intent, shares float64) string {
	return fmt.Sprintf("**%s** %s %s주 · 묶음 %s", stockMark(in.Symbol), sideText[in.Side], strconv.FormatFloat(shares, 'f', -1, 64), in.Sleeve)
}

// fill alerts a fill of in: ev holds its cumulative fills.
func (a *Alerts) fill(in Intent, ev OrderEvent, now time.Time) {
	title := "체결"
	line := orderLine(in, ev.FilledQuantity) + " @ " + priceText(ev.AvgPrice, in.Currency)
	if ev.Kind == EventPartiallyFilled {
		title = "부분 체결"
		line += fmt.Sprintf(" (주문 %s주 중)", strconv.FormatFloat(in.Quantity, 'f', -1, 64))
	}
	a.send(title, line, colorFill, now, false)
}

// brokerRejected alerts the broker's refusal of in with its error code.
func (a *Alerts) brokerRejected(in Intent, code string, now time.Time) {
	a.send("주문 거절(증권사)", orderLine(in, in.Quantity)+" — "+code, colorReject, now, false)
}

// riskRejected alerts the risk check's rejection of in; failed names the checks that failed.
func (a *Alerts) riskRejected(in Intent, failed string, now time.Time) {
	a.send("주문 거절(위험 검사)", orderLine(in, in.Quantity)+"\n걸린 검사: "+failed, colorReject, now, false)
}

// bookSkipped alerts a buy the quote book check held until its order window's last check (spread.go):
// it is not bought this trading day.
func (a *Alerts) bookSkipped(in Intent, failed string, now time.Time) {
	a.send("매수 건너뜀(호가)", orderLine(in, in.Quantity)+"\n주문 창이 닫힐 때까지 호가 간격이 넓거나 최우선 매도 잔량이 얕아 오늘은 사지 않습니다. 걸린 검사: "+failed,
		colorReject, now, false)
}

// stuck alerts an intent whose sending did not settle within the resend window or before a halt, or whose
// order the owner changed in the app (replaced).
func (a *Alerts) stuck(in Intent, replaced bool, now time.Time) {
	if replaced {
		a.send("앱에서 정정한 봇의 주문", orderLine(in, in.Quantity)+"\n앱에서 정정해 다른 주문으로 이어졌습니다. 어느 주문인지 서버가 알 수 없어 이 종목의 "+
			"주문을 막았습니다. 이어진 주문이 끝나거나 앱에서 취소한 뒤, 웹의 거래 패널 '결과 모르는 주문'에 체결을 모두 합쳐 적으면 풀립니다.", colorHalt, now, false)
		return
	}
	a.send("주문 결과 모름", orderLine(in, in.Quantity)+"\n증권사의 답을 받지 못했고, 정지 중이거나 다시 보낼 수 있는 시간이 지나 더 보내지 않습니다. "+
		"이 종목의 주문을 막았습니다. 증권사 앱에서 주문 내역을 확인하고, 주문이 서 있으면 직접 취소하세요. "+
		"그다음 웹의 거래 패널 '결과 모르는 주문'에 확인한 결과를 적으면 풀립니다.", colorHalt, now, false)
}

// released alerts that the owner released the stuck intent in on the web with the outcome ev.
func (a *Alerts) released(in Intent, ev OrderEvent, now time.Time) {
	outcome := "체결 없음으로 끝냈습니다."
	if ev.FilledQuantity > 0 {
		outcome = fmt.Sprintf("%s 체결 @ %s(으)로 원장에 넣고 끝냈습니다.", sharesText(ev.FilledQuantity), priceText(ev.AvgPrice, in.Currency))
	}
	a.send("결과 모르는 주문 풀기", orderLine(in, in.Quantity)+"\n"+outcome+" 이 주문은 다시 보내지 않습니다. 정지 상태는 그대로입니다.",
		colorResume, now, false)
}

// handSold alerts that the owner booked the sale o made in the app, as parts.
func (a *Alerts) handSold(parts []Intent, o OrderStatus, now time.Time) {
	lines := make([]string, len(parts))
	for i, in := range parts {
		lines[i] = orderLine(in, in.Quantity)
	}
	a.send("앱에서 판 주식 반영", strings.Join(lines, "\n")+"\n"+priceText(o.AvgPrice, parts[0].Currency)+"에 직접 판 것으로 원장에 적었습니다. "+
		"증권사와 다시 맞춰 본 뒤 재개할 수 있습니다.", colorResume, now, false)
}

// haltChanged alerts a change of the halt state to st by actor through action. A halt the server lifts
// by itself says so.
func (a *Alerts) haltChanged(st State, actor ActorKind, action AuditAction, now time.Time) {
	title, color := "정지 상태: "+haltText[st.Halt], colorHalt
	if action == AuditResume {
		title, color = "재개: "+haltText[st.Halt], colorResume
	}
	reason := st.Reason
	if t, ok := triggerText[reason]; ok && actor == ActorAuto {
		reason = t
	}
	line := "주체: " + actorText[actor]
	if reason != "" {
		line += " · 이유: " + reason
	}
	if st.selfClearing() {
		line += "\n수집이 돌아와 확인을 연속으로 통과하면 저절로 풀립니다."
	}
	a.send(title, line, color, now, true)
}

// haltLifted alerts that the server lifted its own halt for t once the cause was gone, back to st: the
// state before the halt, whose reason is named when it still holds new buys.
func (a *Alerts) haltLifted(st State, t HaltTrigger, now time.Time) {
	line := "주체: 자동 · 이유: " + triggerText[string(t)] + "이 풀려 정지 전 상태로 돌아갑니다."
	if st.Halt != HaltActive && st.Reason != "" {
		reason := st.Reason
		if text, ok := triggerText[reason]; ok {
			reason = text
		}
		line += "\n정지 전 이유: " + reason
	}
	a.send("자동 해제: "+haltText[st.Halt], line, colorResume, now, true)
}

// liveAllowed alerts that the owner allowed live orders on the web.
func (a *Alerts) liveAllowed(now time.Time) {
	a.send("실주문 허용", "웹에서 실주문(live)을 허용했습니다. 증권사와 대사한 뒤 정지 상태로 기다리며, 웹에서 재개해야 주문합니다.",
		colorHalt, now, false)
}

// hoursDisagree alerts that the broker's market hours do not have market's session open while the
// holiday table does: a live engine orders nothing there until they agree.
func (a *Alerts) hoursDisagree(market string, now time.Time) {
	a.send("장 운영 시간 불일치", fmt.Sprintf("증권사의 %s 장 운영 시간이 휴장일 표와 맞지 않거나 읽히지 않습니다. 맞을 때까지 이 시장에는 주문하지 않습니다.", market),
		colorReject, now, false)
}

// calendarFailed alerts that the holiday calendar refresh has problems: the built-in tables answer
// for what is missing.
func (a *Alerts) calendarFailed(problems []string, now time.Time) {
	a.send("휴장일 표 갱신 실패", strings.Join(problems, "\n")+"\n받지 못한 날은 내장 휴장일 표로 판단합니다(표에 없는 해의 평일에는 주문하지 않습니다).",
		colorReject, now, false)
}

// calendarRecovered alerts that a refresh of the holiday calendar had no problem again.
func (a *Alerts) calendarRecovered(now time.Time) {
	a.send("휴장일 표 갱신 복구", "증권사 장 운영 캘린더를 다시 받았습니다.", colorResume, now, false)
}

// calendarDisagrees alerts the days the fetched calendar and the built-in tables answer differently
// (lines), of which the stricter answer holds.
func (a *Alerts) calendarDisagrees(lines []string, now time.Time) {
	if len(lines) > calendarListed {
		lines = append(lines[:calendarListed:calendarListed], fmt.Sprintf("외 %d일", len(lines)-calendarListed))
	}
	a.send("휴장일 표 불일치", "증권사 장 운영 캘린더와 내장 휴장일 표가 다릅니다. 보수적인 쪽(휴장, 늦은 개장, 이른 마감)으로 판단합니다.\n"+
		strings.Join(lines, "\n"), colorReject, now, false)
}

// symbolFlagged alerts that symbol's orders are blocked for flags (all orders or buys, as the flags
// say), or no longer blocked (no flags).
func (a *Alerts) symbolFlagged(symbol string, flags []string, now time.Time) {
	if len(flags) == 0 {
		a.send("종목 주문 금지 해제", "**"+stockMark(symbol)+"**: 조건이 풀려 다시 주문할 수 있습니다.", colorResume, now, false)
		return
	}
	title := "종목 매수 금지"
	for _, f := range flags {
		if flagStopsAll[f] {
			title = "종목 주문 금지"
		}
	}
	a.send(title, "**"+stockMark(symbol)+"**: "+flagsText(flags)+". 풀리면 저절로 다시 주문합니다.", colorReject, now, false)
}

// splitHeldText is why a symbol's orders wait for a split, for the alert.
var splitHeldText = map[string]string{
	splitMissing:  "가격이 앞 장에서 분할·병합만큼 크게 뛰었는데 분할 자료가 없습니다. 봇이 분할 여부를 조사해 분할이 아니면 풉니다. 그 전에 분할 자료나 일봉이 들어오면 저절로 풀립니다. 그때까지 평가에는 뛰기 전 가격을 씁니다.",
	splitMismatch: "들어온 분할·병합 자료가 가격이나 원장과 맞지 않습니다. 봇은 풀 수 없고, 자료나 가격이 맞으면 풀립니다.",
	splitBroker:   "분할·병합으로 보이는 만큼 증권사의 보유 수량이 원장과 다릅니다. 봇은 풀 수 없고, 수량이 맞으면 풀립니다.",
}

// splitHeld alerts that symbol's orders are blocked until its split is told: why is the reason
// (Engine.watchSplits).
func (a *Alerts) splitHeld(symbol, why string, now time.Time) {
	a.send("종목 주문 금지(액면분할·병합 의심)", "**"+stockMark(symbol)+"**: "+splitHeldText[why]+"\n풀리면 저절로 다시 주문합니다. 증권사 앱에서 보유 수량을 확인하세요.",
		colorReject, now, false)
}

// splitCleared alerts that symbol's orders no longer wait for a split.
func (a *Alerts) splitCleared(symbol string, now time.Time) {
	a.send("종목 주문 금지 해제(액면분할·병합)", "**"+stockMark(symbol)+"**: 확인이 끝나 다시 주문할 수 있습니다.", colorResume, now, false)
}

// splitReleased alerts that the bot told that the jump of symbol's price from ref to price is no split, and
// why: its reason and the links it found.
func (a *Alerts) splitReleased(symbol, currency string, ref, price float64, reason string, evidence []string, now time.Time) {
	a.send("종목 주문 금지 해제(봇 조사: 분할 아님)", fmt.Sprintf("**%s**: %s에서 %s(으)로 뛴 것을 봇이 조사해 액면분할·병합이 아니라고 보고 풀었습니다. "+
		"손익은 읽은 가격으로 셉니다. 정지 상태는 바꾸지 않았고 손실 한도는 다음 확인부터 규칙대로 봅니다. 나중에 분할 자료가 들어오면 자료대로 바로잡고 알립니다.\n사유: %s\n근거: %s",
		stockMark(symbol), priceText(ref, currency), priceText(price, currency), reason, strings.Join(evidence, "\n")), colorResume, now, false)
}

// splitBooked alerts that the ledger counts s: its holding of before shares is after shares. released says
// that the bot had told it was no split.
func (a *Alerts) splitBooked(s BookedSplit, before, after float64, released bool, now time.Time) {
	number := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	name := "액면분할"
	if s.ratio() < 1 {
		name = "액면병합"
	}
	text := fmt.Sprintf("**%s**: %s일부터 %s주가 %s주입니다. 원장의 보유를 %s주에서 %s주로 셉니다(1주 미만은 현금).", stockMark(s.Symbol),
		s.Effective, number(s.Denominator), number(s.Numerator), number(before), number(after))
	if released {
		text += "\n봇이 분할이 아니라고 보고 풀었던 종목입니다. 분할 자료를 따라 수량과 그 뒤의 손익을 다시 계산했습니다."
	}
	a.send(name+" 반영", text, colorResume, now, false)
}

// buysHeld alerts that market's buys are held for reason ("sidecar", "unknown"), or no longer ("").
func (a *Alerts) buysHeld(market, reason string, now time.Time) {
	switch reason {
	case "":
		a.send("신규 매수 보류 해제", market+" 시장의 신규 매수를 다시 합니다.", colorResume, now, false)
	case "sidecar":
		a.send("신규 매수 보류", market+" 시장: 지수가 전일 종가에서 크게 움직여 사이드카로 추정합니다. 풀릴 때까지 신규 매수를 하지 않습니다.",
			colorReject, now, false)
	default:
		a.send("신규 매수 보류", market+" 시장: 서킷브레이커·사이드카 판단에 쓰는 지수를 읽지 못했습니다. 읽힐 때까지 신규 매수를 하지 않습니다.",
			colorReject, now, false)
	}
}

// stopLine is "**name(symbol)** 3주 · 묶음 dca · 손절가 9,000원" of a broker stop.
func stopLine(s Stop) string {
	return fmt.Sprintf("**%s** %s주 · 묶음 %s · 손절가 %s", stockMark(s.Symbol), strconv.FormatFloat(s.Quantity, 'f', -1, 64), s.Sleeve,
		priceText(s.Trigger, s.Currency))
}

// stopFired alerts that the broker stop s triggered: the broker sells the holding, and the fill follows.
func (a *Alerts) stopFired(s Stop, now time.Time) {
	a.send("증권사 손절 발동", stopLine(s)+"\n증권사에 걸어 둔 손절이 발동해 매도 주문이 나갔습니다. 체결은 따로 알립니다.", colorHalt, now, false)
}

// stopRefused alerts the broker's refusal of the stop s with its error code: the holding has no stop.
func (a *Alerts) stopRefused(s Stop, code string, now time.Time) {
	a.send("증권사 손절 등록 거절", stopLine(s)+" — "+code+"\n이 보유에는 증권사 손절이 걸려 있지 않습니다. 30분 뒤 다시 시도합니다.",
		colorReject, now, false)
}

// stopUnplaced alerts that the stop s was given up: its placing got no answer and the broker shows none.
func (a *Alerts) stopUnplaced(s Stop, now time.Time) {
	a.send("증권사 손절 등록 확인 안 됨", stopLine(s)+"\n증권사의 답을 받지 못했고 증권사 목록에도 없어 걸리지 않은 것으로 봅니다. 지금 이 보유에는 손절이 없을 수 있습니다. "+
		"처음 보낸 때부터 30분 뒤 다시 겁니다.", colorReject, now, false)
}

// stopSpill alerts only the part of a stop fill taken from other sleeves of the bot.
func (a *Alerts) stopSpill(key sleeveSymbol, shares float64, now time.Time) {
	a.send("증권사 손절로 다른 묶음 주식까지 매도", fmt.Sprintf("**%s** · 묶음 %s\n이 묶음의 손절로 다른 묶음이 보유한 %s도 팔렸습니다. "+
		"봇 전체 보유량을 넘지 않아 이 사유로는 거래를 정지하지 않았습니다. 매도 내역과 묶음별 잔여 수량을 확인하세요.",
		stockMark(key.symbol), key.sleeve, sharesText(shares)), colorReject, now, false)
}

// oversold alerts that the bot sold shares more of symbol than it held: a stop that came late sold too.
func (a *Alerts) oversold(symbol string, shares float64, now time.Time) {
	a.send("봇이 가진 것보다 많이 팔림", fmt.Sprintf("**%s** %s\n뒤늦게 걸린 증권사 손절과 다른 매도가 함께 체결돼, 봇의 것이 아닌 주식까지 이만큼 팔렸습니다. "+
		"원장에는 봇의 주식만 판 것으로 적었고 거래를 정지했습니다. 증권사 앱에서 이 종목의 매도 내역과 남은 수량을 확인한 뒤 웹에서 재개하세요. "+
		"판 주식을 자동으로 다시 사지는 않습니다.", stockMark(symbol), sharesText(shares)), colorHalt, now, false)
}

// stopGone alerts that the broker no longer shows the stop s and it placed no order: canceled in the
// app, or by the broker.
func (a *Alerts) stopGone(s Stop, now time.Time) {
	a.send("증권사 손절이 사라짐", stopLine(s)+"\n증권사에 걸어 둔 손절이 주문 없이 없어졌습니다(앱에서 취소했거나 증권사가 취소). 조건이 맞으면 다시 겁니다.",
		colorReject, now, false)
}

// stopBelow alerts that a sleeve's holding of symbol trades at or below its stop's trigger, so no stop
// can be placed for it.
func (a *Alerts) stopBelow(sleeve, symbol string, now time.Time) {
	a.send("손절선 아래: 증권사 손절 없음", fmt.Sprintf("**%s** · 묶음 %s\n현재가가 이미 손절가 이하라 증권사에 손절을 걸 수 없습니다. "+
		"가격이 손절가 위로 돌아오면 겁니다. 그때까지 이 보유는 전략 규칙만 따릅니다.", stockMark(symbol), sleeve), colorReject, now, false)
}

// mismatch alerts a reconciliation with broker that failed: the engine halts until it passes.
func (a *Alerts) mismatch(broker Broker, now time.Time) {
	a.send("대사 불일치", fmt.Sprintf("%s 브로커의 주문·보유가 원장과 맞지 않아 정지했습니다. 원인을 확인한 뒤 웹에서 재개하세요. "+
		"증권사 앱에서 직접 판 주식이 있으면 거래 패널의 '앱에서 판 주식'에 적어야 맞습니다.", broker),
		colorHalt, now, false)
}

// failedChecks names the checks of v that failed: the sleeve's, the account's, then the quote book's.
func failedChecks(v RiskVerdict) string {
	var book []RiskCheck
	if v.Book != nil {
		book = v.Book.Checks
	}
	var parts []string
	for _, r := range []struct {
		label  string
		checks []RiskCheck
	}{{"묶음", v.Sleeve.Checks}, {"계좌", v.Account.Checks}, {"호가", book}} {
		if names := failedNames(r.checks); names != "" {
			parts = append(parts, r.label+" "+names)
		}
	}
	return strings.Join(parts, " · ")
}

// failedNames names the checks of checks that failed, by commas.
func failedNames(checks []RiskCheck) string {
	var names []string
	for _, c := range checks {
		if !c.OK {
			names = append(names, c.Check)
		}
	}
	return strings.Join(names, ", ")
}
