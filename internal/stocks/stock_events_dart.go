package stocks

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"stocks/internal/shared"
)

// OpenDART (free key DART_API_KEY): domestic earnings dates estimated from the last year's
// preliminary results disclosures ("영업(잠정)실적(공정공시)"), or from periodic reports (분기·반기·사업
// 보고서) for companies that publish no preliminary results. Korean companies rarely announce the date
// ahead, so every DART date is an estimate. The key travels in the query string and is never logged;
// the log keeps DART's status code only.

const (
	dartTTL         = 24 * time.Hour
	dartCorpCodeTTL = 7 * 24 * time.Hour
	dartGap         = 100 * time.Millisecond
	dartMaxPages    = 5
)

// dartClient is stockEventsClient with RSA key exchange allowed. opendart.fss.or.kr offers only
// TLS 1.2 with RSA key exchange (TLS_RSA_WITH_AES_*_GCM_*, checked 2026-11), which Go stopped enabling
// by default in 1.22, so the default client fails the handshake. Only this host gets the wider list;
// certificates are still verified against the system roots.
var dartClient = &http.Client{
	Timeout:       stockEventsClient.Timeout,
	CheckRedirect: stockEventsClient.CheckRedirect,
	Transport:     dartTransport(nil),
}

// dartTransport is the default transport with the secure TLS 1.2 suites plus the two RSA-kex GCM
// suites DART needs. roots nil uses the system roots (tests pass their own).
func dartTransport(roots *x509.CertPool) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	var suites []uint16
	for _, s := range tls.CipherSuites() {
		suites = append(suites, s.ID)
	}
	suites = append(suites, tls.TLS_RSA_WITH_AES_128_GCM_SHA256, tls.TLS_RSA_WITH_AES_256_GCM_SHA384)
	t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, CipherSuites: suites, RootCAs: roots}
	return t
}

// dartSource is the one OpenDART client of the server (stocksService.dart), shared by the event
// collector (earnings dates) and the fundamentals collector (business reports): one key, one quota.
// Requests go one at a time, gap apart, and the corp-code table is downloaded once for both.
type dartSource struct {
	base, key string
	gap       time.Duration // between the end of one request and the start of the next; tests set 0

	slot     chan struct{} // holds the one request in flight
	lastCall time.Time     // end of the previous request; guarded by slot

	corpsMu sync.Mutex        // guards corps and corpsAt; held while the table downloads
	corps   map[string]string // stock code -> DART corp_code
	corpsAt time.Time
}

func newDartSource() *dartSource {
	return &dartSource{
		base: shared.EnvOr("DART_BASE_URL", "https://opendart.fss.or.kr"),
		key:  strings.TrimSpace(os.Getenv("DART_API_KEY")),
		gap:  dartGap,
		slot: make(chan struct{}, 1),
	}
}

func (d *dartSource) id() string       { return "dart" }
func (d *dartSource) configured() bool { return d.key != "" }

// get sends one request once no other is in flight and gap has passed since the previous one.
func (d *dartSource) get(ctx context.Context, path string, q url.Values) ([]byte, error) {
	select {
	case d.slot <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-d.slot }()
	if err := shared.Sleep(ctx, time.Until(d.lastCall.Add(d.gap))); err != nil {
		return nil, err
	}
	q.Set("crtfc_key", d.key)
	data, err := fetchStockEventBody(ctx, dartClient, d.base+path+"?"+q.Encode(), nil)
	d.lastCall = time.Now()
	return data, err
}

// parseDartCorpCodes reads the CORPCODE.xml of the corpCode.xml zip: listed companies only.
func parseDartCorpCodes(data []byte) (map[string]string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(zr.File) == 0 {
		// DART answers errors (bad key, limit) with a small XML or JSON body instead of the zip.
		return nil, fmt.Errorf("%w: corp codes not a zip", errStockEventUpstream)
	}
	f, err := zr.File[0].Open()
	if err != nil {
		return nil, fmt.Errorf("%w: corp codes zip", errStockEventUpstream)
	}
	defer f.Close()
	dec := xml.NewDecoder(io.LimitReader(f, stockEventBodyLimit*4))
	out := map[string]string{}
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: corp codes xml", errStockEventUpstream)
		}
		start, ok := tok.(xml.StartElement)
		if !ok || start.Name.Local != "list" {
			continue
		}
		var row struct {
			CorpCode  string `xml:"corp_code"`
			StockCode string `xml:"stock_code"`
		}
		if err := dec.DecodeElement(&row, &start); err != nil {
			return nil, fmt.Errorf("%w: corp codes xml", errStockEventUpstream)
		}
		if code := strings.TrimSpace(row.StockCode); code != "" {
			out[code] = strings.TrimSpace(row.CorpCode)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: no listed corp codes", errStockEventUpstream)
	}
	return out, nil
}

// corpCode is the DART corp_code of a listed stock code; ok false: DART lists no company under it
// (funds, preferred shares). The table is downloaded when missing or dartCorpCodeTTL old.
func (d *dartSource) corpCode(ctx context.Context, symbol string, now time.Time) (string, bool, error) {
	d.corpsMu.Lock()
	defer d.corpsMu.Unlock()
	if d.corps == nil || now.Sub(d.corpsAt) >= dartCorpCodeTTL {
		data, err := d.get(ctx, "/api/corpCode.xml", url.Values{})
		if err != nil {
			return "", false, err
		}
		corps, err := parseDartCorpCodes(data)
		if err != nil {
			return "", false, err
		}
		d.corps, d.corpsAt = corps, now
	}
	corp, ok := d.corps[symbol]
	return corp, ok, nil
}

type dartList struct {
	Status    string `json:"status"`
	TotalPage int    `json:"total_page"`
	List      []struct {
		ReportName string `json:"report_nm"`
		ReceiptDay string `json:"rcept_dt"`
		ReceiptNo  string `json:"rcept_no"`
	} `json:"list"`
}

// dartFiling is one disclosure of a DART list: report name, receipt date (YYYY-MM-DD) and receipt
// number (rcept_no, the key of its viewer page).
type dartFiling struct{ name, date, receipt string }

// reports lists the disclosures of one disclosure type since from, newest first; kind "" lists
// every type.
func (d *dartSource) reports(ctx context.Context, corp, kind string, from, to time.Time) ([]dartFiling, error) {
	var out []dartFiling
	for page := 1; page <= dartMaxPages; page++ {
		q := url.Values{
			"corp_code": {corp}, "bgn_de": {from.Format("20060102")}, "end_de": {to.Format("20060102")},
			"page_no": {fmt.Sprint(page)}, "page_count": {"100"},
		}
		if kind != "" {
			q.Set("pblntf_ty", kind)
		}
		data, err := d.get(ctx, "/api/list.json", q)
		if err != nil {
			return nil, err
		}
		var body dartList
		if json.Unmarshal(data, &body) != nil {
			return nil, fmt.Errorf("%w: malformed list", errStockEventUpstream)
		}
		switch body.Status {
		case "013": // no disclosures in the range
			return out, nil
		case "000":
		default:
			return nil, fmt.Errorf("%w: status %s", errStockEventUpstream, body.Status)
		}
		for _, r := range body.List {
			if t, err := time.Parse("20060102", r.ReceiptDay); err == nil {
				out = append(out, dartFiling{r.ReportName, t.Format(shared.DateLayout), strings.TrimSpace(r.ReceiptNo)})
			}
		}
		if page >= body.TotalPage {
			break
		}
	}
	return out, nil
}

// dartQuarter is the fiscal quarter a results filing reports: the last calendar quarter end before
// the filing date (preliminary results come days after it, periodic reports within 90 days).
func dartQuarter(date string) string {
	t, err := time.Parse(shared.DateLayout, date)
	if err != nil {
		return ""
	}
	q := (int(t.Month()) - 1) / 3 // quarter of the filing; the reported one is the previous
	end := time.Date(t.Year(), time.Month(q*3+1), 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
	return end.Format(shared.DateLayout)
}

// dartReleaseDates picks one earnings date per fiscal quarter (keyed by quarter end). A quarter's date
// is its earliest preliminary results filing (first publication; companies like Samsung file one again
// with the final results), or its periodic report when the company filed no preliminary results for it.
func dartReleaseDates(exchange, periodic []dartFiling) map[string]string {
	first := map[string]string{}    // quarter end -> earliest preliminary results date
	fallback := map[string]string{} // quarter end -> periodic report date
	keep := func(m map[string]string, date string) {
		if q := dartQuarter(date); q != "" && (m[q] == "" || date < m[q]) {
			m[q] = date
		}
	}
	for _, r := range exchange {
		if !strings.Contains(r.name, "정정") && strings.Contains(r.name, "(잠정)실적") {
			keep(first, r.date)
		}
	}
	for _, r := range periodic {
		name := r.name
		if !strings.Contains(name, "정정") && (strings.HasPrefix(name, "분기보고서") ||
			strings.HasPrefix(name, "반기보고서") || strings.HasPrefix(name, "사업보고서")) {
			keep(fallback, r.date)
		}
	}
	for q, date := range fallback {
		if _, ok := first[q]; !ok {
			first[q] = date
		}
	}
	return first
}

// dartEarnings projects one earnings date per fiscal quarter of dartReleaseDates.
func dartEarnings(symbol string, exchange, periodic []dartFiling, today string) []StockEvent {
	first := dartReleaseDates(exchange, periodic)
	dates := make([]string, 0, len(first))
	for _, date := range first {
		dates = append(dates, date)
	}
	_, next := projectReports(dates, today)
	out := make([]StockEvent, len(next))
	for i, date := range next {
		out[i] = StockEvent{Symbol: symbol, Kind: "earnings", Date: date, Estimated: true, Source: "dart"}
	}
	return out
}

func (d *dartSource) refresh(ctx context.Context, c *eventCollector, kr, _ []string, now time.Time) error {
	fetched, failed := 0, 0
	defer func() {
		if fetched+failed > 0 {
			log.Printf("stock events dart: %d symbols fetched, %d failed", fetched, failed)
		}
	}()
	to := now.In(shared.Seoul)
	from := to.AddDate(0, 0, -370)
	for _, sym := range kr {
		if !c.due(ctx, "dart", sym, dartTTL, now) {
			continue
		}
		corp, ok, err := d.corpCode(ctx, sym, now)
		if err != nil {
			return err
		}
		var events []StockEvent
		// ETFs and other funds have no DART corp code.
		if ok {
			exchange, err := d.reports(ctx, corp, "I", from, to)
			var periodic []dartFiling
			if err == nil {
				// Periodic reports fill quarters without preliminary results.
				periodic, err = d.reports(ctx, corp, "A", from, to)
			}
			if err != nil {
				c.fail("dart", sym, now)
				failed++
				log.Printf("stock events dart: %v", err)
				continue
			}
			events = dartEarnings(sym, exchange, periodic, marketToday(sym, now))
		}
		if err := c.save(ctx, "dart", sym, events, now); err != nil {
			return err
		}
		fetched++
	}
	return nil
}
