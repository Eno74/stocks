package stocks

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"stocks/internal/shared"
	"stocks/internal/testutil"
)

func TestParseWeeklyTime(t *testing.T) {
	at, err := ParseWeeklyTime("")
	if err != nil || at.String() != "20:00" {
		t.Fatalf("default = %v, %v; want 20:00", at, err)
	}
	if at, err = ParseWeeklyTime(" 7:05 "); err != nil || at.String() != "07:05" {
		t.Fatalf("7:05 = %v, %v", at, err)
	}
	if _, err := ParseWeeklyTime("25:00"); err == nil || !strings.Contains(err.Error(), "STOCKS_WEEKLY_REVIEW_TIME") {
		t.Fatalf("25:00: %v; want an error naming the variable", err)
	}
}

func TestWeeklyDue(t *testing.T) {
	at, _ := ParseWeeklyTime("")
	for _, c := range []struct{ now, week, sunday string }{
		{"2026-12-20 19:59", "2026-12-07", "2026-12-13"}, // Sunday before the time: the week before is the latest due
		{"2026-12-20 20:00", "2026-12-14", "2026-12-20"}, // at the time
		{"2026-12-21 09:00", "2026-12-14", "2026-12-20"}, // Monday after
		{"2026-12-26 23:59", "2026-12-14", "2026-12-20"}, // Saturday
		{"2026-12-27 21:00", "2026-12-21", "2026-12-27"},
	} {
		now := seoulAt(t, c.now)
		week, sunday, due := weeklyDue(now, at)
		if week != c.week || sunday != c.sunday {
			t.Errorf("%s: week %s–%s, want %s–%s", c.now, week, sunday, c.week, c.sunday)
		}
		if want := seoulAt(t, c.sunday+" 20:00"); !due.Equal(want) {
			t.Errorf("%s: due %v, want %v", c.now, due, want)
		}
	}
}

// weeklyTestTrading is a made-up trading week that records the weeks it was asked for.
type weeklyTestTrading struct{ asked []string }

func (f *weeklyTestTrading) week(_ context.Context, from, to string) (WeeklyTrading, error) {
	f.asked = append(f.asked, from+"/"+to)
	return WeeklyTrading{Running: true, Mode: "paper", Account: WeeklyBook{Return: new(0.0042), Drawdown: new(0.003)}, Benchmark: new(0.025),
		Sleeves: []WeeklyBook{{ID: "dca", Return: new(0.006), Drawdown: new(0.002)}}, SP500: new(0.5),
		Orders: []WeeklyCount{{"체결", 3}}, Held: []WeeklyCount{}, Rejected: []WeeklyCount{{"가격 범위", 2}}, Halts: []WeeklyCount{}}, nil
}

// weeklyTestRun is the owner's server with a fake DeepSeek and a review loop posting to p.
func weeklyTestRun(t *testing.T, p *morningPosts) (*weeklyRun, *fakeDeepSeek, *weeklyTestTrading) {
	t.Helper()
	f, _ := newFakeDeepSeek(t)
	f.answer = "- 계좌는 이번 주 조금 올랐습니다.\n거절은 가격 범위 검사에 몰렸습니다.\n수익률은 0.42%였습니다.\n**확인**할 것은 없습니다."
	s, _ := summaryTestServer(t)
	tr := &weeklyTestTrading{}
	at, _ := ParseWeeklyTime("")
	return &weeklyRun{s: s, at: at, link: "https://stocks.test/#/review", post: p.post, trading: tr.week, ai: newDeepseekClient()}, f, tr
}

type weeklyRow struct {
	week, status, prompt, answer, lines string
	late                                bool
	sent                                bool
	cost                                float64
	input, output                       int
}

func weeklyRows(t *testing.T, r *weeklyRun) []weeklyRow {
	t.Helper()
	rows, err := r.s.db.Query(`SELECT week, late, ai_status, coalesce(ai_prompt, ''), coalesce(ai_answer, ''), ai_lines, ai_cost_krw,
		ai_input_tokens, ai_output_tokens, sent_at IS NOT NULL FROM weekly_reviews ORDER BY week`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []weeklyRow
	for rows.Next() {
		var w weeklyRow
		if err := rows.Scan(&w.week, &w.late, &w.status, &w.prompt, &w.answer, &w.lines, &w.cost, &w.input, &w.output, &w.sent); err != nil {
			t.Fatal(err)
		}
		out = append(out, w)
	}
	return out
}

func TestWeeklyReviewOncePerWeekOnSunday(t *testing.T) {
	p := &morningPosts{}
	r, f, tr := weeklyTestRun(t, p)
	ctx := context.Background()

	r.tick(ctx, seoulAt(t, "2026-12-20 20:00"))
	r.tick(ctx, seoulAt(t, "2026-12-20 20:01"))
	if len(p.sent) != 1 || f.count() != 1 {
		t.Fatalf("posts %d, DeepSeek calls %d; want one each", len(p.sent), f.count())
	}
	// A restart finds the week made.
	again := &weeklyRun{s: r.s, at: r.at, post: p.post, trading: tr.week, ai: r.ai}
	again.tick(ctx, seoulAt(t, "2026-12-20 20:30"))
	if len(p.sent) != 1 {
		t.Fatalf("a restart posted again: %d posts", len(p.sent))
	}
	if got := tr.asked[len(tr.asked)-1]; got != "2026-12-14/2026-12-20" {
		t.Errorf("trading week asked %s, want 2026-12-14/2026-12-20", got)
	}
	rows := weeklyRows(t, r)
	if len(rows) != 1 || rows[0].week != "2026-12-14" || rows[0].late || !rows[0].sent || rows[0].status != weeklyAIOK {
		t.Fatalf("rows = %+v", rows)
	}
	// Code's numbers only: the sentence with a digit is dropped, the rest kept without marks.
	if want := "계좌는 이번 주 조금 올랐습니다.\n거절은 가격 범위 검사에 몰렸습니다.\n확인할 것은 없습니다."; rows[0].lines != want {
		t.Errorf("lines %q, want %q", rows[0].lines, want)
	}
	if rows[0].prompt == "" || rows[0].answer != f.answer || rows[0].input != 271 || rows[0].output != 50 {
		t.Errorf("the call is not recorded: %+v", rows[0])
	}
	if want := weeklyCost(271, 50); rows[0].cost != want {
		t.Errorf("cost %v, want %v", rows[0].cost, want)
	}
	m := p.sent[0]
	if len(m.Embeds) != 4 || !strings.HasPrefix(m.Embeds[0].Title, "주간 회고 · 12/14–12/20") || strings.Contains(m.Embeds[0].Title, "늦게") {
		t.Fatalf("message %+v", m.Embeds)
	}
	if m.Embeds[0].URL != "https://stocks.test/#/review" || m.Embeds[3].Title != "AI 해석" {
		t.Errorf("embeds %+v", m.Embeds)
	}
	if desc := m.Embeds[0].Description; !strings.Contains(desc, "**계좌** +0.42%") || !strings.Contains(desc, "**거절** 가격 범위 2") ||
		!strings.Contains(desc, "S&P 500 합산 노출 50.00%") {
		t.Errorf("trading embed %q", desc)
	}
	if len(m.AllowedMentions.Parse) != 0 {
		t.Error("the message may mention")
	}
}

func TestWeeklyReviewMissedWeekIsSentOnceLate(t *testing.T) {
	p := &morningPosts{}
	r, _, _ := weeklyTestRun(t, p)
	ctx := context.Background()
	// Off from before 12-13 20:00 to after 12-20 20:00: only the latest week due is made.
	r.tick(ctx, seoulAt(t, "2026-12-22 10:00"))
	r.tick(ctx, seoulAt(t, "2026-12-23 10:00"))
	restarted := &weeklyRun{s: r.s, at: r.at, post: p.post, trading: r.trading, ai: r.ai}
	restarted.tick(ctx, seoulAt(t, "2026-12-24 10:00"))
	rows := weeklyRows(t, r)
	if len(rows) != 1 || rows[0].week != "2026-12-14" || !rows[0].late {
		t.Fatalf("rows = %+v; want the latest week once, late", rows)
	}
	if len(p.sent) != 1 || !strings.Contains(p.sent[0].Embeds[0].Title, "늦게 보냄") {
		t.Fatalf("posts %+v", p.sent)
	}
	// A failed post is kept on the row and not tried again.
	p.err = context.DeadlineExceeded
	r.tick(ctx, seoulAt(t, "2026-12-27 20:00"))
	r.tick(ctx, seoulAt(t, "2026-12-27 20:05"))
	var sendError string
	if err := r.s.db.QueryRow(`SELECT coalesce(send_error, '') FROM weekly_reviews WHERE week = '2026-12-21'`).Scan(&sendError); err != nil || sendError == "" {
		t.Fatalf("send_error %q, %v", sendError, err)
	}
	if rows := weeklyRows(t, r); len(rows) != 2 || rows[1].sent {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestWeeklyReviewStaysWithinTheMonthsAIBudget(t *testing.T) {
	p := &morningPosts{}
	r, f, _ := weeklyTestRun(t, p)
	ctx := context.Background()
	// Earlier reviews of December spent all but 0.5 won; a call reserves more than that.
	if _, err := r.s.db.Exec(`INSERT INTO weekly_reviews (week, created_at, late, report, ai_status, ai_cost_krw)
		VALUES ('2026-12-07', ?, 0, '{}', 'ok', ?)`, seoulAt(t, "2026-12-13 20:00").UnixMilli(), weeklyBudgetKRW-0.5); err != nil {
		t.Fatal(err)
	}
	r.tick(ctx, seoulAt(t, "2026-12-20 20:00"))
	if f.count() != 0 {
		t.Fatalf("DeepSeek called %d times over the budget", f.count())
	}
	rows := weeklyRows(t, r)
	if got := rows[1]; got.status != weeklyAIOverBudget || got.cost != 0 || got.lines != "" || got.answer != "" || !got.sent {
		t.Fatalf("over the budget: %+v", got)
	}
	if len(p.sent) != 1 || len(p.sent[0].Embeds) != 3 {
		t.Fatalf("the review without AI sentences: %+v", p.sent)
	}
	// A new month has the whole budget again.
	r.tick(ctx, seoulAt(t, "2027-01-03 20:00"))
	if f.count() != 1 {
		t.Fatalf("DeepSeek calls in January %d, want 1", f.count())
	}
	if rows := weeklyRows(t, r); rows[2].status != weeklyAIOK {
		t.Fatalf("January: %+v", rows[2])
	}
}

func TestWeeklyReviewGoesOutWhenTheAIFails(t *testing.T) {
	p := &morningPosts{}
	r, f, _ := weeklyTestRun(t, p)
	ctx := context.Background()
	f.failing["주간"] = true // every prompt
	r.tick(ctx, seoulAt(t, "2026-12-20 20:00"))
	rows := weeklyRows(t, r)
	if len(rows) != 1 || rows[0].status != weeklyAIFailed || rows[0].lines != "" || !rows[0].sent || len(p.sent) != 1 {
		t.Fatalf("rows %+v, posts %d", rows, len(p.sent))
	}
	// Without the usage the call counts at its reserve: a few won at most.
	if rows[0].cost <= 0 || rows[0].cost > 10 {
		t.Errorf("cost of a failed call %v", rows[0].cost)
	}
	if len(p.sent[0].Embeds) != 3 {
		t.Errorf("a failed call left an AI embed: %+v", p.sent[0].Embeds)
	}

	// An answer whose every sentence has a digit adds none.
	f.failing = map[string]bool{}
	f.answer = "계좌는 0.42% 올랐습니다.\n거절이 2건 있었습니다."
	r.tick(ctx, seoulAt(t, "2026-12-27 20:00"))
	if rows := weeklyRows(t, r); rows[1].status != weeklyAIRejected || rows[1].lines != "" || !rows[1].sent {
		t.Fatalf("rejected answer: %+v", rows[1])
	}

	// Without a key the review goes out without calling.
	r.ai = nil
	r.tick(ctx, seoulAt(t, "2027-01-03 20:00"))
	if rows := weeklyRows(t, r); rows[2].status != weeklyAIOff || f.count() != 2 || len(p.sent) != 3 {
		t.Fatalf("no key: %+v, calls %d", rows[2], f.count())
	}
}

func TestWeeklyReportReadsTheWeekAndNextWeek(t *testing.T) {
	s, uid := summaryTestServer(t)
	setWatchlist(t, s.db, uid, "AAPL", "005930")
	// Decided in the week: one hit, one expiry with a close, one expiry without; one before the week.
	addThesis(t, s.db, uid, "005930", "가람전자", thesisAchieved, 120, "2026-12-31", "2026-12-15", 121)
	addThesis(t, s.db, uid, "AAPL", "Acme", thesisExpired, 130, "2026-12-18", "2026-12-18", 104.5)
	addThesis(t, s.db, uid, "AAPL", "Acme", thesisExpired, 140, "2026-12-19", "", 0)
	addThesis(t, s.db, uid, "005930", "가람전자", thesisExpired, 150, "2026-12-11", "2026-12-11", 99)
	events, _ := json.Marshal([]StockEvent{
		{Symbol: "AAPL", Kind: "earnings", Date: "2026-12-23", Timing: new("post"), Source: "alphavantage"},
		{Symbol: "AAPL", Kind: "earnings", Date: "2027-01-28", Source: "alphavantage"},
		{Symbol: "AAPL", Kind: "dividend", Date: "2026-12-22", Source: "alphavantage"},
	})
	now := seoulAt(t, "2026-12-20 20:00")
	if _, err := s.db.Exec(`INSERT INTO stock_event_fetches (source, key, fetched_at, events) VALUES ('alphavantage', '*', ?, ?)`,
		now.Unix(), string(events)); err != nil {
		t.Fatal(err)
	}
	tr := &weeklyTestTrading{}
	rep, err := s.weeklyReport(context.Background(), "2026-12-14", "2026-12-20", now, tr.week)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Trading == nil || len(tr.asked) != 1 || tr.asked[0] != "2026-12-14/2026-12-20" {
		t.Fatalf("trading %+v, asked %q", rep.Trading, tr.asked)
	}
	th := rep.Theses
	if th.Achieved != 1 || th.Missed != 2 || len(th.Misses) != 2 || th.Judged != 4 {
		t.Fatalf("theses %+v", th)
	}
	if m := th.Misses[0]; m.Name != "Acme" || m.Close == nil || *m.Close != 104.5 || th.Misses[1].Close != nil {
		t.Errorf("misses %+v", th.Misses)
	}
	sc := rep.Schedule
	if sc.From != "2026-12-21" || sc.To != "2026-12-27" {
		t.Fatalf("next week %s–%s", sc.From, sc.To)
	}
	if len(sc.Earnings) != 1 || sc.Earnings[0].Date != "2026-12-23" || *sc.Earnings[0].Time != "장 후" || *sc.Earnings[0].Symbol != "AAPL" {
		t.Errorf("earnings %+v", sc.Earnings)
	}
	var closures []string
	for _, e := range sc.Closures {
		closures = append(closures, e.Date+" "+e.Market+" "+e.Title)
	}
	if want := []string{"2026-12-24 US 미국 증시 13:00 조기 폐장(현지)", "2026-12-25 KR 국내 증시 휴장", "2026-12-25 US 미국 증시 휴장"}; !slices.Equal(closures, want) {
		t.Errorf("closures %q, want %q", closures, want)
	}

	// The prompt carries rates and counts, no symbol or name.
	prompt := weeklyPrompt(rep)
	for _, secret := range []string{"AAPL", "005930", "Acme", "가람전자", "104.5"} {
		if strings.Contains(prompt, secret) {
			t.Errorf("the prompt names %q:\n%s", secret, prompt)
		}
	}
	for _, want := range []string{"주간 수익률 +0.42%", "S&P 500 단순 보유(원화 상장 ETF): 주간 +2.50%", "맞음 1건, 빗나감 2건", "관심 종목 실적 1건"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, prompt)
		}
	}
}

func TestMarketScheduleOfAWeek(t *testing.T) {
	var got []string
	for _, e := range slices.Concat(indicatorEvents("2027-01-11", "2027-01-31"), expiryEvents("2027-01-11", "2027-01-31")) {
		clock := ""
		if e.Time != nil {
			clock = " " + *e.Time
		}
		got = append(got, e.Date+clock+" "+e.Title)
	}
	want := []string{
		"2027-01-28 04:00 FOMC 금리 결정", // 14:00 New York in winter
		"2027-01-13 22:30 미국 CPI (12월)",
		"2027-01-14 국내 옵션 만기", // the second Thursday
		"2027-01-15 미국 옵션 만기", // the third Friday
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	// An expiry on a holiday moves to the trading day before: 2027-05-13 is a KRX holiday.
	if e := expiryEvents("2027-05-01", "2027-05-31"); len(e) != 2 || e[0].Date != "2027-05-12" || e[1].Date != "2027-05-21" {
		t.Errorf("May 2027 %+v", e)
	}
	if e := expiryEvents("2027-09-01", "2027-09-30"); len(e) != 2 || e[0].Title != "국내 선물·옵션 동시만기" || e[1].Title != "미국 트리플 위칭" {
		t.Errorf("September 2027 %+v", e)
	}
}

func TestMarketScheduleFollowsTheFetchedCalendar(t *testing.T) {
	t.Cleanup(func() { shared.SetFetched("KR", shared.Fetched{}) })
	// The broker closes KRX on 2027-01-14 (an expiry Thursday) and opens it late the day before.
	shared.SetFetched("KR", shared.Fetched{Source: "toss", At: time.Now(), Days: map[string]shared.Day{
		"2027-01-13": {Open: true, Hours: shared.Hours{Open: 10 * 60, Close: 15*60 + 30}},
		"2027-01-14": {},
	}})
	var got []string
	for _, e := range slices.Concat(closureEvents("2027-01-11", "2027-01-17"), expiryEvents("2027-01-11", "2027-01-17")) {
		got = append(got, e.Date+" "+e.Market+" "+e.Title)
	}
	want := []string{"2027-01-13 KR 국내 증시 10:00 늦게 개장(현지)", "2027-01-14 KR 국내 증시 휴장", "2027-01-13 KR 국내 옵션 만기",
		"2027-01-15 US 미국 옵션 만기"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestScheduleTablesMatchThePage keeps the FOMC, CPI and MSCI dates the same as the page's schedule.
func TestScheduleTablesMatchThePage(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "stocks", "marketSchedule.ts"))
	if err != nil {
		t.Fatal(err)
	}
	block := func(name string) string {
		m := regexp.MustCompile(`(?s)const ` + name + `[^=]*= \[(.*?)\];`).FindSubmatch(src)
		if m == nil {
			t.Fatalf("%s not found in marketSchedule.ts", name)
		}
		return string(m[1])
	}
	date := regexp.MustCompile(`'(\d{4}-\d{2}(?:-\d{2})?)'`)
	var fomc []string
	for _, m := range date.FindAllStringSubmatch(block("FOMC_DECISION_DAYS"), -1) {
		fomc = append(fomc, m[1])
	}
	if !slices.Equal(fomc, fomcDecisionDays) {
		t.Errorf("FOMC: page %q, server %q", fomc, fomcDecisionDays)
	}
	var cpi []string
	for _, m := range date.FindAllStringSubmatch(block("CPI_RELEASES"), -1) {
		cpi = append(cpi, m[1])
	}
	var server []string
	for _, r := range cpiReleases {
		server = append(server, r[0], r[1])
	}
	if !slices.Equal(cpi, server) {
		t.Errorf("CPI: page %q, server %q", cpi, server)
	}
	var msci []string
	for _, m := range date.FindAllStringSubmatch(block("MSCI_REVIEWS"), -1) {
		msci = append(msci, m[1])
	}
	var serverMSCI []string
	for _, r := range msciReviews {
		serverMSCI = append(serverMSCI, r[0], r[1], r[2])
	}
	if !slices.Equal(msci, serverMSCI) {
		t.Errorf("MSCI: page %q, server %q", msci, serverMSCI)
	}
}

func TestWeeklyReviewsAPI(t *testing.T) {
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)
	get := func() WeeklyReviews {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stocks/weekly-reviews", nil))
		testutil.Expect(t, rec, http.StatusOK)
		// Every list is a list, empty or not: the page refuses null.
		nullable := []string{"time", "model", "return", "drawdown", "benchmark", "sp500", "hitRate", "sentAt", "symbol", "date", "close", "trading", "ab"}
		for _, m := range regexp.MustCompile(`"(\w+)":null`).FindAllStringSubmatch(rec.Body.String(), -1) {
			if !slices.Contains(nullable, m[1]) {
				t.Errorf("%s is null in %s", m[1], rec.Body.String())
			}
		}
		var out WeeklyReviews
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := get(); out.On || out.Time != nil || len(out.Items) != 0 || out.BudgetKRW != weeklyBudgetKRW {
		t.Fatalf("before the loop: %+v", out)
	}
	f, _ := newFakeDeepSeek(t)
	f.answer = "계좌는 조금 올랐습니다."
	p := &morningPosts{}
	at, _ := ParseWeeklyTime("")
	r := &weeklyRun{s: s, at: at, post: p.post, trading: (&weeklyTestTrading{}).week, ai: newDeepseekClient()}
	s.weekly.Store(&weeklyState{at: at, discord: true, ai: true})
	now := time.Now()
	r.tick(context.Background(), now)
	r.tick(context.Background(), now.AddDate(0, 0, 7))
	out := get()
	if !out.On || *out.Time != "20:00" || !out.Discord || !out.AI || len(out.Items) != 2 {
		t.Fatalf("reviews %+v", out)
	}
	first, second := out.Items[0], out.Items[1]
	if first.Week <= second.Week || first.SentAt == nil || first.AI.Status != weeklyAIOK || *first.AI.Model != digestDefaultModel ||
		!slices.Equal(first.AI.Lines, []string{"계좌는 조금 올랐습니다."}) || first.Trading == nil || first.Trading.Orders[0].Count != 3 {
		t.Fatalf("newest %+v", first)
	}
	if out.MonthCostKRW <= 0 {
		t.Errorf("month cost %v", out.MonthCostKRW)
	}
}

// The paper books' comparison goes into the message and the prompt as rates and ratios, with the
// decision of the owner's bar and the warning of a sample too short to judge.
func TestWeeklyBooksComparison(t *testing.T) {
	tr := &WeeklyTrading{Running: true, Mode: "paper", AB: &WeeklyAB{From: "2026-12-07", To: "2026-12-18", Days: 10, MinDays: 60,
		A: WeeklyABBook{Return: 0.0112, CAGR: 0.34, MaxDrawdown: 0.0091, Volatility: 0.071, Sharpe: 4.2, Sortino: 6.8, Calmar: 37.4,
			Turnover: 0.42},
		B: WeeklyABBook{Return: 0.0098, CAGR: 0.29, MaxDrawdown: 0.0064, Volatility: 0.058, Sharpe: 4.5, Sortino: 7.1, Calmar: 45.3,
			Turnover: 0.38},
		ReturnGain: -0.05, SharpeGain: 0.3, DrawdownRise: -0.0027, DrawdownLimit: 0.05, Decision: "early"}}
	lines := strings.Join(weeklyTradingLines(tr), "\n")
	for _, want := range []string{"**장부 A·B** 2026-12-07 ~ 2026-12-18 (10거래일)",
		"- A 누적 +1.12% · 최대 낙폭 0.91% · 샤프 4.20 · 소르티노 6.80 · 회전율 0.42",
		"- B 누적 +0.98% · 최대 낙폭 0.64%",
		"판정: 판단 이르다 · 샤프 +0.30 · 최대 낙폭 -0.27%p(허용 +5%p) (표본 부족 10일/최소 60일, 참고만)"} {
		if !strings.Contains(lines, want) {
			t.Errorf("the message lacks %q:\n%s", want, lines)
		}
	}
	prompt := weeklyPrompt(WeeklyReport{Week: "2026-12-14", To: "2026-12-20", Trading: tr})
	for _, want := range []string{"페이퍼 장부 A(현행 규칙), 비교 10거래일: 누적 +1.12%, 최대 낙폭 0.91%", "샤프 4.20, 소르티노 6.80, 회전율 0.42",
		"페이퍼 장부 B(시험 설정)", "장부 비교 판정(연수익↑·샤프↑, 최대 낙폭 +5%p 이내, 최소 60거래일): 판단 이르다",
		"(표본 부족 10일/최소 60일, 참고만)"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, prompt)
		}
	}
	tr.AB.Days, tr.AB.Enough, tr.AB.Pass, tr.AB.Decision = 60, true, true, "adopt"
	tr.AB.ReturnGain = 0.012
	if got := abVerdict(tr.AB); got != "B 채택 · 연수익 +1.20%p · 샤프 +0.30 · 최대 낙폭 -0.27%p(허용 +5%p) → 통과" {
		t.Errorf("verdict with enough days = %q", got)
	}
	if lines := strings.Join(weeklyTradingLines(tr), "\n"); !strings.Contains(lines,
		"- A 누적 +1.12% · 연수익 +34.00% · 최대 낙폭 0.91% · 샤프 4.20 · 소르티노 6.80 · 칼마 37.40 · 회전율 0.42") {
		t.Errorf("the message of enough days lacks the yearly figures:\n%s", lines)
	}
	if prompt := weeklyPrompt(WeeklyReport{Week: "2026-12-14", To: "2026-12-20", Trading: tr}); !strings.Contains(prompt,
		"누적 +1.12%, 연수익 +34.00%, 최대 낙폭 0.91%") || !strings.Contains(prompt, "소르티노 6.80, 칼마 37.40") {
		t.Errorf("the prompt of enough days lacks the yearly figures:\n%s", prompt)
	}
	// A review made under the earlier bar has no decision of this one.
	if got := abVerdict(&WeeklyAB{Pass: true}); got != "판정 없음(이전 기준으로 만든 회고)" {
		t.Errorf("verdict of an earlier review = %q", got)
	}
	tr.AB = nil
	if lines := strings.Join(weeklyTradingLines(tr), "\n"); strings.Contains(lines, "장부") {
		t.Errorf("a week without a book B writes of one:\n%s", lines)
	}
}
