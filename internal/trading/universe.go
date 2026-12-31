package trading

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"stocks/internal/shared"
)

// The stocks sleeve's candidates picked by a rule each week (종목 자동 선정, docs/trading.md 9):
// SelectUniverse ranks the collected stocks, a Selector stores each week's pick, asks the outside
// reviewer about it and keeps the owner's overrides, and the engine reads the effective candidates of
// each book from its view.

// UniverseRule is how a stocks sleeve picks its candidates each week from the collected stocks: the
// first Size by grade (then score) among those whose share costs at most MaxPrice won, whose traded
// value averaged at least MinTurnover won a session over the latest turnoverSessions, whose grade is the
// sleeve's floor or better and that filed nothing adverse within its veto days. Review applies the
// outside reviewer's holds to this book's candidates.
type UniverseRule struct {
	Size        int     `json:"size"`
	MinTurnover float64 `json:"minTurnover"`
	MaxPrice    float64 `json:"maxPrice"`
	Review      bool    `json:"review,omitempty"`
}

const (
	defaultUniverseSize     = 10
	defaultUniverseTurnover = 10e9 // 100억 원 a session
	// turnoverSessions is how many of a stock's latest sessions its traded value is averaged over;
	// poolMinSessions of them must be stored.
	turnoverSessions = 20
	poolMinSessions  = 10
	// poolStaleDays: a stock whose newest bar is older than this sits the week out (halted, delisted).
	poolStaleDays = 10
	// poolSpan is how far back the selection reads the stocks' bars.
	poolSpan = 45 * 24 * time.Hour
	// reviewWindow is how long the outside reviewer has to judge a week's candidates before the rule's
	// pick takes effect as it is.
	reviewWindow = time.Hour
	// maxReviewReason is the longest reason the reviewer may give, maxAnswer the longest answer.
	maxReviewReason = 200
	maxAnswer       = 1500
	// selectEvery is how often the selector checks for a week to pick and a review to close.
	selectEvery = time.Minute
)

// Why a stock of the pool is not picked (PoolPick.Why).
const (
	poolNoBars    = "no bars"
	poolNoFX      = "fx"
	poolNoGrade   = "no grade"
	poolFund      = "fund"
	poolPrice     = "price"
	poolTurnover  = "turnover"
	poolGrade     = "grade"
	poolFiling    = "filing"
	poolBeyondTop = "size"
)

// PoolPick is how the rule judged one stock of the pool in a week: its rank by grade and score among
// the graded (0 without a grade), the grade and score, its latest close and its average traded value
// in won (0 when unknown), and whether it is picked or why not.
type PoolPick struct {
	Symbol   string  `json:"symbol"`
	Market   string  `json:"market"`
	Rank     int     `json:"rank"`
	Grade    int     `json:"grade"`
	Score    float64 `json:"score"`
	Price    float64 `json:"priceKrw"`
	Turnover float64 `json:"turnoverKrw"`
	Picked   bool    `json:"picked"`
	Why      string  `json:"why,omitempty"`
}

// SelectUniverse is rule's pick at now among the stocks of prices (each one's stored bars, oldest
// first, of which only those of sessions closed by now count): every stock with a grade ranked by its
// newest grade dated before now's Seoul date (gradeSlack days at most), then by score, the first
// rule.Size of those that pass the price, turnover, grade floor (minGrade) and filing checks picked.
// A filing check sees the adverse notices of the last vetoDays days of the stock's market date; a
// stock whose stored filings name no company (a fund) is left out. Dollar prices are won at usdkrw
// (0: such stocks are left out). The answer is the picked first by rank, then the rest by rank, then
// the ungraded by symbol.
func SelectUniverse(rule UniverseRule, minGrade, vetoDays int, now time.Time, prices map[string]PriceHistory,
	grades map[string][]Grade, notices []Notice, filings map[string]FilingCover, usdkrw float64) []PoolPick {
	end := now.In(shared.Seoul).Format(shared.DateLayout)
	oldest := now.In(shared.Seoul).AddDate(0, 0, -gradeSlack).Format(shared.DateLayout)
	adverse := map[string]bool{}
	for _, n := range notices {
		if !n.Kind.adverse() {
			continue
		}
		ph, ok := prices[n.Symbol]
		if !ok {
			continue
		}
		loc, _ := locationOf(ph.Market)
		today, _ := dayOf(now.In(loc).Format(shared.DateLayout))
		if day, ok := dayOf(n.Date); ok && today-day >= 0 && today-day <= vetoDays {
			adverse[n.Symbol] = true
		}
	}
	var out []PoolPick
	for symbol, ph := range prices {
		p := PoolPick{Symbol: symbol, Market: ph.Market}
		g, graded := gradeBefore(grades[symbol], oldest, end)
		if graded {
			p.Grade, p.Score = g.Grade, g.Score
		}
		price, turnover, ok := poolValue(ph, now)
		fx := wonPer(ph.Currency, usdkrw)
		switch {
		case !graded:
			p.Why = poolNoGrade
		case !ok:
			p.Why = poolNoBars
		case !(fx > 0):
			p.Why = poolNoFX
		}
		if ok && fx > 0 {
			p.Price, p.Turnover = price*fx, turnover*fx
		}
		if p.Why == "" {
			f, read := filings[symbol]
			switch {
			case read && !f.Company:
				p.Why = poolFund
			case p.Price > rule.MaxPrice:
				p.Why = poolPrice
			case p.Turnover < rule.MinTurnover:
				p.Why = poolTurnover
			case p.Grade < minGrade:
				p.Why = poolGrade
			case adverse[symbol]:
				p.Why = poolFiling
			}
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Why == poolNoGrade) != (b.Why == poolNoGrade) {
			return b.Why == poolNoGrade
		}
		if a.Why != poolNoGrade && (a.Grade != b.Grade || a.Score != b.Score) {
			return a.Grade > b.Grade || a.Grade == b.Grade && a.Score > b.Score
		}
		return a.Symbol < b.Symbol
	})
	picked := 0
	for i := range out {
		if out[i].Why == poolNoGrade {
			continue
		}
		out[i].Rank = i + 1
		if out[i].Why == "" {
			if picked < rule.Size {
				out[i].Picked = true
				picked++
			} else {
				out[i].Why = poolBeyondTop
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Picked && !out[j].Picked })
	return out
}

// poolValue is a stock's latest close settled by now in its currency and its traded value (close times
// volume) averaged over its latest turnoverSessions sessions; ok is false with fewer than
// poolMinSessions of them or a latest bar older than poolStaleDays.
func poolValue(ph PriceHistory, now time.Time) (price, turnover float64, ok bool) {
	k := settled(ph.Market, now)
	j := sort.Search(len(ph.Bars), func(i int) bool { return ph.Bars[i].Date > k })
	bars := ph.Bars[max(0, j-turnoverSessions):j]
	if len(bars) < poolMinSessions {
		return 0, 0, false
	}
	last := bars[len(bars)-1]
	day, _ := dayOf(last.Date)
	today, _ := dayOf(k)
	if today-day > poolStaleDays || !(last.Close > 0) {
		return 0, 0, false
	}
	for _, b := range bars {
		turnover += b.Close * b.Volume
	}
	return last.Close, turnover / float64(len(bars)), true
}

// weekOf is the week of t's trading day: the Monday ('YYYY-MM-DD') of the Seoul week it falls in.
func weekOf(t time.Time) string {
	day, _ := time.ParseInLocation(shared.DateLayout, tradingDay(t), shared.Seoul)
	back := (int(day.Weekday()) + 6) % 7
	return day.AddDate(0, 0, -back).Format(shared.DateLayout)
}

// UniverseView is what the engine composes a stocks sleeve's candidates from: the week of the pick
// in effect, the symbols it picked, the reviewer's holds of that week with their reasons, and the
// owner's overrides.
type UniverseView struct {
	Week    string
	Picks   []string
	Holds   map[string]string
	Include map[string]bool
	Exclude map[string]bool
}

// candidates are the candidates of a stocks sleeve of rule that holds held: the week's picks without
// the reviewer's holds (when rule.Review) and the owner's exclusions, with the owner's inclusions and
// every holding that is not excluded (a stock the rule no longer picks is not sold for that alone; the
// sleeve's own ranking decides), sorted. The owner's overrides come before the rule and the review.
func (v UniverseView) candidates(rule UniverseRule, held []string) []string {
	var out []string
	for _, s := range v.Picks {
		if _, hold := v.Holds[s]; !(rule.Review && hold) && !v.Exclude[s] {
			out = append(out, s)
		}
	}
	for s := range v.Include {
		out = append(out, s)
	}
	for _, s := range held {
		if !v.Exclude[s] {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// PoolSource reads what a week's pick needs: the pool of stocks (the collected ones), their stored
// daily bars with volumes from a date on, their composite grades, their stored filings' notices and
// cover, and the USD/KRW rate.
type PoolSource struct {
	Symbols func(ctx context.Context) ([]string, error)
	Bars    func(ctx context.Context, symbols []string, from string) (map[string]PriceHistory, error)
	Grades  GradesFunc
	Notices NoticesFunc
	USDKRW  func(ctx context.Context) (float64, error)
}

// ReviewHook is the outside reviewer (docs/trading.md 9 '평가 거부권'): URL takes a POST of each
// week's candidates and of each Discord question, signed with Key (HMAC-SHA256 of the body,
// X-Stocks-Signature), which the reviewer also sends back to the review and answer routes; Link is the
// service's public origin those routes are named under ("" leaves them out).
type ReviewHook struct {
	URL, Key, Link string
	Client         *http.Client
	Lookup         bool // only a request ID goes to this recipient; both replies must echo it
	sending        sync.RWMutex
}

// on reports whether the hook can ask and be answered.
func (h *ReviewHook) on() bool { return h != nil && h.URL != "" && h.Key != "" }

// post sends body to the hook; any answer but 2xx, and no answer within the client's timeout, is an
// error that names neither the URL nor the answer.
func (h *ReviewHook) post(ctx context.Context, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL, strings.NewReader(string(body)))
	if err != nil {
		return errors.New("the review webhook is not a URL")
	}
	mac := hmac.New(sha256.New, []byte(h.Key))
	mac.Write(body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Stocks-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	client := h.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	res, err := client.Do(req)
	if err != nil {
		return errors.New("the review webhook did not answer")
	}
	res.Body.Close()
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("the review webhook answered %d", res.StatusCode)
	}
	return nil
}

// Selector picks the stocks sleeve's candidates each week by rule (a stocks sleeve's MinGrade and
// VetoDays are minGrade and vetoDays), stores the pick, asks the outside reviewer to judge it within
// reviewWindow, and keeps the owner's overrides. Every book reads the same view; each composes its own
// candidates from it (UniverseView.candidates).
type Selector struct {
	db       *sql.DB
	rule     UniverseRule
	minGrade int
	vetoDays int
	src      PoolSource
	hook     *ReviewHook
	alerts   *Alerts
	now      func() time.Time
	mu       sync.Mutex // one pick, close or review at a time
}

// NewSelector picks by the rule of the stocks sleeve j (whose Pool is set) from src's pool, asking
// hook (nil or off: no review) and alerting through alerts (nil: none).
func NewSelector(db *sql.DB, j Stocks, src PoolSource, hook *ReviewHook, alerts *Alerts) *Selector {
	return &Selector{db: db, rule: *j.Pool, minGrade: j.MinGrade, vetoDays: j.VetoDays, src: src, hook: hook, alerts: alerts,
		now: time.Now}
}

// PoolStocks is the first stocks sleeve among sleeves whose candidates a rule picks.
func PoolStocks(sleeves ...[]Sleeve) (Stocks, bool) {
	for _, list := range sleeves {
		for _, s := range list {
			if j, ok := s.Strategy.(Stocks); ok && j.Pool != nil {
				return j, true
			}
		}
	}
	return Stocks{}, false
}

// Run picks each week and closes each review that is due, until ctx ends.
func (s *Selector) Run(ctx context.Context) {
	ticker := time.NewTicker(selectEvery)
	defer ticker.Stop()
	for {
		if err := s.step(ctx); err != nil && ctx.Err() == nil {
			log.Printf("trading: universe: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// step picks the current week when it has no pick yet, and closes the reviews past due.
func (s *Selector) step(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	week := weekOf(now)
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM trading_universe_runs WHERE week = ?`, week).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		if err := s.pick(ctx, week, now); err != nil {
			return err
		}
	}
	// A crash between storing the pick and opening its review leaves no deadline. Never reissue it.
	rows, err := s.db.QueryContext(ctx, `SELECT week FROM trading_universe_runs WHERE closed_at IS NULL AND (review_due IS NULL OR review_due <= ?)`,
		now.UnixMilli())
	if err != nil {
		return err
	}
	var due []string
	for rows.Next() {
		var w string
		if err := rows.Scan(&w); err != nil {
			rows.Close()
			return err
		}
		due = append(due, w)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, w := range due {
		if err := s.close(ctx, w, now); err != nil {
			return err
		}
	}
	return nil
}

// pick selects week's candidates at now and stores them; then asks the reviewer (the pick takes effect
// at once when there is none or the hook fails).
func (s *Selector) pick(ctx context.Context, week string, now time.Time) error {
	symbols, err := s.src.Symbols(ctx)
	if err != nil {
		return fmt.Errorf("pool: %w", err)
	}
	bars, err := s.src.Bars(ctx, symbols, now.Add(-poolSpan).In(shared.Seoul).Format(shared.DateLayout))
	if err != nil {
		return fmt.Errorf("pool bars: %w", err)
	}
	grades, err := s.src.Grades(ctx, symbols, now.Add(-gradeSpan).In(shared.Seoul).Format(shared.DateLayout))
	if err != nil {
		return fmt.Errorf("pool grades: %w", err)
	}
	from := now.AddDate(0, 0, -s.vetoDays-2).In(shared.Seoul).Format(shared.DateLayout)
	notices, filings, err := s.src.Notices(ctx, symbols, from)
	if err != nil {
		return fmt.Errorf("pool filings: %w", err)
	}
	usdkrw := 0.0
	if slices.ContainsFunc(symbols, func(sym string) bool { return bars[sym].Currency == "USD" }) {
		// A rate that does not read leaves the dollar stocks out of this week's pick.
		if usdkrw, err = s.src.USDKRW(ctx); err != nil {
			log.Printf("trading: universe: USD/KRW: %v: the US stocks sit this week out", err)
			usdkrw = 0
		}
	}
	picks := SelectUniverse(s.rule, s.minGrade, s.vetoDays, now, bars, grades, notices, filings, usdkrw)
	rule, err := json.Marshal(struct {
		UniverseRule
		MinGrade int     `json:"minGrade"`
		VetoDays int     `json:"vetoDays"`
		USDKRW   float64 `json:"usdkrw,omitempty"`
	}{s.rule, s.minGrade, s.vetoDays, usdkrw})
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO trading_universe_runs (week, created_at, rule) VALUES (?, ?, ?)`,
		week, now.UnixMilli(), string(rule)); err != nil {
		return err
	}
	for _, p := range picks {
		var rank, grade, score any
		if p.Why != poolNoGrade {
			rank, grade, score = p.Rank, p.Grade, p.Score
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO trading_universe_picks
			(week, symbol, market, rank, grade, score, price_krw, turnover_krw, picked, why) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			week, p.Symbol, p.Market, rank, grade, score, p.Price, p.Turnover, p.Picked, p.Why); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	n := 0
	for _, p := range picks {
		if p.Picked {
			n++
		}
	}
	log.Printf("trading: universe: week %s picked %d of %d stocks", week, n, len(picks))
	return s.ask(ctx, week, now)
}

// reviewCandidate is one candidate the reviewer is asked about: a stock the rule picked or the owner
// included.
type reviewCandidate struct {
	Symbol   string   `json:"symbol"`
	Market   string   `json:"market"`
	Source   string   `json:"source"` // "rule" or "include"
	Rank     int      `json:"rank,omitempty"`
	Grade    *int     `json:"grade,omitempty"`
	Score    *float64 `json:"score,omitempty"`
	Price    float64  `json:"priceKrw,omitempty"`
	Turnover float64  `json:"turnoverKrw,omitempty"`
}

// reviewRequest is the webhook's body for a week's candidates.
type reviewRequest struct {
	Kind       string            `json:"kind"` // "universe_review"
	Week       string            `json:"week"`
	Due        time.Time         `json:"due"`
	ReviewURL  string            `json:"reviewUrl,omitempty"`
	Candidates []reviewCandidate `json:"candidates"`
	Rules      string            `json:"rules"`
}

const reviewRules = "후보마다 pass(통과) 또는 hold(보류)와 한 줄 이유(200자까지)를 POST로 보낸다: " +
	`{"week": "<week>", "reviews": [{"symbol": "<symbol>", "verdict": "pass|hold", "reason": "<한 줄>"}]}` +
	", Authorization: Bearer <평가 키>. hold는 그 주의 후보에서 빼기만 한다. 마감(due)이 지나면 받지 않고 규칙의 선정이 그대로 쓰인다."

// ask sends week's candidates to the reviewer and opens the review until reviewWindow from now. Without
// a reviewer, or when the hook fails, the pick takes effect now.
func (s *Selector) ask(ctx context.Context, week string, now time.Time) error {
	if !s.hook.on() {
		return s.close(ctx, week, now)
	}
	cands, err := reviewCandidates(ctx, s.db, week)
	if err != nil {
		return err
	}
	due := now.Add(reviewWindow)
	req := reviewRequest{Kind: "universe_review", Week: week, Due: due.In(shared.Seoul), Candidates: cands, Rules: reviewRules}
	if s.hook.Link != "" {
		req.ReviewURL = strings.TrimSuffix(s.hook.Link, "/") + ReviewRoute
	}
	if len(cands) == 0 {
		return s.close(ctx, week, now)
	}
	if err := s.hook.issue(ctx, s.db, req, now); err != nil {
		log.Printf("trading: universe: %v: week %s takes the rule's pick", err, week)
		return s.close(ctx, week, now)
	}
	return nil
}

// reviewCandidates are week's picks and the owner's inclusions, by rank and then symbol.
func reviewCandidates(ctx context.Context, db queryer, week string) ([]reviewCandidate, error) {
	rows, err := db.QueryContext(ctx, `SELECT p.symbol, p.market, p.rank, p.grade, p.score, p.price_krw, p.turnover_krw, p.picked
		FROM trading_universe_picks p WHERE p.week = ? AND (p.picked = 1 OR p.symbol IN
		(SELECT symbol FROM trading_universe_overrides WHERE action = 'include'))
		UNION ALL
		SELECT o.symbol, '', NULL, NULL, NULL, 0, 0, 0 FROM trading_universe_overrides o WHERE o.action = 'include'
		AND o.symbol NOT IN (SELECT symbol FROM trading_universe_picks WHERE week = ?)`, week, week)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []reviewCandidate
	for rows.Next() {
		var c reviewCandidate
		var rank sql.NullInt64
		var picked bool
		if err := rows.Scan(&c.Symbol, &c.Market, &rank, &c.Grade, &c.Score, &c.Price, &c.Turnover, &picked); err != nil {
			return nil, err
		}
		c.Rank, c.Source = int(rank.Int64), "rule"
		if !picked {
			c.Source = "include"
		}
		out = append(out, c)
	}
	// Ranked first by rank, then the unranked inclusions by symbol.
	order := func(c reviewCandidate) int {
		if c.Rank == 0 {
			return math.MaxInt
		}
		return c.Rank
	}
	slices.SortFunc(out, func(a, b reviewCandidate) int {
		return cmp.Or(cmp.Compare(order(a), order(b)), strings.Compare(a.Symbol, b.Symbol))
	})
	return out, rows.Err()
}

// close puts week's pick into effect at now (a second close changes nothing) and alerts its candidates
// with the reviewer's verdicts.
func (s *Selector) close(ctx context.Context, week string, now time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE trading_universe_runs SET closed_at = ? WHERE week = ? AND closed_at IS NULL`,
		now.UnixMilli(), week)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	return s.announce(ctx, week, now)
}

func (s *Selector) announce(ctx context.Context, week string, now time.Time) error {
	if s.alerts == nil {
		return nil
	}
	cands, err := reviewCandidates(ctx, s.db, week)
	if err != nil {
		return err
	}
	reviews, err := s.reviews(ctx, week)
	if err != nil {
		return err
	}
	s.alerts.universeChosen(week, cands, reviews, s.hook.on(), now)
	return nil
}

// UniverseReview is the reviewer's verdict on one candidate of a week: "pass" or "hold", why, and when.
type UniverseReview struct {
	Symbol  string    `json:"symbol"`
	Verdict string    `json:"verdict"`
	Reason  string    `json:"reason"`
	At      time.Time `json:"at"`
}

// reviews are week's reviews by symbol.
func (s *Selector) reviews(ctx context.Context, week string) (map[string]UniverseReview, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT symbol, verdict, reason, at FROM trading_universe_reviews WHERE week = ?`, week)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]UniverseReview{}
	for rows.Next() {
		var r UniverseReview
		var at int64
		if err := rows.Scan(&r.Symbol, &r.Verdict, &r.Reason, &at); err != nil {
			return nil, err
		}
		r.At = time.UnixMilli(at)
		out[r.Symbol] = r
	}
	return out, rows.Err()
}

// View is the pick in effect now (the newest week whose review closed or is past due; none before the
// first) with its holds, and the owner's overrides.
func (s *Selector) View(ctx context.Context) (UniverseView, error) {
	v := UniverseView{Holds: map[string]string{}, Include: map[string]bool{}, Exclude: map[string]bool{}}
	err := s.db.QueryRowContext(ctx, `SELECT week FROM trading_universe_runs WHERE closed_at IS NOT NULL OR review_due <= ?
		ORDER BY week DESC LIMIT 1`, s.now().UnixMilli()).Scan(&v.Week)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return v, err
	}
	if v.Week != "" {
		rows, err := s.db.QueryContext(ctx, `SELECT symbol FROM trading_universe_picks WHERE week = ? AND picked = 1 ORDER BY symbol`,
			v.Week)
		if err != nil {
			return v, err
		}
		for rows.Next() {
			var sym string
			if err := rows.Scan(&sym); err != nil {
				rows.Close()
				return v, err
			}
			v.Picks = append(v.Picks, sym)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return v, err
		}
		reviews, err := s.reviews(ctx, v.Week)
		if err != nil {
			return v, err
		}
		for sym, r := range reviews {
			if r.Verdict == verdictHold {
				v.Holds[sym] = r.Reason
			}
		}
	}
	overrides, err := s.overrides(ctx)
	if err != nil {
		return v, err
	}
	for _, o := range overrides {
		if o.Action == overrideInclude {
			v.Include[o.Symbol] = true
		} else {
			v.Exclude[o.Symbol] = true
		}
	}
	return v, nil
}

// Watched are the symbols whose stored filings the next picks and the stocks's entry veto read: this
// week's and the effective week's picks and near misses (ranked within twice the size among the
// eligible), and the owner's inclusions.
func (s *Selector) Watched(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT symbol FROM trading_universe_picks WHERE week IN
		(SELECT week FROM trading_universe_runs ORDER BY week DESC LIMIT 2) AND (picked = 1 OR why IN ('size', 'filing'))
		UNION SELECT symbol FROM trading_universe_overrides WHERE action = 'include'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var sym string
		if err := rows.Scan(&sym); err != nil {
			return nil, err
		}
		out = append(out, sym)
	}
	sort.Strings(out)
	return out, rows.Err()
}

// Overrides of the owner (덮어쓰기): a stock always a candidate or never one.
const (
	overrideInclude = "include"
	overrideExclude = "exclude"
	overrideClear   = "clear"
	verdictPass     = "pass"
	verdictHold     = "hold"
)

// ErrUniverse refuses an override or a review the rules do not allow.
var ErrUniverse = errors.New("trading: universe")

// ErrReviewClosed refuses a review of a week whose review is not open.
var ErrReviewClosed = errors.New("trading: universe: the review is closed")

// UniverseOverride is one standing override of the owner.
type UniverseOverride struct {
	Symbol    string    `json:"symbol"`
	Action    string    `json:"action"`
	Reason    string    `json:"reason"`
	ChangedAt time.Time `json:"changedAt"`
}

func (s *Selector) overrides(ctx context.Context) ([]UniverseOverride, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT symbol, action, reason, changed_at FROM trading_universe_overrides ORDER BY symbol`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UniverseOverride
	for rows.Next() {
		var o UniverseOverride
		var at int64
		if err := rows.Scan(&o.Symbol, &o.Action, &o.Reason, &at); err != nil {
			return nil, err
		}
		o.ChangedAt = time.UnixMilli(at)
		out = append(out, o)
	}
	return out, rows.Err()
}

// oneLine is text on one line without control characters, cut to limit runes; ok is false when nothing
// is left.
func oneLine(text string, limit int) (string, bool) {
	text = strings.Join(strings.FieldsFunc(text, func(r rune) bool { return r < ' ' || r == 0x7f || r == ' ' }), " ")
	if utf8.RuneCountInString(text) > limit {
		text = string([]rune(text)[:limit])
	}
	return text, text != ""
}

// SetOverride sets the owner's override of symbol (include, exclude, or clear to drop it) for reason,
// by actor (the web), and appends it to the audit in the same transaction. The engine follows it at
// its next read of the view (within inputsEvery), without a restart.
func (s *Selector) SetOverride(ctx context.Context, symbol, action, reason string, actor Actor, at time.Time) error {
	if !symbolRe.MatchString(symbol) {
		return fmt.Errorf("%w: %q is not a symbol", ErrUniverse, symbol)
	}
	if action != overrideInclude && action != overrideExclude && action != overrideClear {
		return fmt.Errorf("%w: action must be include, exclude or clear", ErrUniverse)
	}
	reason, ok := oneLine(reason, maxReason)
	if !ok {
		return fmt.Errorf("%w: a reason is required", ErrUniverse)
	}
	if actor.Kind != ActorWeb || len(actor.Session) != sha256.Size {
		return fmt.Errorf("%w: only the owner on the web overrides", ErrUniverse)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if action == overrideClear {
		_, err = tx.ExecContext(ctx, `DELETE FROM trading_universe_overrides WHERE symbol = ?`, symbol)
	} else {
		_, err = tx.ExecContext(ctx, `INSERT INTO trading_universe_overrides (symbol, action, reason, changed_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (symbol) DO UPDATE SET action = excluded.action, reason = excluded.reason, changed_at = excluded.changed_at`,
			symbol, action, reason, at.UnixMilli())
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO trading_universe_changes (at, symbol, action, reason, user_id, session)
		VALUES (?, ?, ?, ?, ?, ?)`, at.UnixMilli(), symbol, action, reason, actor.UserID, actor.Session); err != nil {
		return err
	}
	return tx.Commit()
}

// ReviewInput is one verdict the reviewer posts.
type ReviewInput struct {
	Symbol  string `json:"symbol"`
	Verdict string `json:"verdict"`
	Reason  string `json:"reason"`
}

// Review requires one complete batch for the issued lookup snapshot. The inline recipient can
// split or revise its verdicts; each submission uses the rule's picks and the current inclusions.
func (s *Selector) Review(ctx context.Context, requestID, week string, in []ReviewInput) (int, bool, error) {
	if !s.hook.accepts(requestID) {
		return 0, false, ErrReviewClosed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	at := s.now()
	var snapshot []byte
	err = tx.QueryRowContext(ctx, `SELECT CASE WHEN r.request_id IS NOT NULL THEN r.candidates END FROM trading_review_requests r
		JOIN trading_universe_runs u ON u.week = r.week AND u.review_due = r.due
		WHERE r.week = ? AND r.request_id IS NULLIF(?, '') AND u.closed_at IS NULL AND r.due > ?`,
		week, requestID, at.UnixMilli()).Scan(&snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, ErrReviewClosed
	}
	if err != nil {
		return 0, false, err
	}
	var cands []reviewCandidate
	if s.hook.Lookup {
		err = json.Unmarshal(snapshot, &cands)
	} else {
		cands, err = reviewCandidates(ctx, tx, week)
	}
	if err != nil {
		return 0, false, err
	}
	known := make(map[string]bool, len(cands))
	for _, c := range cands {
		known[c.Symbol] = true
	}
	if len(in) == 0 || (s.hook.Lookup && len(in) != len(known)) {
		return 0, false, fmt.Errorf("%w: wrong number of verdicts", ErrUniverse)
	}
	for i, r := range in {
		if !known[r.Symbol] {
			return 0, false, fmt.Errorf("%w: unknown or repeated candidate", ErrUniverse)
		}
		if s.hook.Lookup {
			delete(known, r.Symbol)
		}
		if r.Verdict != verdictPass && r.Verdict != verdictHold {
			return 0, false, fmt.Errorf("%w: verdict must be pass or hold", ErrUniverse)
		}
		var ok bool
		if in[i].Reason, ok = oneLine(r.Reason, maxReviewReason); !ok {
			return 0, false, fmt.Errorf("%w: a reason is required", ErrUniverse)
		}
	}
	for _, r := range in {
		if _, err := tx.ExecContext(ctx, `INSERT INTO trading_universe_reviews (week, symbol, verdict, reason, at) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (week, symbol) DO UPDATE SET verdict = excluded.verdict, reason = excluded.reason, at = excluded.at`,
			week, r.Symbol, r.Verdict, r.Reason, at.UnixMilli()); err != nil {
			return 0, false, err
		}
	}
	if !s.hook.Lookup {
		// A prior verdict may be for a stock no longer included. Count coverage, not rows.
		rows, err := tx.QueryContext(ctx, `SELECT symbol FROM trading_universe_reviews WHERE week = ?`, week)
		if err != nil {
			return 0, false, err
		}
		for rows.Next() {
			var symbol string
			if err := rows.Scan(&symbol); err != nil {
				rows.Close()
				return 0, false, err
			}
			delete(known, symbol)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, false, err
		}
	}
	closed := len(known) == 0
	if closed {
		if _, err := tx.ExecContext(ctx, `UPDATE trading_universe_runs SET closed_at = ? WHERE week = ?`, at.UnixMilli(), week); err != nil {
			return 0, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	if closed {
		err = s.announce(ctx, week, at)
	}
	return len(in), closed, err
}

// UniverseChange is one override change of the audit.
type UniverseChange struct {
	At     time.Time `json:"at"`
	Symbol string    `json:"symbol"`
	Action string    `json:"action"`
	Reason string    `json:"reason"`
}

// UniverseWeek is one week's pick: when it was made, when its review was due and when it took effect
// (nil: not yet), and how the rule judged each stock with the reviewer's verdict.
type UniverseWeek struct {
	Week      string                    `json:"week"`
	CreatedAt time.Time                 `json:"createdAt"`
	ReviewDue *time.Time                `json:"reviewDue"`
	ClosedAt  *time.Time                `json:"closedAt"`
	Picks     []PoolPick                `json:"picks"`
	Reviews   map[string]UniverseReview `json:"reviews"`
}

// UniverseStatus is the screen's view of the rule selection: the rule, the newest week and the one in
// effect (the same week once its review closed; nil without one), the owner's overrides and their
// recent changes, and whether a reviewer is asked.
type UniverseStatus struct {
	Rule      UniverseRule       `json:"rule"`
	MinGrade  int                `json:"minGrade"`
	VetoDays  int                `json:"vetoDays"`
	Reviewer  bool               `json:"reviewer"`
	Latest    *UniverseWeek      `json:"latest"`
	Effective *UniverseWeek      `json:"effective"`
	Overrides []UniverseOverride `json:"overrides"`
	Changes   []UniverseChange   `json:"changes"`
}

// maxShownPicks bounds the stocks of a week the screen lists: the picks and the best-ranked others.
const maxShownPicks = 40

// Status reads the selection for the screen.
func (s *Selector) Status(ctx context.Context) (UniverseStatus, error) {
	st := UniverseStatus{Rule: s.rule, MinGrade: s.minGrade, VetoDays: s.vetoDays, Reviewer: s.hook.on(),
		Overrides: []UniverseOverride{}, Changes: []UniverseChange{}}
	var latest string
	err := s.db.QueryRowContext(ctx, `SELECT week FROM trading_universe_runs ORDER BY week DESC LIMIT 1`).Scan(&latest)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return st, err
	}
	view, err := s.View(ctx)
	if err != nil {
		return st, err
	}
	if latest != "" {
		if st.Latest, err = s.week(ctx, latest); err != nil {
			return st, err
		}
	}
	switch {
	case view.Week == "":
	case view.Week == latest:
		st.Effective = st.Latest
	default:
		if st.Effective, err = s.week(ctx, view.Week); err != nil {
			return st, err
		}
	}
	overrides, err := s.overrides(ctx)
	if err != nil {
		return st, err
	}
	st.Overrides = append(st.Overrides, overrides...)
	rows, err := s.db.QueryContext(ctx, `SELECT at, symbol, action, reason FROM trading_universe_changes ORDER BY id DESC LIMIT 20`)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var c UniverseChange
		var at int64
		if err := rows.Scan(&at, &c.Symbol, &c.Action, &c.Reason); err != nil {
			return st, err
		}
		c.At = time.UnixMilli(at)
		st.Changes = append(st.Changes, c)
	}
	return st, rows.Err()
}

// week reads one week's pick: the picked and ranked stocks in rank order (maxShownPicks at most, the
// picks always), with the reviews.
func (s *Selector) week(ctx context.Context, week string) (*UniverseWeek, error) {
	w := &UniverseWeek{Week: week, Picks: []PoolPick{}}
	var created int64
	var due, closed sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT created_at, review_due, closed_at FROM trading_universe_runs WHERE week = ?`,
		week).Scan(&created, &due, &closed); err != nil {
		return nil, err
	}
	w.CreatedAt = time.UnixMilli(created)
	if due.Valid {
		w.ReviewDue = new(time.UnixMilli(due.Int64))
	}
	if closed.Valid {
		w.ClosedAt = new(time.UnixMilli(closed.Int64))
	}
	rows, err := s.db.QueryContext(ctx, `SELECT symbol, market, rank, grade, score, price_krw, turnover_krw, picked, why
		FROM trading_universe_picks WHERE week = ? AND rank IS NOT NULL ORDER BY picked DESC, rank LIMIT ?`, week, maxShownPicks)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p PoolPick
		if err := rows.Scan(&p.Symbol, &p.Market, &p.Rank, &p.Grade, &p.Score, &p.Price, &p.Turnover, &p.Picked, &p.Why); err != nil {
			return nil, err
		}
		w.Picks = append(w.Picks, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if w.Reviews, err = s.reviews(ctx, week); err != nil {
		return nil, err
	}
	return w, nil
}

// ReviewRoute and AnswerRoute are the outside reviewer's routes, opened by the review key instead of a
// tailnet login (internal/auth): its verdicts on a week's candidates and its answers to the owner's
// Discord questions.
const (
	ReviewRoute = "/api/trading/universe/reviews"
	AnswerRoute = "/api/trading/answers"
)

// universeChosen alerts the candidates of week that took effect: the rule's picks and the owner's
// inclusions with the reviewer's verdict on each (asked: a reviewer was asked).
func (a *Alerts) universeChosen(week string, cands []reviewCandidate, reviews map[string]UniverseReview, asked bool, now time.Time) {
	if a == nil {
		return
	}
	var b strings.Builder
	passed, held, missing := 0, 0, 0
	for _, c := range cands {
		fmt.Fprintf(&b, "**%s**", stockMark(c.Symbol))
		if c.Grade != nil {
			fmt.Fprintf(&b, " 등급 %+d", *c.Grade)
		}
		if c.Source == "include" {
			b.WriteString(" · 직접 포함")
		}
		switch r, ok := reviews[c.Symbol]; {
		case !asked:
		case !ok:
			missing++
			b.WriteString(" · 평가 없음")
		case r.Verdict == verdictHold:
			held++
			fmt.Fprintf(&b, " · **보류**: %s", r.Reason)
		default:
			passed++
			fmt.Fprintf(&b, " · 통과: %s", r.Reason)
		}
		b.WriteByte('\n')
	}
	if len(cands) == 0 {
		b.WriteString("조건을 채운 종목이 없습니다.\n")
	}
	if asked {
		fmt.Fprintf(&b, "평가: 통과 %d · 보류 %d · 평가 없음 %d (보류는 후보에서 빠지고, 직접 포함은 그대로 둡니다)", passed, held, missing)
	} else {
		b.WriteString("평가자 없음: 규칙의 선정 그대로")
	}
	a.send("종목 판단 후보 ("+week+" 주)", b.String(), colorResume, now, false)
}
