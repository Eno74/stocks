package stocks

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"stocks/internal/testutil"
)

// fakeInsiderUpstreams serves SEC and DART for the insider trades, dates relative to now.
type fakeInsiderUpstreams struct {
	srv   *httptest.Server
	mu    sync.Mutex
	calls map[string]int
	// docStatus, when set, is the status DART answers every document.xml with instead of the zip.
	docStatus string
}

func (f *fakeInsiderUpstreams) count(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[path]
}

func zipOf(t *testing.T, name, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(w, content)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// form4Fixture is a Form 4 in the shape of SEC's ownershipDocument, with made-up people.
func form4Fixture(plan, owner, relationship, transactions string) string {
	return `<?xml version="1.0"?>
<ownershipDocument>
  <schemaVersion>X0508</schemaVersion>
  <documentType>4</documentType>
  <aff10b5One>` + plan + `</aff10b5One>
  <issuer><issuerCik>0000320193</issuerCik><issuerName>Demo Corp</issuerName><issuerTradingSymbol>AAPL</issuerTradingSymbol></issuer>
  <reportingOwner>
    <reportingOwnerId><rptOwnerCik>0000000001</rptOwnerCik><rptOwnerName>` + owner + `</rptOwnerName></reportingOwnerId>
    <reportingOwnerRelationship>` + relationship + `</reportingOwnerRelationship>
  </reportingOwner>
  <nonDerivativeTable>` + transactions + `
    <nonDerivativeHolding>
      <securityTitle><value>Common Stock</value></securityTitle>
      <postTransactionAmounts><sharesOwnedFollowingTransaction><value>999</value></sharesOwnedFollowingTransaction></postTransactionAmounts>
    </nonDerivativeHolding>
  </nonDerivativeTable>
  <derivativeTable>
    <derivativeTransaction>
      <securityTitle><value>Stock Option</value></securityTitle>
      <transactionDate><value>2026-01-02</value></transactionDate>
      <transactionCoding><transactionCode>M</transactionCode></transactionCoding>
      <transactionAmounts><transactionShares><value>5000</value></transactionShares>
        <transactionAcquiredDisposedCode><value>D</value></transactionAcquiredDisposedCode></transactionAmounts>
    </derivativeTransaction>
  </derivativeTable>
</ownershipDocument>`
}

func form4Transaction(date, code, shares, price, side, after string) string {
	priceTag := `<transactionPricePerShare><footnoteId id="F1"/></transactionPricePerShare>`
	if price != "" {
		priceTag = `<transactionPricePerShare><value>` + price + `</value></transactionPricePerShare>`
	}
	return `
    <nonDerivativeTransaction>
      <securityTitle><value>Common Stock</value></securityTitle>
      <transactionDate><value>` + date + `</value></transactionDate>
      <transactionCoding><transactionFormType>4</transactionFormType><transactionCode>` + code + `</transactionCode></transactionCoding>
      <transactionAmounts>
        <transactionShares><value>` + shares + `</value></transactionShares>` + priceTag + `
        <transactionAcquiredDisposedCode><value>` + side + `</value></transactionAcquiredDisposedCode>
      </transactionAmounts>
      <postTransactionAmounts><sharesOwnedFollowingTransaction><value>` + after + `</value></sharesOwnedFollowingTransaction></postTransactionAmounts>
    </nonDerivativeTransaction>`
}

// dartOfficerDocument is a 임원ㆍ주요주주 report in DART's XML shape: a two-row header with spans and
// TE/TU cells, a bond row, a total row and an unknown entity.
func dartOfficerDocument(d func(int) string) string {
	dot := func(days int) string { return strings.ReplaceAll(d(days), "-", ".") }
	return `<?xml version="1.0" encoding="utf-8"?>
<DOCUMENT><BODY>
<P>보고자 : 한가람&cr;</P>
<TABLE BORDER="1"><TBODY><TR><TD>보고구분</TD><TD>변동</TD></TR></TBODY></TABLE>
<P>다. 세부변동내역</P>
<TABLE BORDER="1">
<THEAD>
<TR><TH ROWSPAN="2">보고사유</TH><TH ROWSPAN="2">변동일*</TH><TH ROWSPAN="2">특정증권등의<BR/>종류</TH><TH COLSPAN="3">소 유 주 식 수 (주)</TH><TH ROWSPAN="2">취득/처분<BR/>단가(원)**</TH><TH ROWSPAN="2">비 고</TH></TR>
<TR><TH>변동전</TH><TH>증감</TH><TH>변동후</TH></TR>
</THEAD>
<TBODY>
<TR><TE>장내매수(+)</TE><TU AUNIT="DATE">` + dot(-30) + `</TU><TE>보통주</TE><TE>1,000</TE><TE>500</TE><TE>1,500</TE><TE>71,200</TE><TE>-</TE></TR>
<TR><TE>장내매도(-)</TE><TU AUNIT="DATE">` + dot(-25) + `</TU><TE>보통주</TE><TE>1,500</TE><TE>-300</TE><TE>1,200</TE><TE><P>73,000</P></TE><TE>-</TE></TR>
<TR><TE>전환사채취득(+)</TE><TU AUNIT="DATE">` + dot(-24) + `</TU><TE>전환사채권</TE><TE>-</TE><TE>100</TE><TE>100</TE><TE>50,000</TE><TE>-</TE></TR>
<TR><TE COLSPAN="3">합 계</TE><TE>1,000</TE><TE>200</TE><TE>1,200</TE><TE>-</TE><TE>-</TE></TR>
</TBODY>
</TABLE>
</BODY></DOCUMENT>`
}

// dartHolderDocument is a 대량보유 report whose rows name the holder, with Korean dates and a price
// column two wide.
func dartHolderDocument(d func(int) string) string {
	kor := func(days int) string {
		t, _ := time.Parse("2006-01-02", d(days))
		return t.Format("2006년 01월 02일")
	}
	return `<?xml version="1.0" encoding="utf-8"?>
<DOCUMENT><BODY><TABLE>
<TR><TH ROWSPAN="2">성명(명칭)</TH><TH ROWSPAN="2">생년월일 또는<BR/>사업자등록번호 등</TH><TH ROWSPAN="2">변동일*</TH><TH ROWSPAN="2">취득/처분<BR/>방법</TH><TH ROWSPAN="2">주식등의<BR/>종류</TH><TH COLSPAN="3">변동 내역</TH><TH ROWSPAN="2" COLSPAN="2">취득/처분<BR/>단가**</TH><TH ROWSPAN="2">비 고</TH></TR>
<TR><TH>변동전</TH><TH>증감</TH><TH>변동후</TH></TR>
<TR><TD>누리자산운용</TD><TD>000-00-00000</TD><TD>` + kor(-40) + `</TD><TD>장내매도(-)</TD><TD>의결권있는 주식</TD><TD>501,067</TD><TD>-1,478</TD><TD>499,589</TD><TD>21,350</TD><TD>-</TD><TD>-</TD></TR>
<TR><TD>누리자산운용</TD><TD>000-00-00000</TD><TD>` + kor(-200) + `</TD><TD>장내매수(+)</TD><TD>의결권있는 주식</TD><TD>499,589</TD><TD>2,000</TD><TD>501,589</TD><TD>20,000</TD><TD>-</TD><TD>-</TD></TR>
<TR><TD>누리자산운용</TD><TD>000-00-00000</TD><TD>` + kor(-380) + `</TD><TD>장내매수(+)</TD><TD>의결권있는 주식</TD><TD>498,589</TD><TD>1,000</TD><TD>499,589</TD><TD>19,000</TD><TD>-</TD><TD>-</TD></TR>
</TABLE></BODY></DOCUMENT>`
}

func newFakeInsiderUpstreams(t *testing.T, now time.Time) *fakeInsiderUpstreams {
	f := &fakeInsiderUpstreams{calls: map[string]int{}}
	kr := marketToday("005930", now)
	us := marketToday("AAPL", now)
	krDay := func(days int) string { return addDate(kr, days) }
	usDay := func(days int) string { return addDate(us, days) }
	corpZip := dartCorpZip(t)
	officerZip := zipOf(t, "20261101000100.xml", dartOfficerDocument(krDay))
	holderZip := zipOf(t, "20261101000300.xml", dartHolderDocument(krDay))
	// A new officer's first report: holdings, not a trade.
	newOfficerZip := zipOf(t, "20261101000400.xml", `<DOCUMENT><TABLE>
<TR><TH>보고사유</TH><TH>변동일*</TH><TH>종류</TH><TH>변동전</TH><TH>증감</TH><TH>변동후</TH><TH>단가</TH></TR>
<TR><TD>신규선임(+)</TD><TD>`+strings.ReplaceAll(krDay(-10), "-", ".")+`</TD><TD>보통주</TD><TD>-</TD><TD>277</TD><TD>277</TD><TD>-</TD></TR>
</TABLE></DOCUMENT>`)
	ceo := `<isDirector>1</isDirector><isOfficer>true</isOfficer><isTenPercentOwner>0</isTenPercentOwner><isOther>0</isOther>
		<officerTitle>Chief Executive Officer</officerTitle>`
	director := `<isDirector>1</isDirector><isOfficer>0</isOfficer>`
	sale := form4Fixture("1", "Sample  Alex", ceo,
		form4Transaction(usDay(-10), "M", "2000", "0", "A", "52000")+
			form4Transaction(usDay(-10), "S", "1,000", "190.25", "D", "51000")+
			form4Transaction(usDay(-10)+"-05:00", "F", "800", "191", "D", "50200"))
	buy := form4Fixture("0", "Example Casey", director, form4Transaction(usDay(-50), "P", "300", "", "A", "1300"))
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		f.mu.Lock()
		f.calls[r.URL.Path]++
		docStatus := f.docStatus
		f.mu.Unlock()
		if r.Method != http.MethodGet {
			t.Errorf("%s %s: only reads are allowed", r.Method, r.URL.Path)
		}
		if strings.HasPrefix(r.URL.Path, "/api/") && q.Get("crtfc_key") != "dartkey" {
			t.Errorf("dart key %q", q.Get("crtfc_key"))
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") && r.Header.Get("User-Agent") != "stocks a@example.com" {
			t.Errorf("SEC user agent %q", r.Header.Get("User-Agent"))
		}
		if (r.URL.Path == "/api/elestock.json" || r.URL.Path == "/api/majorstock.json") && q.Get("corp_code") != "00126380" {
			t.Errorf("dart owner list query %v", q)
		}
		switch r.URL.Path {
		case "/api/corpCode.xml":
			w.Write(corpZip)
		case "/api/elestock.json":
			// The fourth report is older than the window.
			fmt.Fprintf(w, `{"status":"000","message":"정상","list":[
				{"rcept_no":"20261101000100","rcept_dt":%q,"repror":"한가람","isu_exctv_rgist_at":"등기임원","isu_exctv_ofcps":"대표이사",
				 "isu_main_shrholdr":"-","sp_stock_lmp_cnt":"1,200","sp_stock_lmp_irds_cnt":"200"},
				{"rcept_no":"20261101000200","rcept_dt":%q,"repror":"서누리","isu_exctv_rgist_at":"비등기임원","isu_exctv_ofcps":"상무",
				 "isu_main_shrholdr":"-","sp_stock_lmp_cnt":"8,000","sp_stock_lmp_irds_cnt":"-2,000"},
				{"rcept_no":"20261101000400","rcept_dt":%q,"repror":"오다온","isu_exctv_ofcps":"전무","isu_main_shrholdr":"-",
				 "sp_stock_lmp_cnt":"277","sp_stock_lmp_irds_cnt":277},
				{"rcept_no":"20241101000900","rcept_dt":%q,"repror":"서누리","isu_exctv_ofcps":"상무","isu_main_shrholdr":"-",
				 "sp_stock_lmp_cnt":"10,000","sp_stock_lmp_irds_cnt":"10,000"}]}`, krDay(-20), krDay(-15), krDay(-8), krDay(-insiderDays-5))
		case "/api/majorstock.json":
			fmt.Fprintf(w, `{"status":"000","message":"정상","list":[
				{"rcept_no":"20261101000300","rcept_dt":%q,"report_tp":"일반","repror":"누리자산운용","stkqy":"499,589","stkqy_irds":"-1,478",
				 "stkrt":"5.01","stkrt_irds":"-0.02","report_resn":"변동"}]}`, ymdCompact(krDay(-35)))
		case "/api/document.xml":
			if docStatus != "" {
				fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><result><status>%s</status><message>x</message></result>`, docStatus)
				return
			}
			switch q.Get("rcept_no") {
			case "20261101000100":
				w.Write(officerZip)
			case "20261101000300":
				w.Write(holderZip)
			case "20261101000400":
				w.Write(newOfficerZip)
			default:
				fmt.Fprint(w, `{"status":"014","message":"파일이 존재하지 않습니다."}`)
			}
		case "/files/company_tickers.json":
			fmt.Fprint(w, `{"0":{"cik_str":320193,"ticker":"AAPL","title":"Demo Corp"}}`)
		case "/submissions/CIK0000320193.json":
			// Two Form 4s in the window, an amendment, one older than the window and a 10-Q.
			fmt.Fprintf(w, `{"filings":{"recent":{
				"form":["4","4/A","10-Q","4","4"],
				"filingDate":[%q,%q,%q,%q,%q],
				"accessionNumber":["0001140361-26-000001","0001140361-26-000002","0000320193-26-000003","0001140361-26-000004","0001140361-25-000005"],
				"primaryDocument":["xslF345X05/form4.xml","xslF345X05/form4a.xml","q3.htm","xslF345X05/wk-form4_1.xml","xslF345X05/old.xml"]}}}`,
				usDay(-8), usDay(-7), usDay(-40), usDay(-48), usDay(-insiderDays-3))
		case "/Archives/edgar/data/320193/000114036126000001/form4.xml":
			fmt.Fprint(w, sale)
		case "/Archives/edgar/data/320193/000114036126000004/wk-form4_1.xml":
			fmt.Fprint(w, buy)
		default:
			t.Errorf("unexpected upstream call %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func insidersTestServer(t *testing.T, f *fakeInsiderUpstreams, dartKey string) (*Server, http.Handler) {
	t.Helper()
	for _, name := range []string{"SEC_BASE_URL", "SEC_DATA_BASE_URL", "DART_BASE_URL"} {
		t.Setenv(name, f.srv.URL)
	}
	t.Setenv("DART_API_KEY", dartKey)
	s, h, _, _ := stocksTestServer(t, true, false)
	s.stocks.dart.gap = 0
	s.insiders.edgar.gap = 0
	return s, h
}

func insiderLine(t StockInsiderTrade) string {
	s := fmt.Sprintf("%s %s %s/%s %q %s %s %g", t.Date, t.Form, t.Name, t.Role, t.Code, t.Side, map[bool]string{true: "open", false: "-"}[t.OpenMarket], t.Shares)
	if t.Price != nil {
		s += fmt.Sprintf(" @%g", *t.Price)
	}
	if t.OwnedAfter != nil {
		s += fmt.Sprintf(" after=%g", *t.OwnedAfter)
	}
	if t.Plan {
		s += " plan"
	}
	return s
}

func insiderLines(list StockInsiderTrades) string {
	var out []string
	for _, t := range list.Trades {
		out = append(out, insiderLine(t))
	}
	return strings.Join(out, "\n")
}

func TestStockInsidersEdgar(t *testing.T) {
	now := time.Now()
	f := newFakeInsiderUpstreams(t, now)
	s, h := insidersTestServer(t, f, "dartkey")
	day := func(days int) string { return addDate(marketToday("AAPL", now), days) }

	// Not on the watchlist: nothing is fetched.
	var list StockInsiderTrades
	getStocksJSON(t, h, "/api/stocks/insiders?symbol=AAPL", &list)
	if list.Tracked || list.Status != "ok" || len(list.Trades) != 0 || list.Currency != "USD" || list.Source != "edgar" {
		t.Fatalf("untracked %+v", list)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["AAPL"]`), http.StatusNoContent)
	getStocksJSON(t, h, "/api/stocks/insiders?symbol=AAPL", &list)
	if !list.Tracked || list.Status != "pending" || list.FetchedAt != nil {
		t.Fatalf("before the first fetch %+v", list)
	}

	if err := s.insiders.fetch(context.Background(), "AAPL", now); err != nil {
		t.Fatal(err)
	}
	getStocksJSON(t, h, "/api/stocks/insiders?symbol=AAPL", &list)
	if list.Status != "ok" || list.Pending != 0 || list.FetchedAt == nil {
		t.Fatalf("after the fetch %+v", list)
	}
	// Newest first; the holding, the derivative row, the amendment and the old filing are left out.
	want := strings.Join([]string{
		day(-10) + ` 4 Sample Alex/Chief Executive Officer · 이사 "M" buy - 2000 @0 after=52000 plan`,
		day(-10) + ` 4 Sample Alex/Chief Executive Officer · 이사 "S" sell open 1000 @190.25 after=51000 plan`,
		day(-10) + ` 4 Sample Alex/Chief Executive Officer · 이사 "F" sell - 800 @191 after=50200 plan`,
		day(-50) + ` 4 Example Casey/이사 "P" buy open 300 after=1300`,
	}, "\n")
	if got := insiderLines(list); got != want {
		t.Fatalf("trades:\n%s\nwant:\n%s", got, want)
	}
	if u := list.Trades[0].URL; u != "https://www.sec.gov/Archives/edgar/data/320193/000114036126000001/xslF345X05/form4.xml" {
		t.Errorf("url %s", u)
	}
	// 90 days: one sale with its value, one buy without a price.
	if got := list.Summaries[0]; got != (InsiderSummary{Days: 90, Buys: 1, Sells: 1, Buyers: 1, Sellers: 1, BoughtShares: 300,
		SoldShares: 1000, SoldValue: 190250, Unpriced: 1}) {
		t.Errorf("90-day summary %+v", got)
	}

	// A second fetch reads no filing again.
	if err := s.insiders.fetch(context.Background(), "AAPL", now); err != nil {
		t.Fatal(err)
	}
	if n := f.count("/Archives/edgar/data/320193/000114036126000001/form4.xml"); n != 1 {
		t.Errorf("form 4 read %d times", n)
	}
	testutil.Expect(t, testutil.Do(h, http.MethodGet, "/api/stocks/insiders?symbol=bad%20sym", ""), http.StatusBadRequest)
}

func TestStockInsidersDart(t *testing.T) {
	now := time.Now()
	f := newFakeInsiderUpstreams(t, now)
	s, h := insidersTestServer(t, f, "dartkey")
	day := func(days int) string { return addDate(marketToday("005930", now), days) }
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["005930"]`), http.StatusNoContent)

	// DART's limit answers the documents: the fetch fails and keeps the filings for the next one.
	f.docStatus = "020"
	if err := s.insiders.fetch(context.Background(), "005930", now); err == nil {
		t.Fatal("a document limit must fail the fetch")
	}
	var list StockInsiderTrades
	getStocksJSON(t, h, "/api/stocks/insiders?symbol=005930", &list)
	if list.Status != "failed" || list.Pending != 4 || len(list.Trades) != 0 {
		t.Fatalf("failed fetch %+v", list)
	}

	f.docStatus = ""
	if err := s.insiders.fetch(context.Background(), "005930", now); err != nil {
		t.Fatal(err)
	}
	getStocksJSON(t, h, "/api/stocks/insiders?symbol=005930", &list)
	if list.Status != "ok" || list.Pending != 0 || list.Currency != "KRW" {
		t.Fatalf("after the fetch %+v", list)
	}
	// The officer's table gives two trades (the bond and total rows are left out), the report without a
	// document its list's net change on the filing date, the 5% holder's table its rows by name (but
	// not the one older than the year).
	want := strings.Join([]string{
		day(-15) + ` elestock 서누리/상무 "" sell - 2000 after=8000`,
		day(-25) + ` elestock 한가람/대표이사 "장내매도" sell open 300 @73000 after=1200`,
		day(-30) + ` elestock 한가람/대표이사 "장내매수" buy open 500 @71200 after=1500`,
		day(-40) + ` majorstock 누리자산운용/5% 이상 보유 "장내매도" sell open 1478 @21350 after=499589`,
		day(-200) + ` majorstock 누리자산운용/5% 이상 보유 "장내매수" buy open 2000 @20000 after=501589`,
	}, "\n")
	if got := insiderLines(list); got != want {
		t.Fatalf("trades:\n%s\nwant:\n%s", got, want)
	}
	if got := list.Summaries[0]; got != (InsiderSummary{Days: 90, Buys: 1, Sells: 2, Buyers: 1, Sellers: 2, BoughtShares: 500,
		SoldShares: 1778, BoughtValue: 500 * 71200, SoldValue: 300*73000 + 1478*21350}) {
		t.Errorf("90-day summary %+v", got)
	}
	if got := list.Summaries[1]; got.Buys != 2 || got.BoughtShares != 2500 || got.Buyers != 2 {
		t.Errorf("365-day summary %+v", got)
	}

	// Without a key the source is unconfigured; nothing is asked.
	t.Setenv("DART_API_KEY", "")
	s.stocks.dart = newDartSource()
	s.insiders = newInsiderService(s)
	s.insiders.autoRefresh = false
	getStocksJSON(t, h, "/api/stocks/insiders?symbol=005930", &list)
	if list.Status != "unconfigured" || len(list.Trades) != 0 {
		t.Fatalf("no key %+v", list)
	}
}

func TestDartTablesExpandSpans(t *testing.T) {
	grid := dartTables([]byte(`<html><body><table>
		<tr><th rowspan="2">a</th><th colspan="2">b</th></tr>
		<tr><td>c<br>d</td><td>e</td></tr>
		<tr><td>f</td><td>g</td><td>h</td></tr>
	</table></body></html>`))
	if len(grid) != 1 {
		t.Fatalf("%d tables", len(grid))
	}
	got := fmt.Sprint(grid[0])
	if want := "[[a b b] [a c d e] [f g h]]"; got != want {
		t.Fatalf("grid %s, want %s", got, want)
	}
}

func TestDartNumbersAndDates(t *testing.T) {
	for in, want := range map[string]string{"-1,478": "-1478", "△1,478": "-1478", "(1,478)": "-1478", "213,569 (210,000)": "213569",
		"1,500": "1500", "-": "nil", "": "nil", "보통주": "nil"} {
		got := "nil"
		if n := dartNumber(in); n != nil {
			got = fmt.Sprint(*n)
		}
		if got != want {
			t.Errorf("dartNumber(%q) = %s, want %s", in, got, want)
		}
	}
	for in, want := range map[string]string{"2026.11.24": "2026-11-24", "2026년 10월 3일": "2026-10-03", "20261124": "2026-11-24",
		"2026-02-30": "", "104-81-26688": "", "합 계": ""} {
		if got := dartDate(in); got != want {
			t.Errorf("dartDate(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDedupeInsiderTrades(t *testing.T) {
	p := new(100.0)
	trades := []StockInsiderTrade{
		{FilingID: "b", Date: "2026-11-02", Side: "sell", Code: "장내매도", Shares: 10, Price: p, Name: "가람 홀딩스"},
		{FilingID: "a", Date: "2026-11-02", Side: "sell", Code: "장내매도", Shares: 10, Price: p, Name: "가람홀딩스"},
		{FilingID: "a", Date: "2026-11-02", Side: "sell", Code: "장내매도", Shares: 20, Price: p, Name: "가람홀딩스"},
	}
	got := dedupeInsiderTrades(trades)
	if len(got) != 2 || got[0].FilingID != "b" || got[1].Shares != 20 {
		t.Fatalf("dedupe %+v", got)
	}
}
