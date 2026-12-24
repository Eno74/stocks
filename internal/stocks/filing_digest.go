package stocks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"stocks/internal/shared"
)

// AI filing summaries (#19): once a day, for each symbol of the owner's watchlist head (the morning
// summary's symbols) whose stored disclosure copy holds filings no summary covered yet, DeepSeek
// writes at most three Korean lines from those filings' public titles, dates and forms. Only that
// public text and the company's name and symbol leave the server: no key, account, holding or
// watchlist order. Nothing reads the filings' bodies; the summary says what was filed, not what is
// inside.
//
// The day's run starts at digestHour (Seoul), or earlier when the morning summary is due first: the
// summary runs it before it is assembled and lists the summaries since the previous one. The run
// fetches the stale copies again first (as the summary does), claims its Seoul date
// (filing_digest_runs) so a restart never runs a day twice, and stops calling once the daily caps of
// calls or tokens would be passed. A failed call is logged and skipped: its filings stay uncovered
// and the next day's run tries them again while they are within digestLookbackDays. Summaries are
// stored with the filings they cover (filing_digests), the links the stock tab shows under them.
// Symbols, titles and answers stay out of the log.

const (
	digestDefaultModel  = "deepseek-flash"
	digestDefaultCalls  = 20
	digestDefaultTokens = 100_000
	// digestHour is the Seoul hour the daily run starts: after the overnight EDGAR filings, before
	// the default morning summary.
	digestHour = 8
	// digestLookbackDays bounds how old an uncovered filing may be (market-local dates): a new
	// watchlist symbol or a failed day does not reach further back.
	digestLookbackDays = 7
	// digestMaxFilings are sent per symbol, newest first; the rest are only counted in the prompt.
	digestMaxFilings = 20
	digestTitleMax   = 200
	digestNameMax    = 60
	digestLines      = 3
	digestLineMax    = 150
	// digestMaxOutput is the max_tokens of one answer: three short Korean lines, and the hidden
	// thinking some servers of the model bill as answer (400 left whole answers empty or cut).
	digestMaxOutput = 2000
	// digestFetchBudget bounds the refresh of stale copies, digestRunBudget the calls of one run.
	digestFetchBudget = 3 * time.Minute
	digestRunBudget   = 5 * time.Minute
	// digestKeep is how long summaries and runs are kept; digestListMax summaries answer per symbol.
	digestKeep    = 90 * 24 * time.Hour
	digestListMax = 10
)

// filingDigester runs the daily summaries; nil on the server without STOCKS_DEEPSEEK_API_KEY.
type filingDigester struct {
	s  *Server
	ai *deepseekClient
	// calls and tokens are the daily caps: DeepSeek requests, and tokens of prompts and answers.
	calls, tokens int

	mu sync.Mutex // one run at a time: the daily loop and the morning summary
	// handled is the Seoul date this process ran or found run; guarded by mu.
	handled string
}

// newFilingDigester reads the DeepSeek settings. Off (nil) without a key or with a malformed cap;
// the log names the variable, never a value but the model.
func newFilingDigester(s *Server) *filingDigester {
	ai := newDeepseekClient()
	if ai == nil {
		log.Print("stocks: STOCKS_DEEPSEEK_API_KEY is empty: AI filing summaries are off")
		return nil
	}
	calls, err := digestCap("STOCKS_DEEPSEEK_DAILY_CALLS", digestDefaultCalls)
	if err == nil {
		var tokens int
		if tokens, err = digestCap("STOCKS_DEEPSEEK_DAILY_TOKENS", digestDefaultTokens); err == nil {
			log.Printf("stocks: AI filing summaries with DeepSeek %s, at most %d calls and %d tokens a day", ai.model, calls, tokens)
			return &filingDigester{s: s, ai: ai, calls: calls, tokens: tokens}
		}
	}
	log.Printf("stocks: %v: AI filing summaries are off", err)
	return nil
}

// digestCap reads a daily cap: a positive whole number, fallback when empty.
func digestCap(key string, fallback int) (int, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s is not a positive whole number", key)
	}
	return n, nil
}

// run starts the day's summaries once the Seoul clock passes digestHour, until ctx ends.
func (g *filingDigester) run(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if now := time.Now(); now.In(shared.Seoul).Hour() >= digestHour {
			g.daily(ctx, now)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// daily runs now's Seoul day unless it ran already, here or before a restart.
func (g *filingDigester) daily(ctx context.Context, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	today := now.In(shared.Seoul).Format(shared.DateLayout)
	if g.handled == today {
		return
	}
	res, err := g.s.db.ExecContext(ctx, `INSERT INTO filing_digest_runs (date, started_at, calls, tokens) VALUES (?, ?, 0, 0)
		ON CONFLICT (date) DO NOTHING`, today, now.UnixMilli())
	if err != nil {
		log.Printf("filing digests: %v", err)
		return
	}
	g.handled = today
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, digestRunBudget+digestFetchBudget)
	defer cancel()
	r, err := g.digest(ctx, today, now)
	if err != nil {
		log.Printf("filing digests: %v", err)
	}
	if r.written+r.failed+r.capped > 0 {
		log.Printf("filing digests: %d written, %d failed, %d over the daily cap (%d calls, %d tokens)",
			r.written, r.failed, r.capped, r.calls, r.tokens)
	}
	if err := g.prune(ctx, now); err != nil {
		log.Printf("filing digests: %v", err)
	}
}

// digestRun is what one day's run did.
type digestRun struct {
	written, failed, capped int
	calls, tokens           int
}

// digestPending are the uncovered filings of one symbol, newest first.
type digestPending struct {
	symbol  string
	filings []StockDisclosure
}

// digest summarizes the uncovered filings of the watchlist head, symbol by symbol in watchlist
// order, within the daily caps.
func (g *filingDigester) digest(ctx context.Context, today string, now time.Time) (digestRun, error) {
	var r digestRun
	pending, err := g.pending(ctx, now)
	if err != nil || len(pending) == 0 {
		return r, err
	}
	symbols := make([]string, 0, len(pending))
	for _, p := range pending {
		symbols = append(symbols, p.symbol)
	}
	names := g.s.stocks.stockNames(ctx, symbols)
	ctx, cancel := context.WithTimeout(ctx, digestRunBudget)
	defer cancel()
	for _, p := range pending {
		if ctx.Err() != nil {
			r.capped++
			continue
		}
		user := digestPrompt(nameOr(names[p.symbol], p.symbol), p.symbol, p.filings)
		// A rune is at most one token for DeepSeek's tokenizer (about 0.3 per English and 0.6 per
		// CJK character): the estimate bounds the call's prompt and answer from above.
		estimate := utf8.RuneCountInString(digestSystem) + utf8.RuneCountInString(user) + digestMaxOutput
		if r.calls >= g.calls || r.tokens+estimate > g.tokens {
			r.capped++
			continue
		}
		answer, usage, err := g.ai.complete(ctx, digestSystem, user, digestMaxOutput)
		tokens := usage.TotalTokens
		if tokens <= 0 {
			tokens = estimate
		}
		r.calls++
		r.tokens += tokens
		if _, err := g.s.db.ExecContext(ctx, `UPDATE filing_digest_runs SET calls = ?, tokens = ? WHERE date = ?`,
			r.calls, r.tokens, today); err != nil {
			return r, err
		}
		lines := digestLinesOf(answer)
		if err == nil && len(lines) == 0 {
			err = errors.New("deepseek: empty answer")
		}
		if err != nil {
			r.failed++
			log.Printf("filing digests: %v", err)
			continue
		}
		if err := g.s.saveDigest(ctx, p.symbol, now, g.ai.model, lines, p.filings); err != nil {
			return r, err
		}
		r.written++
	}
	return r, nil
}

// pending are the watchlist head's filings that became public within digestLookbackDays and no
// summary covers, per symbol with any. A copy missing or older than disclosureTTL is fetched again
// first while digestFetchBudget lasts; domestic symbols need DART_API_KEY as on the timeline.
func (g *filingDigester) pending(ctx context.Context, now time.Time) ([]digestPending, error) {
	symbols, err := g.s.filingSymbols(ctx)
	if err != nil || len(symbols) == 0 {
		return nil, err
	}
	d := g.s.disclosures
	budget, cancel := context.WithTimeout(ctx, digestFetchBudget)
	defer cancel()
	var out []digestPending
	for _, symbol := range symbols {
		if stockMarketOf(symbol) == "KR" && !d.dart.configured() {
			continue
		}
		st, err := d.loadFresh(ctx, budget, symbol, now)
		if err != nil {
			return nil, err
		}
		if st == nil {
			continue
		}
		covered, err := g.s.digestedFilings(ctx, symbol, now)
		if err != nil {
			return nil, err
		}
		today := marketToday(symbol, now)
		from := addDate(today, -digestLookbackDays)
		var filings []StockDisclosure
		for _, x := range st.items {
			if !x.Estimated && x.Date >= from && x.Date <= today && !covered[x.ID] {
				filings = append(filings, x)
			}
		}
		if len(filings) > 0 {
			sortDisclosures(filings)
			out = append(out, digestPending{symbol, filings})
		}
	}
	return out, nil
}

// digestedFilings are the filing IDs the summaries of symbol cover, as far back as an uncovered
// filing can reach. A summary that was cut off covers nothing: its filings are summarized again.
func (s *Server) digestedFilings(ctx context.Context, symbol string, now time.Time) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT created_at, lines, filings FROM filing_digests WHERE symbol = ? AND created_at >= ?`,
		symbol, now.AddDate(0, 0, -digestLookbackDays-2).UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var created int64
		var lines, data string
		if err := rows.Scan(&created, &lines, &data); err != nil {
			return nil, err
		}
		if _, cut := digestWhole(strings.Split(lines, "\n"), time.UnixMilli(created)); cut {
			continue
		}
		var filings []DigestFiling
		if err := json.Unmarshal([]byte(data), &filings); err != nil {
			return nil, err
		}
		for _, f := range filings {
			out[f.ID] = true
		}
	}
	return out, rows.Err()
}

// saveDigest stores one summary with every filing it covers.
func (s *Server) saveDigest(ctx context.Context, symbol string, now time.Time, model string, lines []string, filings []StockDisclosure) error {
	links := make([]DigestFiling, 0, len(filings))
	for _, x := range filings {
		links = append(links, DigestFiling{ID: x.ID, Date: x.Date, Title: x.Title, Form: x.Form, URL: x.URL})
	}
	data, err := json.Marshal(links)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO filing_digests (symbol, created_at, model, lines, filings) VALUES (?, ?, ?, ?, ?)`,
		symbol, now.UnixMilli(), model, strings.Join(lines, "\n"), string(data))
	return err
}

// prune forgets summaries and runs older than digestKeep.
func (g *filingDigester) prune(ctx context.Context, now time.Time) error {
	cut := now.Add(-digestKeep)
	if _, err := g.s.db.ExecContext(ctx, `DELETE FROM filing_digests WHERE created_at < ?`, cut.UnixMilli()); err != nil {
		return err
	}
	_, err := g.s.db.ExecContext(ctx, `DELETE FROM filing_digest_runs WHERE date < ?`, cut.In(shared.Seoul).Format(shared.DateLayout))
	return err
}

// digestCheckedFrom (2026-12-25 in Seoul) is since when an answer cut off at max_tokens is refused.
// The summaries stored before it may end in the middle of a sentence; they go with digestKeep.
var digestCheckedFrom = time.Date(2026, 12, 25, 0, 0, 0, 0, shared.Seoul)

// digestEndRe is the end of a sentence as the summaries write it.
var digestEndRe = regexp.MustCompile(`[.!?…다]$`)

// digestWhole are the lines of a summary stored at created without a last one that was cut off; cut
// reports whether there was one.
func digestWhole(lines []string, created time.Time) (whole []string, cut bool) {
	if last := len(lines) - 1; created.Before(digestCheckedFrom) && !digestEndRe.MatchString(lines[last]) {
		return lines[:last], true
	}
	return lines, false
}

// ---- the prompt and the answer ----

// digestSystem is the instruction of every call.
const digestSystem = `너는 한 회사의 공시 목록을 한국어로 요약한다. 주어진 공시의 날짜·유형·제목만 근거로 무슨 공시가 나왔는지 최대 세 줄로 쓴다.
- 한 줄은 한 문장이고 80자를 넘지 않는다.
- 목록에 없는 숫자·사실·전망·평가를 지어내지 않는다. 제목만으로 내용을 알 수 없으면 어떤 종류의 공시인지만 쓴다.
- 투자 의견이나 매수·매도 권유를 쓰지 않는다.
- 머리말, 번호, 글머리표, 마크다운 없이 요약 문장만 줄바꿈으로 나눠 쓴다.`

var digestKindNames = map[string]string{
	disclosureEarnings: "실적", disclosurePeriodic: "정기", disclosureCurrent: "수시", disclosureOwnership: "지분", disclosureOther: "기타",
}

// digestPrompt is the user message: the company and its filings, newest first, digestMaxFilings at most.
func digestPrompt(name, symbol string, filings []StockDisclosure) string {
	source := "미국 SEC EDGAR"
	if stockMarketOf(symbol) == "KR" {
		source = "국내 DART"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "회사: %s (%s, %s)\n공시 %d건:\n", digestText(name, digestNameMax), symbol, source, len(filings))
	for _, x := range filings[:min(len(filings), digestMaxFilings)] {
		title := digestText(x.Title, digestTitleMax)
		if x.Form != "" {
			title = "[" + digestText(x.Form, 20) + "] " + title
		}
		fmt.Fprintf(&b, "%s · %s · %s\n", x.Date, nameOr(digestKindNames[x.Kind], "기타"), title)
	}
	if rest := len(filings) - digestMaxFilings; rest > 0 {
		fmt.Fprintf(&b, "(그 밖에 %d건은 생략)\n", rest)
	}
	return b.String()
}

// digestText is s on one line, cut to max characters.
func digestText(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max-1]) + "…"
	}
	return s
}

// digestBulletRe is a leading list mark the model may write despite the instruction.
var digestBulletRe = regexp.MustCompile(`^(?:[-*•·‣▪]|\d{1,2}[.)])\s*`)

// digestLinesOf are the first digestLines non-empty lines of an answer, without list marks or
// markdown emphasis, each cut to digestLineMax characters.
func digestLinesOf(answer string) []string {
	var out []string
	for _, line := range strings.Split(answer, "\n") {
		line = strings.ReplaceAll(strings.TrimSpace(line), "**", "")
		line = digestText(digestBulletRe.ReplaceAllString(line, ""), digestLineMax)
		if line == "" {
			continue
		}
		if out = append(out, line); len(out) == digestLines {
			break
		}
	}
	return out
}

// ---- GET /api/stocks/filing-digests ----

// StockFilingDigests answers GET /api/stocks/filing-digests: the stored AI summaries of one symbol,
// newest first. Status: "ok", or "unconfigured" without STOCKS_DEEPSEEK_API_KEY (no new summaries;
// stored ones still answer). Covered: the daily run summarizes the symbol (the head of the owner's
// watchlist; a domestic one also needs DART_API_KEY).
type StockFilingDigests struct {
	Symbol  string              `json:"symbol"`
	Status  string              `json:"status"`
	Covered bool                `json:"covered"`
	Items   []StockFilingDigest `json:"items"`
}

// StockFilingDigest is one summary: Date is the Seoul date of the run, CreatedAt its RFC 3339 time;
// Lines are at most three lines DeepSeek (Model) wrote from the titles of Filings.
type StockFilingDigest struct {
	Date      string         `json:"date"`
	CreatedAt string         `json:"createdAt"`
	Model     string         `json:"model"`
	Lines     []string       `json:"lines"`
	Filings   []DigestFiling `json:"filings"`
}

// DigestFiling is a filing a summary covers, as the timeline listed it then.
type DigestFiling struct {
	ID    string  `json:"id"`
	Date  string  `json:"date"`
	Title string  `json:"title"`
	Form  string  `json:"form"`
	URL   *string `json:"url"`
}

func (s *Server) getFilingDigests(w http.ResponseWriter, r *http.Request, uid int64) {
	symbol := r.URL.Query().Get("symbol")
	if !stockSymbolRe.MatchString(symbol) {
		http.Error(w, "invalid symbol", http.StatusBadRequest)
		return
	}
	out, err := s.filingDigests(r.Context(), uid, symbol)
	if err != nil {
		shared.InternalError(w, "filing digests", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

func (s *Server) filingDigests(ctx context.Context, uid int64, symbol string) (StockFilingDigests, error) {
	out := StockFilingDigests{Symbol: symbol, Status: "ok", Items: []StockFilingDigest{}}
	if s.digests == nil {
		out.Status = "unconfigured"
	}
	watchlist, err := s.watchlistOf(ctx, uid)
	if err != nil {
		return out, err
	}
	out.Covered = slices.Contains(watchlist[:min(len(watchlist), summaryMaxItems)], symbol) &&
		(stockMarketOf(symbol) != "KR" || s.disclosures != nil && s.disclosures.dart.configured())
	rows, err := s.db.QueryContext(ctx, `SELECT created_at, model, lines, filings FROM filing_digests
		WHERE symbol = ? ORDER BY created_at DESC, id DESC LIMIT ?`, symbol, digestListMax)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var created int64
		var lines, filings string
		var it StockFilingDigest
		if err := rows.Scan(&created, &it.Model, &lines, &filings); err != nil {
			return out, err
		}
		at := time.UnixMilli(created)
		it.Date = at.In(shared.Seoul).Format(shared.DateLayout)
		it.CreatedAt = at.UTC().Format(time.RFC3339)
		if it.Lines, _ = digestWhole(strings.Split(lines, "\n"), at); len(it.Lines) == 0 {
			continue
		}
		if err := json.Unmarshal([]byte(filings), &it.Filings); err != nil {
			return out, err
		}
		out.Items = append(out.Items, it)
	}
	return out, rows.Err()
}

// ---- the morning summary ----

// morningDigest is one stored summary the morning summary lists.
type morningDigest struct {
	name  string
	lines []string
}

// morningDigests are the summaries written since from of the summary's symbols, in their order.
func (s *Server) morningDigests(ctx context.Context, items []SummaryItem, from time.Time) ([]morningDigest, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT symbol, lines FROM filing_digests WHERE created_at >= ? ORDER BY created_at, id`,
		from.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	bySymbol := map[string][]morningDigest{}
	for rows.Next() {
		var symbol, lines string
		if err := rows.Scan(&symbol, &lines); err != nil {
			return nil, err
		}
		bySymbol[symbol] = append(bySymbol[symbol], morningDigest{lines: strings.Split(lines, "\n")})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []morningDigest
	for _, it := range items {
		for _, d := range bySymbol[it.Symbol] {
			d.name = it.Name
			out = append(out, d)
		}
	}
	return out, nil
}

// morningDigestLine is "**name** line · line · line".
func morningDigestLine(d morningDigest) string {
	parts := make([]string, 0, len(d.lines))
	for _, l := range d.lines {
		parts = append(parts, discordText(l, digestLineMax))
	}
	return "**" + discordText(d.name, morningNameMax) + "** " + strings.Join(parts, " · ")
}
