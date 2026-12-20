package stocks

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	kisapi "stocks/internal/brokerapi/kis"
)

func TestBreakingTitle(t *testing.T) {
	for _, tc := range []struct {
		title, rest string
		want        bool
	}{
		{"[속보] 삼성전자, 미국 공장 착공", "삼성전자, 미국 공장 착공", true},
		{"<속보>삼성전자 미국 공장 착공", "삼성전자 미국 공장 착공", true},
		{"삼성전자 미국 공장 착공(1보)", "삼성전자 미국 공장 착공", true},
		{"【긴급】 매매거래 정지", "매매거래 정지", true},
		{"[속보·단독] 합병 추진", "합병 추진", true},
		{"[Breaking News] Apple recalls", "Apple recalls", true},
		{"BREAKING: Apple recalls", "Apple recalls", true},
		{"속보 : 공장 화재", "공장 화재", true},
		{"[2보] 삼성전자 미국 공장 착공", "", false},
		{"[단독] 합병 추진", "", false},
		{"[특징주] 삼성전자 강세", "", false},
		{"속보치 웃돈 고용 지표", "", false},
		{"긴급점검 [마감 시황]", "", false},
		{"Fed: urgent rate cut unlikely", "", false},
	} {
		rest, got := breakingTitle(tc.title)
		if got != tc.want || (tc.want && rest != tc.rest) {
			t.Errorf("%q: %v %q, want %v %q", tc.title, got, rest, tc.want, tc.rest)
		}
	}
	a, _ := breakingTitle("[속보] 삼성전자, 美 공장 착공")
	b, _ := breakingTitle("<속보>삼성전자 美 공장 착공(1보)")
	if newsTitleKey(a, "KR:1") != newsTitleKey(b, "KR:2") {
		t.Errorf("keys %q and %q differ", newsTitleKey(a, "KR:1"), newsTitleKey(b, "KR:2"))
	}
}

func TestNewsHours(t *testing.T) {
	for _, tc := range []struct {
		symbol, at string
		want       bool
	}{
		{"005930", "2026-12-03 06:59", false},
		{"005930", "2026-12-03 07:00", true},
		{"005930", "2026-12-03 19:59", true},
		{"005930", "2026-12-03 20:00", false},
		{"005930", "2026-12-05 10:00", false}, // Saturday
		{"AAPL", "2026-12-03 18:00", true},    // 04:00 Thursday in New York
		{"AAPL", "2026-12-03 17:59", false},
		{"AAPL", "2026-12-04 09:59", true},  // 19:59 Thursday in New York
		{"AAPL", "2026-12-04 10:00", false}, // 20:00
		{"AAPL", "2026-12-05 23:00", false}, // Saturday in New York
	} {
		if got := newsHours(tc.symbol, seoulAt(t, tc.at)); got != tc.want {
			t.Errorf("%s at %s (Seoul): %v, want %v", tc.symbol, tc.at, got, tc.want)
		}
	}
}

// fakeNewsKIS serves the two KIS headline quotations from kr (any domestic code; each entry lists
// its related codes) and us (NAS:AAPL only), counting the calls by code or exchange:symbol.
type fakeNewsKIS struct {
	mu     sync.Mutex
	kr, us []string
	calls  map[string]int
}

func (f *fakeNewsKIS) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[key]
}

func (f *fakeNewsKIS) addKR(id, at, title, press string, codes ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entry := fmt.Sprintf(`{"cntt_usiq_srno":%q,"data_dt":%q,"data_tm":%q,"dorg":%q,"hts_pbnt_titl_cntt":%q`,
		id, strings.ReplaceAll(at[:10], "-", ""), strings.ReplaceAll(at[11:], ":", "")+"00", press, title)
	for i, code := range codes {
		entry += fmt.Sprintf(`,"iscd%d":%q`, i+1, code)
	}
	f.kr = append(f.kr, entry+"}")
}

func (f *fakeNewsKIS) addUS(id, at, title, press string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.us = append(f.us, fmt.Sprintf(`{"news_key":%q,"data_dt":%q,"data_tm":%q,"source":%q,"symb":"AAPL","title":%q}`,
		id, strings.ReplaceAll(at[:10], "-", ""), strings.ReplaceAll(at[11:], ":", "")+"00", press, title))
}

// newsAlertTestServer is a stocks server whose owner watches symbols, with headlines from a fake KIS.
func newsAlertTestServer(t *testing.T, symbols ...string) (*Server, *fakeNewsKIS) {
	t.Helper()
	f := &fakeNewsKIS{calls: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.URL.Path != "/oauth2/tokenP" {
			t.Errorf("%s %s: only reads are allowed", r.Method, r.URL.Path)
		}
		q := r.URL.Query()
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.URL.Path {
		case "/oauth2/tokenP":
			fmt.Fprint(w, `{"access_token":"tok","expires_in":86400}`)
		case kisapi.NewsPath:
			f.calls[q.Get("FID_INPUT_ISCD")]++
			fmt.Fprintf(w, `{"rt_cd":"0","output":[%s]}`, strings.Join(f.kr, ","))
		case kisapi.OverseasNewsPath:
			key := q.Get("EXCHANGE_CD") + ":" + q.Get("SYMB")
			f.calls[key]++
			list := ""
			if key == "NAS:AAPL" {
				list = strings.Join(f.us, ",")
			}
			fmt.Fprintf(w, `{"rt_cd":"0","outblock1":[%s]}`, list)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	s, owner := summaryTestServer(t)
	s.stocks.kis = newTestKis(srv.URL)
	s.news = newNewsCollector(s)
	s.news.autoKick = false
	setWatchlist(t, s.db, owner, symbols...)
	return s, f
}

func newNewsAlertRun(s *Server, p *morningPosts) *newsAlertRun {
	return &newsAlertRun{s: s, link: "https://stocks.test", post: p.post}
}

func TestNewsAlertOncePerStory(t *testing.T) {
	s, f := newsAlertTestServer(t, "005930", "000660", "AAPL")
	// One article related to both watchlist codes, the same story from another press, a headline
	// that is not breaking, one older than the hour, a follow-up (2보).
	f.addKR("K1", "2026-12-03 09:55", "[속보] 삼성전자, 美 공장 착공", "연합뉴스", "000660", "005930")
	f.addKR("K2", "2026-12-03 09:57", "<속보>삼성전자 美 공장 착공", "뉴스1", "005930")
	f.addKR("K3", "2026-12-03 09:50", "삼성전자 실적 기대", "이데일리", "005930")
	f.addKR("K4", "2026-12-03 08:50", "[속보] 한 시간 넘은 기사", "연합뉴스", "005930")
	f.addKR("K5", "2026-12-03 09:58", "[2보] 삼성전자 美 공장 착공 규모", "연합뉴스", "005930")
	p := &morningPosts{}
	r := newNewsAlertRun(s, p)
	ctx := context.Background()
	now := seoulAt(t, "2026-12-03 10:00") // 20:00 Wednesday in New York: AAPL is not asked

	r.tick(ctx, now)
	if len(p.sent) != 1 {
		t.Fatalf("%d messages, want 1", len(p.sent))
	}
	m := p.sent[0]
	if len(m.Embeds) != 1 || m.AllowedMentions.Parse == nil || len(m.AllowedMentions.Parse) != 0 {
		t.Fatalf("message = %+v", m)
	}
	e := m.Embeds[0]
	want := "**005930·000660** 09:55 \\[속보\\] 삼성전자, 美 공장 착공 · 연합뉴스"
	if e.Title != "속보 1건" || e.URL != "https://stocks.test" || e.Timestamp != "2026-12-03T01:00:00Z" || e.Description != want {
		t.Fatalf("embed = %+v", e)
	}
	if f.count("005930") != 1 || f.count("000660") != 1 || f.count("NAS:AAPL") != 0 {
		t.Fatalf("calls %v", f.calls)
	}

	// Sent once: not on the next check (which asks KIS again), nor after a restart.
	r.tick(ctx, now.Add(newsAlertEvery))
	newNewsAlertRun(s, p).tick(ctx, now.Add(2*newsAlertEvery))
	if len(p.sent) != 1 || f.count("005930") != 3 {
		t.Fatalf("%d messages, %d calls of 005930", len(p.sent), f.count("005930"))
	}

	// A later breaking headline goes out alone, and the same story under a new number does not.
	f.addKR("K6", "2026-12-03 10:12", "[긴급] SK하이닉스 공장 화재", "뉴스핌", "000660")
	f.addKR("K7", "2026-12-03 10:13", "(속보) 삼성전자 美 공장 착공", "머니투데이", "005930")
	r.tick(ctx, now.Add(3*newsAlertEvery))
	if len(p.sent) != 2 || p.sent[1].Embeds[0].Title != "속보 1건" ||
		p.sent[1].Embeds[0].Description != "**000660** 10:12 \\[긴급\\] SK하이닉스 공장 화재 · 뉴스핌" {
		t.Fatalf("messages %+v", p.sent)
	}

	// At 23:00 Seoul (09:00 in New York) AAPL is asked and KR codes are not.
	late := seoulAt(t, "2026-12-03 23:00")
	f.addUS("U1", "2026-12-03 22:58", "BREAKING: Apple halts shipments", "Dow Jones")
	r.tick(ctx, late)
	if len(p.sent) != 3 || !strings.Contains(p.sent[2].Embeds[0].Description, "**AAPL** 22:58 BREAKING: Apple halts shipments · Dow Jones") {
		t.Fatalf("messages %+v", p.sent)
	}
	if f.count("005930") != 4 || f.count("NAS:AAPL") != 1 {
		t.Fatalf("calls %v", f.calls)
	}

	// Outside the news hours of both markets nothing is asked.
	r.tick(ctx, seoulAt(t, "2026-12-06 10:00"))
	if f.count("005930") != 4 || f.count("NAS:AAPL") != 1 || len(p.sent) != 3 {
		t.Fatalf("asked on a weekend: %v", f.calls)
	}
}

func TestNewsAlertFailedSendIsNotRecorded(t *testing.T) {
	s, f := newsAlertTestServer(t, "005930")
	f.addKR("K1", "2026-12-03 09:55", "[속보] 삼성전자, 美 공장 착공", "연합뉴스", "005930")
	p := &morningPosts{err: errors.New("discord: status 403 (code 50013)")}
	r := newNewsAlertRun(s, p)
	ctx := context.Background()
	now := seoulAt(t, "2026-12-03 10:00")
	r.tick(ctx, now)
	p.err = nil
	r.tick(ctx, now.Add(newsAlertEvery))
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM discord_news_alerts`).Scan(&n); err != nil || n != 0 || len(p.sent) != 0 {
		t.Fatalf("%d recorded (%v), %d sent during the pause", n, err, len(p.sent))
	}
	r.tick(ctx, now.Add(alertFailPause))
	if err := s.db.QueryRow(`SELECT count(*) FROM discord_news_alerts`).Scan(&n); err != nil || n != 1 || len(p.sent) != 1 {
		t.Fatalf("%d recorded (%v), %d sent after the pause", n, err, len(p.sent))
	}
}

func TestNewsAlertMessageStaysWithinDiscordLimits(t *testing.T) {
	var fired []breakingItem
	long := strings.Repeat("가", 300)
	for range 300 {
		fired = append(fired, breakingItem{names: []string{long, long}, StockNewsItem: StockNewsItem{
			At: "2026-12-03T01:00:00Z", Title: "[속보] " + long, Press: long}})
	}
	e := newsAlertMessage(seoulAt(t, "2026-12-03 10:00"), "", fired).Embeds[0]
	if n := len([]rune(e.Description)); n > 4096 || n+len([]rune(e.Title))+len([]rune(e.Footer.Text)) > 6000 || !strings.HasSuffix(e.Description, "건") {
		t.Fatalf("embed of %d characters ending %q", n, e.Description[len(e.Description)-20:])
	}
}

func TestNewsAlertsNeedKIS(t *testing.T) {
	s, _ := summaryTestServer(t)
	if loop, ok := s.NewsAlerts("", (&morningPosts{}).post); ok || loop != nil {
		t.Fatal("news alerts on without KIS")
	}
}
