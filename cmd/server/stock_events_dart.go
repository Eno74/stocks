package main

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
	"slices"
	"strings"
	"time"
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

type dartSource struct {
	base, key string
	gap       time.Duration
	corps     map[string]string // stock code -> DART corp_code; collector goroutine only
	corpsAt   time.Time
}

func newDartSource() *dartSource {
	return &dartSource{
		base: envOr("DART_BASE_URL", "https://opendart.fss.or.kr"),
		key:  strings.TrimSpace(os.Getenv("DART_API_KEY")),
		gap:  dartGap,
	}
}

func (d *dartSource) id() string       { return "dart" }
func (d *dartSource) configured() bool { return d.key != "" }

func (d *dartSource) get(ctx context.Context, path string, q url.Values) ([]byte, error) {
	if err := sleepCtx(ctx, d.gap); err != nil {
		return nil, err
	}
	q.Set("crtfc_key", d.key)
	return fetchStockEventBody(ctx, dartClient, d.base+path+"?"+q.Encode(), nil)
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

func (d *dartSource) loadCorpCodes(ctx context.Context, now time.Time) error {
	if d.corps != nil && now.Sub(d.corpsAt) < dartCorpCodeTTL {
		return nil
	}
	data, err := d.get(ctx, "/api/corpCode.xml", url.Values{})
	if err != nil {
		return err
	}
	corps, err := parseDartCorpCodes(data)
	if err != nil {
		return err
	}
	d.corps, d.corpsAt = corps, now
	return nil
}

type dartList struct {
	Status    string `json:"status"`
	TotalPage int    `json:"total_page"`
	List      []struct {
		ReportName string `json:"report_nm"`
		ReceiptDay string `json:"rcept_dt"`
	} `json:"list"`
}

// reports lists the report names and receipt dates (YYYY-MM-DD) of one disclosure type since from.
func (d *dartSource) reports(ctx context.Context, corp, kind string, from, to time.Time) ([][2]string, error) {
	var out [][2]string
	for page := 1; page <= dartMaxPages; page++ {
		data, err := d.get(ctx, "/api/list.json", url.Values{
			"corp_code": {corp}, "bgn_de": {from.Format("20060102")}, "end_de": {to.Format("20060102")},
			"pblntf_ty": {kind}, "page_no": {fmt.Sprint(page)}, "page_count": {"100"},
		})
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
				out = append(out, [2]string{r.ReportName, t.Format(dateLayout)})
			}
		}
		if page >= body.TotalPage {
			break
		}
	}
	return out, nil
}

// dartEarnings projects the next earnings dates from preliminary results, else from periodic reports.
func dartEarnings(symbol string, exchange, periodic [][2]string, today string) []StockEvent {
	pick := func(rows [][2]string, match func(string) bool) []string {
		var dates []string
		for _, r := range rows {
			if !strings.Contains(r[0], "정정") && match(r[0]) {
				dates = append(dates, r[1])
			}
		}
		return dates
	}
	dates := pick(exchange, func(name string) bool { return strings.Contains(name, "(잠정)실적") })
	if len(dates) == 0 {
		dates = pick(periodic, func(name string) bool {
			return strings.HasPrefix(name, "분기보고서") || strings.HasPrefix(name, "반기보고서") || strings.HasPrefix(name, "사업보고서")
		})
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
	to := now.In(seoul)
	from := to.AddDate(0, 0, -370)
	for _, sym := range kr {
		if !c.due(ctx, "dart", sym, dartTTL, now) {
			continue
		}
		if err := d.loadCorpCodes(ctx, now); err != nil {
			return err
		}
		var events []StockEvent
		// ETFs and other funds have no DART corp code.
		if corp, ok := d.corps[sym]; ok {
			exchange, err := d.reports(ctx, corp, "I", from, to)
			var periodic [][2]string
			if err == nil && !slices.ContainsFunc(exchange, func(r [2]string) bool { return strings.Contains(r[0], "(잠정)실적") }) {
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
