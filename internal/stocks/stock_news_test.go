package stocks

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	kisapi "stocks/internal/brokerapi/kis"
	"stocks/internal/shared"
	"stocks/internal/testutil"
)

// newsTestServer serves the two KIS headline quotations. 005930 gets one related and one unrelated
// headline; AAPL has headlines on NAS only, KO on NYS, ZZZZ nowhere.
func newsTestServer(t *testing.T) (*Server, http.Handler, *newsCollector, map[string]int) {
	t.Helper()
	var mu sync.Mutex
	calls := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/oauth2/tokenP":
			fmt.Fprint(w, `{"access_token":"tok","expires_in":86400}`)
			return
		case kisapi.NewsPath:
			if r.Header.Get("tr_id") != kisNewsTR {
				t.Errorf("news tr_id %q", r.Header.Get("tr_id"))
			}
			mu.Lock()
			calls[q.Get("FID_INPUT_ISCD")]++
			mu.Unlock()
			fmt.Fprint(w, `{"rt_cd":"0","output":[`+
				`{"cntt_usiq_srno":"2026112315211674317","data_dt":"20261123","data_tm":"152116","dorg":"이데일리","hts_pbnt_titl_cntt":"반도체 업황","iscd1":"000660","iscd2":"","iscd3":"005930"},`+
				`{"cntt_usiq_srno":"2026112315144381488","data_dt":"20261123","data_tm":"151400","dorg":"뉴스핌","hts_pbnt_titl_cntt":"다른 종목 기사","iscd1":"000660"},`+
				`{"cntt_usiq_srno":"2026110109000000001","data_dt":"20261101","data_tm":"090000","dorg":"연합뉴스","hts_pbnt_titl_cntt":"오래된 기사","iscd1":"005930"}]}`)
			return
		case kisapi.OverseasNewsPath:
			if r.Header.Get("tr_id") != kisOverseasNewsTR || q.Get("NATION_CD") != "US" {
				t.Errorf("overseas news %q %v", r.Header.Get("tr_id"), q)
			}
			key := q.Get("EXCHANGE_CD") + ":" + q.Get("SYMB")
			mu.Lock()
			calls[key]++
			mu.Unlock()
			switch key {
			case "NAS:AAPL":
				fmt.Fprint(w, `{"rt_cd":"0","outblock1":[{"news_key":"ICH810635","data_dt":"20261120","data_tm":"142953","source":"연합미국","symb":"AAPL","title":"애플 기사"}]}`)
			case "NYS:KO":
				fmt.Fprint(w, `{"rt_cd":"0","outblock1":[{"news_key":"AKR1","data_dt":"20261123","data_tm":"074648","source":"연합미국","symb":"KO","title":"코카콜라 기사"}]}`)
			default:
				fmt.Fprint(w, `{"rt_cd":"0","outblock1":[]}`)
			}
			return
		}
		t.Errorf("unexpected %s", r.URL.Path)
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	s, h := newTestServer(t, t.TempDir()+"/d.db")
	enableStocks(t, s)
	s.stocks.kis = newTestKis(srv.URL)
	s.news = newNewsCollector(s)
	s.news.autoKick = false
	return s, h, s.news, calls
}

func TestStockNews(t *testing.T) {
	_, h, c, calls := newsTestServer(t)
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["005930","AAPL","KO","ZZZZ"]`), http.StatusNoContent)
	var got StockNewsList
	getStocksJSON(t, h, "/api/stocks/news", &got)
	if !got.Configured || got.FetchedAt != nil || len(got.Items) != 0 {
		t.Fatalf("before a fetch %+v", got)
	}
	now := time.Date(2026, 11, 23, 16, 0, 0, 0, shared.Seoul)
	if failed := c.collect(context.Background(), now); failed != 0 {
		t.Fatalf("%d failed", failed)
	}
	getStocksJSON(t, h, "/api/stocks/news", &got)
	var titles []string
	for _, it := range got.Items {
		titles = append(titles, it.Symbol+" "+it.Title+" "+it.Press+" "+it.At)
	}
	// Only headlines that list 005930 among their related stocks, newest first across symbols; the
	// 11-01 one is older than newsKeepDays and pruned.
	want := []string{
		"005930 반도체 업황 이데일리 2026-11-23T06:21:16Z",
		"KO 코카콜라 기사 연합미국 2026-11-22T22:46:48Z",
		"AAPL 애플 기사 연합미국 2026-11-20T05:29:53Z",
	}
	if strings.Join(titles, "|") != strings.Join(want, "|") || got.FetchedAt == nil {
		t.Fatalf("news %q fetchedAt %v", titles, got.FetchedAt)
	}
	getStocksJSON(t, h, "/api/stocks/news?symbol=KO", &got)
	if !got.Tracked || len(got.Items) != 1 || got.Items[0].ID != "AKR1" {
		t.Fatalf("KO %+v", got)
	}
	getStocksJSON(t, h, "/api/stocks/news?symbol=000660", &got)
	if got.Tracked || len(got.Items) != 0 {
		t.Fatalf("untracked %+v", got)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/news?symbol=bad%20sym", ""), http.StatusBadRequest)

	// Within newsTTL nothing is fetched again; after it the found exchanges are asked directly.
	if c.collect(context.Background(), now.Add(time.Minute)); calls["005930"] != 1 {
		t.Fatalf("refetched within the TTL: %v", calls)
	}
	c.collect(context.Background(), now.Add(newsTTL))
	if calls["005930"] != 2 || calls["NAS:AAPL"] != 2 || calls["NAS:KO"] != 1 || calls["NYS:KO"] != 2 || calls["AMS:ZZZZ"] != 1 {
		t.Fatalf("calls %v", calls)
	}

	// Untracking a symbol drops its headlines.
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["005930"]`), http.StatusNoContent)
	c.collect(context.Background(), now.Add(2*newsTTL))
	getStocksJSON(t, h, "/api/stocks/news", &got)
	if len(got.Items) != 1 || got.Items[0].Symbol != "005930" {
		t.Fatalf("after untracking %+v", got.Items)
	}
}

func TestStockNewsUnconfigured(t *testing.T) {
	s, h := newTestServer(t, t.TempDir()+"/d.db")
	enableStocks(t, s)
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["005930"]`), http.StatusNoContent)
	var got StockNewsList
	getStocksJSON(t, h, "/api/stocks/news", &got)
	if got.Configured || len(got.Items) != 0 {
		t.Fatalf("%+v", got)
	}
}
