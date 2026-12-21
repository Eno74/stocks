package trading

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"stocks/internal/shared"
	"stocks/internal/store"
)

// poolBars are n sessions of a stock ending the session before 2026-12-21 (Monday), each closing at
// price with volume shares.
func poolBars(market string, n int, price, volume float64) PriceHistory {
	ph := PriceHistory{Market: market, Currency: "KRW"}
	if market == "US" {
		ph.Currency = "USD"
	}
	day := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	var bars []Bar
	for len(bars) < n {
		if day.Weekday() != time.Saturday && day.Weekday() != time.Sunday {
			bars = append(bars, Bar{Date: day.Format(shared.DateLayout), Open: price, Close: price, Volume: volume})
		}
		day = day.AddDate(0, 0, -1)
	}
	slices.Reverse(bars)
	ph.Bars = bars
	return ph
}

// Every stock is judged on what was known before the week began: the first Size of those whose share,
// traded value, grade and filings pass are picked by grade then score, each other one says why not, and
// a grade dated on the pick's own day is not read.
func TestSelectUniverse(t *testing.T) {
	now := at(t, shared.Seoul, "2026-12-21 07:00:00")
	prices := map[string]PriceHistory{
		"A000001": poolBars("KR", 25, 50_000, 1_000_000), // 500억 a session
		"A000002": poolBars("KR", 25, 60_000, 1_000_000),
		"A000003": poolBars("KR", 25, 40_000, 1_000_000),
		"A000004": poolBars("KR", 25, 150_000, 1_000_000), // a share over the limit
		"A000005": poolBars("KR", 25, 5_000, 10_000),      // 5천만 a session
		"A000006": poolBars("KR", 25, 30_000, 1_000_000),  // graded 0
		"A000007": poolBars("KR", 25, 30_000, 1_000_000),  // an offering a week ago
		"A000008": poolBars("KR", 25, 30_000, 1_000_000),  // no grade
		"A000009": poolBars("KR", 5, 30_000, 1_000_000),   // too few sessions
		"A000010": poolBars("KR", 25, 30_000, 1_000_000),  // a fund
		"ZZZZ":    poolBars("US", 25, 50, 10_000_000),     // $50, 7천억 won a session at 1,400
	}
	graded := func(g int, score float64) []Grade {
		return []Grade{{Date: "2026-12-17", Grade: 0, Score: 0.5}, {Date: "2026-12-18", Grade: g, Score: score},
			{Date: "2026-12-21", Grade: -2, Score: 0}}
	}
	grades := map[string][]Grade{"A000001": graded(2, 0.9), "A000002": graded(1, 0.7), "A000003": graded(2, 0.95),
		"A000004": graded(2, 0.99), "A000005": graded(2, 0.98), "A000006": graded(0, 0.5), "A000007": graded(2, 0.97),
		"A000009": graded(2, 0.96), "A000010": graded(2, 0.94), "ZZZZ": graded(1, 0.8)}
	notices := []Notice{{Symbol: "A000007", Date: "2026-12-14", Kind: NoticeOffering}, {Symbol: "A000001", Date: "2026-12-18", Kind: NoticeEarnings}}
	filings := map[string]FilingCover{"A000010": {From: "2024-01-01"}, "A000001": {From: "2024-01-01", Company: true}}
	rule := UniverseRule{Size: 3, MinTurnover: 10e9, MaxPrice: 100_000}
	got := SelectUniverse(rule, 1, 30, now, prices, grades, notices, filings, 1_400)
	why := map[string]string{}
	var picked []string
	for _, p := range got {
		why[p.Symbol] = p.Why
		if p.Picked {
			picked = append(picked, p.Symbol)
		}
	}
	if want := []string{"A000003", "A000001", "ZZZZ"}; !reflect.DeepEqual(picked, want) {
		t.Fatalf("picked %v, want %v (%+v)", picked, want, got)
	}
	want := map[string]string{"A000001": "", "A000002": poolBeyondTop, "A000003": "", "A000004": poolPrice, "A000005": poolTurnover,
		"A000006": poolGrade, "A000007": poolFiling, "A000008": poolNoGrade, "A000009": poolNoBars, "A000010": poolFund, "ZZZZ": ""}
	if !reflect.DeepEqual(why, want) {
		t.Fatalf("why = %v, want %v", why, want)
	}
	if z := got[2]; z.Symbol != "ZZZZ" || z.Price != 70_000 || z.Turnover != 50*10e6*1_400 || z.Grade != 1 {
		t.Fatalf("the dollar stock = %+v", z)
	}
	// Without a USD/KRW rate the dollar stock sits the week out.
	for _, p := range SelectUniverse(rule, 1, 30, now, prices, grades, notices, filings, 0) {
		if p.Symbol == "ZZZZ" && (p.Picked || p.Why != poolNoFX) {
			t.Fatalf("without a rate: %+v", p)
		}
	}
}

// The owner's overrides come before the rule and the review; a hold takes a pick out only of a book
// that applies the review; a holding stays a candidate unless excluded.
func TestUniverseCandidates(t *testing.T) {
	v := UniverseView{Picks: []string{"A", "B", "C"}, Holds: map[string]string{"B": "why", "I": "why"},
		Include: map[string]bool{"I": true}, Exclude: map[string]bool{"C": true, "H2": true}}
	if got := v.candidates(UniverseRule{Review: true}, []string{"H1", "H2"}); !reflect.DeepEqual(got, []string{"A", "H1", "I"}) {
		t.Fatalf("with the review: %v", got)
	}
	if got := v.candidates(UniverseRule{}, nil); !reflect.DeepEqual(got, []string{"A", "B", "I"}) {
		t.Fatalf("without the review: %v", got)
	}
	if got := (UniverseView{}).candidates(UniverseRule{Review: true}, []string{"H1"}); !reflect.DeepEqual(got, []string{"H1"}) {
		t.Fatalf("before the first pick: %v", got)
	}
}

// selectorRig is a selector on a fresh database whose pool is three stocks, and a reviewer webhook that
// records what it was sent.
type selectorRig struct {
	t     *testing.T
	db    *sql.DB
	s     *Selector
	clock time.Time
	sent  [][]byte
	fail  bool
}

func newSelectorRig(t *testing.T, review bool) *selectorRig {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r := &selectorRig{t: t, db: db}
	const key = "a-made-up-review-key-of-32-characters"
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		mac := hmac.New(sha256.New, []byte(key))
		mac.Write(body)
		if req.Header.Get("X-Stocks-Signature") != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
			t.Errorf("signature %q", req.Header.Get("X-Stocks-Signature"))
		}
		r.sent = append(r.sent, body)
		if r.fail {
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	t.Cleanup(hook.Close)
	prices := map[string]PriceHistory{"A000001": poolBars("KR", 25, 50_000, 1_000_000),
		"A000002": poolBars("KR", 25, 60_000, 1_000_000), "A000003": poolBars("KR", 25, 40_000, 1_000_000)}
	src := PoolSource{
		Symbols: func(context.Context) ([]string, error) { return []string{"A000001", "A000002", "A000003"}, nil },
		Bars:    func(context.Context, []string, string) (map[string]PriceHistory, error) { return prices, nil },
		Grades: func(context.Context, []string, string) (map[string][]Grade, error) {
			return map[string][]Grade{"A000001": {{Date: "2026-12-18", Grade: 2, Score: 0.9}},
				"A000002": {{Date: "2026-12-18", Grade: 1, Score: 0.7}}, "A000003": {{Date: "2026-12-18", Grade: -1, Score: 0.3}}}, nil
		},
		Notices: func(context.Context, []string, string) ([]Notice, map[string]FilingCover, error) {
			return nil, nil, nil
		},
		USDKRW: func(context.Context) (float64, error) { return 0, errors.New("unused") },
	}
	var h *ReviewHook
	if review {
		h = &ReviewHook{URL: hook.URL, Key: key, Link: "https://stocks.example.ts.net"}
	}
	j := Judgment{Max: 5, MinGrade: 1, VetoDays: 30, Pool: &UniverseRule{Size: 2, MinTurnover: 10e9, MaxPrice: 100_000, Review: true}}
	r.s = NewSelector(db, j, src, h, nil)
	r.s.now = func() time.Time { return r.clock }
	r.clock = at(t, shared.Seoul, "2026-12-21 07:01:00")
	return r
}

func (r *selectorRig) step() {
	r.t.Helper()
	if err := r.s.step(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

func (r *selectorRig) view() UniverseView {
	r.t.Helper()
	v, err := r.s.View(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	return v
}

// The week's pick waits for the reviewer at most an hour: it takes effect once every candidate has a
// verdict, a hold leaves the week's candidates, and a review after the close or of a stock out of the
// week is refused. The webhook names the candidates and the review route, signed with the key.
func TestSelectorReview(t *testing.T) {
	r := newSelectorRig(t, true)
	r.step()
	if len(r.sent) != 1 {
		t.Fatalf("webhook calls = %d", len(r.sent))
	}
	var req reviewRequest
	if err := json.Unmarshal(r.sent[0], &req); err != nil || req.Kind != "universe_review" || req.Week != "2026-12-21" ||
		req.ReviewURL != "https://stocks.example.ts.net"+ReviewRoute || len(req.Candidates) != 2 ||
		req.Candidates[0].Symbol != "A000001" || req.Candidates[1].Symbol != "A000002" {
		t.Fatalf("webhook body = %s (%v)", r.sent[0], err)
	}
	if v := r.view(); v.Week != "" || len(v.Picks) != 0 {
		t.Fatalf("view while the review is open = %+v", v)
	}
	ctx := context.Background()
	if _, _, err := r.s.Review(ctx, "2026-12-21", []ReviewInput{{"A000003", verdictHold, "no"}}, r.clock); !errors.Is(err, ErrUniverse) {
		t.Fatalf("a stock out of the week: %v", err)
	}
	if _, _, err := r.s.Review(ctx, "2026-12-21", []ReviewInput{{"A000001", "veto", "no"}}, r.clock); !errors.Is(err, ErrUniverse) {
		t.Fatalf("a verdict that is not pass or hold: %v", err)
	}
	n, closed, err := r.s.Review(ctx, "2026-12-21", []ReviewInput{{"A000002", verdictHold, " 유상증자\n검토 "}}, r.clock)
	if err != nil || n != 1 || closed {
		t.Fatalf("first verdict: %d %v %v", n, closed, err)
	}
	if n, closed, err = r.s.Review(ctx, "2026-12-21", []ReviewInput{{"A000001", verdictPass, "ok"}}, r.clock); err != nil || n != 1 || !closed {
		t.Fatalf("last verdict: %d %v %v", n, closed, err)
	}
	v := r.view()
	if v.Week != "2026-12-21" || !reflect.DeepEqual(v.Picks, []string{"A000001", "A000002"}) || v.Holds["A000002"] != "유상증자 검토" {
		t.Fatalf("view after the review = %+v", v)
	}
	if _, _, err := r.s.Review(ctx, "2026-12-21", []ReviewInput{{"A000001", verdictHold, "late"}}, r.clock); !errors.Is(err, ErrReviewClosed) {
		t.Fatalf("a verdict after the close: %v", err)
	}
	// The next week is asked again; without verdicts its pick takes effect an hour later.
	r.clock = at(t, shared.Seoul, "2026-12-28 07:00:00")
	r.step()
	if v := r.view(); v.Week != "2026-12-21" {
		t.Fatalf("view while the next review is open = %+v", v)
	}
	r.clock = r.clock.Add(reviewWindow)
	if v := r.view(); v.Week != "2026-12-28" || len(v.Holds) != 0 {
		t.Fatalf("view once the review is due = %+v", v)
	}
	r.step()
	var closedAt sql.NullInt64
	if err := r.db.QueryRow(`SELECT closed_at FROM trading_universe_runs WHERE week = '2026-12-28'`).Scan(&closedAt); err != nil ||
		closedAt.Int64 != r.clock.UnixMilli() {
		t.Fatalf("closed at %v (%v)", closedAt, err)
	}
}

// Without a reviewer, or when its webhook fails, the rule's pick takes effect at once: the review
// never holds up the orders.
func TestSelectorWithoutReview(t *testing.T) {
	r := newSelectorRig(t, false)
	r.step()
	if v := r.view(); v.Week != "2026-12-21" || len(v.Picks) != 2 || len(r.sent) != 0 {
		t.Fatalf("without a reviewer: %+v, %d calls", v, len(r.sent))
	}
	r = newSelectorRig(t, true)
	r.fail = true
	r.step()
	if v := r.view(); v.Week != "2026-12-21" || len(v.Picks) != 2 || len(r.sent) != 1 {
		t.Fatalf("a failed webhook: %+v, %d calls", v, len(r.sent))
	}
	if _, _, err := r.s.Review(context.Background(), "2026-12-21", []ReviewInput{{"A000001", verdictHold, "x"}}, r.clock); !errors.Is(err, ErrReviewClosed) {
		t.Fatalf("a review nobody asked for: %v", err)
	}
	// The same week is picked once.
	r.step()
	if len(r.sent) != 1 {
		t.Fatalf("webhook calls = %d", len(r.sent))
	}
}

// An override needs a symbol, an action, a reason and the owner on the web; each change is audited
// and the audit cannot be rewritten.
func TestSetOverride(t *testing.T) {
	r := newSelectorRig(t, false)
	ctx := context.Background()
	for name, call := range map[string]func() error{
		"bad symbol": func() error { return r.s.SetOverride(ctx, "a b", overrideInclude, "x", webActor, r.clock) },
		"bad action": func() error { return r.s.SetOverride(ctx, "A000009", "buy", "x", webActor, r.clock) },
		"no reason":  func() error { return r.s.SetOverride(ctx, "A000009", overrideInclude, " \n", webActor, r.clock) },
		"not web": func() error {
			return r.s.SetOverride(ctx, "A000009", overrideInclude, "x", Actor{Kind: ActorAuto}, r.clock)
		},
	} {
		if err := call(); !errors.Is(err, ErrUniverse) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, c := range []struct{ symbol, action string }{{"A000009", overrideInclude}, {"A000001", overrideExclude},
		{"A000009", overrideClear}} {
		if err := r.s.SetOverride(ctx, c.symbol, c.action, "owner's reason", webActor, r.clock); err != nil {
			t.Fatal(err)
		}
	}
	if v := r.view(); len(v.Include) != 0 || !v.Exclude["A000001"] {
		t.Fatalf("overrides = %+v", v)
	}
	st, err := r.s.Status(ctx)
	if err != nil || len(st.Changes) != 3 || st.Changes[0].Action != overrideClear || len(st.Overrides) != 1 {
		t.Fatalf("status = %+v (%v)", st, err)
	}
	if _, err := r.db.Exec(`DELETE FROM trading_universe_changes`); err == nil {
		t.Fatal("the audit was deleted")
	}
}

// The engine trades a rule-picked judgment sleeve's candidates without a restart: the pick and the
// overrides join the candidates and the symbols it may trade, a holding stays (and an excluded one may
// be sold), and before the first read the sleeve has only its holdings.
func TestEngineComposesThePick(t *testing.T) {
	j := Judgment{Max: 5, MinGrade: 1, VetoDays: 30, Pool: &UniverseRule{Size: 2, Review: true}}
	r := newRig(t, Sleeve{ID: "judgment", Weight: 0.1, PositionWeight: 0.25, Strategy: j})
	view := UniverseView{}
	reads := 0
	r.cfg.Pool = func(context.Context) (UniverseView, error) { reads++; return view, nil }
	r.restart()
	r.at("2026-12-21 10:00:00")
	books := map[string]*positions{"judgment": newPositions()}
	books["judgment"].lots["H000001"] = &lot{currency: "KRW", qty: 3, cost: 30_000, local: 30_000}
	r.e.compose(context.Background(), r.clock, books)
	if got := r.e.Sleeves()[0].Strategy.(Judgment).Candidates; !reflect.DeepEqual(got, []string{"H000001"}) || !r.e.cfg.Universe["H000001"] {
		t.Fatalf("before a pick: %v", got)
	}
	view = UniverseView{Week: "2026-12-21", Picks: []string{"P000001", "P000002"}, Holds: map[string]string{"P000002": "x"},
		Include: map[string]bool{"I000001": true}, Exclude: map[string]bool{"H000001": true}}
	r.e.compose(context.Background(), r.clock.Add(time.Minute), books)
	if reads != 1 {
		t.Fatalf("the view was read %d times within inputsEvery", reads)
	}
	r.e.compose(context.Background(), r.clock.Add(inputsEvery), books)
	got := r.e.Sleeves()[0].Strategy.(Judgment).Candidates
	if !reflect.DeepEqual(got, []string{"I000001", "P000001"}) {
		t.Fatalf("candidates = %v", got)
	}
	for _, s := range []string{"I000001", "P000001", "H000001", "A000001"} {
		if !r.e.cfg.Universe[s] {
			t.Errorf("%s may not be traded", s)
		}
	}
	if r.e.cfg.Universe["P000002"] || !r.e.inputsAt.IsZero() || r.e.decisionConfig != nil {
		t.Fatalf("universe %v, inputs read at %v", r.e.cfg.Universe, r.e.inputsAt)
	}
	// The configured symbols are left as they were.
	if len(r.cfg.Universe) != 3 {
		t.Fatalf("the configuration's universe changed: %v", r.cfg.Universe)
	}
}

// A question goes to the reviewer with its id, and only its first answer is taken.
func TestQuestions(t *testing.T) {
	r := newSelectorRig(t, true)
	q := NewQuestions(r.db, r.s.hook, nil)
	ctx := context.Background()
	if got := q.Ask(ctx, "nvda"); !strings.Contains(got, "종목과 질문") {
		t.Fatalf("a question without words: %q", got)
	}
	if got := q.Ask(ctx, "nvda 다음 분기\n실적에서 볼 것은?"); !strings.Contains(got, "#1") {
		t.Fatalf("ask = %q", got)
	}
	var req questionRequest
	if err := json.Unmarshal(r.sent[len(r.sent)-1], &req); err != nil || req.Kind != "question" || req.ID != 1 || req.Symbol != "NVDA" ||
		req.Question != "다음 분기 실적에서 볼 것은?" || req.AnswerURL != "https://stocks.example.ts.net"+AnswerRoute {
		t.Fatalf("webhook body = %s (%v)", r.sent[len(r.sent)-1], err)
	}
	if err := q.Answer(ctx, 2, "x", r.clock); !errors.Is(err, ErrUniverse) {
		t.Fatalf("an unknown question: %v", err)
	}
	if err := q.Answer(ctx, 1, " \n", r.clock); !errors.Is(err, ErrUniverse) {
		t.Fatalf("an empty answer: %v", err)
	}
	if err := q.Answer(ctx, 1, "매출 총이익률", r.clock); err != nil {
		t.Fatal(err)
	}
	if err := q.Answer(ctx, 1, "again", r.clock); !errors.Is(err, ErrAnswered) {
		t.Fatalf("a second answer: %v", err)
	}
	if got := NewQuestions(r.db, nil, nil).Ask(ctx, "NVDA 질문"); !strings.Contains(got, "STOCKS_TRADING_REVIEW_WEBHOOK") {
		t.Fatalf("without a reviewer: %q", got)
	}
}

// The Sharpe and Sortino ratios are the mean daily return over its standard deviation and over its
// downside deviation, made yearly; the Calmar ratio is the yearly return over the drawdown.
func TestRatios(t *testing.T) {
	equity := []float64{102, 102 * 0.99, 102 * 0.99 * 1.02, 102 * 0.99 * 1.02 * 0.99} // +2%, -1%, +2%, -1%
	sharpe, sortino, calmar := ratios(100, equity, 4.0/252, 0.3, 0.02)
	near := func(name string, got, want float64) {
		if math.Abs(got-want) > 1e-3 {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	near("Sharpe", sharpe, 0.005/math.Sqrt(0.0003)*math.Sqrt(252))
	near("Sortino", sortino, 0.005/math.Sqrt(0.00005)*math.Sqrt(252))
	near("Calmar", calmar, 15)
	if s, so, c := ratios(100, []float64{101, 102, 103}, 3.0/252, 0.1, 0); so != 0 || c != 0 || !(s > 0) {
		t.Errorf("no loss: Sharpe %v, Sortino %v, Calmar %v", s, so, c)
	}
}
