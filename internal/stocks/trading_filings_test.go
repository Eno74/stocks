package stocks

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"stocks/internal/testutil"
)

// Every company, symbol, filing and grade here is made up.

// The adverse kinds are read from a report's name: the company's own bad news, not its release, a
// subsidiary's or a technical halt.
func TestDartAdverse(t *testing.T) {
	for name, want := range map[string]string{
		"주요사항보고서(유상증자결정)":                     NoticeOffering,
		"[기재정정]주요사항보고서(유상증자결정)":               NoticeOffering,
		"주요사항보고서(유무상증자결정)":                    NoticeOffering,
		"유상증자결정(종속회사의주요경영사항)":                 "",
		"유상증자또는주식관련사채등의발행결과(자율공시)":            "",
		"주요사항보고서(무상증자결정)":                     "",
		"감사보고서제출":                             "",
		"감사의견 비적정설 조회공시 요구":                   NoticeAudit,
		"반기검토(감사)의견부적정등사실확인":                  NoticeAudit,
		"감사범위제한으로인한한정의견":                      NoticeAudit,
		"관리종목지정":                              NoticeDesignation,
		"관리종목지정해제":                            "",
		"투자경고종목지정":                            NoticeDesignation,
		"투자경고종목지정해제":                          "",
		"투자위험종목지정예고":                          NoticeDesignation,
		"투자주의환기종목지정":                          NoticeDesignation,
		"[투자주의]소수계좌 매수관여 과다종목":                "",
		"불성실공시법인지정":                           NoticeDesignation,
		"불성실공시법인미지정":                          "",
		"상장폐지사유발생":                            NoticeDesignation,
		"기타시장안내(상장적격성실질심사대상결정)":               NoticeDesignation,
		"기타시장안내(상장적격성실질심사대상제외)":               "",
		"주요사항보고서(해외증권시장주권등상장폐지결정)":            "",
		"주권매매거래정지 (자본감소)":                     NoticeHalt,
		"매매거래정지및정지해제(중요내용공시)":                 NoticeHalt,
		"주권매매거래정지해제 (감자 주권 변경상장)":             "",
		"주권매매거래정지 (무상증자)":                     "",
		"주권매매거래정지 (주식의 병합, 분할 등 전자등록 변경, 말소)": "",
		"연결재무제표기준영업실적등에대한전망(공정공시)":            "",
		"매출액또는손익구조30%(대규모법인은15%)이상변경":         "",
		"단일판매ㆍ공급계약체결":                         "",
	} {
		if got := dartAdverse(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	for _, tc := range []struct {
		form, items, want string
	}{
		{"8-K", "2.02,9.01", ""},
		{"8-K", "3.02,9.01", NoticeOffering},
		{"8-K", "4.02", NoticeAudit},
		{"8-K", "1.03", NoticeDesignation},
		{"8-K/A", "3.01,8.01", NoticeDesignation},
		{"8-K", "4.01", ""},
		{"NT 10-K", "", NoticeAudit},
		{"NT 10-Q/A", "", NoticeAudit},
		{"10-K", "", ""},
		{"424B5", "", ""},
		{"S-3", "", ""},
	} {
		if got := edgarAdverse(tc.form, edgarDisclosureTitle(tc.form, tc.items, "")); got != tc.want {
			t.Errorf("%s %s: %q, want %q", tc.form, tc.items, got, tc.want)
		}
	}
}

// storeFilings stores a disclosure copy of symbol fetched at at.
func storeFilings(t *testing.T, s *Server, symbol string, filer bool, at time.Time, items []StockDisclosure) {
	t.Helper()
	if err := s.disclosures.save(context.Background(), symbol, filer, items, at); err != nil {
		t.Fatal(err)
	}
}

// The notices come out of the stored copies alone: the adverse filings, one results release a quarter
// and the announced US dates; a copy says how far it reaches and whether it is a company's.
func TestFilingNotices(t *testing.T) {
	ctx := context.Background()
	s, _ := thesesTestServer(t)
	at := time.Date(2027, 2, 1, 3, 0, 0, 0, time.UTC) // noon in Seoul, the evening of 2027-01-31 in New York
	dart := func(date, kind, title string) StockDisclosure {
		return StockDisclosure{ID: date + title, Date: date, Kind: kind, Title: title, Source: "dart"}
	}
	edgar := func(date, form, items string) StockDisclosure {
		return StockDisclosure{ID: date + form + items, Date: date, Kind: edgarDisclosureKind(form, items),
			Title: edgarDisclosureTitle(form, items, ""), Form: form, Source: "edgar"}
	}
	storeFilings(t, s, "9F0001", true, at, []StockDisclosure{
		dart("2026-01-29", disclosureEarnings, "연결재무제표기준영업(잠정)실적(공정공시)"),
		dart("2026-02-03", disclosureEarnings, "[기재정정]연결재무제표기준영업(잠정)실적(공정공시)"),
		dart("2026-03-10", disclosurePeriodic, "사업보고서 (2025.12)"),
		dart("2026-05-15", disclosurePeriodic, "분기보고서 (2026.03)"),
		dart("2026-12-16", disclosureOther, "주요사항보고서(유상증자결정)"),
		dart("2026-12-20", disclosureCurrent, "투자경고종목지정해제"),
		dart("2027-01-12", disclosureCurrent, "투자경고종목지정"),
		dart("2027-01-20", disclosureCurrent, "유상증자결정(종속회사의주요경영사항)"),
		{ID: "dart:2027-04-28", Date: "2027-04-28", Kind: disclosureEarnings, Title: "실적 발표 예상", Estimated: true, Source: "dart"},
	})
	storeFilings(t, s, "9F0002", false, at, nil) // an ETF: DART lists no company
	storeFilings(t, s, "ZZZZ", true, at, []StockDisclosure{
		edgar("2026-10-28", "8-K", "2.02,9.01"),
		edgar("2026-11-02", "10-Q", ""),
		edgar("2026-11-10", "8-K/A", "2.02"),
		edgar("2026-12-01", "8-K", "3.02,9.01"),
		edgar("2027-01-05", "NT 10-K", ""),
	})
	storeFilings(t, s, "FUND", true, at, []StockDisclosure{edgar("2026-12-30", "NPORT-P", ""), edgar("2027-01-28", "497", "")})
	// A filer whose index is full: its copy starts at its oldest filing, not at the window.
	var many []StockDisclosure
	for i := range edgarRecentFilings {
		many = append(many, StockDisclosure{ID: fmt.Sprint(i), Date: addDate("2026-11-15", i%60), Kind: disclosureOther, Title: "424B2",
			Form: "424B2", Source: "edgar"})
	}
	many[7] = edgar(many[7].Date, "10-K", "")
	storeFilings(t, s, "BANK", true, at, many)
	events, err := json.Marshal([]StockEvent{
		{Symbol: "ZZZZ", Kind: "earnings", Date: "2027-02-17", Source: "alphavantage"},
		{Symbol: "ZZZZ", Kind: "earnings", Date: "2027-05-19", Estimated: true, Source: "edgar"},
		{Symbol: "ZZZZ", Kind: "dividend", Date: "2027-02-10", Source: "alphavantage"},
		{Symbol: "QQQQ", Kind: "earnings", Date: "2027-02-18", Source: "alphavantage"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO stock_event_fetches (source, key, fetched_at, events) VALUES ('alphavantage', '*', ?, ?)`,
		at.Unix(), string(events)); err != nil {
		t.Fatal(err)
	}

	notices, covers, err := s.FilingNotices(ctx, []string{"ZZZZ", "9F0001", "9F0002", "9F0003", "FUND", "BANK", "ZZZZ"}, "2026-02-01")
	if err != nil {
		t.Fatal(err)
	}
	wantNotices := []FilingNotice{
		{"9F0001", "2026-05-15", NoticeEarnings},
		{"9F0001", "2026-12-16", NoticeOffering},
		{"9F0001", "2027-01-12", NoticeDesignation},
		{"ZZZZ", "2026-10-28", NoticeEarnings},
		{"ZZZZ", "2026-12-01", NoticeOffering},
		{"ZZZZ", "2027-01-05", NoticeAudit},
		{"ZZZZ", "2027-02-17", NoticeEarningsDue},
	}
	if !reflect.DeepEqual(notices, wantNotices) {
		t.Fatalf("notices = %+v", notices)
	}
	wantCovers := map[string]FilingCover{
		"9F0001": {From: "2024-01-26", ReadAt: at, Company: true},
		"9F0002": {From: "2024-01-26", ReadAt: at},
		"ZZZZ":   {From: "2024-01-25", ReadAt: at, Company: true},
		"FUND":   {From: "2024-01-25", ReadAt: at},
		"BANK":   {From: "2026-11-15", ReadAt: at, Company: true},
	}
	if len(covers) != len(wantCovers) {
		t.Fatalf("covers = %+v", covers)
	}
	for symbol, want := range wantCovers {
		if got := covers[symbol]; got.From != want.From || !got.ReadAt.Equal(want.ReadAt) || got.Company != want.Company {
			t.Errorf("cover of %s = %+v, want %+v", symbol, got, want)
		}
	}
	// Without a date every release is read, last year's preliminary results among them.
	notices, _, err = s.FilingNotices(ctx, []string{"9F0001"}, "")
	if err != nil || len(notices) != 4 || notices[0] != (FilingNotice{"9F0001", "2026-01-29", NoticeEarnings}) {
		t.Fatalf("every notice = %+v (%v)", notices, err)
	}
}

// The kept filings are fetched when they have no copy or an old one, a domestic symbol only with a
// DART key, and the reader then answers from those copies.
func TestKeepFilings(t *testing.T) {
	ctx := context.Background()
	// 10:00 in Seoul and 20:00 the day before in New York: three hours later is the same day in both.
	now := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
	f := newFakeDisclosureUpstreams(t, now)
	s, _ := disclosuresTestServer(t, f, "dartkey")
	s.KeepFilings([]string{"005930", "AAPL"})
	s.KeepFilings([]string{"AAPL", "069500"})
	if want := []string{"005930", "AAPL", "069500"}; !slices.Equal(s.filings, want) {
		t.Fatalf("kept = %v", s.filings)
	}
	s.refreshFilings(ctx, now)
	fetched := f.total()
	if fetched == 0 {
		t.Fatal("nothing was fetched")
	}
	s.refreshFilings(ctx, now.Add(filingKeepAge-time.Minute))
	if f.total() != fetched {
		t.Fatalf("%d calls for fresh copies", f.total()-fetched)
	}
	s.refreshFilings(ctx, now.Add(filingKeepAge))
	if f.total() == fetched {
		t.Fatal("old copies were not fetched again")
	}

	notices, covers, err := s.FilingNotices(ctx, s.filings, "")
	if err != nil {
		t.Fatal(err)
	}
	kr, us := marketToday("005930", now), marketToday("AAPL", now)
	want := []FilingNotice{
		{"005930", addDate(kr, -330), NoticeEarnings}, {"005930", addDate(kr, -30), NoticeEarnings},
		{"AAPL", addDate(us, -340), NoticeEarnings},
	}
	if !reflect.DeepEqual(notices, want) {
		t.Fatalf("notices = %+v, want %+v", notices, want)
	}
	if c := covers["005930"]; !c.Company || !c.ReadAt.Equal(now.Add(filingKeepAge)) || c.From != addDate(kr, -disclosureDays) {
		t.Fatalf("cover of 005930 = %+v", c)
	}
	if c, ok := covers["069500"]; !ok || c.Company || !covers["AAPL"].Company {
		t.Fatalf("covers = %+v", covers)
	}

	// Without a DART key the domestic symbols are left alone.
	g := newFakeDisclosureUpstreams(t, now)
	s, _ = disclosuresTestServer(t, g, "")
	s.KeepFilings([]string{"005930", "AAPL"})
	s.refreshFilings(ctx, now)
	if _, covers, err := s.FilingNotices(ctx, s.filings, ""); err != nil || len(covers) != 1 || !covers["AAPL"].Company {
		t.Fatalf("covers without a DART key = %+v (%v)", covers, err)
	}
}

// The stocks sleeve's candidates are the owner's watchlist, its grades the owner's stored ones.
func TestWatchlistAndStoredGrades(t *testing.T) {
	ctx := context.Background()
	s, _ := thesesTestServer(t)
	owner, found, err := s.ownerID(ctx)
	if err != nil || !found {
		t.Fatalf("owner: %v, %v", found, err)
	}
	other := testutil.AddUser(t, s.db, "sub-b", "b@example.com")
	for _, row := range []struct {
		uid      int64
		position int
		symbol   string
	}{{owner, 0, "ZZZZ"}, {owner, 1, "9F0001"}, {other, 0, "9F0001"}, {other, 1, "YYYY"}, {other, 2, "9F0009"}} {
		if _, err := s.db.Exec(`INSERT INTO stock_watchlist (user_id, position, symbol) VALUES (?, ?, ?)`, row.uid, row.position, row.symbol); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.OwnerWatchlist(ctx); err != nil || !slices.Equal(got, []string{"ZZZZ", "9F0001"}) {
		t.Fatalf("the owner's watchlist = %v (%v)", got, err)
	}
	if got, err := s.StoredWatchlist(ctx); err != nil || !slices.Equal(got, []string{"9F0001", "ZZZZ", "YYYY", "9F0009"}) {
		t.Fatalf("the stored watchlist = %v (%v)", got, err)
	}

	for _, row := range []struct {
		uid    int64
		symbol string
		date   string
		grade  int
		score  float64
	}{
		{owner, "ZZZZ", "2027-01-27", 1, 0.7}, {owner, "ZZZZ", "2027-01-28", 2, 0.9}, {owner, "ZZZZ", "2026-11-30", -1, 0.3},
		{owner, "9F0001", "2027-01-28", 0, 0.5}, {owner, "YYYY", "2027-01-28", 2, 0.99}, {other, "9F0001", "2027-01-28", -2, 0.1},
	} {
		if _, err := s.db.Exec(`INSERT INTO stock_grades (user_id, symbol, date, grade, score, basis, rank, count, factors)
			VALUES (?, ?, ?, ?, ?, 'universe', NULL, 100, '[]')`, row.uid, row.symbol, row.date, row.grade, row.score); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.StoredGrades(ctx, []string{"ZZZZ", "9F0001", "9F0002"}, "2026-12-03")
	want := map[string][]TradingGrade{"ZZZZ": {{"2027-01-27", 1, 0.7}, {"2027-01-28", 2, 0.9}}, "9F0001": {{"2027-01-28", 0, 0.5}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("stored grades = %+v (%v)", got, err)
	}
}

// The price-only grades of a backtest rank a symbol among the grade universe of its market, and a day's
// grade does not change with the candles after it.
func TestPriceGrades(t *testing.T) {
	ctx := context.Background()
	s, _ := thesesTestServer(t)
	dates := gradeDays(time.Date(2027, 1, 29, 0, 0, 0, 0, time.UTC), 420)
	var universe []string
	for k := range 12 {
		symbol := fmt.Sprintf("9G%04d", k)
		universe = append(universe, symbol)
		insertCandles(t, s, symbol, trendCandles(dates, 0.0002*float64(k-6), float64(k)))
	}
	s.universe = map[string][]string{"KR": universe}
	insertCandles(t, s, "9F0001", trendCandles(dates, 0.003, 0.5))  // far ahead of the universe
	insertCandles(t, s, "9F0002", trendCandles(dates, -0.003, 1.5)) // far behind it
	all, err := s.PriceGrades(ctx, []string{"9F0001", "9F0002"}, "")
	if err != nil {
		t.Fatal(err)
	}
	best, worst := all["9F0001"], all["9F0002"]
	if len(best) < 100 || len(best) != len(worst) || best[len(best)-1].Date != "2027-01-29" {
		t.Fatalf("%d and %d grades, the last of %+v", len(best), len(worst), best[len(best)-1:])
	}
	for i := range best {
		if best[i].Grade != 2 || worst[i].Grade != -2 || best[i].Score <= worst[i].Score || best[i].Date != worst[i].Date {
			t.Fatalf("on %s the grades are %+v and %+v", best[i].Date, best[i], worst[i])
		}
	}
	const cut = "2026-12-15"
	since, err := s.PriceGrades(ctx, []string{"9F0001", "9F0002"}, cut)
	if err != nil || len(since["9F0001"]) == 0 || since["9F0001"][0].Date != cut ||
		!slices.Equal(since["9F0001"], best[len(best)-len(since["9F0001"]):]) {
		t.Fatalf("grades from %s = %+v (%v)", cut, since["9F0001"], err)
	}

	// Without the candles after the cut the grades up to it are the same ones.
	if _, err := s.db.Exec(`DELETE FROM stock_daily_candles WHERE date > ?`, cut); err != nil {
		t.Fatal(err)
	}
	// A symbol graded on its own past as well: no universe of its market.
	insertCandles(t, s, "ZZZZ", trendCandles(dates[:len(dates)-40], 0.001, 0.2))
	early, err := s.PriceGrades(ctx, []string{"9F0001", "9F0002", "ZZZZ"}, "")
	if err != nil {
		t.Fatal(err)
	}
	for symbol, grades := range map[string][]TradingGrade{"9F0001": best, "9F0002": worst} {
		n := len(early[symbol])
		if n == 0 || early[symbol][n-1].Date != cut || !slices.Equal(early[symbol], grades[:n]) {
			t.Fatalf("%s: %d grades up to %s differ from the full run's", symbol, n, cut)
		}
	}
	if len(early["ZZZZ"]) == 0 {
		t.Fatal("a US symbol without a universe has no grade of its own past")
	}
}

// The point-in-time grades rank each day among that day's members: a stock that joins later (from
// bars the store does not have) is placed among them before, without moving the members' grades, and
// moves them once it is a member.
func TestPointInTimeGrades(t *testing.T) {
	ctx := context.Background()
	s, _ := thesesTestServer(t)
	dates := gradeDays(time.Date(2027, 1, 29, 0, 0, 0, 0, time.UTC), 420)
	var members []string
	for k := range 12 {
		symbol := fmt.Sprintf("9G%04d", k)
		members = append(members, symbol)
		insertCandles(t, s, symbol, trendCandles(dates, 0.0002*float64(k-6), float64(k)))
	}
	var later []PriceBar
	for _, c := range trendCandles(dates, 0.003, 0.5) { // far ahead of the members
		later = append(later, PriceBar{Date: c.date, Open: c.close, Close: c.close, Volume: 1000})
	}
	joins := dates[350]
	with := PointInTimeUniverse{Symbols: append(slices.Clone(members), "9F0003"), Bars: map[string][]PriceBar{"9F0003": later},
		Member: func(symbol, date string) bool { return symbol != "9F0003" || date >= joins }}
	without := PointInTimeUniverse{Symbols: members, Member: func(string, string) bool { return true }}
	got, err := s.PointInTimeGrades(ctx, append(slices.Clone(members), "9F0003"), with)
	if err != nil {
		t.Fatal(err)
	}
	alone, err := s.PointInTimeGrades(ctx, members, without)
	if err != nil {
		t.Fatal(err)
	}
	top := got["9G0011"]
	if len(top) < 100 || len(top) != len(alone["9G0011"]) || len(got["9F0003"]) != len(top) {
		t.Fatalf("%d, %d and %d grades", len(top), len(alone["9G0011"]), len(got["9F0003"]))
	}
	moved := false
	for i, g := range top {
		before := alone["9G0011"][i]
		if g.Date < joins && g != before {
			t.Fatalf("on %s, before the outsider joins, the top member's grade %+v differs from %+v without it", g.Date, g, before)
		}
		if out := got["9F0003"][i]; out.Score < 1-1.0/24 || out.Grade != 2 {
			t.Fatalf("on %s the outsider ahead of every member is graded %+v", out.Date, out)
		}
		if g.Date >= joins && before.Score == 1 && g.Score < 1 {
			moved = true
		}
	}
	if !moved {
		t.Fatal("the member that joined never moved the top member's score")
	}
}
