package stocks

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
)

// SEC Form 13F for the institutional holdings: a manager's submissions index lists its 13F-HR reports
// and amendments (13F-HR/A) with the quarter each one reports (reportDate); the filing folder's
// index.json names the information table, an XML file beside the primary document. An amendment's
// primary document tells whether it restates the report or adds holdings to it (the positions a
// manager kept confidential for a while). 13F-NT notices hold no positions and are not listed.

// errThirteenFUnreadable marks a filing whose information table could not be found or parsed: it is
// stored without positions instead of being asked again on every fetch.
var errThirteenFUnreadable = errors.New("13f filing unreadable")

// thirteenFFiling is one 13F-HR or 13F-HR/A of a manager.
type thirteenFFiling struct {
	accession, form, period, filed string
	doc                            string // primary document, raw XML (no XSL folder)
	url                            string // the filing index on sec.gov
}

// thirteenFHolding is one position of a filing: the rows of the same security (CUSIP) and option side
// summed, as a manager splits one position among the managers it reports for.
type thirteenFHolding struct {
	cusip, putCall, issuer, class, shareType string
	value, shares                            float64 // value in dollars
}

type thirteenFSubmissions struct {
	Name string `json:"name"`
	edgarSubmissions
}

// thirteenFFilings lists the manager's 13F-HR and 13F-HR/A filings and its name.
func (e *edgarSource) thirteenFFilings(ctx context.Context, cik int) (string, []thirteenFFiling, error) {
	var sub thirteenFSubmissions
	if err := e.get(ctx, fmt.Sprintf("%s/submissions/CIK%010d.json", e.data, cik), &sub); err != nil {
		return "", nil, err
	}
	r := sub.Filings.Recent
	at := func(list []string, i int) string {
		if i < len(list) {
			return strings.TrimSpace(list[i])
		}
		return ""
	}
	var out []thirteenFFiling
	for i, form := range r.Form {
		f := thirteenFFiling{accession: at(r.Accession, i), form: form, period: at(r.ReportDate, i), filed: at(r.FilingDate, i),
			doc: edgarRawXML(at(r.Document, i)), url: thirteenFURL(cik, at(r.Accession, i))}
		if (form != "13F-HR" && form != "13F-HR/A") || f.accession == "" || len(f.period) != 10 || len(f.filed) != 10 {
			continue
		}
		out = append(out, f)
	}
	return strings.Join(strings.Fields(sub.Name), " "), out, nil
}

// thirteenFFolder is the filing's folder under base (SEC's www host or its test stand-in).
func thirteenFFolder(base string, cik int, accession string) string {
	return fmt.Sprintf("%s/Archives/edgar/data/%d/%s/", base, cik, strings.ReplaceAll(accession, "-", ""))
}

// thirteenFURL is the filing's index page on sec.gov.
func thirteenFURL(cik int, accession string) string {
	return thirteenFFolder("https://www.sec.gov", cik, accession) + accession + "-index.htm"
}

// thirteenFRead reads one filing: its kind ("original", "restatement", "new" for an amendment that
// adds holdings, "notice" for one that reports none) and its positions.
func (e *edgarSource) thirteenFRead(ctx context.Context, cik int, f thirteenFFiling) (string, []thirteenFHolding, error) {
	folder := thirteenFFolder(e.www, cik, f.accession)
	kind := "original"
	if f.form == "13F-HR/A" {
		if f.doc == "" {
			return "", nil, fmt.Errorf("%w: primary document", errThirteenFUnreadable)
		}
		data, err := e.body(ctx, folder+f.doc)
		if err != nil {
			return "", nil, err
		}
		if kind, err = thirteenFAmendment(data); err != nil {
			return "", nil, err
		}
		if kind == "notice" {
			return kind, nil, nil
		}
	}
	var index struct {
		Directory struct {
			Item []struct {
				Name string `json:"name"`
			} `json:"item"`
		} `json:"directory"`
	}
	if err := e.get(ctx, folder+"index.json", &index); err != nil {
		return "", nil, err
	}
	// The information table is the XML file that is not the primary document; its name varies.
	for _, it := range index.Directory.Item {
		name := path.Base(it.Name)
		if !strings.HasSuffix(strings.ToLower(name), ".xml") || name == path.Base(f.doc) || name == "primary_doc.xml" {
			continue
		}
		data, err := e.body(ctx, folder+name)
		if err != nil {
			return "", nil, err
		}
		if holdings, ok := parseThirteenFTable(data, f.filed); ok {
			return kind, holdings, nil
		}
	}
	return "", nil, fmt.Errorf("%w: information table", errThirteenFUnreadable)
}

// thirteenFAmendment reads an amendment's cover page: "new" adds holdings to the report, "notice"
// reports none, anything else restates it.
func thirteenFAmendment(data []byte) (string, error) {
	var doc struct {
		XMLName       xml.Name `xml:"edgarSubmission"`
		ReportType    string   `xml:"formData>coverPage>reportType"`
		AmendmentType string   `xml:"formData>coverPage>amendmentInfo>amendmentType"`
	}
	if err := xml.Unmarshal(data, &doc); err != nil {
		return "", fmt.Errorf("%w: cover page", errThirteenFUnreadable)
	}
	switch {
	case strings.Contains(strings.ToUpper(doc.ReportType), "NOTICE"):
		return "notice", nil
	case strings.EqualFold(strings.TrimSpace(doc.AmendmentType), "NEW HOLDINGS"):
		return "new", nil
	}
	return "restatement", nil
}

// thirteenFDollars: filings from this date report values in dollars, earlier ones in thousands.
const thirteenFDollars = "2023-01-03"

// parseThirteenFTable reads an information table; ok false when data is not one. Rows of the same
// CUSIP and option side are summed, in the order they first appear.
func parseThirteenFTable(data []byte, filed string) ([]thirteenFHolding, bool) {
	var doc struct {
		XMLName xml.Name `xml:"informationTable"`
		Rows    []struct {
			Issuer  string `xml:"nameOfIssuer"`
			Class   string `xml:"titleOfClass"`
			CUSIP   string `xml:"cusip"`
			Value   string `xml:"value"`
			Amount  string `xml:"shrsOrPrnAmt>sshPrnamt"`
			Type    string `xml:"shrsOrPrnAmt>sshPrnamtType"`
			PutCall string `xml:"putCall"`
		} `xml:"infoTable"`
	}
	if xml.Unmarshal(data, &doc) != nil {
		return nil, false
	}
	scale := 1.0
	if filed < thirteenFDollars {
		scale = 1000
	}
	number := func(v string) (float64, bool) {
		f, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(v), ",", ""), 64)
		return f, err == nil && f >= 0
	}
	out := []thirteenFHolding{}
	at := map[string]int{}
	for _, r := range doc.Rows {
		cusip := strings.ToUpper(strings.TrimSpace(r.CUSIP))
		value, okValue := number(r.Value)
		shares, okShares := number(r.Amount)
		if cusip == "" || !okValue || !okShares {
			continue
		}
		putCall := strings.ToLower(strings.TrimSpace(r.PutCall))
		if putCall != "put" && putCall != "call" {
			putCall = ""
		}
		key := cusip + "|" + putCall
		if i, ok := at[key]; ok {
			out[i].value += value * scale
			out[i].shares += shares
			continue
		}
		shareType := "SH"
		if strings.EqualFold(strings.TrimSpace(r.Type), "PRN") {
			shareType = "PRN"
		}
		at[key] = len(out)
		out = append(out, thirteenFHolding{
			cusip: cusip, putCall: putCall, issuer: strings.Join(strings.Fields(r.Issuer), " "),
			class: strings.Join(strings.Fields(r.Class), " "), shareType: shareType, value: value * scale, shares: shares,
		})
	}
	return out, true
}

// A 13F names the issuer as SEC's list of 13(f) securities does: upper case, abbreviated ("BANK OF AMER
// CORP", "OCCIDENTAL PETE CORP") and cut at 28 characters ("JEFFERIES FINANCIAL GROUP IN"). It has no
// ticker, so a watchlist symbol is matched by comparing the name with the company name SEC lists under
// the ticker (company_tickers.json): same words once the legal-form words are dropped, a word of one
// being the other's abbreviation, or the same letters once the spaces are dropped ("SIRIUSXM").

// issuerNoise are the words a company name is compared without.
var issuerNoise = map[string]bool{
	"INC": true, "INCORPORATED": true, "CORP": true, "CORPORATION": true, "CO": true, "COMPANY": true, "LTD": true,
	"LIMITED": true, "PLC": true, "LLC": true, "LP": true, "NV": true, "SA": true, "AG": true, "SE": true, "THE": true,
	"OF": true, "AND": true, "DEL": true, "DE": true, "NEW": true,
}

// issuerWords is name upper-cased into words without punctuation and legal-form words; a last word
// that is the start of one ("IN" of a cut "INC") goes too. What follows a slash goes first: SEC appends
// the state of incorporation or the listing to company names ("/DE/", "INC/CA", "/ADR").
func issuerWords(name string) []string {
	name, _, _ = strings.Cut(strings.ToUpper(name), "/")
	name = strings.NewReplacer(".", "", "'", "", "’", "").Replace(name)
	words := strings.FieldsFunc(name, func(r rune) bool { return (r < 'A' || r > 'Z') && (r < '0' || r > '9') })
	out := words[:0]
	for _, w := range words {
		if !issuerNoise[w] {
			out = append(out, w)
		}
	}
	if n := len(out); n > 1 {
		for noise := range issuerNoise {
			if strings.HasPrefix(noise, out[n-1]) {
				out = out[:n-1]
				break
			}
		}
	}
	return out
}

// issuerAbbreviates reports whether short abbreviates long: same first letter, its letters in order
// within long, and no digits.
func issuerAbbreviates(short, long string) bool {
	if len(short) < 2 || len(short) >= len(long) || short[0] != long[0] || strings.ContainsAny(short+long, "0123456789") {
		return false
	}
	i := 0
	for j := 0; j < len(long) && i < len(short); j++ {
		if long[j] == short[i] {
			i++
		}
	}
	return i == len(short)
}

// issuerMatch compares two names' words: 2 the same, 1 the same up to abbreviations after an equal
// first word (the first word names the company: "APPLE" does not abbreviate "APPLEX"), 0 different.
func issuerMatch(a, b []string) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	if strings.Join(a, "") == strings.Join(b, "") {
		return 2
	}
	if len(a) != len(b) || a[0] != b[0] {
		return 0
	}
	for i := range a {
		if a[i] != b[i] && !issuerAbbreviates(a[i], b[i]) && !issuerAbbreviates(b[i], a[i]) {
			return 0
		}
	}
	return 1
}

// matchIssuers maps each issuer name to the symbols it matches: a symbol takes the issuers of its best
// match level (so "APPLE INC" alone, not an abbreviation that happens to fit). titles maps SEC tickers
// ("BRK-B") to company names; a symbol SEC does not list matches nothing.
func matchIssuers(issuers, symbols []string, titles map[string]string) map[string][]string {
	words := make([][]string, len(issuers))
	for i, name := range issuers {
		words[i] = issuerWords(name)
	}
	out := map[string][]string{}
	for _, sym := range symbols {
		title, ok := titles[strings.ReplaceAll(sym, ".", "-")]
		if !ok {
			continue
		}
		t := issuerWords(title)
		best, hits := 0, []string(nil)
		for i, name := range issuers {
			switch level := issuerMatch(words[i], t); {
			case level > best:
				best, hits = level, []string{name}
			case level == best && level > 0:
				hits = append(hits, name)
			}
		}
		for _, name := range hits {
			if !slices.Contains(out[name], sym) {
				out[name] = append(out[name], sym)
			}
		}
	}
	return out
}

// tickerTitles reads SEC's company names by ticker (SEC form, "BRK-B").
func (e *edgarSource) tickerTitles(ctx context.Context) (map[string]string, error) {
	var rows map[string]struct {
		Ticker string `json:"ticker"`
		Title  string `json:"title"`
	}
	if err := e.get(ctx, e.www+"/files/company_tickers.json", &rows); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%w: empty ticker list", errStockEventUpstream)
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[strings.ToUpper(r.Ticker)] = r.Title
	}
	return out, nil
}
