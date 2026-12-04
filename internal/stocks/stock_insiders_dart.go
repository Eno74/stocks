package stocks

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"stocks/internal/shared"
)

// OpenDART for the insider trades. Two lists name the filings with their reporter and net change:
// elestock.json (임원ㆍ주요주주 특정증권등 소유상황보고서: officers and 10% holders) and majorstock.json
// (주식등의 대량보유상황보고서: 5% holders). The trades themselves (date, reason, shares, price) are only
// in the filing's document (document.xml, a zip of DART's XML): its 세부변동내역 table is read by its
// header, a grid with row and column spans. A filing without that table (short-form 약식 reports, a
// layout the reader does not know) is stored as one row of the list's net change on the filing date,
// without a price.

// dartOwnerKinds are the lists asked, as the stored form of their filings.
var dartOwnerKinds = []string{"elestock", "majorstock"}

// dartText is a list field DART sends as a string, a number or null.
type dartText string

func (t *dartText) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*t = dartText(s)
		return nil
	}
	if string(b) == "null" {
		*t = ""
		return nil
	}
	*t = dartText(b)
	return nil
}

func (t dartText) clean() string { return strings.Join(strings.Fields(string(t)), " ") }

// dartOwnerReport is one row of elestock.json or majorstock.json; each list fills its own fields.
type dartOwnerReport struct {
	Receipt  dartText `json:"rcept_no"`
	Date     dartText `json:"rcept_dt"` // elestock YYYY-MM-DD, majorstock YYYYMMDD
	Reporter dartText `json:"repror"`
	// elestock: the reporter's position (상무, 사내이사 …), 10% holder mark, holdings and change.
	Position   dartText `json:"isu_exctv_ofcps"`
	MainHolder dartText `json:"isu_main_shrholdr"`
	Owned      dartText `json:"sp_stock_lmp_cnt"`
	Change     dartText `json:"sp_stock_lmp_irds_cnt"`
	// majorstock: holdings and change of the reporter with its related parties.
	Held       dartText `json:"stkqy"`
	HeldChange dartText `json:"stkqy_irds"`
}

// ownerReports asks one list for corp; no reports is status 013.
func (d *dartSource) ownerReports(ctx context.Context, corp, kind string) ([]dartOwnerReport, error) {
	data, err := d.get(ctx, "/api/"+kind+".json", url.Values{"corp_code": {corp}})
	if err != nil {
		return nil, err
	}
	var body struct {
		Status string            `json:"status"`
		List   []dartOwnerReport `json:"list"`
	}
	if json.Unmarshal(data, &body) != nil {
		return nil, fmt.Errorf("%w: malformed %s", errStockEventUpstream, kind)
	}
	switch body.Status {
	case "000":
		return body.List, nil
	case "013":
		return nil, nil
	}
	return nil, fmt.Errorf("%w: %s status %s", errStockEventUpstream, kind, body.Status)
}

// dartInsiderRole is the reporter's relation to the company: position and 10% holder mark.
func dartInsiderRole(position, holder dartText) string {
	var parts []string
	for _, p := range []string{position.clean(), holder.clean()} {
		if p != "" && p != "-" {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		return "임원·주요주주"
	}
	return strings.Join(parts, " · ")
}

// insiderFilings lists the filings of both lists in the window; filer false: DART has no company
// under the code.
func (d *dartSource) insiderFilings(ctx context.Context, symbol string, now time.Time) ([]insiderFiling, bool, error) {
	corp, ok, err := d.corpCode(ctx, symbol, now)
	if err != nil || !ok {
		return nil, false, err
	}
	since := addDate(marketToday(symbol, now), -insiderDays)
	var out []insiderFiling
	seen := map[string]bool{}
	for _, kind := range dartOwnerKinds {
		reports, err := d.ownerReports(ctx, corp, kind)
		if err != nil {
			return nil, true, err
		}
		for _, r := range reports {
			id, filed := r.Receipt.clean(), dartDate(string(r.Date))
			if id == "" || filed == "" || filed < since || seen[id] {
				continue
			}
			seen[id] = true
			f := insiderFiling{id: id, form: kind, filed: filed, url: dartViewerURL + id, name: r.Reporter.clean()}
			if kind == "elestock" {
				f.role, f.change, f.owned = dartInsiderRole(r.Position, r.MainHolder), dartNumber(string(r.Change)), dartNumber(string(r.Owned))
			} else {
				f.role, f.change, f.owned = "5% 이상 보유", dartNumber(string(r.HeldChange)), dartNumber(string(r.Held))
			}
			out = append(out, f)
		}
	}
	return out, true, nil
}

// insiderTrades reads the detail table of one filing's document, or keeps the list's net change.
func (d *dartSource) insiderTrades(ctx context.Context, f insiderFiling) ([]StockInsiderTrade, error) {
	data, err := d.get(ctx, "/api/document.xml", url.Values{"rcept_no": {f.id}})
	if err != nil {
		return nil, err
	}
	doc, err := dartDocument(data, f.id)
	if err != nil {
		return nil, err
	}
	if trades, ok := dartDetailTrades(doc, f); ok {
		return trades, nil
	}
	return dartSummaryTrade(f), nil
}

var dartStatusRe = regexp.MustCompile(`(?:<status>|"status"\s*:\s*")(\d{3})`)

// dartDocument is the main XML of a document.xml zip; nil when DART has no document (status 014) or
// the zip holds none that opens. DART answers other errors (key, limit) with a status instead of the zip.
func dartDocument(data []byte, id string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		m := dartStatusRe.FindSubmatch(data)
		switch {
		case m == nil:
			return nil, fmt.Errorf("%w: document not a zip", errStockEventUpstream)
		case string(m[1]) == "014":
			return nil, nil
		}
		return nil, fmt.Errorf("%w: document status %s", errStockEventUpstream, m[1])
	}
	var main *zip.File
	for _, f := range zr.File {
		if strings.EqualFold(f.Name, id+".xml") {
			main = f
			break
		}
		if main == nil && strings.HasSuffix(strings.ToLower(f.Name), ".xml") {
			main = f
		}
	}
	if main == nil {
		return nil, nil
	}
	r, err := main.Open()
	if err != nil {
		return nil, nil
	}
	defer r.Close()
	doc, err := io.ReadAll(io.LimitReader(r, stockEventBodyLimit))
	if err != nil {
		return nil, nil
	}
	return doc, nil
}

// dartSummaryTrade is the list's net change of a filing as one trade on the filing date; none for a
// filing that changed nothing (a new officer reporting what they hold).
func dartSummaryTrade(f insiderFiling) []StockInsiderTrade {
	if f.change == nil || *f.change == 0 {
		return nil
	}
	side := "buy"
	if *f.change < 0 {
		side = "sell"
	}
	return []StockInsiderTrade{{
		FilingID: f.id, Form: f.form, Filed: f.filed, Date: f.filed, Name: f.name, Role: f.role, Side: side,
		Shares: math.Abs(*f.change), OwnedAfter: f.owned, URL: f.url,
	}}
}

// dartTables reads the tables of a document as grids of cell text, row and column spans expanded.
// The document is DART's XML (TABLE, TR, cells TD, TH, TE, TU) or the viewer's HTML: any element
// directly inside a TR is a cell, and markup inside a cell only adds its text. Broken markup ends the
// read with the tables closed so far.
func dartTables(data []byte) [][][]string {
	type cell struct {
		text       strings.Builder
		rows, cols int
	}
	type table struct {
		rows  [][]*cell
		inRow bool
		cell  *cell
		depth int // elements open inside cell
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = false
	dec.AutoClose = xml.HTMLAutoClose
	dec.Entity = xml.HTMLEntity
	span := func(e xml.StartElement, name string) int {
		for _, a := range e.Attr {
			if strings.EqualFold(a.Name.Local, name) {
				if n, err := strconv.Atoi(strings.TrimSpace(a.Value)); err == nil && n > 1 {
					return min(n, 100)
				}
			}
		}
		return 1
	}
	var stack []*table
	var out [][][]string
	for {
		tok, err := dec.Token()
		if err != nil {
			return out
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := strings.ToUpper(t.Name.Local)
			if name == "TABLE" {
				stack = append(stack, &table{})
				continue
			}
			if len(stack) == 0 {
				continue
			}
			tb := stack[len(stack)-1]
			switch {
			case tb.cell != nil:
				// A line break or paragraph inside a cell separates words.
				tb.depth++
				tb.cell.text.WriteByte(' ')
			case name == "TR":
				tb.rows = append(tb.rows, nil)
				tb.inRow = true
			case tb.inRow:
				tb.cell = &cell{rows: span(t, "rowspan"), cols: span(t, "colspan")}
				tb.rows[len(tb.rows)-1] = append(tb.rows[len(tb.rows)-1], tb.cell)
			}
		case xml.EndElement:
			if len(stack) == 0 {
				continue
			}
			tb := stack[len(stack)-1]
			switch name := strings.ToUpper(t.Name.Local); {
			case tb.cell != nil && tb.depth > 0:
				tb.depth--
				tb.cell.text.WriteByte(' ')
			case tb.cell != nil:
				tb.cell = nil
			case name == "TR":
				tb.inRow = false
			case name == "TABLE":
				stack = stack[:len(stack)-1]
				grid := make([][]string, len(tb.rows))
				for r, row := range tb.rows {
					c := 0
					for _, cl := range row {
						for c < len(grid[r]) && grid[r][c] != "\x00" {
							c++
						}
						text := strings.Join(strings.Fields(cl.text.String()), " ")
						for dr := 0; dr < cl.rows && r+dr < len(grid); dr++ {
							line := grid[r+dr]
							for len(line) < c+cl.cols {
								line = append(line, "\x00")
							}
							for dc := range cl.cols {
								line[c+dc] = text
							}
							grid[r+dr] = line
						}
						c += cl.cols
					}
				}
				out = append(out, grid)
			}
		case xml.CharData:
			if len(stack) > 0 && stack[len(stack)-1].cell != nil {
				stack[len(stack)-1].cell.text.Write(t)
			}
		}
	}
}

// dartLabel is a header text without spaces and footnote marks: "변동일*" → "변동일".
func dartLabel(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '*' || r == ' ' || r == '\u00a0' {
			return -1
		}
		return r
	}, s)
}

// dartCell is grid[r][c], "" outside the grid or in a hole a span left.
func dartCell(grid [][]string, r, c int) string {
	if c < 0 || r >= len(grid) || c >= len(grid[r]) || grid[r][c] == "\x00" {
		return ""
	}
	return grid[r][c]
}

var (
	dartDateRe        = regexp.MustCompile(`^(\d{4})\s*[.\-/년]\s*(\d{1,2})\s*[.\-/월]\s*(\d{1,2})\s*일?$`)
	dartCompactDateRe = regexp.MustCompile(`^(\d{4})(\d{2})(\d{2})$`)
	dartSignRe        = regexp.MustCompile(`\(\s*[+\-−]\s*\)`)
)

// dartDate reads "2026.11.24", "2026년 10월 23일", "2026-11-24" or "20261124" as YYYY-MM-DD; "" otherwise.
func dartDate(s string) string {
	s = strings.TrimSpace(s)
	m := dartDateRe.FindStringSubmatch(s)
	if m == nil {
		m = dartCompactDateRe.FindStringSubmatch(s)
	}
	if m == nil {
		return ""
	}
	y, _ := strconv.Atoi(m[1])
	mo, _ := strconv.Atoi(m[2])
	d, _ := strconv.Atoi(m[3])
	date := fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
	if _, err := time.Parse(shared.DateLayout, date); err != nil {
		return ""
	}
	return date
}

// dartNumber reads "-1,478", "△1,478", "(1,478)" (negative) or "213,569 (210,000)" (the first
// figure); nil for "-", "" or text.
func dartNumber(s string) *float64 {
	s = strings.ReplaceAll(strings.TrimSpace(s), ",", "")
	neg := false
	switch {
	case strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")"):
		neg, s = true, s[1:len(s)-1]
	case strings.HasPrefix(s, "△"):
		neg, s = true, strings.TrimPrefix(s, "△")
	default:
		if i := strings.Index(s, "("); i > 0 {
			s = s[:i]
		}
	}
	s = strings.ReplaceAll(strings.TrimSpace(s), " ", "")
	s = strings.Replace(s, "−", "-", 1)
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil
	}
	if neg {
		f = -f
	}
	return &f
}

// dartShareKind reports whether a 종류 cell is shares (보통주, 우선주, 의결권있는 주식), not a bond,
// warrant, option or depositary receipt.
func dartShareKind(kind string) bool {
	for _, w := range []string{"사채", "인수권", "선택권", "예탁", "파생", "옵션"} {
		if strings.Contains(kind, w) {
			return false
		}
	}
	return true
}

// dartDetailTrades reads the trades of every 세부변동내역 table of a document; ok false when it has
// none.
func dartDetailTrades(doc []byte, f insiderFiling) (out []StockInsiderTrade, ok bool) {
	for _, grid := range dartTables(doc) {
		trades, found := dartTableTrades(grid, f)
		out, ok = append(out, trades...), ok || found
	}
	return out, ok
}

// dartTableTrades reads one table whose header has a 변동일 column: the header rows run down to the
// first row with a date there, and each column is named by its header cells (spans repeat a group
// header over its columns: "소유주식수(주)/증감"). Rows without a date (합계) are left out, and so are
// the holdings a new officer or holder reports (신규보고, 신규선임): they were not traded. ok false:
// not such a table.
func dartTableTrades(grid [][]string, f insiderFiling) ([]StockInsiderTrade, bool) {
	top, dateCol := -1, -1
	for r := range grid {
		for c := range grid[r] {
			if strings.HasPrefix(dartLabel(dartCell(grid, r, c)), "변동일") {
				top, dateCol = r, c
				break
			}
		}
		if top >= 0 {
			break
		}
	}
	if top < 0 {
		return nil, false
	}
	first := -1
	for r := top + 1; r < len(grid); r++ {
		if dartDate(dartCell(grid, r, dateCol)) != "" {
			first = r
			break
		}
	}
	if first < 0 {
		return nil, false
	}
	width := 0
	for _, row := range grid {
		width = max(width, len(row))
	}
	labels := make([]string, width)
	for c := range labels {
		var parts []string
		for r := top; r < first; r++ {
			if v := dartLabel(dartCell(grid, r, c)); v != "" && (len(parts) == 0 || parts[len(parts)-1] != v) {
				parts = append(parts, v)
			}
		}
		labels[c] = strings.Join(parts, "/")
	}
	col := func(words ...string) int {
		for c, l := range labels {
			for _, w := range words {
				if strings.Contains(l, w) {
					return c
				}
			}
		}
		return -1
	}
	reasonCol, nameCol, kindCol := col("보고사유", "취득/처분방법", "변동사유"), col("성명"), col("종류")
	changeCol, afterCol, priceCol := col("증감"), col("변동후"), col("단가")
	if changeCol < 0 {
		return nil, false
	}
	var out []StockInsiderTrade
	for r := first; r < len(grid); r++ {
		date := dartDate(dartCell(grid, r, dateCol))
		change := dartNumber(dartCell(grid, r, changeCol))
		if date == "" || change == nil || *change == 0 || !dartShareKind(dartCell(grid, r, kindCol)) {
			continue
		}
		reason := dartCell(grid, r, reasonCol)
		code := dartLabel(dartSignRe.ReplaceAllString(reason, ""))
		if strings.HasPrefix(code, "신규") {
			continue
		}
		side := "buy"
		switch {
		case strings.Contains(reason, "(-)") || strings.Contains(reason, "(−)"):
			side = "sell"
		case strings.Contains(reason, "(+)"):
		case *change < 0:
			side = "sell"
		}
		name := f.name
		if v := dartCell(grid, r, nameCol); v != "" && v != "-" {
			name = v
		}
		out = append(out, StockInsiderTrade{
			FilingID: f.id, Form: f.form, Filed: f.filed, Date: date, Name: name, Role: f.role, Side: side, Code: code,
			OpenMarket: strings.Contains(code, "장내매수") || strings.Contains(code, "장내매도"),
			Shares:     math.Abs(*change), Price: dartNumber(dartCell(grid, r, priceCol)), OwnedAfter: dartNumber(dartCell(grid, r, afterCol)),
			URL: f.url,
		})
	}
	return out, true
}
