package stocks

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"stocks/internal/testutil"
)

// thirteenFRow is one information table row in SEC's shape.
func thirteenFRow(issuer, class, cusip string, value, shares int, putCall string) string {
	pc := ""
	if putCall != "" {
		pc = "<putCall>" + putCall + "</putCall>"
	}
	return fmt.Sprintf(`<infoTable><nameOfIssuer>%s</nameOfIssuer><titleOfClass>%s</titleOfClass><cusip>%s</cusip><value>%d</value>
		<shrsOrPrnAmt><sshPrnamt>%d</sshPrnamt><sshPrnamtType>SH</sshPrnamtType></shrsOrPrnAmt>%s
		<investmentDiscretion>DFND</investmentDiscretion><votingAuthority><Sole>%d</Sole><Shared>0</Shared><None>0</None></votingAuthority>
		</infoTable>`, issuer, class, cusip, value, shares, pc, shares)
}

func thirteenFTable(rows ...string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<informationTable xmlns="http://www.sec.gov/edgar/document/thirteenf/informationtable">` + strings.Join(rows, "") + `</informationTable>`
}

func thirteenFCover(amendmentType string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<edgarSubmission xmlns="http://www.sec.gov/edgar/thirteenffiler"><formData><coverPage>
<reportCalendarOrQuarter>06-30-2026</reportCalendarOrQuarter><isAmendment>true</isAmendment>
<amendmentInfo><amendmentType>` + amendmentType + `</amendmentType></amendmentInfo>
<reportType>13F HOLDINGS REPORT</reportType></coverPage></formData></edgarSubmission>`
}

// fakeThirteenF serves SEC for a made-up manager (CIK 1) with five reported quarters, a restatement, an
// amendment of new holdings and an unreadable report, and a company without 13F reports (CIK 2).
type fakeThirteenF struct {
	srv   *httptest.Server
	mu    sync.Mutex
	calls map[string]int
}

func (f *fakeThirteenF) count(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[path]
}

const thirteenFTestFolder = "/Archives/edgar/data/1/"

func newFakeThirteenF(t *testing.T) *fakeThirteenF {
	f := &fakeThirteenF{calls: map[string]int{}}
	apple := func(value, shares int) string {
		return thirteenFRow("APPLE INC", "COM", "037833100", value, shares, "")
	}
	files := map[string]string{
		// 2026-09-30: Apple in two rows, its put, both Alphabet classes, Bank of America, a cut name.
		"000000000126000005/q3.xml": thirteenFTable(apple(400, 40), apple(200, 20),
			thirteenFRow("ALPHABET INC", "CAP STK CL A", "02079K305", 200, 10, ""),
			thirteenFRow("ALPHABET INC", "CAP STK CL C", "02079K107", 100, 5, ""),
			thirteenFRow("BANK OF AMER CORP", "COM", "060505104", 90, 10, ""),
			thirteenFRow("APPLE INC", "COM", "037833100", 60, 5, "Put"),
			thirteenFRow("JEFFERIES FINANCIAL GROUP IN", "COM", "47233W109", 50, 5, "")),
		"000000000126000004/q2.xml": thirteenFTable(apple(500, 50),
			thirteenFRow("OCCIDENTAL PETE CORP", "COM", "674599105", 300, 30, ""),
			thirteenFRow("BANK OF AMER CORP", "COM", "060505104", 200, 20, "")),
		"000000000126000044/primary_doc.xml": thirteenFCover("NEW HOLDINGS"),
		"000000000126000044/q2a.xml":         thirteenFTable(thirteenFRow("ALPHABET INC", "CAP STK CL A", "02079K305", 100, 5, "")),
		"000000000126000003/q1.xml":          thirteenFTable(apple(450, 45), thirteenFRow("BANK OF AMER CORP", "COM", "060505104", 10, 1, "")),
		"000000000126000033/primary_doc.xml": thirteenFCover("RESTATEMENT"),
		"000000000126000033/q1r.xml":         thirteenFTable(apple(400, 40)),
		"000000000126000002/broken.xml":      `<html>not a table</html>`,
	}
	indexOf := map[string][]string{}
	for name := range files {
		folder, file, _ := strings.Cut(name, "/")
		indexOf[folder] = append(indexOf[folder], file)
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls[r.URL.Path]++
		f.mu.Unlock()
		if r.Method != http.MethodGet {
			t.Errorf("%s %s: only reads are allowed", r.Method, r.URL.Path)
		}
		if r.Header.Get("User-Agent") != "stocks a@example.com" {
			t.Errorf("SEC user agent %q", r.Header.Get("User-Agent"))
		}
		switch p := r.URL.Path; {
		case p == "/files/company_tickers.json":
			fmt.Fprint(w, `{"0":{"cik_str":320193,"ticker":"AAPL","title":"Apple Inc."},
				"1":{"cik_str":1652044,"ticker":"GOOGL","title":"Alphabet Inc."},
				"2":{"cik_str":797468,"ticker":"OXY","title":"OCCIDENTAL PETROLEUM CORP /DE/"},
				"3":{"cik_str":96223,"ticker":"JEF","title":"Jefferies Financial Group Inc."},
				"4":{"cik_str":70858,"ticker":"BAC","title":"BANK OF AMERICA CORP /DE/"},
				"5":{"cik_str":9,"ticker":"APLX","title":"Applex Corp"}}`)
		case p == "/submissions/CIK0000000001.json":
			// Newest first as SEC lists them; a notice and a 10-Q are not reports.
			fmt.Fprint(w, `{"name":"SAMPLE CAPITAL  MANAGEMENT LLC","filings":{"recent":{
				"form":["13F-HR","13F-HR/A","13F-HR","13F-HR/A","13F-NT","13F-HR","13F-HR","10-Q","13F-HR"],
				"reportDate":["2026-09-30","2026-06-30","2026-06-30","2026-03-31","2026-03-31","2026-03-31","2025-12-31","2025-12-31","2025-09-30"],
				"filingDate":["2026-11-14","2026-09-20","2026-08-14","2026-06-01","2026-05-20","2026-05-15","2026-02-14","2026-02-10","2025-11-14"],
				"accessionNumber":["0000000001-26-000005","0000000001-26-000044","0000000001-26-000004","0000000001-26-000033",
					"0000000001-26-000099","0000000001-26-000003","0000000001-26-000002","0000000001-26-000098","0000000001-25-000001"],
				"primaryDocument":["xslForm13F_X02/primary_doc.xml","xslForm13F_X02/primary_doc.xml","xslForm13F_X02/primary_doc.xml",
					"xslForm13F_X02/primary_doc.xml","xslForm13F_X02/primary_doc.xml","xslForm13F_X02/primary_doc.xml",
					"xslForm13F_X02/primary_doc.xml","q.htm","xslForm13F_X02/primary_doc.xml"]}}}`)
		case p == "/submissions/CIK0000000002.json":
			fmt.Fprint(w, `{"name":"PLAIN OPERATING CO","filings":{"recent":{"form":["10-K"],"reportDate":["2025-12-31"],
				"filingDate":["2026-02-20"],"accessionNumber":["0000000002-26-000001"],"primaryDocument":["k.htm"]}}}`)
		case p == "/submissions/CIK0000000003.json":
			http.NotFound(w, r)
		case strings.HasPrefix(p, thirteenFTestFolder) && strings.HasSuffix(p, "/index.json"):
			folder := strings.TrimSuffix(strings.TrimPrefix(p, thirteenFTestFolder), "/index.json")
			items := []string{`{"name":"primary_doc.xml"}`, `{"name":"` + folder + `.txt"}`}
			for _, file := range indexOf[folder] {
				if file != "primary_doc.xml" {
					items = append(items, `{"name":"`+file+`"}`)
				}
			}
			fmt.Fprintf(w, `{"directory":{"item":[%s]}}`, strings.Join(items, ","))
		case strings.HasPrefix(p, thirteenFTestFolder):
			body, ok := files[strings.TrimPrefix(p, thirteenFTestFolder)]
			if !ok {
				t.Errorf("unexpected filing document %s", p)
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, body)
		default:
			t.Errorf("unexpected upstream call %s", p)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func institutionsTestServer(t *testing.T, f *fakeThirteenF, managers string) (*Server, http.Handler) {
	t.Helper()
	t.Setenv("SEC_BASE_URL", f.srv.URL)
	t.Setenv("SEC_DATA_BASE_URL", f.srv.URL)
	t.Setenv(institutionEnv, managers)
	s, h, _, _ := stocksTestServer(t, true, false)
	s.institutions.edgar.gap = 0
	return s, h
}

func weightsText(ws []*float64) string {
	out := make([]string, len(ws))
	for i, w := range ws {
		out[i] = "-"
		if w != nil {
			out[i] = fmt.Sprintf("%.3f", *w)
		}
	}
	return strings.Join(out, " ")
}

func holdingLine(h InstitutionHolding) string {
	s := fmt.Sprintf("%d %s/%s/%s %v %g $%g [%s] %s", h.Rank, h.Issuer, h.Class, h.PutCall, h.Symbols, h.Shares, h.Value,
		weightsText(h.Weights), h.Change)
	if h.PrevShares != nil {
		s += fmt.Sprintf(" from %g", *h.PrevShares)
	}
	return s
}

func TestStockInstitutions(t *testing.T) {
	f := newFakeThirteenF(t)
	s, h := institutionsTestServer(t, f, "1, 0000000002")
	testutil.Expect(t, testutil.Do(h, http.MethodPut, "/api/stocks/watchlist", `["AAPL","GOOGL","OXY","JEF","APLX","005930"]`),
		http.StatusNoContent)

	var list StockInstitutions
	getStocksJSON(t, h, "/api/stocks/institutions", &list)
	if !list.Configured || list.Matched || len(list.Managers) != 2 || list.Managers[0].Status != "pending" ||
		list.Managers[0].Name != "CIK 1" || list.Managers[0].FetchedAt != nil {
		t.Fatalf("before the first fetch %+v", list)
	}

	now := time.Now()
	if err := s.institutions.refresh(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	getStocksJSON(t, h, "/api/stocks/institutions", &list)
	m := list.Managers[0]
	if !list.Matched || m.Status != "ok" || m.Name != "SAMPLE CAPITAL MANAGEMENT LLC" || m.Pending != 0 || m.FetchedAt == nil {
		t.Fatalf("after the fetch %+v", m)
	}
	if other := list.Managers[1]; other.CIK != 2 || other.Status != "nofilings" || len(other.Quarters) != 0 {
		t.Errorf("manager without reports %+v", other)
	}
	// The oldest quarter is past the four kept; 2025-12-31 could not be read, so three quarters show.
	var quarters []string
	for _, q := range m.Quarters {
		amended := "-"
		if q.AmendedAt != nil {
			amended = *q.AmendedAt
		}
		quarters = append(quarters, fmt.Sprintf("%s %s %s $%g %d", q.Period, q.Filed, amended, q.Value, q.Positions))
	}
	if got, want := strings.Join(quarters, "\n"), strings.Join([]string{
		"2026-09-30 2026-11-14 - $1100 6",
		"2026-06-30 2026-08-14 2026-09-20 $1100 4",
		"2026-03-31 2026-05-15 2026-06-01 $400 1",
	}, "\n"); got != want {
		t.Fatalf("quarters:\n%s\nwant:\n%s", got, want)
	}
	if u := m.Quarters[0].URL; u != "https://www.sec.gov/Archives/edgar/data/1/000000000126000005/0000000001-26-000005-index.htm" {
		t.Errorf("url %s", u)
	}
	if m.NextPeriod == nil || *m.NextPeriod != "2026-12-31" || m.NextDue == nil || *m.NextDue != "2027-02-14" {
		t.Errorf("next report %v %v", m.NextPeriod, m.NextDue)
	}
	var lines []string
	for _, h := range m.Holdings {
		lines = append(lines, holdingLine(h))
	}
	if got, want := strings.Join(lines, "\n"), strings.Join([]string{
		"1 APPLE INC/COM/ [AAPL] 60 $600 [0.545 0.455 1.000] added from 50",
		"2 ALPHABET INC/CAP STK CL A/ [GOOGL] 10 $200 [0.182 0.091 -] added from 5",
		"3 ALPHABET INC/CAP STK CL C/ [GOOGL] 5 $100 [0.091 - -] new",
		"4 BANK OF AMER CORP/COM/ [] 10 $90 [0.082 0.182 -] reduced from 20",
		"5 APPLE INC/COM/put [AAPL] 5 $60 [0.055 - -] new",
		"6 JEFFERIES FINANCIAL GROUP IN/COM/ [JEF] 5 $50 [0.045 - -] new",
	}, "\n"); got != want {
		t.Fatalf("holdings:\n%s\nwant:\n%s", got, want)
	}
	if len(m.Exited) != 1 || holdingLine(m.Exited[0]) != "0 OCCIDENTAL PETE CORP/COM/ [OXY] 0 $0 [- 0.273 -] exited from 30" {
		t.Fatalf("exited %+v", m.Exited)
	}

	// A second refresh is not due; a forced one reads no filing again.
	if err := s.institutions.refresh(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if n := f.count("/submissions/CIK0000000001.json"); n != 1 {
		t.Errorf("submissions read %d times before the TTL", n)
	}
	if err := s.institutions.refresh(context.Background(), now.Add(institutionTTL)); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"000000000126000005/q3.xml", "000000000126000002/broken.xml", "000000000126000044/primary_doc.xml"} {
		if n := f.count(thirteenFTestFolder + p); n != 1 {
			t.Errorf("%s read %d times", p, n)
		}
	}
	if n := f.count(thirteenFTestFolder + "000000000125000001/index.json"); n != 0 {
		t.Errorf("the fifth quarter was read")
	}
	if n := f.count(thirteenFTestFolder + "000000000126000005/primary_doc.xml"); n != 0 {
		t.Errorf("an original report's cover page was read")
	}

	// A manager no longer followed is dropped with its filings.
	t.Setenv(institutionEnv, "2")
	s.institutions = newInstitutionService(s)
	s.institutions.autoRefresh = false
	if err := s.institutions.refresh(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM stock_13f_holdings`).Scan(&left); err != nil || left != 0 {
		t.Errorf("holdings left %d (%v)", left, err)
	}

	// Set but empty turns the holdings off.
	t.Setenv(institutionEnv, "")
	s.institutions = newInstitutionService(s)
	getStocksJSON(t, h, "/api/stocks/institutions", &list)
	if list.Configured || len(list.Managers) != 0 {
		t.Fatalf("off %+v", list)
	}
}

func TestStockInstitutionsFailedFetch(t *testing.T) {
	f := newFakeThirteenF(t)
	s, h := institutionsTestServer(t, f, "3")
	if err := s.institutions.refresh(context.Background(), time.Now()); err == nil {
		t.Fatal("a missing manager must fail the fetch")
	}
	var list StockInstitutions
	getStocksJSON(t, h, "/api/stocks/institutions", &list)
	if len(list.Managers) != 1 || list.Managers[0].Status != "failed" {
		t.Fatalf("failed %+v", list)
	}
}

func TestInstitutionManagers(t *testing.T) {
	t.Setenv(institutionEnv, "") // restored after the test
	if err := os.Unsetenv(institutionEnv); err != nil {
		t.Fatal(err)
	}
	if got := institutionManagers(); !slices.Equal(got, []int{berkshireCIK}) {
		t.Errorf("unset: %v", got)
	}
	for in, want := range map[string][]int{
		"":                          nil,
		" ":                         nil,
		"0001067983":                {1067983},
		"102909, 1350694 x 102909,": {102909, 1350694},
		"-5,0,1":                    {1},
		"1 2 3 4 5 6 7 8 9 10 11":   {1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
	} {
		t.Setenv(institutionEnv, in)
		if got := institutionManagers(); !slices.Equal(got, want) {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
}

func TestMatchIssuers(t *testing.T) {
	titles := map[string]string{
		"AAPL": "Apple Inc.", "APLX": "Applied Inc", "BAC": "BANK OF AMERICA CORP /DE/", "OXY": "OCCIDENTAL PETROLEUM CORP /DE/",
		"SIRI": "SIRIUS XM HOLDINGS INC.", "JEF": "Jefferies Financial Group Inc.", "DPZ": "DOMINO'S PIZZA, INC.",
		"BRK-B": "BERKSHIRE HATHAWAY INC", "TSM": "TAIWAN SEMICONDUCTOR MANUFACTURING CO LTD", "KO": "COCA COLA CO",
		"VRSN": "VERISIGN INC/CA",
	}
	issuers := []string{"APPLE INC", "APPLIED INC", "BANK OF AMER CORP", "OCCIDENTAL PETE CORP", "SIRIUSXM HOLDINGS INC",
		"JEFFERIES FINANCIAL GROUP IN", "DOMINOS PIZZA INC", "BERKSHIRE HATHAWAY INC DEL", "TAIWAN SEMICONDUCTOR MFG LTD",
		"COCA-COLA CO", "COCA COLA FEMSA SAB DE CV", "VERISIGN INC"}
	got := matchIssuers(issuers, []string{"AAPL", "APLX", "BAC", "OXY", "SIRI", "JEF", "DPZ", "BRK.B", "TSM", "KO", "VRSN", "MSFT"},
		titles)
	want := map[string][]string{
		"APPLE INC": {"AAPL"}, "APPLIED INC": {"APLX"}, "BANK OF AMER CORP": {"BAC"}, "OCCIDENTAL PETE CORP": {"OXY"},
		"SIRIUSXM HOLDINGS INC": {"SIRI"}, "JEFFERIES FINANCIAL GROUP IN": {"JEF"}, "DOMINOS PIZZA INC": {"DPZ"},
		"BERKSHIRE HATHAWAY INC DEL": {"BRK.B"}, "TAIWAN SEMICONDUCTOR MFG LTD": {"TSM"}, "COCA-COLA CO": {"KO"},
		"VERISIGN INC": {"VRSN"},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("matches\n%v\nwant\n%v", got, want)
	}
}

func TestParseThirteenFTable(t *testing.T) {
	// A prefixed namespace, and values in thousands before 2023.
	data := `<ns1:informationTable xmlns:ns1="http://www.sec.gov/edgar/document/thirteenf/informationtable">
		<ns1:infoTable><ns1:nameOfIssuer>SAMPLE  CORP</ns1:nameOfIssuer><ns1:titleOfClass>COM</ns1:titleOfClass>
		<ns1:cusip>000000aa0</ns1:cusip><ns1:value>1,234</ns1:value>
		<ns1:shrsOrPrnAmt><ns1:sshPrnamt>500</ns1:sshPrnamt><ns1:sshPrnamtType>PRN</ns1:sshPrnamtType></ns1:shrsOrPrnAmt>
		</ns1:infoTable></ns1:informationTable>`
	got, ok := parseThirteenFTable([]byte(data), "2022-11-14")
	if !ok || len(got) != 1 || got[0] != (thirteenFHolding{cusip: "000000AA0", issuer: "SAMPLE CORP", class: "COM", shareType: "PRN",
		value: 1_234_000, shares: 500}) {
		t.Fatalf("%v %+v", ok, got)
	}
	if _, ok := parseThirteenFTable([]byte(thirteenFCover("NEW HOLDINGS")), "2026-01-01"); ok {
		t.Error("a cover page read as a table")
	}
}

func TestNextThirteenF(t *testing.T) {
	for period, want := range map[string]string{
		"2026-03-31": "2026-06-30 2026-08-14", "2026-06-30": "2026-09-30 2026-11-14", "2026-09-30": "2026-12-31 2027-02-14",
		"2026-12-31": "2027-03-31 2027-05-15",
	} {
		next, due, ok := nextThirteenF(period)
		if got := next + " " + due; !ok || got != want {
			t.Errorf("%s: %s, want %s", period, got, want)
		}
	}
}
