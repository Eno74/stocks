package stocks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	kisapi "stocks/internal/brokerapi/kis"
	"stocks/internal/shared"
	"stocks/internal/testutil"
)

func TestConsensusDateAndNextRun(t *testing.T) {
	for _, c := range []struct{ now, date, next string }{
		// Before 08:00 Seoul the slot is still the previous day's.
		{"2026-11-22T07:59:00+09:00", "2026-11-21", "2026-11-22T08:00:00+09:00"},
		{"2026-11-22T08:00:00+09:00", "2026-11-22", "2026-11-23T08:00:00+09:00"},
		// 18:00 New York on the 21st is 08:00 Seoul on the 22nd.
		{"2026-11-21T18:00:00-05:00", "2026-11-22", "2026-11-23T08:00:00+09:00"},
	} {
		now, err := time.Parse(time.RFC3339, c.now)
		if err != nil {
			t.Fatal(err)
		}
		next, _ := time.Parse(time.RFC3339, c.next)
		if got := consensusDate(now); got != c.date {
			t.Errorf("consensusDate(%s) = %s, want %s", c.now, got, c.date)
		}
		if got := nextConsensusRun(now); !got.Equal(next) {
			t.Errorf("nextConsensusRun(%s) = %s, want %s", c.now, got, c.next)
		}
	}
}

type fakeConsensus struct {
	source string
	data   map[string]*ConsensusSnapshot
	calls  int
	past   map[string]*ConsensusSnapshot // consensusAsOf answers; a symbol without one has no reports
	asOf   []string                      // symbol@date of each consensusAsOf call
}

func (f *fakeConsensus) name() string { return f.source }

func (f *fakeConsensus) covers(symbol string) bool { return stockMarketOf(symbol) == "KR" }

func (f *fakeConsensus) consensus(_ context.Context, symbol string) (*ConsensusSnapshot, error) {
	f.calls++
	snap, ok := f.data[symbol]
	if !ok {
		return nil, errStockUpstream
	}
	cp := *snap
	cp.Brokers = append([]BrokerConsensus(nil), snap.Brokers...)
	return &cp, nil
}

func (f *fakeConsensus) consensusAsOf(_ context.Context, symbol string, day time.Time) (*ConsensusSnapshot, error) {
	f.asOf = append(f.asOf, symbol+"@"+day.Format(shared.DateLayout))
	snap, ok := f.past[symbol]
	if !ok {
		return &ConsensusSnapshot{Brokers: []BrokerConsensus{}}, nil
	}
	cp := *snap
	cp.Brokers = append([]BrokerConsensus(nil), snap.Brokers...)
	return &cp, nil
}

func broker(name, opinion string, target float64) BrokerConsensus {
	return BrokerConsensus{Broker: name, Opinion: new(opinion), TargetPrice: new(target)}
}

func getConsensus(t *testing.T, h http.Handler, symbol string) StockConsensus {
	t.Helper()
	var out StockConsensus
	getStocksJSON(t, h, "/api/stocks/consensus?symbol="+symbol, &out)
	return out
}

func TestConsensusCollectRecordsChanges(t *testing.T) {
	s, h, _, _ := stocksTestServer(t, false, false)
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["005930","MSFT"]`), http.StatusNoContent)

	// No provider: an empty, unconfigured answer.
	if got := getConsensus(t, h, "005930"); got.Configured || got.Covered || got.Latest != nil || got.Currency != "KRW" ||
		got.EPSHistory == nil || got.Changes == nil {
		t.Fatalf("unconfigured consensus %+v", got)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/consensus?symbol=bad!", ""), http.StatusBadRequest)

	p := &fakeConsensus{source: "kis", data: map[string]*ConsensusSnapshot{
		"005930": {Opinion: new("buy"), TargetPrice: new(85000.0), EPS12M: new(5200.0), Brokers: []BrokerConsensus{
			broker("A증권", "buy", 80000), broker("B증권", "hold", 90000),
		}},
	}}
	s.stocks.consensus = p
	c := &consensusCollector{s: s, p: p}
	ctx := context.Background()
	day1 := time.Date(2026, 11, 20, 9, 0, 0, 0, shared.Seoul)
	c.collect(ctx, day1)
	if p.calls != 1 {
		t.Fatalf("provider calls %d, want 1 (005930; MSFT is not covered)", p.calls)
	}
	// A second run in the same slot asks for nothing again.
	if failed := c.collect(ctx, day1.Add(3*time.Hour)); p.calls != 1 || failed != 0 {
		t.Fatalf("provider calls after rerun %d, %d failed, want 1, 0", p.calls, failed)
	}

	got := getConsensus(t, h, "005930")
	if !got.Configured || !got.Covered || got.Latest == nil || got.Latest.Date != "2026-11-20" || got.Latest.Source != "kis" ||
		len(got.Latest.Brokers) != 2 || len(got.Changes) != 0 {
		t.Fatalf("first snapshot %+v", got)
	}
	if got := getConsensus(t, h, "MSFT"); !got.Configured || got.Covered || got.Latest != nil || got.Currency != "USD" {
		t.Fatalf("uncovered symbol %+v", got)
	}

	// Next day: opinion up, targets moved, EPS cut, B증권 upgraded, A증권 dropped coverage, C증권 new.
	p.data["005930"] = &ConsensusSnapshot{Opinion: new("strong-buy"), TargetPrice: new(95000.0), EPS12M: new(5000.0),
		Brokers: []BrokerConsensus{broker("B증권", "buy", 100000), broker("C증권", "buy", 90000)}}
	c.collect(ctx, day1.AddDate(0, 0, 1))

	got = getConsensus(t, h, "005930")
	changes, _ := json.Marshal(got.Changes)
	want := `[{"date":"2026-11-21","broker":null,"field":"eps","direction":"down","from":5200,"to":5000},` +
		`{"date":"2026-11-21","broker":null,"field":"opinion","direction":"up","from":"buy","to":"strong-buy"},` +
		`{"date":"2026-11-21","broker":null,"field":"target","direction":"up","from":85000,"to":95000},` +
		`{"date":"2026-11-21","broker":"B증권","field":"opinion","direction":"up","from":"hold","to":"buy"},` +
		`{"date":"2026-11-21","broker":"B증권","field":"target","direction":"up","from":90000,"to":100000}]`
	if string(changes) != want {
		t.Fatalf("changes\n got %s\nwant %s", changes, want)
	}
	if fmt.Sprint(got.EPSHistory) != "[{2026-11-20 5200} {2026-11-21 5000}]" {
		t.Fatalf("eps history %v", got.EPSHistory)
	}

	// A different source starts a new series: no changes against the old one.
	p.source = "other"
	p.data["005930"].TargetPrice = new(70000.0)
	c.collect(ctx, day1.AddDate(0, 0, 2))
	got = getConsensus(t, h, "005930")
	if got.Latest.Source != "other" || len(got.Changes) != 0 || len(got.EPSHistory) != 1 {
		t.Fatalf("after source switch %+v", got)
	}
}

func TestConsensusRejectsInvalidSnapshot(t *testing.T) {
	s, h, _, _ := stocksTestServer(t, false, false)
	for _, snap := range []*ConsensusSnapshot{
		{Date: "2026-11-20", Source: "kis", Opinion: new("outperform")},
		{Date: "2026-11-20", Source: "kis", Brokers: []BrokerConsensus{broker("A", "buy", 1), broker("A", "buy", 2)}},
	} {
		if err := s.storeConsensus(context.Background(), "005930", snap); err == nil {
			t.Errorf("stored invalid snapshot %+v", snap)
		}
	}
	if got := getConsensus(t, h, "005930"); got.Latest != nil {
		t.Fatalf("invalid snapshot left a row: %+v", got.Latest)
	}
}

// fakeKisReports are invest-opinion rows per symbol, newest first as KIS sends them.
var fakeKisReports = map[string][]string{
	"005930": {
		`{"stck_bsop_date":"20261116","invt_opnn":"BUY","invt_opnn_cls_code":"2","mbcr_name":"키움","hts_goal_prc":"290000"}`,
		`{"stck_bsop_date":"20261112","invt_opnn":"Strong BUY","invt_opnn_cls_code":"3","mbcr_name":"하나증권","hts_goal_prc":"400000"}`,
		`{"stck_bsop_date":"20261104","invt_opnn":"매수","invt_opnn_cls_code":"2","mbcr_name":"키움","hts_goal_prc":"250000"}`,
		`{"stck_bsop_date":"20261030","invt_opnn":"Not Rated","invt_opnn_cls_code":"0","mbcr_name":"LS증권","hts_goal_prc":"0"}`,
		`{"stck_bsop_date":"20261020","invt_opnn":"중립","invt_opnn_cls_code":"4","mbcr_name":"삼성","hts_goal_prc":"210000"}`,
	},
}

func fakeKisOpinions(t *testing.T, q url.Values) string {
	from, err1 := time.Parse(kisDay, q.Get("FID_INPUT_DATE_1"))
	to, err2 := time.Parse(kisDay, q.Get("FID_INPUT_DATE_2"))
	// 90 days: a longer window let half-year-old targets inflate the 005930 mean by about 50,000 won.
	if err1 != nil || err2 != nil || to.Sub(from) != 90*24*time.Hour ||
		q.Get("FID_COND_MRKT_DIV_CODE") != "J" || q.Get("FID_COND_SCR_DIV_CODE") != "16633" {
		t.Errorf("kis opinion query %v", q)
	}
	return `{"rt_cd":"0","msg_cd":"MCA00000","output":[` + strings.Join(fakeKisReports[q.Get("FID_INPUT_ISCD")], ",") + `]}`
}

// fakeKisEstimate answers estimate-perform: 005930 is estimated by KIS research (figures times ten),
// 000660 answers a short indicator table (no telling the EPS row: no estimate), 035420 a malformed
// one (more rows than the table has) and any other stock empty columns.
func fakeKisEstimate(symbol string) string {
	filler := `{"data1":"1.0","data2":"1.0","data3":"1.0","data4":"1.0","data5":"1.0"}`
	eps := `{"data1":"66610.0","data2":"127020.0","data3":"130090.0","data4":"101120.0","data5":"132378.0"}`
	cols := `[{"dt":"2023.12"},{"dt":"2024.12"},{"dt":"2025.12"},{"dt":"2026.12E"},{"dt":"2027.12E"}]`
	indicators := []string{filler, eps, filler, filler, filler, filler, filler, filler} // EPS is the second row
	switch symbol {
	case "000660":
		indicators = indicators[:3]
	case "035420":
		indicators = append(indicators, filler)
	}
	switch symbol {
	case "005930", "000660", "035420":
		return `{"rt_cd":"0","msg_cd":"MCA00000","output1":{"sht_cd":"A` + symbol + `","estdate":"20261019"},"output2":[],` +
			`"output3":[` + strings.Join(indicators, ",") + `],"output4":` + cols + `}`
	}
	return `{"rt_cd":"0","msg_cd":"MCA00000","output1":{"sht_cd":"","estdate":""},"output2":[],"output3":[],"output4":[]}`
}

func TestKisConsensusCollect(t *testing.T) {
	s, h, _, kis := stocksTestServer(t, false, true)
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["005930","000660","035420","AAPL"]`), http.StatusNoContent)
	c := newConsensusCollector(s)
	c.gap = 0
	now := time.Now()
	if failed := c.collect(context.Background(), now); failed != 1 {
		t.Fatalf("%d failed, want 1 (035420's malformed estimate)", failed)
	}

	got := getConsensus(t, h, "005930")
	brokers, _ := json.Marshal(got.Latest.Brokers)
	// Newest report per broker by name; "Not Rated" and target 0 are no opinion and no target.
	want := `[{"broker":"LS증권","opinion":null,"targetPrice":null,"reportDate":"2026-10-30"},` +
		`{"broker":"삼성","opinion":"hold","targetPrice":210000,"reportDate":"2026-10-20"},` +
		`{"broker":"키움","opinion":"buy","targetPrice":290000,"reportDate":"2026-11-16"},` +
		`{"broker":"하나증권","opinion":"strong-buy","targetPrice":400000,"reportDate":"2026-11-12"}]`
	if !got.Covered || got.Latest.Date != consensusDate(now) || got.Latest.Source != "kis" || string(brokers) != want {
		t.Fatalf("005930 %+v brokers %s", got, brokers)
	}
	// Mean of hold, buy, strong-buy is buy; mean target of the three; forward EPS as of 2026-10-19:
	// 74 of 365 days of 2026 ahead, 10112 × 74/365 + 13237.8 × 291/365 = 12604.
	if *got.Latest.Opinion != "buy" || !near(got.Latest.TargetPrice, 300000) || !near(got.Latest.EPS12M, 12604) {
		t.Fatalf("005930 consensus %v %v %v", *got.Latest.Opinion, *got.Latest.TargetPrice, *got.Latest.EPS12M)
	}

	// Covered without reports or estimate: a stored snapshot of nulls.
	got = getConsensus(t, h, "000660")
	if !got.Covered || got.Latest == nil || got.Latest.Opinion != nil || got.Latest.TargetPrice != nil ||
		got.Latest.EPS12M != nil || len(got.Latest.Brokers) != 0 {
		t.Fatalf("000660 %+v", got)
	}
	if got := getConsensus(t, h, "035420"); got.Latest != nil {
		t.Fatalf("malformed estimate stored %+v", got.Latest)
	}
	if got := getConsensus(t, h, "AAPL"); !got.Configured || got.Covered || got.Latest != nil {
		t.Fatalf("AAPL %+v", got)
	}
	// The snapshot rebuilt 30 days back counts only reports dated on or before that day.
	then := shiftDate(consensusDate(now), -revisionDays)
	back, err := latestConsensus(context.Background(), s.db, "005930", shiftDate(then, 1))
	if err != nil || back == nil || back.Date != then || back.EPS12M != nil {
		t.Fatalf("rebuilt snapshot %+v, %v", back, err)
	}
	for _, b := range back.Brokers {
		if *b.ReportDate > then {
			t.Fatalf("report %+v after %s", b, then)
		}
	}
	kisCalls := func() int {
		kis.mu.Lock()
		defer kis.mu.Unlock()
		return kis.calls[kisapi.OpinionPath] + kis.calls[kisapi.EstimatePath]
	}
	calls := kisCalls()
	// Rerun in the slot: only the failed symbol is asked again (opinion and estimate).
	c.collect(context.Background(), now)
	if kisCalls()-calls != 2 {
		t.Fatalf("rerun made %d KIS calls, want 2", kisCalls()-calls)
	}
}
