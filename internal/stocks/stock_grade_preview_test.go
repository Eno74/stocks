package stocks

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dashboard/internal/shared"
	"dashboard/internal/testutil"
)

// previewToss is a Toss stand-in that serves the daily candles of one symbol, newest first, in pages.
func previewToss(t *testing.T, symbol string, candles []gradeCandle) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/token" {
			fmt.Fprint(w, `{"access_token":"toss-1","token_type":"Bearer","expires_in":3600}`)
			return
		}
		q := r.URL.Query()
		if r.URL.Path != "/api/v1/candles" || q.Get("symbol") != symbol || q.Get("interval") != "1d" {
			t.Errorf("unexpected toss call %s", r.URL)
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		end := len(candles) // exclusive index of the page's newest candle
		if b := q.Get("before"); b != "" {
			fmt.Sscan(b, &end)
		}
		start := max(0, end-candlePageSize)
		var bars []string
		for i := end - 1; i >= start; i-- {
			c := candles[i]
			bars = append(bars, tossCandleJSON(c.date+"T00:00:00+09:00", c.close, c.high, c.close, c.close, 1000))
		}
		next := "null"
		if start > 0 {
			next = fmt.Sprintf("%q", fmt.Sprint(start))
		}
		fmt.Fprintf(w, `{"result":{"candles":[%s],"nextBefore":%s}}`, strings.Join(bars, ","), next)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestGradePreviewOfUntrackedSymbol(t *testing.T) {
	now := time.Now()
	dates := gradeDays(now.In(shared.Seoul).AddDate(0, 0, -1), 400)
	// The previewed symbol has the steepest trend, so the best momentum among the peers.
	toss, calls := previewToss(t, "035720", trendCandles(dates, 0.002, 0))
	t.Setenv("TOSS_CLIENT_ID", "tid")
	t.Setenv("TOSS_CLIENT_SECRET", "tsecret")
	t.Setenv("TOSS_BASE_URL", toss.URL)
	t.Setenv("KIS_APP_KEY", "")
	t.Setenv("KIS_APP_SECRET", "")
	s, h := newTestServer(t, filepath.Join(t.TempDir(), "d.db"))
	enableStocks(t, s)

	var peers []string
	for k := range 12 {
		sym := fmt.Sprintf("%06d", 100000+k)
		peers = append(peers, `"`+sym+`"`)
		insertCandles(t, s, sym, trendCandles(dates, 0.0002*float64(k-6), float64(k)))
	}
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", "["+strings.Join(peers, ",")+"]"), http.StatusNoContent)
	s.updateGrades(context.Background(), now)
	var stored int
	if err := s.db.QueryRow(`SELECT count(*) FROM stock_grades`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var list StockGradeList
	getStocksJSON(t, h, "/api/stocks/grades", &list)

	var one StockGradeOne
	getStocksJSON(t, h, "/api/stocks/grades/symbol?symbol=035720", &one)
	g := one.Grade
	if g == nil || !g.Preview || g.Symbol != "035720" || g.Date != dates[len(dates)-1] || g.Basis != "peers" ||
		g.Count != 13 || g.Rank == nil || *g.Rank != 1 || g.Grade != bandGrade(g.Score) || g.Grade != gradeTop ||
		g.MonthAgo != nil || g.Direction != nil || g.NextUp != nil || g.FallBelow == nil || *g.FallBelow != gradeLowerBound(gradeTop) {
		t.Fatalf("preview %+v", g)
	}
	if m := g.Factors[factorMomentum]; m.Status != "ok" || *m.Basis != "peers" || *m.Percentile != 1 {
		t.Fatalf("momentum %+v", m)
	}
	if f := g.Factors[factorFlow]; f.Status != "no-data" {
		t.Fatalf("flow without KIS %+v", f)
	}
	pages := calls.Load()
	if pages < 2 {
		t.Fatalf("%d candle pages, want the history paged", pages)
	}

	// The second ask is served from memory; nothing about the symbol was stored, and the tracked
	// grades are the same as before.
	getStocksJSON(t, h, "/api/stocks/grades/symbol?symbol=035720", &one)
	if calls.Load() != pages || one.Grade == nil || one.Grade.Score != g.Score {
		t.Fatalf("cached preview: %d calls, %+v", calls.Load(), one.Grade)
	}
	var after, candles int
	if err := s.db.QueryRow(`SELECT count(*) FROM stock_grades`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT count(*) FROM stock_daily_candles WHERE symbol = '035720'`).Scan(&candles); err != nil {
		t.Fatal(err)
	}
	if after != stored || candles != 0 {
		t.Fatalf("grade rows %d -> %d, preview candles stored %d", stored, after, candles)
	}

	// A tracked symbol answers its stored grade, the same as the list.
	getStocksJSON(t, h, "/api/stocks/grades/symbol?symbol="+list.Grades[0].Symbol, &one)
	if one.Grade == nil || one.Grade.Preview || one.Grade.Date != list.Grades[0].Date || one.Grade.Score != list.Grades[0].Score {
		t.Fatalf("tracked %+v, list %+v", one.Grade, list.Grades[0])
	}
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/grades/symbol?symbol=bad!", ""), http.StatusBadRequest)
}
