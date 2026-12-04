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
	"time"
)

func TestFilingImportance(t *testing.T) {
	for _, tc := range []struct {
		ty, name string
		want     bool
	}{
		{"A", "사업보고서 (2025.12)", true},
		{"A", "[기재정정]분기보고서 (2026.09)", true},
		{"A", "[첨부추가]반기보고서 (2026.06)", false},
		{"B", "주요사항보고서(유상증자결정)", true},
		{"B", "주요사항보고서(회사합병결정)", true},
		{"I", "연결재무제표기준영업(잠정)실적(공정공시)", true},
		{"I", "매출액또는손익구조30%(대규모법인은15%)이상변동", true},
		{"I", "단일판매ㆍ공급계약체결", true},
		{"I", "현금ㆍ현물배당결정", true},
		{"I", "최대주주변경", true},
		{"I", "기업설명회(IR)개최(안내공시)", false},
		{"I", "[첨부정정]단일판매ㆍ공급계약체결", false},
		{"D", "주식등의대량보유상황보고서(일반)", false},
		{"D", "임원ㆍ주요주주특정증권등소유상황보고서", false},
		{"C", "증권신고서(지분증권)", false},
	} {
		if got := dartImportant(tc.ty, tc.name); got != tc.want {
			t.Errorf("dart %s %q important = %v, want %v", tc.ty, tc.name, got, tc.want)
		}
	}
	for _, tc := range []struct {
		form, items string
		want        bool
	}{
		{"10-K", "", true},
		{"10-Q", "", true},
		{"20-F", "", true},
		{"10-K/A", "", false},
		{"8-K", "2.02,9.01", true},
		{"8-K", "5.02", true},
		{"8-K", "1.01, 2.03, 9.01", true},
		{"8-K", "4.02", true},
		{"8-K", "7.01,9.01", false},
		{"8-K", "8.01", false},
		{"8-K", "5.07", false},
		{"8-K/A", "2.02", false},
		{"6-K", "", false},
		{"4", "", false},
		{"SC 13D", "", true},
		{"SC 13G", "", false},
	} {
		if got := edgarImportant(tc.form, tc.items); got != tc.want {
			t.Errorf("edgar %s %q important = %v, want %v", tc.form, tc.items, got, tc.want)
		}
	}
}

func TestFilingHours(t *testing.T) {
	for _, tc := range []struct {
		symbol, at string
		want       bool
	}{
		{"005930", "2026-12-03 06:59", false},
		{"005930", "2026-12-03 07:00", true},
		{"005930", "2026-12-03 18:59", true},
		{"005930", "2026-12-03 19:00", false},
		{"005930", "2026-12-05 10:00", false}, // Saturday
		{"AAPL", "2026-12-03 20:00", true},    // 06:00 Thursday in New York
		{"AAPL", "2026-12-03 19:59", false},
		{"AAPL", "2026-12-04 11:59", true},  // 21:59 Thursday in New York
		{"AAPL", "2026-12-05 12:00", false}, // 22:00 Friday
		{"AAPL", "2026-12-05 23:00", false}, // Saturday in New York
	} {
		if got := filingHours(tc.symbol, seoulAt(t, tc.at)); got != tc.want {
			t.Errorf("%s at %s (Seoul): %v, want %v", tc.symbol, tc.at, got, tc.want)
		}
	}
}

func newFilingRun(s *Server, p *morningPosts) *filingRun {
	return &filingRun{s: s, link: "https://stocks.test", post: p.post, probed: map[string]string{}}
}

func TestFilingAlertOncePerFiling(t *testing.T) {
	s, owner := summaryTestServer(t)
	setWatchlist(t, s.db, owner, "005930", "AAPL")
	now := seoulAt(t, "2026-12-03 10:00")
	viewer := "https://dart.fss.or.kr/dsaf001/main.do?rcpNo="
	dart := func(id, date, title string, important bool) StockDisclosure {
		return StockDisclosure{ID: id, Date: date, Kind: disclosureCurrent, Title: title, URL: new(viewer + id), Source: "dart", Important: important}
	}
	kr := []StockDisclosure{
		dart("20261203000001", "2026-12-03", "주요사항보고서(유상증자결정)", true),
		dart("20261203000002", "2026-12-03", "기업설명회(IR)개최(안내공시)", false),
		// Older than the lookback: the morning summary reported it.
		dart("20261130000003", "2026-11-30", "단일판매ㆍ공급계약체결", true),
		{ID: "dart:2027-01-08", Date: "2027-01-08", Kind: disclosureEarnings, Title: "실적 발표 예상", Estimated: true, Source: "dart"},
	}
	addDisclosures(t, s.db, "005930", now, kr...)
	addDisclosures(t, s.db, "AAPL", now,
		// 06:30 Seoul today, within the day.
		StockDisclosure{ID: "0000320193-26-000010", Date: "2026-12-02", At: new("2026-12-02T21:30:00Z"), Kind: disclosureEarnings,
			Title: "수시 보고 (8-K): 실적 발표", Form: "8-K", URL: new("https://www.sec.gov/Archives/edgar/data/320193/x/er.htm"),
			Source: "edgar", Important: true},
		// A day and an hour before now.
		StockDisclosure{ID: "0000320193-26-000011", Date: "2026-12-01", At: new("2026-12-01T23:59:00Z"), Kind: disclosurePeriodic,
			Title: "분기 보고서 (10-Q)", Form: "10-Q", Source: "edgar", Important: true},
	)
	p := &morningPosts{}
	r := newFilingRun(s, p)
	ctx := context.Background()

	r.tick(ctx, now)
	if len(p.sent) != 1 {
		t.Fatalf("%d messages, want 1", len(p.sent))
	}
	m := p.sent[0]
	if len(m.Embeds) != 1 || m.AllowedMentions.Parse == nil || len(m.AllowedMentions.Parse) != 0 {
		t.Fatalf("message = %+v", m)
	}
	e := m.Embeds[0]
	want := "**005930** 12/03 [주요사항보고서\\(유상증자결정\\)](" + viewer + "20261203000001)\n" +
		"**AAPL** 12/02 [8-K 수시 보고 \\(8-K\\): 실적 발표](https://www.sec.gov/Archives/edgar/data/320193/x/er.htm)"
	if e.Title != "중요 공시 2건" || e.URL != "https://stocks.test" || e.Timestamp != "2026-12-03T01:00:00Z" || e.Description != want {
		t.Fatalf("embed = %+v", e)
	}

	// Sent once: not on the next check, nor after a restart over the same database.
	r.tick(ctx, now.Add(filingCheckEvery))
	newFilingRun(s, p).tick(ctx, now.Add(2*filingCheckEvery))
	if len(p.sent) != 1 {
		t.Fatalf("%d messages, want the first only", len(p.sent))
	}

	// A filing that arrives later goes out alone.
	kr = append(kr, dart("20261203000004", "2026-12-03", "연결재무제표기준영업(잠정)실적(공정공시)", true))
	addDisclosures(t, s.db, "005930", now.Add(time.Hour), kr...)
	r.tick(ctx, now.Add(time.Hour))
	if len(p.sent) != 2 || p.sent[1].Embeds[0].Title != "중요 공시 1건" ||
		!strings.Contains(p.sent[1].Embeds[0].Description, "20261203000004") {
		t.Fatalf("messages %+v", p.sent)
	}

	// The morning summary still lists the alerted filing (domestic filings need a DART key there).
	got, err := s.morningDisclosures(ctx, []SummaryItem{{Symbol: "AAPL", Name: "애플"}},
		seoulAt(t, "2026-12-02 08:30"), seoulAt(t, "2026-12-04 08:30"))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, d := range got {
		ids = append(ids, d.item.ID)
	}
	if strings.Join(ids, " ") != "0000320193-26-000010 0000320193-26-000011" {
		t.Fatalf("morning summary filings %v", ids)
	}
}

func TestFilingAlertFailedSendIsNotRecorded(t *testing.T) {
	s, owner := summaryTestServer(t)
	setWatchlist(t, s.db, owner, "005930")
	now := seoulAt(t, "2026-12-03 10:00")
	addDisclosures(t, s.db, "005930", now,
		StockDisclosure{ID: "20261203000001", Date: "2026-12-03", Kind: disclosureCurrent, Title: "주요사항보고서(유상증자결정)", Source: "dart", Important: true})
	p := &morningPosts{err: errors.New("discord: status 403 (code 50013)")}
	r := newFilingRun(s, p)
	ctx := context.Background()
	r.tick(ctx, now)
	p.err = nil
	r.tick(ctx, now.Add(filingCheckEvery))
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM discord_filing_alerts`).Scan(&n); err != nil || n != 0 || len(p.sent) != 0 {
		t.Fatalf("%d recorded (%v), %d sent during the pause", n, err, len(p.sent))
	}
	r.tick(ctx, now.Add(alertFailPause))
	if err := s.db.QueryRow(`SELECT count(*) FROM discord_filing_alerts`).Scan(&n); err != nil || n != 1 || len(p.sent) != 1 {
		t.Fatalf("%d recorded (%v), %d sent after the pause", n, err, len(p.sent))
	}
}

func TestFilingAlertMessageStaysWithinDiscordLimits(t *testing.T) {
	var fired []firedFiling
	long := strings.Repeat("가", 300)
	for range 300 {
		fired = append(fired, firedFiling{"005930", morningDisclosure{name: long, item: StockDisclosure{Date: "2026-12-03", Title: long,
			URL: new("https://dart.fss.or.kr/dsaf001/main.do?rcpNo=20261203000001")}}})
	}
	e := filingAlertMessage(seoulAt(t, "2026-12-03 10:00"), "", fired).Embeds[0]
	if n := len([]rune(e.Description)); n > 4096 || n+len([]rune(e.Title)) > 6000 || !strings.HasSuffix(e.Description, "건") {
		t.Fatalf("embed of %d characters ending %q", n, e.Description[len(e.Description)-20:])
	}
}

// fakeFilingUpstreams serves DART and SEC for the filing alerts: dart holds the filings of each
// disclosure type, probe the ones only the all-types list shows (fund types the timeline skips).
type fakeFilingUpstreams struct {
	srv   *httptest.Server
	mu    sync.Mutex
	calls map[string]int
	dart  map[string][]string // type -> `{"report_nm":…}` entries
	probe []string
}

func (f *fakeFilingUpstreams) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[key]
}

func (f *fakeFilingUpstreams) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		n += c
	}
	return n
}

func (f *fakeFilingUpstreams) add(ty, name, date, receipt string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entry := fmt.Sprintf(`{"report_nm":%q,"rcept_dt":%q,"rcept_no":%q}`, name, ymdCompact(date), receipt)
	if ty == "" {
		f.probe = append(f.probe, entry)
	} else {
		f.dart[ty] = append(f.dart[ty], entry)
	}
}

func newFakeFilingUpstreams(t *testing.T) *fakeFilingUpstreams {
	f := &fakeFilingUpstreams{calls: map[string]int{}, dart: map[string][]string{}}
	corpZip := dartCorpZip(t)
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		key := r.URL.Path
		if key == "/api/list.json" {
			key += ":" + q.Get("pblntf_ty")
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls[key]++
		switch {
		case r.Method != http.MethodGet:
			t.Errorf("%s %s: only reads are allowed", r.Method, r.URL.Path)
		case key == "/api/corpCode.xml":
			w.Write(corpZip)
		case key == "/api/list.json:":
			// The probe asks yesterday and today of every type.
			if _, typed := q["pblntf_ty"]; typed || q.Get("bgn_de") != "20261202" || q.Get("end_de") != "20261203" {
				t.Errorf("probe query %v", q)
			}
			var all []string
			for _, ty := range dartDisclosureTypes {
				all = append(all, f.dart[ty]...)
			}
			all = append(all, f.probe...)
			fmt.Fprintf(w, `{"status":"000","total_page":1,"list":[%s]}`, strings.Join(all, ","))
		case strings.HasPrefix(key, "/api/list.json:"):
			list := f.dart[q.Get("pblntf_ty")]
			if len(list) == 0 {
				fmt.Fprint(w, `{"status":"013","message":"조회된 데이타가 없습니다."}`)
				return
			}
			fmt.Fprintf(w, `{"status":"000","total_page":1,"list":[%s]}`, strings.Join(list, ","))
		case key == "/files/company_tickers.json":
			fmt.Fprint(w, `{"0":{"cik_str":320193,"ticker":"AAPL","title":"Apple"}}`)
		case key == "/submissions/CIK0000320193.json":
			fmt.Fprint(w, `{"filings":{"recent":{"form":["10-Q","4"],"items":["",""],
				"filingDate":["2026-12-02","2026-12-02"],
				"acceptanceDateTime":["2026-12-02T21:05:00.000Z","2026-12-02T22:00:00.000Z"],
				"accessionNumber":["0000320193-26-000020","0001140361-26-000021"],
				"reportDate":["2026-09-26",""],"primaryDocument":["aapl-q4.htm","form4.xml"]}}}`)
		default:
			t.Errorf("unexpected upstream call %s", key)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func TestFilingAlertsFetchNewFilings(t *testing.T) {
	f := newFakeFilingUpstreams(t)
	for _, name := range []string{"SEC_BASE_URL", "SEC_DATA_BASE_URL", "DART_BASE_URL"} {
		t.Setenv(name, f.srv.URL)
	}
	t.Setenv("DART_API_KEY", "dartkey")
	s, owner := summaryTestServer(t)
	s.stocks.dart.gap = 0
	s.disclosures.edgar.gap = 0
	s.disclosures.autoRefresh = true
	setWatchlist(t, s.db, owner, "005930", "AAPL")
	f.add("A", "분기보고서 (2026.09)", "2026-11-14", "20261114000100")
	p := &morningPosts{}
	r := newFilingRun(s, p)
	ctx := context.Background()
	now := seoulAt(t, "2026-12-03 10:00") // 20:00 Wednesday in New York

	// Without copies both are fetched: the 10-Q accepted last night alerts, the old quarterly report
	// and the Form 4 do not.
	r.tick(ctx, now)
	if len(p.sent) != 1 || p.sent[0].Embeds[0].Title != "중요 공시 1건" ||
		!strings.Contains(p.sent[0].Embeds[0].Description, "10-Q") {
		t.Fatalf("messages %+v", p.sent)
	}
	if f.count("/api/list.json:") != 0 || f.count("/api/list.json:B") != 1 || f.count("/submissions/CIK0000320193.json") != 1 {
		t.Fatalf("calls %v", f.calls)
	}

	// A new 주요사항보고서 shows in the probe and starts a fetch; a fund filing the timeline does
	// not ask starts one fetch only.
	f.add("B", "주요사항보고서(유상증자결정)", "2026-12-03", "20261203000777")
	f.add("", "투자설명서(집합투자증권)", "2026-12-03", "20261203000888")
	r.tick(ctx, now.Add(filingCheckEvery))
	if len(p.sent) != 2 || !strings.Contains(p.sent[1].Embeds[0].Description, "20261203000777") {
		t.Fatalf("messages %+v", p.sent)
	}
	r.tick(ctx, now.Add(2*filingCheckEvery))
	if len(p.sent) != 2 || f.count("/api/list.json:") != 2 || f.count("/api/list.json:B") != 2 ||
		f.count("/submissions/CIK0000320193.json") != 3 {
		t.Fatalf("%d messages, calls %v", len(p.sent), f.calls)
	}

	// Outside the filing hours (Sunday in Seoul, Saturday in New York) nothing is asked.
	calls := f.total()
	r.tick(ctx, seoulAt(t, "2026-12-06 10:00"))
	if f.total() != calls || len(p.sent) != 2 {
		t.Fatalf("asked %d on a weekend", f.total()-calls)
	}
}
