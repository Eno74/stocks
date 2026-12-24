package stocks

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"stocks/internal/testutil"
)

// fakeDeepSeek stands in for the DeepSeek API: it keeps every request and answers with answer, or
// with a 500 for a prompt that names a symbol in failing.
type fakeDeepSeek struct {
	mu       sync.Mutex
	requests []deepseekRequest
	auth     []string
	failing  map[string]bool
	answer   string
	finish   string // finish_reason of the answers
	tokens   int
}

func newFakeDeepSeek(t *testing.T) (*fakeDeepSeek, *httptest.Server) {
	t.Helper()
	f := &fakeDeepSeek{failing: map[string]bool{}, answer: "- 첫 줄\n2. 둘째 줄\n\n**셋째** 줄.\n넷째 줄", finish: "stop", tokens: 321}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req deepseekRequest
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.requests = append(f.requests, req)
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		fail := false
		for symbol := range f.failing {
			fail = fail || strings.Contains(req.Messages[1].Content, symbol)
		}
		answer, finish, tokens := f.answer, f.finish, f.tokens
		f.mu.Unlock()
		if fail {
			http.Error(w, "overloaded", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": answer}, "finish_reason": finish}},
			"usage":   map[string]any{"prompt_tokens": tokens - 50, "completion_tokens": 50, "total_tokens": tokens},
		})
	}))
	t.Cleanup(srv.Close)
	t.Setenv("STOCKS_DEEPSEEK_API_KEY", "test-deepseek-key") // made up
	t.Setenv("DEEPSEEK_BASE_URL", srv.URL)
	t.Setenv("STOCKS_DEEPSEEK_MODEL", "")
	t.Setenv("STOCKS_DEEPSEEK_DAILY_CALLS", "")
	t.Setenv("STOCKS_DEEPSEEK_DAILY_TOKENS", "")
	return f, srv
}

func (f *fakeDeepSeek) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

// digestTestServer is the owner's server with DART configured, a fake DeepSeek and digests on.
func digestTestServer(t *testing.T) (*Server, int64, *fakeDeepSeek) {
	t.Helper()
	t.Setenv("DART_API_KEY", "test-key") // made up; tests fetch nothing
	f, _ := newFakeDeepSeek(t)
	s, owner := summaryTestServer(t)
	if s.digests = newFilingDigester(s); s.digests == nil {
		t.Fatal("digests off with a key set")
	}
	return s, owner, f
}

type storedDigest struct {
	symbol, model string
	lines         []string
	filings       []DigestFiling
}

func storedDigests(t *testing.T, s *Server) []storedDigest {
	t.Helper()
	rows, err := s.db.Query(`SELECT symbol, model, lines, filings FROM filing_digests ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []storedDigest
	for rows.Next() {
		var d storedDigest
		var lines, filings string
		if err := rows.Scan(&d.symbol, &d.model, &lines, &filings); err != nil {
			t.Fatal(err)
		}
		d.lines = strings.Split(lines, "\n")
		if err := json.Unmarshal([]byte(filings), &d.filings); err != nil {
			t.Fatal(err)
		}
		out = append(out, d)
	}
	return out
}

func TestFilingDigestDailyRun(t *testing.T) {
	s, owner, f := digestTestServer(t)
	f.failing["000660"] = true
	setWatchlist(t, s.db, owner, "005930", "AAPL", "000660")
	now := seoulAt(t, "2026-12-03 08:00")
	addDisclosures(t, s.db, "005930", now,
		StockDisclosure{ID: "k1", Date: "2026-12-03", Kind: disclosureCurrent, Title: "주요사항보고서(유상증자결정)", URL: new("https://dart.test/k1"), Source: "dart"},
		StockDisclosure{ID: "k2", Date: "2026-11-30", Kind: disclosureEarnings, Title: "영업(잠정)실적(공정공시)", URL: new("https://dart.test/k2"), Source: "dart"},
		// Older than the lookback: never summarized.
		StockDisclosure{ID: "k0", Date: "2026-11-20", Kind: disclosureCurrent, Title: "오래된 공시", Source: "dart"},
		StockDisclosure{ID: "dart:2027-01-08", Date: "2027-01-08", Kind: disclosureEarnings, Title: "실적 발표 예상", Estimated: true, Source: "dart"},
	)
	// Nothing new: no call.
	addDisclosures(t, s.db, "AAPL", now,
		StockDisclosure{ID: "a0", Date: "2026-11-01", Kind: disclosurePeriodic, Form: "10-Q", Title: "분기 보고서", Source: "edgar"})
	addDisclosures(t, s.db, "000660", now,
		StockDisclosure{ID: "h1", Date: "2026-12-02", Kind: disclosureCurrent, Title: "단일판매ㆍ공급계약체결", Source: "dart"})
	ctx := context.Background()

	s.digests.daily(ctx, now)
	if f.count() != 2 {
		t.Fatalf("%d DeepSeek calls, want 2", f.count())
	}
	req := f.requests[0]
	if f.auth[0] != "Bearer test-deepseek-key" || req.Model != digestDefaultModel || req.Thinking.Type != "disabled" ||
		req.MaxTokens != digestMaxOutput || req.Stream || len(req.Messages) != 2 || req.Messages[0].Content != digestSystem {
		t.Fatalf("request = %+v (auth %q)", req, f.auth[0])
	}
	wantPrompt := "회사: 005930 (005930, 국내 DART)\n공시 2건:\n" +
		"2026-12-03 · 수시 · 주요사항보고서(유상증자결정)\n2026-11-30 · 실적 · 영업(잠정)실적(공정공시)\n"
	if req.Messages[1].Content != wantPrompt {
		t.Fatalf("prompt = %q", req.Messages[1].Content)
	}
	for _, r := range f.requests {
		if strings.Contains(r.Messages[1].Content, "example.com") || strings.Contains(r.Messages[1].Content, "AAPL") {
			t.Fatalf("prompt leaks the account or the watchlist: %q", r.Messages[1].Content)
		}
	}
	got := storedDigests(t, s)
	if len(got) != 1 || got[0].symbol != "005930" || got[0].model != digestDefaultModel ||
		strings.Join(got[0].lines, "|") != "첫 줄|둘째 줄|셋째 줄." || len(got[0].filings) != 2 ||
		got[0].filings[0].ID != "k1" || got[0].filings[0].URL == nil || *got[0].filings[0].URL != "https://dart.test/k1" {
		t.Fatalf("stored = %+v", got)
	}
	var calls, tokens int
	if err := s.db.QueryRow(`SELECT calls, tokens FROM filing_digest_runs WHERE date = '2026-12-03'`).Scan(&calls, &tokens); err != nil {
		t.Fatal(err)
	}
	// The failed call reported no usage: its estimate counts.
	if calls != 2 || tokens <= 321 {
		t.Fatalf("run = %d calls, %d tokens", calls, tokens)
	}

	// Once a day: not again in this process, nor after a restart.
	s.digests.daily(ctx, now.Add(3*time.Hour))
	newFilingDigester(s).daily(ctx, now.Add(4*time.Hour))
	if f.count() != 2 {
		t.Fatalf("%d calls after the day ran", f.count())
	}

	// The next day: the failed symbol is tried again; covered filings are not sent twice.
	delete(f.failing, "000660")
	s.digests.daily(ctx, now.AddDate(0, 0, 1))
	if f.count() != 3 || !strings.Contains(f.requests[2].Messages[1].Content, "000660") {
		t.Fatalf("next day: %d calls", f.count())
	}
	if got := storedDigests(t, s); len(got) != 2 || got[1].symbol != "000660" {
		t.Fatalf("stored after the next day = %+v", got)
	}
}

func TestFilingDigestDailyCaps(t *testing.T) {
	s, owner, f := digestTestServer(t)
	setWatchlist(t, s.db, owner, "005930", "000660")
	now := seoulAt(t, "2026-12-03 08:00")
	for _, symbol := range []string{"005930", "000660"} {
		addDisclosures(t, s.db, symbol, now, StockDisclosure{ID: symbol + "-1", Date: "2026-12-02", Kind: disclosureCurrent, Title: "공시", Source: "dart"})
	}
	ctx := context.Background()

	// One call a day: the second symbol waits for tomorrow.
	s.digests.calls = 1
	s.digests.daily(ctx, now)
	if f.count() != 1 || len(storedDigests(t, s)) != 1 {
		t.Fatalf("%d calls, %d stored with a cap of one call", f.count(), len(storedDigests(t, s)))
	}
	// A token cap below one call's estimate: no call at all.
	s.digests.calls, s.digests.tokens = 20, digestMaxOutput+100
	s.digests.daily(ctx, now.AddDate(0, 0, 1))
	if f.count() != 1 {
		t.Fatalf("%d calls with a token cap below one call", f.count())
	}
	s.digests.tokens = digestDefaultTokens
	s.digests.daily(ctx, now.AddDate(0, 0, 2))
	if f.count() != 2 || len(storedDigests(t, s)) != 2 {
		t.Fatalf("%d calls, %d stored once the cap allows", f.count(), len(storedDigests(t, s)))
	}
}

func TestFilingDigesterSettings(t *testing.T) {
	_, _ = newFakeDeepSeek(t)
	s := &Server{}
	for _, tc := range []struct {
		key, calls, tokens, model string
		on                        bool
	}{
		{"", "", "", "", false},
		{"k", "", "", "", true},
		{"k", "5", "1000", "deepseek-v4-pro", true},
		{"k", "0", "", "", false},
		{"k", "", "many", "", false},
		{"k", "-3", "", "", false},
	} {
		t.Setenv("STOCKS_DEEPSEEK_API_KEY", tc.key)
		t.Setenv("STOCKS_DEEPSEEK_DAILY_CALLS", tc.calls)
		t.Setenv("STOCKS_DEEPSEEK_DAILY_TOKENS", tc.tokens)
		t.Setenv("STOCKS_DEEPSEEK_MODEL", tc.model)
		g := newFilingDigester(s)
		if (g != nil) != tc.on {
			t.Errorf("%+v: on = %v", tc, g != nil)
			continue
		}
		if g != nil && tc.model != "" && (g.ai.model != tc.model || g.calls != 5 || g.tokens != 1000) {
			t.Errorf("%+v: %+v", tc, g)
		}
	}
}

// An answer cut off at max_tokens is not stored, and a summary stored before that was checked shows its
// whole sentences only and covers nothing, so its filings are summarized again.
func TestFilingDigestCutOff(t *testing.T) {
	s, owner, f := digestTestServer(t)
	setWatchlist(t, s.db, owner, "005930")
	ctx := context.Background()
	old := seoulAt(t, "2026-12-19 08:00")
	k1 := StockDisclosure{ID: "k1", Date: "2026-12-18", Kind: disclosureOwnership, Title: "주식등의대량보유상황보고서(일반)", Source: "dart"}
	addDisclosures(t, s.db, "005930", old, k1)
	for _, lines := range [][]string{{"가상전자가 지분 공시로 주식등"}, {"지분 공시가 여러 건 나왔다.", "대량보유상황보고서와 임원·주요주"}} {
		if err := s.saveDigest(ctx, "005930", old, "m", lines, []StockDisclosure{k1}); err != nil {
			t.Fatal(err)
		}
	}
	shown := func() []StockFilingDigest {
		t.Helper()
		got, err := s.filingDigests(ctx, owner, "005930")
		if err != nil {
			t.Fatal(err)
		}
		return got.Items
	}
	if got := shown(); len(got) != 1 || strings.Join(got[0].Lines, "|") != "지분 공시가 여러 건 나왔다." {
		t.Fatalf("cut summaries = %+v", got)
	}

	f.finish = "length"
	s.digests.daily(ctx, seoulAt(t, "2026-12-24 08:00"))
	if f.count() != 1 || len(storedDigests(t, s)) != 2 {
		t.Fatalf("%d calls, stored %+v", f.count(), storedDigests(t, s))
	}
	f.finish, f.answer = "stop", "대량보유 보고서 한 건이 제출됐다"
	s.digests.daily(ctx, seoulAt(t, "2026-12-25 08:00"))
	if got := shown(); f.count() != 2 || len(got) != 2 || strings.Join(got[0].Lines, "|") != "대량보유 보고서 한 건이 제출됐다" {
		t.Fatalf("%d calls, summaries %+v", f.count(), got)
	}
	s.digests.daily(ctx, seoulAt(t, "2026-12-25 08:01"))
	if f.count() != 2 {
		t.Fatalf("%d calls after a whole summary", f.count())
	}
}

func TestDigestLinesOf(t *testing.T) {
	long := strings.Repeat("가", digestLineMax+20)
	for _, tc := range []struct {
		answer string
		want   []string
	}{
		{"", nil},
		{"\n  \n", nil},
		{"한 줄", []string{"한 줄"}},
		{"• 하나\n· 둘\n1) 셋\n4. 넷", []string{"하나", "둘", "셋"}},
		{"**굵게** 쓴 줄\r\n  공백   많은   줄  ", []string{"굵게 쓴 줄", "공백 많은 줄"}},
		{long, []string{strings.Repeat("가", digestLineMax-1) + "…"}},
	} {
		if got := digestLinesOf(tc.answer); strings.Join(got, "|") != strings.Join(tc.want, "|") || len(got) != len(tc.want) {
			t.Errorf("%q: %q, want %q", tc.answer, got, tc.want)
		}
	}
}

func TestDigestPromptCutsLongLists(t *testing.T) {
	var filings []StockDisclosure
	for i := range digestMaxFilings + 5 {
		filings = append(filings, StockDisclosure{ID: fmt.Sprint(i), Date: "2026-12-02", Kind: disclosureOwnership, Form: "4",
			Title: "Statement of changes\nin beneficial ownership " + strings.Repeat("x", digestTitleMax)})
	}
	p := digestPrompt("Example Corp", "EXMP", filings)
	if !strings.HasPrefix(p, "회사: Example Corp (EXMP, 미국 SEC EDGAR)\n공시 25건:\n2026-12-02 · 지분 · [4] Statement of changes in beneficial") ||
		strings.Count(p, "\n") != 2+digestMaxFilings+1 || !strings.HasSuffix(p, "(그 밖에 5건은 생략)\n") {
		t.Fatalf("prompt = %q", p)
	}
}

func TestFilingDigestsAPI(t *testing.T) {
	t.Setenv("DART_API_KEY", "")
	s, owner := summaryTestServer(t)
	setWatchlist(t, s.db, owner, "AAPL", "005930")
	h := testutil.AsUser(s.routes(), owner)
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/filing-digests?symbol=bad!", ""), http.StatusBadRequest)

	at := seoulAt(t, "2026-12-03 08:00")
	if err := s.saveDigest(context.Background(), "AAPL", at, "deepseek-flash", []string{"실적을 발표했습니다."},
		[]StockDisclosure{{ID: "a1", Date: "2026-12-02", Form: "8-K", Title: "실적 발표", URL: new("https://www.sec.gov/x")}}); err != nil {
		t.Fatal(err)
	}
	if err := s.saveDigest(context.Background(), "AAPL", at.AddDate(0, 0, 1), "deepseek-flash", []string{"하나", "둘."},
		[]StockDisclosure{{ID: "a2", Date: "2026-12-03", Title: "보고서"}}); err != nil {
		t.Fatal(err)
	}
	want := `{"symbol":"AAPL","status":"unconfigured","covered":true,"items":[` +
		`{"date":"2026-12-04","createdAt":"2026-12-03T23:00:00Z","model":"deepseek-flash","lines":["하나","둘."],` +
		`"filings":[{"id":"a2","date":"2026-12-03","title":"보고서","form":"","url":null}]},` +
		`{"date":"2026-12-03","createdAt":"2026-12-02T23:00:00Z","model":"deepseek-flash","lines":["실적을 발표했습니다."],` +
		`"filings":[{"id":"a1","date":"2026-12-02","title":"실적 발표","form":"8-K","url":"https://www.sec.gov/x"}]}]}`
	if got := testutil.Body(t, h, http.MethodGet, "/api/stocks/filing-digests?symbol=AAPL", "", http.StatusOK); got != want {
		t.Fatalf("digests = %s", got)
	}
	// A domestic symbol without DART_API_KEY, and one off the watchlist, are not summarized.
	for _, symbol := range []string{"005930", "MSFT"} {
		var got StockFilingDigests
		if err := json.Unmarshal([]byte(testutil.Body(t, h, http.MethodGet, "/api/stocks/filing-digests?symbol="+symbol, "", http.StatusOK)), &got); err != nil {
			t.Fatal(err)
		}
		if got.Covered || len(got.Items) != 0 {
			t.Errorf("%s = %+v", symbol, got)
		}
	}
}

func TestMorningSummaryRunsAndListsDigests(t *testing.T) {
	s, owner, f := digestTestServer(t)
	setWatchlist(t, s.db, owner, "005930", "AAPL")
	addDisclosures(t, s.db, "005930", seoulAt(t, "2026-12-03 07:00"),
		StockDisclosure{ID: "k1", Date: "2026-12-02", Kind: disclosureCurrent, Title: "단일판매ㆍ공급계약체결", URL: new("https://dart.test/k1"), Source: "dart"})
	// Before the summary of the day before: listed then.
	if err := s.saveDigest(context.Background(), "AAPL", seoulAt(t, "2026-12-01 08:00"), "deepseek-flash", []string{"old"}, nil); err != nil {
		t.Fatal(err)
	}

	p := &morningPosts{}
	// The summary is due before the daily loop's hour: it runs the day itself.
	r := newMorningRun(s, p)
	r.at = MorningTime{7, 30}
	r.tick(context.Background(), seoulAt(t, "2026-12-03 07:30"))
	if f.count() != 1 || len(p.sent) != 1 || len(p.sent[0].Embeds) != 3 {
		t.Fatalf("%d calls, summary = %+v", f.count(), p.sent)
	}
	e := p.sent[0].Embeds[2]
	if p.sent[0].Embeds[1].Title != "새 공시 1건" || e.Title != "AI 공시 요약 1건" || e.Description != "**005930** 첫 줄 · 둘째 줄 · 셋째 줄." ||
		e.Footer == nil || !strings.Contains(e.Footer.Text, "틀릴 수 있습니다") {
		t.Fatalf("digest embed = %+v", e)
	}
}

func TestMorningMessageFitsDigests(t *testing.T) {
	m := morning{now: seoulAt(t, "2026-12-03 08:30"), summary: Summary{Items: []SummaryItem{}}}
	for i := range 20 {
		m.summary.Items = append(m.summary.Items, SummaryItem{Symbol: fmt.Sprintf("%06d", i), Name: "종목", Currency: "KRW"})
		m.digests = append(m.digests, morningDigest{name: "종목", lines: []string{
			strings.Repeat("가", digestLineMax), strings.Repeat("나", digestLineMax), strings.Repeat("*", digestLineMax)}})
	}
	msg := morningMessage(m, "")
	if len(msg.Embeds) != 2 || msg.Embeds[1].Title != "AI 공시 요약 20건" || !strings.HasSuffix(msg.Embeds[1].Description, "건") {
		t.Fatalf("message = %+v", msg)
	}
	if n := embedChars(msg.Embeds); n > discordMessageMax {
		t.Fatalf("message = %d characters", n)
	}
	// With the other embeds at their limits there is no room left: the summaries are left out.
	long := strings.Repeat("가", 300)
	for i := range 200 {
		m.disclosures = append(m.disclosures, morningDisclosure{name: long, item: StockDisclosure{Date: "2026-12-02", Title: long, URL: new(fmt.Sprintf("https://dart.test/%d", i))}})
	}
	for range 100 {
		m.theses = append(m.theses, morningThesis{name: long, currency: "USD", direction: "down", status: thesisExpired, deadline: "2026-12-02", target: 1})
	}
	if msg := morningMessage(m, ""); embedChars(msg.Embeds) > discordMessageMax {
		t.Fatalf("full message = %d characters", embedChars(msg.Embeds))
	}
}
