package stocks

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"stocks/internal/shared"
)

// Weekly review: every Sunday at the review time (Seoul, 20:00 unless STOCKS_WEEKLY_REVIEW_TIME says
// otherwise) one review of the week, Monday to Sunday, is stored and posted to the Discord trading
// channel. Its numbers are code's: the trading ledger's week (the cmd/server function over
// trading.API.Week: each sleeve's and the account's return and worst day-end decline, the S&P 500 ETF
// held as it is over the same week, the account's S&P 500 exposure, the week's orders, holds,
// rejections and the server's own halts by reason), the theses decided or canceled in the week with the
// misses listed, and next week's schedule (the watchlist's earnings, the FOMC and CPI releases, closures
// and option expiries).
//
// With STOCKS_DEEPSEEK_API_KEY, DeepSeek adds a few sentences reading those numbers: it gets the
// rates and counts only (no symbol, name, price, amount or holding), writes no number itself (a
// sentence with a digit is dropped) and nothing reads its sentences back: the trading engine decides
// without them. A call costs what its reported tokens cost at the list price (weeklyInputUSD,
// weeklyOutputUSD at weeklyUSDKRW); before calling, the most it could cost is reserved against
// weeklyBudgetKRW a Seoul month, and the review goes out without sentences when that would pass the
// budget, or when the call fails. The prompt, the answer, the tokens and the cost are stored with the
// review.
//
// The review of a week is due at its Sunday's time and is made once (weekly_reviews): a server that
// was off then makes it when it starts, marked late, as long as that week is the latest one due, so a
// missed week is sent once and older missed weeks are not. A failed post is logged and kept on the
// row; it is not tried again. Symbols and message text stay out of the log.

const (
	weeklyDefaultTime = "20:00"
	// weeklyLate is how long after its time a review still counts as on time.
	weeklyLate = time.Hour
	// weeklyBudgetKRW bounds the DeepSeek cost of the reviews of one Seoul month, in won.
	weeklyBudgetKRW = 1000
	// The list price of the default model (deepseek-flash) at its peak hours, per million tokens: a
	// prompt token at the cache-miss price, an answer token; and the won per dollar of the budget.
	weeklyInputUSD  = 0.30
	weeklyOutputUSD = 1.20
	weeklyUSDKRW    = 1400
	// weeklyMaxOutput is the max_tokens of the answer: a few short sentences, and the hidden thinking
	// some servers of the model bill as answer (400 left the first review without any).
	weeklyMaxOutput = 4000
	weeklyLines     = 4
	weeklyLineMax   = 150
	weeklyAITimeout = 90 * time.Second
	// weeklyListMax reviews answer GET /api/stocks/weekly-reviews, newest first.
	weeklyListMax = 26
)

// The AI states of a review.
const (
	weeklyAIOK         = "ok"
	weeklyAIOff        = "off"         // no STOCKS_DEEPSEEK_API_KEY
	weeklyAIOverBudget = "over_budget" // the reserve would pass the month's budget
	weeklyAIFailed     = "failed"      // the call failed
	weeklyAIRejected   = "rejected"    // no sentence of the answer passed the checks
	weeklyAIPending    = "pending"     // claimed, the call not finished
)

// WeeklyTradingFunc reads the trading ledger's week of trading days from (Monday) through to (Sunday).
type WeeklyTradingFunc func(ctx context.Context, from, to string) (WeeklyTrading, error)

// WeeklyTrading is the trading part of a review (trading.Week): rates are fractions, Benchmark the S&P
// 500 ETF held as it is over the same week (the trading record's benchmark), SP500 the account's S&P
// 500 exposure when the review was made. Counts are reasons and how many decisions had them.
type WeeklyTrading struct {
	Running   bool          `json:"running"`
	Mode      string        `json:"mode"`
	Sleeves   []WeeklyBook  `json:"sleeves"`
	Account   WeeklyBook    `json:"account"`
	Benchmark *float64      `json:"benchmark"`
	SP500     *float64      `json:"sp500"`
	Orders    []WeeklyCount `json:"orders"`
	Held      []WeeklyCount `json:"held"`
	Rejected  []WeeklyCount `json:"rejected"`
	Halts     []WeeklyCount `json:"halts"`
	// AB is paper book A against book B up to the end of the week; nil without a book B or before both
	// closed a day since it started (and in reviews stored before there was one).
	AB *WeeklyAB `json:"ab"`
}

// WeeklyAB is the paper books' comparison (trading.Comparison) over the Days trading days From to To
// both closed since book B started: Enough whether Days reaches MinDays, the least a decision needs.
// The owner's bar (docs/trading.md 11 '해석할 때'): ReturnGain how much higher book B's yearly return
// is, SharpeGain how much higher its Sharpe ratio, DrawdownRise how much deeper its maximum drawdown,
// DrawdownLimit the deepening allowed (fractions but the ratio), Pass the verdict and Decision what it
// says of book B: adopt, keep or early. Decision is "" in reviews made under the earlier bar, whose
// Pass is not this bar's.
type WeeklyAB struct {
	From          string       `json:"from"`
	To            string       `json:"to"`
	Days          int          `json:"days"`
	MinDays       int          `json:"minDays"`
	Enough        bool         `json:"enough"`
	A             WeeklyABBook `json:"a"`
	B             WeeklyABBook `json:"b"`
	ReturnGain    float64      `json:"returnGain"`
	SharpeGain    float64      `json:"sharpeGain"`
	DrawdownRise  float64      `json:"drawdownRise"`
	DrawdownLimit float64      `json:"drawdownLimit"`
	Pass          bool         `json:"pass"`
	Decision      string       `json:"decision"`
}

// WeeklyABBook is one paper book over the compared days: its return, that return a year, its deepest
// fall from a high, its yearly volatility, its yearly Sharpe, Sortino and Calmar ratios and its yearly
// turnover (the ratios are 0 in reviews made before they were kept).
type WeeklyABBook struct {
	Return      float64 `json:"return"`
	CAGR        float64 `json:"cagr"`
	MaxDrawdown float64 `json:"maxDrawdown"`
	Volatility  float64 `json:"volatility"`
	Sharpe      float64 `json:"sharpe"`
	Sortino     float64 `json:"sortino"`
	Calmar      float64 `json:"calmar"`
	Turnover    float64 `json:"turnover"`
}

// abDecisionText is a decision on book B in the review's words.
var abDecisionText = map[string]string{"adopt": "B 채택", "keep": "유지", "early": "판단 이르다"}

// abBar is the owner's bar in the review's words.
func abBar(ab *WeeklyAB) string {
	return fmt.Sprintf("연수익↑·샤프↑, 최대 낙폭 +%.3g%%p 이내, 최소 %d거래일", ab.DrawdownLimit*100, ab.MinDays)
}

// abVerdict is the comparison's decision and verdict in the review's words. Days too few to judge say
// neither the yearly return nor whether it passes.
func abVerdict(ab *WeeklyAB) string {
	if ab.Decision == "" {
		return "판정 없음(이전 기준으로 만든 회고)"
	}
	rest := fmt.Sprintf("샤프 %+.2f · 최대 낙폭 %+.2f%%p(허용 +%.3g%%p)", ab.SharpeGain, ab.DrawdownRise*100, ab.DrawdownLimit*100)
	if !ab.Enough {
		return fmt.Sprintf("%s · %s (표본 부족 %d일/최소 %d일, 참고만)", abDecisionText[ab.Decision], rest, ab.Days, ab.MinDays)
	}
	pass := "미통과"
	if ab.Pass {
		pass = "통과"
	}
	return fmt.Sprintf("%s · 연수익 %+.2f%%p · %s → %s", abDecisionText[ab.Decision], ab.ReturnGain*100, rest, pass)
}

// yearly is a figure made yearly as format writes it; "" while the days compared are too few to judge
// (Enough false), as on the screen.
func (ab *WeeklyAB) yearly(format string, v float64) string {
	if !ab.Enough {
		return ""
	}
	return fmt.Sprintf(format, v)
}

// WeeklyBook is one sleeve's (or the account's, ID "") week: return and worst decline, nil without the
// snapshots to measure them.
type WeeklyBook struct {
	ID       string   `json:"id"`
	Return   *float64 `json:"return"`
	Drawdown *float64 `json:"drawdown"`
}

// WeeklyCount is how many decisions had one reason.
type WeeklyCount struct {
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

// WeeklyTheses are the owner's theses decided in the week (achieved: hits, expired: misses) and
// canceled in it, the misses listed, and the scorecard's total so far.
type WeeklyTheses struct {
	Achieved int          `json:"achieved"`
	Missed   int          `json:"missed"`
	Canceled int          `json:"canceled"`
	Misses   []WeeklyMiss `json:"misses"`
	Judged   int          `json:"judged"`
	HitRate  *float64     `json:"hitRate"`
}

// WeeklyMiss is one expired thesis: Close is its deciding close on Date, nil when it expired without one.
type WeeklyMiss struct {
	Symbol    string   `json:"symbol"`
	Name      string   `json:"name"`
	Currency  string   `json:"currency"`
	Direction string   `json:"direction"`
	Start     float64  `json:"start"`
	Target    float64  `json:"target"`
	Deadline  string   `json:"deadline"`
	Date      *string  `json:"date"`
	Close     *float64 `json:"close"`
}

// WeeklySchedule is next week, From (Monday) to To (Sunday). Rebalances are the index reviews' closes
// and MSCI's announcements, Distributions the auto-trading ETFs' projected distribution ex-dates (both
// absent from a review made before they were listed).
type WeeklySchedule struct {
	From          string          `json:"from"`
	To            string          `json:"to"`
	Earnings      []ScheduleEvent `json:"earnings"`
	Indicators    []ScheduleEvent `json:"indicators"`
	Closures      []ScheduleEvent `json:"closures"`
	Expiries      []ScheduleEvent `json:"expiries"`
	Rebalances    []ScheduleEvent `json:"rebalances"`
	Distributions []ScheduleEvent `json:"distributions"`
}

// WeeklyReport is the numbers of the week starting Monday Week and ending Sunday To. Trading is nil
// when the ledger could not be read.
type WeeklyReport struct {
	Week     string         `json:"week"`
	To       string         `json:"to"`
	Trading  *WeeklyTrading `json:"trading"`
	Theses   WeeklyTheses   `json:"theses"`
	Schedule WeeklySchedule `json:"schedule"`
}

// WeeklyAI is what DeepSeek added: Status (ok, off, over_budget, failed, rejected, pending), the
// sentences kept and what the call cost in won.
type WeeklyAI struct {
	Status  string   `json:"status"`
	Model   *string  `json:"model"`
	Lines   []string `json:"lines"`
	CostKRW float64  `json:"costKrw"`
}

// WeeklyReview is one stored review: Late when it was made after its time (the server was off), SentAt
// when the Discord post went out (nil: not posted).
type WeeklyReview struct {
	WeeklyReport
	CreatedAt string   `json:"createdAt"`
	Late      bool     `json:"late"`
	SentAt    *string  `json:"sentAt"`
	AI        WeeklyAI `json:"ai"`
}

// WeeklyReviews answers GET /api/stocks/weekly-reviews: whether this server makes reviews and when
// (Seoul "HH:MM"), whether it posts them to Discord and adds DeepSeek sentences, the month's AI
// budget and cost so far in won, and the newest weeklyListMax reviews.
type WeeklyReviews struct {
	On           bool           `json:"on"`
	Time         *string        `json:"time"`
	Discord      bool           `json:"discord"`
	AI           bool           `json:"ai"`
	BudgetKRW    float64        `json:"budgetKrw"`
	MonthCostKRW float64        `json:"monthCostKrw"`
	Items        []WeeklyReview `json:"items"`
}

// weeklyState is what the running loop reports to the handler.
type weeklyState struct {
	at          MorningTime
	discord, ai bool
}

// ParseWeeklyTime reads STOCKS_WEEKLY_REVIEW_TIME: "HH:MM" (24-hour, Seoul), empty for 20:00.
func ParseWeeklyTime(v string) (MorningTime, error) {
	return parseClock(v, weeklyDefaultTime, "STOCKS_WEEKLY_REVIEW_TIME")
}

// weeklyRun is the review loop of one process.
type weeklyRun struct {
	s       *Server
	at      MorningTime
	link    string                              // the page's review tab; "" for none
	post    func(context.Context, []byte) error // the trading channel; nil stores only
	trading WeeklyTradingFunc                   // nil: no trading part
	ai      *deepseekClient                     // nil: no sentences
	handled string                              // the Monday of the week this process made or found made
}

// RunWeeklyReview makes the weekly reviews until ctx ends, looking once a minute: trading reads the
// ledger's week, post sends to the Discord trading channel (nil: stored and shown on the page only),
// link is the page the title links to.
func (s *Server) RunWeeklyReview(ctx context.Context, at MorningTime, link string, post func(context.Context, []byte) error,
	trading WeeklyTradingFunc) {
	r := &weeklyRun{s: s, at: at, link: link, post: post, trading: trading, ai: newDeepseekClient()}
	s.weekly.Store(&weeklyState{at: at, discord: post != nil, ai: r.ai != nil})
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		r.tick(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// weeklyDue is the latest week whose review is due at now: its Monday and Sunday (Seoul dates) and
// the time it was due, Sunday at at.
func weeklyDue(now time.Time, at MorningTime) (monday, sunday string, due time.Time) {
	local := now.In(shared.Seoul)
	day := time.Date(local.Year(), local.Month(), local.Day(), at.hour, at.minute, 0, 0, shared.Seoul)
	due = day.AddDate(0, 0, -int(local.Weekday()))
	if now.Before(due) {
		due = due.AddDate(0, 0, -7)
	}
	return due.AddDate(0, 0, -6).Format(shared.DateLayout), due.Format(shared.DateLayout), due
}

// tick makes the review of the latest week due unless it exists.
func (r *weeklyRun) tick(ctx context.Context, now time.Time) {
	week, sunday, due := weeklyDue(now, r.at)
	if r.handled == week {
		return
	}
	var made int
	if err := r.s.db.QueryRowContext(ctx, `SELECT count(*) FROM weekly_reviews WHERE week = ?`, week).Scan(&made); err != nil {
		log.Printf("weekly review: %v", err)
		return
	}
	r.handled = week
	if made > 0 {
		return
	}
	late := now.After(due.Add(weeklyLate))
	rep, err := r.s.weeklyReport(ctx, week, sunday, now, r.trading)
	if err != nil {
		log.Printf("weekly review: %v", err)
		return
	}
	review, err := r.s.claimWeekly(ctx, rep, now, late)
	if err != nil || review == nil {
		if err != nil {
			log.Printf("weekly review: %v", err)
		}
		return
	}
	review.AI = r.summarize(ctx, rep, now)
	if r.post == nil {
		log.Print("weekly review stored")
		return
	}
	body, err := json.Marshal(weeklyMessage(*review, r.link))
	if err != nil {
		log.Printf("weekly review: %v", err)
		return
	}
	if err := r.post(ctx, body); err != nil {
		log.Printf("weekly review not sent: %v", err)
		if _, err := r.s.db.ExecContext(ctx, `UPDATE weekly_reviews SET send_error = ? WHERE week = ?`, "post failed", week); err != nil {
			log.Printf("weekly review: %v", err)
		}
		return
	}
	if _, err := r.s.db.ExecContext(ctx, `UPDATE weekly_reviews SET sent_at = ? WHERE week = ?`, time.Now().UnixMilli(), week); err != nil {
		log.Printf("weekly review sent, not recorded: %v", err)
		return
	}
	log.Print("weekly review sent")
}

// claimWeekly stores rep as made at now with the AI pending; nil when the week has a review already.
func (s *Server) claimWeekly(ctx context.Context, rep WeeklyReport, now time.Time, late bool) (*WeeklyReview, error) {
	data, err := json.Marshal(rep)
	if err != nil {
		return nil, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO weekly_reviews (week, created_at, late, report, ai_status) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (week) DO NOTHING`, rep.Week, now.UnixMilli(), late, string(data), weeklyAIPending)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return nil, err
	}
	return &WeeklyReview{WeeklyReport: rep, CreatedAt: now.UTC().Format(time.RFC3339), Late: late,
		AI: WeeklyAI{Status: weeklyAIPending, Lines: []string{}}}, nil
}

// ---- the numbers ----

// weeklyReport is the numbers of the week from Monday week to Sunday sunday, made at now.
func (s *Server) weeklyReport(ctx context.Context, week, sunday string, now time.Time, trading WeeklyTradingFunc) (WeeklyReport, error) {
	next := addDate(sunday, 1)
	rep := WeeklyReport{Week: week, To: sunday, Theses: WeeklyTheses{Misses: []WeeklyMiss{}},
		Schedule: WeeklySchedule{From: next, To: addDate(next, 6), Earnings: []ScheduleEvent{},
			Indicators: indicatorEvents(next, addDate(next, 6)), Closures: closureEvents(next, addDate(next, 6)),
			Expiries: expiryEvents(next, addDate(next, 6)), Rebalances: indexReviewEvents(next, addDate(next, 6)),
			Distributions: []ScheduleEvent{}}}
	distributions, err := s.distributionSchedule(ctx, next, addDate(next, 6))
	if err != nil {
		return rep, err
	}
	rep.Schedule.Distributions = distributions
	if trading != nil {
		t, err := trading(ctx, week, sunday)
		if err != nil {
			// The rest of the review still goes out; the page and the message say the ledger was not read.
			log.Printf("weekly review: the trading week: %v", err)
		} else {
			rep.Trading = &t
		}
	}
	if s.stocks == nil {
		return rep, nil
	}
	uid, found, err := s.ownerID(ctx)
	if err != nil || !found {
		return rep, err
	}
	if rep.Theses, err = s.weeklyTheses(ctx, uid, week, sunday, now); err != nil {
		return rep, err
	}
	if s.events != nil {
		events, err := s.events.list(ctx, uid, now)
		if err != nil {
			return rep, err
		}
		for _, e := range events.Events {
			if e.Kind == "earnings" && e.Date >= rep.Schedule.From && e.Date <= rep.Schedule.To {
				rep.Schedule.Earnings = append(rep.Schedule.Earnings, ScheduleEvent{Date: e.Date, Time: earningsTiming(e.Timing),
					Market: stockMarketOf(e.Symbol), Title: e.Name, Symbol: new(e.Symbol), Estimated: e.Estimated})
			}
		}
	}
	return rep, nil
}

// earningsTiming names an earnings release's timing ("장 전", "장 후"); nil when unknown.
func earningsTiming(timing *string) *string {
	switch {
	case timing == nil:
		return nil
	case *timing == "pre":
		return new("장 전")
	case *timing == "post":
		return new("장 후")
	}
	return nil
}

// weeklyTheses are uid's theses decided (the deciding date, or the deadline of an expiry without
// one) or canceled within Monday week to Sunday sunday, and the scorecard's total at now.
func (s *Server) weeklyTheses(ctx context.Context, uid int64, week, sunday string, now time.Time) (WeeklyTheses, error) {
	out := WeeklyTheses{Misses: []WeeklyMiss{}}
	monday, err := time.ParseInLocation(shared.DateLayout, week, shared.Seoul)
	if err != nil {
		return out, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT symbol, name, currency, direction, status, start_price, target_price, deadline,
		resolved_date, resolved_price FROM stock_theses WHERE user_id = ? AND (
			status IN ('achieved', 'expired') AND coalesce(resolved_date, deadline) BETWEEN ? AND ?
			OR status = 'canceled' AND canceled_at >= ? AND canceled_at < ?)
		ORDER BY coalesce(resolved_date, deadline), id`,
		uid, week, sunday, monday.UnixMilli(), monday.AddDate(0, 0, 7).UnixMilli())
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var m WeeklyMiss
		var status string
		var date sql.NullString
		var price sql.NullFloat64
		if err := rows.Scan(&m.Symbol, &m.Name, &m.Currency, &m.Direction, &status, &m.Start, &m.Target, &m.Deadline,
			&date, &price); err != nil {
			return out, err
		}
		switch status {
		case thesisAchieved:
			out.Achieved++
		case thesisCanceled:
			out.Canceled++
		default:
			out.Missed++
			if date.Valid {
				m.Date = new(date.String)
			}
			if price.Valid {
				m.Close = new(price.Float64)
			}
			out.Misses = append(out.Misses, m)
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	rows.Close()
	score, err := s.thesisScorecard(ctx, uid, now)
	if err != nil {
		return out, err
	}
	out.Judged, out.HitRate = score.Total.Judged, score.Total.HitRate
	return out, nil
}

// ---- the AI sentences ----

// weeklySystem is the instruction of the call.
const weeklySystem = `너는 개인 페이퍼 자동투자 계좌의 주간 회고에 붙일 해석 문장을 한국어로 쓴다. 주어진 집계만 근거로 두 문장에서 네 문장까지 쓴다.
- 아라비아 숫자를 쓰지 않는다. 숫자는 표에 이미 있으니 "조금", "크게", "앞섰다", "뒤졌다", "없었다" 같은 말로 비교한다.
- 집계에 없는 사실·원인·전망을 지어내지 않는다. 원인을 알 수 없으면 무엇을 확인하면 되는지만 말한다.
- 매수·매도 권유나 전략·한도를 바꾸라는 말을 쓰지 않는다.
- 머리말, 번호, 글머리표, 마크다운 없이 문장만 줄바꿈으로 나눠 쓴다.`

// weeklyPrompt is the user message: the review's rates and counts, with no symbol, name, price,
// amount or holding.
func weeklyPrompt(rep WeeklyReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "주간 회고 집계 (%s ~ %s)\n", rep.Week, rep.To)
	b.WriteString("[페이퍼 운용]\n")
	if t := rep.Trading; t == nil {
		b.WriteString("- 원장을 읽지 못함\n")
	} else {
		if !t.Running {
			b.WriteString("- 이 서버에서 엔진이 돌지 않음\n")
		}
		fmt.Fprintf(&b, "- 계좌: 주간 수익률 %s, 주간 최대 낙폭 %s\n", pctPlain(t.Account.Return, true), pctPlain(t.Account.Drawdown, false))
		for _, s := range t.Sleeves {
			fmt.Fprintf(&b, "- 묶음 %s: 주간 수익률 %s, 주간 최대 낙폭 %s\n", s.ID, pctPlain(s.Return, true), pctPlain(s.Drawdown, false))
		}
		fmt.Fprintf(&b, "- S&P 500 단순 보유(원화 상장 ETF): 주간 %s\n", pctPlain(t.Benchmark, true))
		fmt.Fprintf(&b, "- 계좌의 S&P 500 합산 노출: %s\n", pctPlain(t.SP500, false))
		fmt.Fprintf(&b, "- 주문(위험 검사 통과): %s\n", countsPlain(t.Orders))
		fmt.Fprintf(&b, "- 호가 보류: %s\n", countsPlain(t.Held))
		fmt.Fprintf(&b, "- 거절: %s\n", countsPlain(t.Rejected))
		fmt.Fprintf(&b, "- 자동 정지: %s\n", countsPlain(t.Halts))
		if ab := t.AB; ab != nil {
			for _, s := range []struct {
				name string
				book WeeklyABBook
			}{{"A(현행 규칙)", ab.A}, {"B(시험 설정)", ab.B}} {
				fmt.Fprintf(&b, "- 페이퍼 장부 %s, 비교 %d거래일: 누적 %+.2f%%%s, 최대 낙폭 %.2f%%, 변동성 %.2f%%, 샤프 %.2f, "+
					"소르티노 %.2f%s, 회전율 %.2f\n", s.name, ab.Days, s.book.Return*100, ab.yearly(", 연수익 %+.2f%%", s.book.CAGR*100),
					s.book.MaxDrawdown*100, s.book.Volatility*100, s.book.Sharpe, s.book.Sortino, ab.yearly(", 칼마 %.2f", s.book.Calmar),
					s.book.Turnover)
			}
			fmt.Fprintf(&b, "- 장부 비교 판정(%s): %s\n", abBar(ab), abVerdict(ab))
		}
	}
	th := rep.Theses
	fmt.Fprintf(&b, "[가설] 이번 주 맞음 %d건, 빗나감 %d건, 취소 %d건; 누적 판정 %d건, 누적 적중률 %s\n",
		th.Achieved, th.Missed, th.Canceled, th.Judged, pctPlain(th.HitRate, false))
	sc := rep.Schedule
	fmt.Fprintf(&b, "[다음 주 일정] 관심 종목 실적 %d건, 큰 지표 %d건, 휴장·조기 폐장 %d건, 옵션 만기 %d건, 지수 변경 %d건, ETF 분배락 %d건\n",
		len(sc.Earnings), len(sc.Indicators), len(sc.Closures), len(sc.Expiries), len(sc.Rebalances), len(sc.Distributions))
	return b.String()
}

// pctPlain is a fraction as "+1.23%" (signed) or "1.23%", "자료 없음" for nil.
func pctPlain(v *float64, signed bool) string {
	if v == nil {
		return "자료 없음"
	}
	if signed {
		return fmt.Sprintf("%+.2f%%", *v*100)
	}
	return fmt.Sprintf("%.2f%%", *v*100)
}

// countsPlain is "a 2, b 1", "없음" for none.
func countsPlain(counts []WeeklyCount) string {
	if len(counts) == 0 {
		return "없음"
	}
	parts := make([]string, len(counts))
	for i, c := range counts {
		parts[i] = fmt.Sprintf("%s %d", c.Reason, c.Count)
	}
	return strings.Join(parts, ", ")
}

// weeklyCost is the won cost of input prompt tokens and output answer tokens at the list price.
func weeklyCost(input, output int) float64 {
	return (float64(input)*weeklyInputUSD + float64(output)*weeklyOutputUSD) / 1e6 * weeklyUSDKRW
}

// monthStart is the start of the Seoul month of t.
func monthStart(t time.Time) time.Time {
	local := t.In(shared.Seoul)
	return time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, shared.Seoul)
}

// weeklyMonthCost is the AI cost of the reviews made in the Seoul month of now, in won.
func (s *Server) weeklyMonthCost(ctx context.Context, now time.Time) (float64, error) {
	start := monthStart(now)
	var cost float64
	err := s.db.QueryRowContext(ctx, `SELECT coalesce(sum(ai_cost_krw), 0) FROM weekly_reviews WHERE created_at >= ? AND created_at < ?`,
		start.UnixMilli(), start.AddDate(0, 1, 0).UnixMilli()).Scan(&cost)
	return cost, err
}

// summarize adds the AI sentences to the claimed review of rep within the month's budget, stores the
// call and returns what the review shows. A failure leaves the review without sentences.
func (r *weeklyRun) summarize(ctx context.Context, rep WeeklyReport, now time.Time) WeeklyAI {
	out := WeeklyAI{Status: weeklyAIOff, Lines: []string{}}
	save := func(prompt, answer string, usage deepseekUsage) WeeklyAI {
		var model any
		if out.Model != nil {
			model = *out.Model
		}
		if _, err := r.s.db.ExecContext(ctx, `UPDATE weekly_reviews SET ai_status = ?, ai_model = ?, ai_prompt = ?, ai_answer = ?,
			ai_lines = ?, ai_input_tokens = ?, ai_output_tokens = ?, ai_cost_krw = ? WHERE week = ?`,
			out.Status, model, nullText(prompt), nullText(answer), strings.Join(out.Lines, "\n"), usage.PromptTokens,
			usage.CompletionTokens, out.CostKRW, rep.Week); err != nil {
			log.Printf("weekly review: %v", err)
		}
		return out
	}
	if r.ai == nil {
		return save("", "", deepseekUsage{})
	}
	out.Model = new(r.ai.model)
	user := weeklyPrompt(rep)
	// A rune is at most one token for DeepSeek's tokenizer: the reserve bounds the call from above.
	estimate := utf8.RuneCountInString(weeklySystem) + utf8.RuneCountInString(user)
	reserve := weeklyCost(estimate, weeklyMaxOutput)
	spent, err := r.s.weeklyMonthCost(ctx, now)
	if err != nil {
		log.Printf("weekly review: %v", err)
		out.Status = weeklyAIFailed
		return save(user, "", deepseekUsage{})
	}
	if spent+reserve > weeklyBudgetKRW {
		log.Print("weekly review: the month's AI budget is spent: no AI sentences")
		out.Status = weeklyAIOverBudget
		return save(user, "", deepseekUsage{})
	}
	call, cancel := context.WithTimeout(ctx, weeklyAITimeout)
	defer cancel()
	answer, usage, err := r.ai.complete(call, weeklySystem, user, weeklyMaxOutput)
	if usage.PromptTokens > 0 || usage.CompletionTokens > 0 {
		out.CostKRW = weeklyCost(usage.PromptTokens, usage.CompletionTokens)
	} else {
		// Without the usage the call is counted at what it could have cost at most.
		out.CostKRW = reserve
	}
	if err != nil {
		log.Printf("weekly review: %v", err)
		out.Status = weeklyAIFailed
		return save(user, "", usage)
	}
	out.Lines = weeklyLinesOf(answer)
	out.Status = weeklyAIOK
	if len(out.Lines) == 0 {
		out.Status = weeklyAIRejected
	}
	return save(user, answer, usage)
}

// nullText is s, NULL when empty.
func nullText(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// weeklyLinesOf are the first weeklyLines sentences of an answer without list marks or markdown,
// each cut to weeklyLineMax characters. A line with a digit is dropped: the numbers are the code's.
func weeklyLinesOf(answer string) []string {
	out := []string{}
	for _, line := range strings.Split(answer, "\n") {
		line = strings.ReplaceAll(strings.TrimSpace(line), "**", "")
		line = digestText(digestBulletRe.ReplaceAllString(line, ""), weeklyLineMax)
		if line == "" || strings.ContainsFunc(line, unicode.IsDigit) {
			continue
		}
		if out = append(out, line); len(out) == weeklyLines {
			break
		}
	}
	return out
}

// ---- the Discord message ----

// weeklyMessage is the Discord message of a review: the trading week, the theses, next week's
// schedule and the AI sentences when there are any. It holds rates and counts, no won amount.
func weeklyMessage(r WeeklyReview, link string) discordMessage {
	title := fmt.Sprintf("주간 회고 · %s–%s", shortDate(r.Week), shortDate(r.To))
	if r.Late {
		title += " (서버가 꺼져 있어 늦게 보냄)"
	}
	trading := discordEmbed{Title: title, URL: link, Description: strings.Join(weeklyTradingLines(r.Trading), "\n"), Color: 0x3b82f6,
		Footer: &discordFooter{Text: "수익률·낙폭은 거래일 끝 스냅샷 기준 · 원화 금액은 웹 거래 패널과 /상태에서"}}
	out := discordMessage{Embeds: []discordEmbed{trading}}
	out.AllowedMentions.Parse = []string{}

	th := r.Theses
	head := []string{fmt.Sprintf("이번 주 판정 %d건: 맞음 %d · 빗나감 %d", th.Achieved+th.Missed, th.Achieved, th.Missed)}
	if th.Canceled > 0 {
		head[0] += fmt.Sprintf(" · 취소 %d", th.Canceled)
	}
	misses := make([]string, 0, len(th.Misses))
	for _, m := range th.Misses {
		misses = append(misses, missLine(m))
	}
	theses := discordEmbed{Title: "가설 성적표", Description: fitLines(head, misses, 1200, "건"), Color: 0x10b981}
	if th.HitRate != nil {
		theses.Footer = &discordFooter{Text: fmt.Sprintf("누적 판정 %d건 · 적중률 %.0f%%", th.Judged, *th.HitRate*100)}
	}
	out.Embeds = append(out.Embeds, theses)

	sc := r.Schedule
	out.Embeds = append(out.Embeds, discordEmbed{Title: fmt.Sprintf("다음 주 일정 · %s–%s", shortDate(sc.From), shortDate(sc.To)),
		Description: fitLines(nil, weeklyScheduleLines(sc), 1500, "건"), Color: 0x8b5cf6})

	if len(r.AI.Lines) > 0 {
		lines := make([]string, len(r.AI.Lines))
		for i, l := range r.AI.Lines {
			lines[i] = discordText(l, weeklyLineMax)
		}
		out.Embeds = append(out.Embeds, discordEmbed{Title: "AI 해석", Description: strings.Join(lines, "\n"), Color: 0x64748b,
			Footer: &discordFooter{Text: "DeepSeek이 위 집계만 보고 쓴 문장입니다. 숫자는 서버가 계산했고, 자동투자 판단에는 쓰지 않습니다."}})
	}
	return out
}

// pctText is a fraction as "+1.23%" (signed) or "1.23%", "—" for nil.
func pctText(v *float64, signed bool) string {
	if v == nil || math.IsNaN(*v) {
		return "—"
	}
	if signed {
		return fmt.Sprintf("%+.2f%%", *v*100)
	}
	return fmt.Sprintf("%.2f%%", *v*100)
}

// weeklyTradingLines are the trading week as message lines.
func weeklyTradingLines(t *WeeklyTrading) []string {
	if t == nil {
		return []string{"자동투자 원장을 읽지 못했습니다. 서버 로그를 확인하세요."}
	}
	var lines []string
	if !t.Running {
		lines = append(lines, "이 서버에서 자동투자 엔진이 돌지 않습니다(기록만 집계).")
	}
	lines = append(lines, fmt.Sprintf("**계좌** %s · 주간 최대 낙폭 %s", pctText(t.Account.Return, true), pctText(t.Account.Drawdown, false)))
	bench := "S&P 500 단순 보유 " + pctText(t.Benchmark, true)
	if t.Benchmark != nil && t.Account.Return != nil {
		bench += fmt.Sprintf(" · 계좌와 차이 %+.2f%%p", (*t.Account.Return-*t.Benchmark)*100)
	}
	lines = append(lines, bench, "S&P 500 합산 노출 "+pctText(t.SP500, false))
	for _, s := range t.Sleeves {
		lines = append(lines, fmt.Sprintf("- %s %s · 낙폭 %s", discordText(s.ID, 40), pctText(s.Return, true), pctText(s.Drawdown, false)))
	}
	for _, c := range []struct {
		label  string
		counts []WeeklyCount
	}{{"주문", t.Orders}, {"호가 보류", t.Held}, {"거절", t.Rejected}, {"자동 정지", t.Halts}} {
		lines = append(lines, "**"+c.label+"** "+countsText(c.counts))
	}
	if ab := t.AB; ab != nil {
		lines = append(lines, fmt.Sprintf("**장부 A·B** %s ~ %s (%d거래일)", ab.From, ab.To, ab.Days))
		for _, s := range []struct {
			name string
			book WeeklyABBook
		}{{"A", ab.A}, {"B", ab.B}} {
			lines = append(lines, fmt.Sprintf("- %s 누적 %+.2f%%%s · 최대 낙폭 %.2f%% · 샤프 %.2f · 소르티노 %.2f%s · 회전율 %.2f", s.name,
				s.book.Return*100, ab.yearly(" · 연수익 %+.2f%%", s.book.CAGR*100), s.book.MaxDrawdown*100, s.book.Sharpe, s.book.Sortino,
				ab.yearly(" · 칼마 %.2f", s.book.Calmar), s.book.Turnover))
		}
		lines = append(lines, "판정: "+abVerdict(ab))
	}
	return lines
}

// countsText is "a 2 · b 1" with markdown escaped, "없음" for none.
func countsText(counts []WeeklyCount) string {
	if len(counts) == 0 {
		return "없음"
	}
	parts := make([]string, len(counts))
	for i, c := range counts {
		parts[i] = fmt.Sprintf("%s %d", discordText(c.Reason, 60), c.Count)
	}
	return strings.Join(parts, " · ")
}

// missLine is one missed thesis: "**name** 상승 목표 … — 기한 12/18, 마지막 종가 …".
func missLine(m WeeklyMiss) string {
	direction := "상승"
	if m.Direction == "down" {
		direction = "하락"
	}
	line := fmt.Sprintf("**%s** %s 목표 %s (시작 %s) — 기한 %s", discordText(m.Name, morningNameMax), direction,
		priceText(&m.Target, m.Currency), priceText(&m.Start, m.Currency), shortDate(m.Deadline))
	if m.Close != nil {
		line += " · 판정 종가 " + priceText(m.Close, m.Currency)
	}
	return line
}

// weeklyScheduleLines are next week's items by date, each "12/22(화) 22:30 미국 CPI".
func weeklyScheduleLines(sc WeeklySchedule) []string {
	type item struct {
		e    ScheduleEvent
		kind string
	}
	var items []item
	for _, g := range []struct {
		kind   string
		events []ScheduleEvent
	}{{"휴장", sc.Closures}, {"지표", sc.Indicators}, {"실적", sc.Earnings}, {"만기", sc.Expiries}, {"지수", sc.Rebalances},
		{"ETF", sc.Distributions}} {
		for _, e := range g.events {
			items = append(items, item{e, g.kind})
		}
	}
	slices.SortStableFunc(items, func(a, b item) int { return strings.Compare(a.e.Date, b.e.Date) })
	if len(items) == 0 {
		return []string{"관심 종목 실적·큰 지표·휴장·만기·지수 변경·분배락이 없습니다."}
	}
	lines := make([]string, 0, len(items))
	for _, it := range items {
		line := weekdayDate(it.e.Date)
		if it.e.Time != nil {
			line += " " + *it.e.Time
		}
		title := discordText(it.e.Title, morningNameMax)
		if it.kind == "실적" {
			title = "**" + title + "**"
		}
		if it.e.Estimated {
			title += "(추정)"
		}
		lines = append(lines, fmt.Sprintf("%s · %s %s", line, it.kind, title))
	}
	return lines
}

// weekdayDate is "12/22(화)" of a YYYY-MM-DD date.
func weekdayDate(date string) string {
	d, err := time.Parse(shared.DateLayout, date)
	if err != nil {
		return date
	}
	return fmt.Sprintf("%s(%s)", shortDate(date), koreanWeekdays[d.Weekday()])
}

// ---- GET /api/stocks/weekly-reviews ----

func (s *Server) getWeeklyReviews(w http.ResponseWriter, r *http.Request, _ int64) {
	out, err := s.weeklyReviews(r.Context(), time.Now())
	if err != nil {
		shared.InternalError(w, "weekly reviews", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

func (s *Server) weeklyReviews(ctx context.Context, now time.Time) (WeeklyReviews, error) {
	out := WeeklyReviews{BudgetKRW: weeklyBudgetKRW, Items: []WeeklyReview{}}
	if st := s.weekly.Load(); st != nil {
		out.On, out.Time, out.Discord, out.AI = true, new(st.at.String()), st.discord, st.ai
	}
	var err error
	if out.MonthCostKRW, err = s.weeklyMonthCost(ctx, now); err != nil {
		return out, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT created_at, late, report, sent_at, ai_status, ai_model, ai_lines, ai_cost_krw
		FROM weekly_reviews ORDER BY week DESC LIMIT ?`, weeklyListMax)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var it WeeklyReview
		var created int64
		var report string
		var sent sql.NullInt64
		var model, lines sql.NullString
		if err := rows.Scan(&created, &it.Late, &report, &sent, &it.AI.Status, &model, &lines, &it.AI.CostKRW); err != nil {
			return out, err
		}
		if err := json.Unmarshal([]byte(report), &it.WeeklyReport); err != nil {
			return out, err
		}
		// A review made before index reviews and distributions were listed has neither.
		if it.Schedule.Rebalances == nil {
			it.Schedule.Rebalances = []ScheduleEvent{}
		}
		if it.Schedule.Distributions == nil {
			it.Schedule.Distributions = []ScheduleEvent{}
		}
		it.CreatedAt = time.UnixMilli(created).UTC().Format(time.RFC3339)
		if sent.Valid {
			it.SentAt = new(time.UnixMilli(sent.Int64).UTC().Format(time.RFC3339))
		}
		if model.Valid {
			it.AI.Model = new(model.String)
		}
		it.AI.Lines = []string{}
		if lines.Valid && lines.String != "" {
			it.AI.Lines = strings.Split(lines.String, "\n")
		}
		out.Items = append(out.Items, it)
	}
	return out, rows.Err()
}
