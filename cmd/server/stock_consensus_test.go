package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"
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
}

func (f *fakeConsensus) name() string { return f.source }

func (f *fakeConsensus) consensus(_ context.Context, symbol string) (*ConsensusSnapshot, error) {
	f.calls++
	snap, ok := f.data[symbol]
	if !ok {
		return nil, nil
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
	expect(t, do(h, http.MethodPut, "/api/stocks/watchlist", `["005930","MSFT"]`), http.StatusNoContent)

	// No provider: an empty, unconfigured answer.
	if got := getConsensus(t, h, "005930"); got.Configured || got.Latest != nil || got.Currency != "KRW" ||
		got.EPSHistory == nil || got.Changes == nil {
		t.Fatalf("unconfigured consensus %+v", got)
	}
	expect(t, do(h, http.MethodGet, "/api/stocks/consensus?symbol=bad!", ""), http.StatusBadRequest)

	p := &fakeConsensus{source: "kis", data: map[string]*ConsensusSnapshot{
		"005930": {Opinion: new("buy"), TargetPrice: new(85000.0), EPS12M: new(5200.0), Brokers: []BrokerConsensus{
			broker("A증권", "buy", 80000), broker("B증권", "hold", 90000),
		}},
	}}
	s.stocks.consensus = p
	c := &consensusCollector{s: s, p: p}
	ctx := context.Background()
	day1 := time.Date(2026, 11, 20, 9, 0, 0, 0, seoul)
	c.collect(ctx, day1)
	if p.calls != 2 {
		t.Fatalf("provider calls %d, want 2 (005930, MSFT)", p.calls)
	}
	// A second run in the same slot asks only for the uncovered symbol again.
	c.collect(ctx, day1.Add(3*time.Hour))
	if p.calls != 3 {
		t.Fatalf("provider calls after rerun %d, want 3", p.calls)
	}

	got := getConsensus(t, h, "005930")
	if !got.Configured || got.Latest == nil || got.Latest.Date != "2026-11-20" || got.Latest.Source != "kis" ||
		len(got.Latest.Brokers) != 2 || len(got.Changes) != 0 {
		t.Fatalf("first snapshot %+v", got)
	}
	if got := getConsensus(t, h, "MSFT"); got.Latest != nil || got.Currency != "USD" {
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
