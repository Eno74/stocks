package stocks

import (
	"context"
	"encoding/xml"
	"fmt"
	"strconv"
	"strings"
	"time"

	"stocks/internal/shared"
)

// SEC Form 4 for the insider trades: the issuer's submissions index lists the Form 4 filings, and each
// one's XML (the primary document without the XSL rendering folder) holds its non-derivative
// transactions. Amendments (4/A) are left out: they restate trades of a filing already read. Derivative
// transactions (options, units) are left out too; an exercise shows as its stock acquisition (code M).

// form4Document is the part of an ownershipDocument the trades need.
type form4Document struct {
	XMLName xml.Name `xml:"ownershipDocument"`
	// Plan: aff10b5One, the Rule 10b5-1 box of filings since 2023.
	Plan   string `xml:"aff10b5One"`
	Owners []struct {
		Name     string `xml:"reportingOwnerId>rptOwnerName"`
		Director string `xml:"reportingOwnerRelationship>isDirector"`
		Officer  string `xml:"reportingOwnerRelationship>isOfficer"`
		Ten      string `xml:"reportingOwnerRelationship>isTenPercentOwner"`
		Other    string `xml:"reportingOwnerRelationship>isOther"`
		Title    string `xml:"reportingOwnerRelationship>officerTitle"`
		Text     string `xml:"reportingOwnerRelationship>otherText"`
	} `xml:"reportingOwner"`
	Transactions []struct {
		Date   string `xml:"transactionDate>value"`
		Code   string `xml:"transactionCoding>transactionCode"`
		Shares string `xml:"transactionAmounts>transactionShares>value"`
		Price  string `xml:"transactionAmounts>transactionPricePerShare>value"`
		Side   string `xml:"transactionAmounts>transactionAcquiredDisposedCode>value"`
		After  string `xml:"postTransactionAmounts>sharesOwnedFollowingTransaction>value"`
	} `xml:"nonDerivativeTable>nonDerivativeTransaction"`
}

func form4Flag(v string) bool {
	v = strings.TrimSpace(v)
	return v == "1" || strings.EqualFold(v, "true")
}

// form4Number parses a Form 4 amount; nil when absent (a footnote stands in for it) or malformed.
func form4Number(v string) *float64 {
	f, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(v), ",", ""), 64)
	if err != nil || f < 0 {
		return nil
	}
	return &f
}

// parseForm4 reads the trades of one Form 4. Joint filers are one trade with their names joined.
func parseForm4(data []byte, f insiderFiling) ([]StockInsiderTrade, error) {
	var doc form4Document
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%w: form 4 xml", errInsiderUnreadable)
	}
	var names, roles []string
	addRole := func(r string) {
		if r = strings.Join(strings.Fields(r), " "); r != "" && !containsFold(roles, r) {
			roles = append(roles, r)
		}
	}
	for _, o := range doc.Owners {
		if n := strings.Join(strings.Fields(o.Name), " "); n != "" {
			names = append(names, n)
		}
		if form4Flag(o.Officer) {
			if strings.TrimSpace(o.Title) == "" {
				addRole("임원")
			}
			addRole(o.Title)
		}
		if form4Flag(o.Director) {
			addRole("이사")
		}
		if form4Flag(o.Ten) {
			addRole("10% 주주")
		}
		if form4Flag(o.Other) {
			if strings.TrimSpace(o.Text) == "" {
				addRole("기타")
			}
			addRole(o.Text)
		}
	}
	var out []StockInsiderTrade
	for _, tr := range doc.Transactions {
		shares := form4Number(tr.Shares)
		date := strings.TrimSpace(tr.Date)
		if len(date) > 10 { // a date with its zone, "2026-11-02-05:00"
			date = date[:10]
		}
		if _, err := time.Parse(shared.DateLayout, date); err != nil || shares == nil || *shares == 0 {
			continue
		}
		var side string
		switch strings.TrimSpace(tr.Side) {
		case "A":
			side = "buy"
		case "D":
			side = "sell"
		default:
			continue
		}
		code := strings.ToUpper(strings.TrimSpace(tr.Code))
		out = append(out, StockInsiderTrade{
			FilingID: f.id, Form: f.form, Filed: f.filed, Date: date, Name: strings.Join(names, ", "),
			Role: strings.Join(roles, " · "), Side: side, Code: code, OpenMarket: code == "P" || code == "S",
			Shares: *shares, Price: form4Number(tr.Price), OwnedAfter: form4Number(tr.After), Plan: form4Flag(doc.Plan), URL: f.url,
		})
	}
	return out, nil
}

func containsFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}

// edgarRawXML is the raw XML of a filing whose primary document is its XSL rendering
// ("xslF345X05/form4.xml", "xslForm13F_X02/primary_doc.xml"); "" for a document that is not XML.
func edgarRawXML(doc string) string {
	if dir, file, ok := strings.Cut(doc, "/"); ok && strings.HasPrefix(dir, "xsl") {
		doc = file
	}
	if !strings.HasSuffix(strings.ToLower(doc), ".xml") {
		return ""
	}
	return doc
}

// insiderFilings lists the Form 4 filings of the window; filer false: SEC lists no company under the
// ticker.
func (e *edgarSource) insiderFilings(ctx context.Context, symbol string, now time.Time) ([]insiderFiling, bool, error) {
	if err := e.loadTickers(ctx, now); err != nil {
		return nil, false, err
	}
	cik, ok := e.ciks[strings.ReplaceAll(symbol, ".", "-")]
	if !ok {
		return nil, false, nil
	}
	var sub edgarSubmissions
	if err := e.get(ctx, fmt.Sprintf("%s/submissions/CIK%010d.json", e.data, cik), &sub); err != nil {
		return nil, true, err
	}
	since := addDate(marketToday(symbol, now), -insiderDays)
	r := sub.Filings.Recent
	at := func(list []string, i int) string {
		if i < len(list) {
			return strings.TrimSpace(list[i])
		}
		return ""
	}
	var out []insiderFiling
	for i, form := range r.Form {
		accession, filed, doc := at(r.Accession, i), at(r.FilingDate, i), at(r.Document, i)
		raw := edgarRawXML(doc)
		if form != "4" || accession == "" || filed < since || raw == "" {
			continue
		}
		folder := fmt.Sprintf("/Archives/edgar/data/%d/%s/", cik, strings.ReplaceAll(accession, "-", ""))
		out = append(out, insiderFiling{
			id: accession, form: "4", filed: filed, url: "https://www.sec.gov" + folder + doc, target: e.www + folder + raw,
		})
	}
	return out, true, nil
}

func (e *edgarSource) insiderTrades(ctx context.Context, f insiderFiling) ([]StockInsiderTrade, error) {
	data, err := e.body(ctx, f.target)
	if err != nil {
		return nil, err
	}
	return parseForm4(data, f)
}
