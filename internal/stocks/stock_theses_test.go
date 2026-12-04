package stocks

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"stocks/internal/testutil"
)

func closesOf(pairs ...any) []dailyClose {
	var out []dailyClose
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, dailyClose{date: pairs[i].(string), close: float64(pairs[i+1].(int))})
	}
	return out
}

func TestJudgeThesis(t *testing.T) {
	// 2026-11-16 is a Monday; 11-21 and 11-22 are a weekend.
	up := thesisTerms{direction: "up", target: 110, startDate: "2026-11-16", deadline: "2026-11-20", anchorDate: "2026-11-16", anchorClose: 100}
	down := up
	down.direction, down.target = "down", 90
	price := func(v float64) *float64 { return &v }
	// The start date closed above the target; the anchor is that close.
	startHigh := up
	startHigh.anchorClose = 115
	for _, tc := range []struct {
		name   string
		terms  thesisTerms
		closes []dailyClose
		want   thesisVerdict
	}{
		{"a close exactly at the target achieves", up,
			closesOf("2026-11-16", 100, "2026-11-17", 105, "2026-11-18", 110, "2026-11-19", 120),
			thesisVerdict{thesisAchieved, "2026-11-18", price(110)}},
		{"below the target and before the deadline stays open", up,
			closesOf("2026-11-16", 100, "2026-11-17", 109, "2026-11-18", 109),
			thesisVerdict{status: thesisOpen}},
		{"the start date's own close does not count", startHigh,
			closesOf("2026-11-16", 115, "2026-11-17", 100, "2026-11-20", 100),
			thesisVerdict{thesisExpired, "2026-11-20", price(100)}},
		{"the deadline's close still counts", up,
			closesOf("2026-11-16", 100, "2026-11-19", 104, "2026-11-20", 111),
			thesisVerdict{thesisAchieved, "2026-11-20", price(111)}},
		{"the deadline's close below the target expires it", up,
			closesOf("2026-11-16", 100, "2026-11-19", 104, "2026-11-20", 108),
			thesisVerdict{thesisExpired, "2026-11-20", price(108)}},
		{"a close after the deadline does not achieve", up,
			closesOf("2026-11-16", 100, "2026-11-20", 108, "2026-11-23", 130),
			thesisVerdict{thesisExpired, "2026-11-20", price(108)}},
		{"without the deadline's candle nothing is judged", up,
			closesOf("2026-11-16", 100, "2026-11-19", 104),
			thesisVerdict{status: thesisOpen}},
		{"a down thesis achieves at or below the target", down,
			closesOf("2026-11-16", 100, "2026-11-17", 91, "2026-11-18", 90),
			thesisVerdict{thesisAchieved, "2026-11-18", price(90)}},
		{"a down thesis is not achieved by a rise", down,
			closesOf("2026-11-16", 100, "2026-11-17", 130, "2026-11-20", 95),
			thesisVerdict{thesisExpired, "2026-11-20", price(95)}},
		// A 2:1 split re-adjusted the whole stored series: every close, the anchor's too, is halved.
		{"after a split closes are compared on the start price's basis", up,
			closesOf("2026-11-16", 50, "2026-11-17", 54, "2026-11-18", 55),
			thesisVerdict{thesisAchieved, "2026-11-18", price(110)}},
		{"a split does not achieve a down thesis", down,
			closesOf("2026-11-16", 50, "2026-11-17", 47, "2026-11-20", 46),
			thesisVerdict{thesisExpired, "2026-11-20", price(92)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 2 { // the same data gives the same verdict
				got, ok := judgeThesis(tc.terms, tc.closes, nil)
				if !ok || got.status != tc.want.status || got.date != tc.want.date ||
					(got.price == nil) != (tc.want.price == nil) || (got.price != nil && !near(got.price, *tc.want.price)) {
					t.Fatalf("verdict = %+v (price %v), ok %v; want %+v (price %v)", got, deref(got.price), ok, tc.want, deref(tc.want.price))
				}
			}
		})
	}
}

func deref(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func TestJudgeThesisClosedDays(t *testing.T) {
	// A deadline on a Saturday: open until the next trading day's candle, then expired on Friday's close.
	terms := thesisTerms{direction: "up", target: 110, startDate: "2026-11-16", deadline: "2026-11-21", anchorDate: "2026-11-16", anchorClose: 100}
	week := closesOf("2026-11-16", 100, "2026-11-19", 104, "2026-11-20", 105)
	if got, ok := judgeThesis(terms, week, nil); !ok || got.status != thesisOpen {
		t.Fatalf("before Monday's candle: %+v, %v", got, ok)
	}
	got, ok := judgeThesis(terms, append(week, dailyClose{"2026-11-23", 120}), nil)
	if !ok || got.status != thesisExpired || got.date != "2026-11-20" || !near(got.price, 105) {
		t.Fatalf("after Monday's candle: %+v, %v", got, ok)
	}

	// No trading day between the start and the deadline: expired without a deciding close.
	terms.startDate, terms.deadline, terms.anchorDate = "2026-11-20", "2026-11-22", "2026-11-20"
	got, ok = judgeThesis(terms, closesOf("2026-11-20", 100, "2026-11-23", 120), nil)
	if !ok || got.status != thesisExpired || got.date != "" || got.price != nil {
		t.Fatalf("empty window: %+v, %v", got, ok)
	}

	// Without the anchor's candle (or an anchor) a thesis is not judged at all.
	if _, ok := judgeThesis(terms, closesOf("2026-11-23", 120), nil); ok {
		t.Fatal("judged without the anchor's candle")
	}
	terms.anchorDate = ""
	if _, ok := judgeThesis(terms, closesOf("2026-11-20", 100, "2026-11-23", 120), nil); ok {
		t.Fatal("judged without an anchor")
	}
}

// A split between the start date and the anchor date was already in the anchor close (or, on the start
// date, not yet): the stored splits bring it to the start price's basis.
func TestJudgeThesisSplitsAroundTheAnchor(t *testing.T) {
	split := []stockSplit{{date: "2026-11-17", numerator: 2, denominator: 1}}
	price := func(v float64) *float64 { return &v }
	for _, tc := range []struct {
		name   string
		terms  thesisTerms
		closes []dailyClose
		splits []stockSplit
		want   thesisVerdict
	}{
		// Written at 110 on 11-16; the series took the 2:1 split of 11-17 in before the first judgement.
		{"a split after the start date is taken out of the anchor",
			thesisTerms{direction: "down", target: 100, startDate: "2026-11-16", deadline: "2026-11-30", anchorDate: "2026-11-17", anchorClose: 56},
			closesOf("2026-11-16", 55, "2026-11-17", 56, "2026-11-18", 52), split,
			thesisVerdict{status: thesisOpen}},
		{"the split-corrected close achieves on the start price's basis",
			thesisTerms{direction: "down", target: 100, startDate: "2026-11-16", deadline: "2026-11-30", anchorDate: "2026-11-17", anchorClose: 56},
			closesOf("2026-11-16", 55, "2026-11-17", 56, "2026-11-18", 52, "2026-11-19", 49), split,
			thesisVerdict{thesisAchieved, "2026-11-19", price(98)}},
		// Written at 55 on the split date 11-17, judged first while 11-16 (110 before the split) was the
		// newest close; the re-adjusted series later stores 11-16 at 55.
		{"a split on the start date the anchor had not taken in",
			thesisTerms{direction: "up", target: 60, startDate: "2026-11-17", deadline: "2026-11-30", anchorDate: "2026-11-16", anchorClose: 110},
			closesOf("2026-11-16", 55, "2026-11-17", 56, "2026-11-18", 60), split,
			thesisVerdict{thesisAchieved, "2026-11-18", price(60)}},
		{"a split before the start date changes nothing",
			thesisTerms{direction: "up", target: 60, startDate: "2026-11-18", deadline: "2026-11-30", anchorDate: "2026-11-18", anchorClose: 56},
			closesOf("2026-11-18", 56, "2026-11-19", 60), split,
			thesisVerdict{thesisAchieved, "2026-11-19", price(60)}},
		{"a split after the anchor is left to the re-adjusted series",
			thesisTerms{direction: "up", target: 120, startDate: "2026-11-13", deadline: "2026-11-30", anchorDate: "2026-11-16", anchorClose: 110},
			closesOf("2026-11-16", 55, "2026-11-17", 56, "2026-11-18", 60), split,
			thesisVerdict{thesisAchieved, "2026-11-18", price(120)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := judgeThesis(tc.terms, tc.closes, tc.splits)
			if !ok || got.status != tc.want.status || got.date != tc.want.date ||
				(got.price == nil) != (tc.want.price == nil) || (got.price != nil && !near(got.price, *tc.want.price)) {
				t.Fatalf("verdict = %+v (price %v), ok %v; want %+v (price %v)", got, deref(got.price), ok, tc.want, deref(tc.want.price))
			}
		})
	}
}

// thesesTestServer is a stocks server with fake Toss quotes, signed in as the owner a@example.com.
func thesesTestServer(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	s, owner, _, _ := stocksTestServer(t, true, false)
	return s, owner
}

func writeThesis(t *testing.T, h http.Handler, body string, status int) StockThesis {
	t.Helper()
	rec := testutil.Do(h, http.MethodPost, "/api/stocks/theses", body)
	testutil.Expect(t, rec, status)
	var out StockThesis
	if status < 300 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func listTheses(t *testing.T, h http.Handler, query string) []StockThesis {
	t.Helper()
	var out []StockThesis
	getStocksJSON(t, h, "/api/stocks/theses"+query, &out)
	return out
}

func TestThesisWriteFixesTheQuote(t *testing.T) {
	_, h := thesesTestServer(t)
	// The fake quote of 005930 is 71,200 at 2026-11-18 10:00 Seoul; AAPL 189.50 at 11:00 on 11-17 in New York.
	kr := writeThesis(t, h, `{"symbol":"005930","direction":"up","targetPrice":80000,"deadline":"2026-12-31","note":"메모리 업황 회복"}`, http.StatusCreated)
	if kr.StartPrice != 71200 || kr.StartDate != "2026-11-18" || kr.StartAt != "2026-11-18T01:00:00Z" || kr.Name != "삼성전자" ||
		kr.Currency != "KRW" || kr.Status != thesisOpen || kr.Note != "메모리 업황 회복" || kr.ResolvedDate != nil || kr.Latest != nil {
		t.Fatalf("thesis = %+v", kr)
	}
	us := writeThesis(t, h, `{"symbol":"AAPL","direction":"down","targetPrice":150,"deadline":"2027-03-31","note":""}`, http.StatusCreated)
	if us.StartPrice != 189.5 || us.StartDate != "2026-11-17" || us.Currency != "USD" {
		t.Fatalf("thesis = %+v", us)
	}
	if got := listTheses(t, h, ""); len(got) != 2 || got[0].ID != us.ID || got[1].ID != kr.ID {
		t.Fatalf("list = %+v", got)
	}
	if got := listTheses(t, h, "?symbol=005930"); len(got) != 1 || got[0].ID != kr.ID {
		t.Fatalf("list of 005930 = %+v", got)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/theses?symbol=aapl", ""), http.StatusBadRequest)

	for _, body := range []string{
		`{"symbol":"005930","direction":"up","targetPrice":71200,"deadline":"2026-12-31","note":""}`,   // not above the start price
		`{"symbol":"005930","direction":"down","targetPrice":72000,"deadline":"2026-12-31","note":""}`, // not below it
		`{"symbol":"005930","direction":"flat","targetPrice":80000,"deadline":"2026-12-31","note":""}`,
		`{"symbol":"005930","direction":"up","targetPrice":0,"deadline":"2026-12-31","note":""}`,
		`{"symbol":"005930","direction":"up","targetPrice":80000,"deadline":"2026-11-18","note":""}`, // the start date itself
		`{"symbol":"005930","direction":"up","targetPrice":80000,"deadline":"2031-11-19","note":""}`, // past five years
		`{"symbol":"005930","direction":"up","targetPrice":80000,"deadline":"2026-12-32","note":""}`,
		`{"symbol":"005930","direction":"up","targetPrice":80000,"deadline":"2026-12-31","note":"","startPrice":1}`,
		`{"symbol":"005930","direction":"up","targetPrice":80000,"deadline":"2026-12-31","note":"` + strings.Repeat("가", maxThesisNote+1) + `"}`,
		`{"symbol":"005930","direction":"up","targetPrice":80000,"deadline":"2026-12-31","note":""} {}`,
		`{"symbol":"x","direction":"up","targetPrice":80000,"deadline":"2026-12-31","note":""}`,
	} {
		writeThesis(t, h, body, http.StatusBadRequest)
	}
	writeThesis(t, h, `{"symbol":"ZZZZ","direction":"up","targetPrice":80000,"deadline":"2026-12-31","note":""}`, http.StatusNotFound)
	if got := listTheses(t, h, ""); len(got) != 2 {
		t.Fatalf("rejected writes stored theses: %+v", got)
	}
}

func TestThesisWriteWithoutToss(t *testing.T) {
	_, h, _, _ := stocksTestServer(t, false, false)
	writeThesis(t, h, `{"symbol":"005930","direction":"up","targetPrice":80000,"deadline":"2026-12-31","note":""}`, http.StatusServiceUnavailable)
}

func TestThesisOnlyTheNoteChanges(t *testing.T) {
	s, h := thesesTestServer(t)
	th := writeThesis(t, h, `{"symbol":"005930","direction":"up","targetPrice":80000,"deadline":"2026-12-31","note":"a"}`, http.StatusCreated)
	path := "/api/stocks/theses/" + itoa(th.ID)

	rec := testutil.Do(h, http.MethodPatch, path, `{"note":"b"}`)
	testutil.Expect(t, rec, http.StatusOK)
	var edited StockThesis
	if err := json.Unmarshal(rec.Body.Bytes(), &edited); err != nil || edited.Note != "b" || edited.TargetPrice != 80000 {
		t.Fatalf("edited = %+v (%v)", edited, err)
	}
	for _, body := range []string{`{"targetPrice":90000}`, `{"note":"c","deadline":"2027-01-31"}`, `{"note":"c","startPrice":1}`, `{}`, `null`} {
		testutil.Expect(t, testutil.Do(h, http.MethodPatch, path, body), http.StatusBadRequest)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodPatch, "/api/stocks/theses/abc", `{"note":"c"}`), http.StatusNotFound)
	// The database refuses a change of terms whatever writes it.
	if _, err := s.db.Exec(`UPDATE stock_theses SET target_price = 90000 WHERE id = ?`, th.ID); err == nil {
		t.Fatal("the database let a target change")
	}

	rec = testutil.Do(h, http.MethodPost, path+"/cancel", "")
	testutil.Expect(t, rec, http.StatusOK)
	var canceled StockThesis
	if err := json.Unmarshal(rec.Body.Bytes(), &canceled); err != nil || canceled.Status != thesisCanceled || canceled.CanceledAt == nil {
		t.Fatalf("canceled = %+v (%v)", canceled, err)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodPost, path+"/cancel", ""), http.StatusBadRequest)
	if _, err := s.db.Exec(`UPDATE stock_theses SET status = 'open' WHERE id = ?`, th.ID); err == nil {
		t.Fatal("the database reopened a canceled thesis")
	}
	// A canceled thesis keeps its row and its note can still be written.
	testutil.Expect(t, testutil.Do(h, http.MethodPatch, path, `{"note":"취소한 이유"}`), http.StatusOK)
	if got := listTheses(t, h, ""); len(got) != 1 || got[0].Status != thesisCanceled || got[0].Note != "취소한 이유" {
		t.Fatalf("list = %+v", got)
	}
}

// The owner moves to another Google account (a changed STOCKS_OWNER_EMAIL): the new account does not
// see or touch the theses of the first.
func TestThesesStayWithTheirAccount(t *testing.T) {
	s, first := thesesTestServer(t)
	th := writeThesis(t, first, `{"symbol":"005930","direction":"up","targetPrice":80000,"deadline":"2026-12-31","note":"first"}`, http.StatusCreated)
	path := "/api/stocks/theses/" + itoa(th.ID)

	s.stocks.owner = "b@example.com"
	second := testutil.AsUser(s.routes(), testutil.AddUser(t, s.db, "sub-b", "b@example.com"))
	testutil.Expect(t, testutil.Do(first, http.MethodGet, "/api/stocks/theses", ""), http.StatusForbidden)
	mine := writeThesis(t, second, `{"symbol":"005930","direction":"down","targetPrice":60000,"deadline":"2026-12-31","note":"second"}`, http.StatusCreated)
	if got := listTheses(t, second, ""); len(got) != 1 || got[0].ID != mine.ID {
		t.Fatalf("second account sees %+v", got)
	}
	if got := listTheses(t, second, "?symbol=005930"); len(got) != 1 || got[0].ID != mine.ID {
		t.Fatalf("second account sees %+v", got)
	}
	testutil.Expect(t, testutil.Do(second, http.MethodPatch, path, `{"note":"taken"}`), http.StatusNotFound)
	testutil.Expect(t, testutil.Do(second, http.MethodPost, path+"/cancel", ""), http.StatusNotFound)

	s.stocks.owner = "a@example.com"
	if got := listTheses(t, first, ""); len(got) != 1 || got[0].Note != "first" || got[0].Status != thesisOpen {
		t.Fatalf("first account's thesis after the second's attempts: %+v", got)
	}
}

func storeCandles(t *testing.T, s *Server, symbol string, bars ...StockCandle) {
	t.Helper()
	se := candleSeries{kind: "stock", symbol: symbol}
	if err := (&candleCollector{s: s}).store(context.Background(), se, bars, true); err != nil {
		t.Fatal(err)
	}
}

func TestThesesJudgedAfterCandles(t *testing.T) {
	s, h := thesesTestServer(t)
	th := writeThesis(t, h, `{"symbol":"005930","direction":"up","targetPrice":80000,"deadline":"2026-12-31","note":""}`, http.StatusCreated)
	// 005930 is on no watchlist; its open thesis keeps its candles collected.
	if got, err := s.candleSymbols(context.Background(), "KR"); err != nil || !slices.Contains(got, "005930") {
		t.Fatalf("candle symbols = %v (%v)", got, err)
	}

	// The 11-19 high passes the target but its close does not: intraday prices do not count.
	storeCandles(t, s, "005930",
		StockCandle{Date: "2026-11-17", Open: 70000, High: 70500, Low: 69500, Close: 70000},
		StockCandle{Date: "2026-11-18", Open: 70000, High: 81000, Low: 69800, Close: 71000},
		StockCandle{Date: "2026-11-19", Open: 71000, High: 85000, Low: 70900, Close: 79900},
	)
	s.judgeTheses(context.Background())
	got := listTheses(t, h, "")
	if len(got) != 1 || got[0].Status != thesisOpen || got[0].Latest == nil || got[0].Latest.Date != "2026-11-19" || got[0].Latest.Close != 79900 {
		t.Fatalf("after 11-19: %+v", got)
	}

	// A 1:2 re-adjustment replaces the stored series; 11-20 closes at 40,000, i.e. 80,000 before it.
	storeCandles(t, s, "005930",
		StockCandle{Date: "2026-11-17", Open: 35000, High: 35250, Low: 34750, Close: 35000},
		StockCandle{Date: "2026-11-18", Open: 35000, High: 40500, Low: 34900, Close: 35500},
		StockCandle{Date: "2026-11-19", Open: 35500, High: 42500, Low: 35450, Close: 39950},
		StockCandle{Date: "2026-11-20", Open: 39950, High: 40100, Low: 39800, Close: 40000},
	)
	s.judgeTheses(context.Background())
	got = listTheses(t, h, "")
	if len(got) != 1 || got[0].ID != th.ID || got[0].Status != thesisAchieved || got[0].ResolvedDate == nil ||
		*got[0].ResolvedDate != "2026-11-20" || !near(got[0].ResolvedPrice, 80000) || got[0].Latest == nil || !near(&got[0].Latest.Close, 80000) {
		t.Fatalf("after 11-20: %+v", got)
	}
	if got, err := s.candleSymbols(context.Background(), "KR"); err != nil || slices.Contains(got, "005930") {
		t.Fatalf("candle symbols after the judgement = %v (%v)", got, err)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodPost, "/api/stocks/theses/"+itoa(th.ID)+"/cancel", ""), http.StatusBadRequest)
}

func itoa(id int64) string { return strconv.FormatInt(id, 10) }
