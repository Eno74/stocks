package stocks

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"stocks/internal/shared"
)

// SEC EDGAR submissions index for the disclosure timeline: the "recent" filings of the company (at
// least a year, up to 1000 filings), with the acceptance time, form, 8-K items and primary document.
// A filer with more than 1000 filings in the window (large banks issuing notes daily) shows the newest
// 1000 only; the older index files are not asked.

// edgarFormTitles names the common forms; others show the form type alone.
var edgarFormTitles = map[string]string{
	"10-K":         "연간 보고서",
	"10-KT":        "전환기 연간 보고서",
	"10-Q":         "분기 보고서",
	"10-QT":        "전환기 분기 보고서",
	"20-F":         "외국 기업 연간 보고서",
	"40-F":         "캐나다 기업 연간 보고서",
	"8-K":          "수시 보고",
	"6-K":          "외국 기업 수시 보고",
	"3":            "내부자 최초 보유 보고",
	"4":            "내부자 거래 보고",
	"5":            "내부자 연간 거래 보고",
	"144":          "내부자 매도 예정 신고",
	"SC 13D":       "5% 이상 지분 보고 (경영 참여)",
	"SC 13G":       "5% 이상 지분 보고",
	"SCHEDULE 13D": "5% 이상 지분 보고 (경영 참여)",
	"SCHEDULE 13G": "5% 이상 지분 보고",
	"DEF 14A":      "주주총회 위임장 설명서",
	"DEFA14A":      "주주총회 추가 자료",
	"ARS":          "주주용 연차 보고서",
	"11-K":         "임직원 저축제도 연간 보고",
	"S-3":          "증권 발행 등록",
	"S-8":          "임직원 주식 보상 증권 등록",
	"424B2":        "증권 발행 설명서",
	"FWP":          "투자 설명 자료",
	"SD":           "분쟁 광물 보고",
}

// edgar8KItems names the 8-K items shown in a title.
var edgar8KItems = map[string]string{
	"1.01": "중요 계약 체결",
	"1.02": "중요 계약 해지",
	"1.03": "파산·회생 절차",
	"1.05": "사이버 보안 사고",
	"2.01": "인수·처분 완료",
	"2.02": "실적 발표",
	"2.03": "채무 발생",
	"2.04": "채무 조기 상환 사유",
	"2.05": "구조조정 비용",
	"2.06": "자산 손상",
	"3.01": "상장 요건 미달·이전",
	"3.02": "비공개 증권 발행",
	"3.03": "주주 권리 변경",
	"4.01": "감사인 변경",
	"4.02": "과거 재무제표 신뢰 불가",
	"5.01": "경영권 변동",
	"5.02": "임원 변동",
	"5.03": "정관 변경",
	"5.07": "주주총회 결과",
	"7.01": "공정 공시 (Reg FD)",
	"8.01": "기타 중요 사항",
	"9.01": "재무제표·첨부",
}

// edgarAlertItems are the 8-K items that send an immediate alert: results, material agreements,
// bankruptcy, cyber incidents, deals, accelerated debt, restructuring and impairments, delisting,
// changes to shareholder rights, auditors, restatements, control and officers. Routine items
// (new debt, unregistered sales, bylaws, vote results, Reg FD, other events) wait for the morning
// summary.
var edgarAlertItems = []string{"1.01", "1.02", "1.03", "1.05", "2.01", "2.02", "2.04", "2.05", "2.06", "3.01", "3.03", "4.01", "4.02", "5.01", "5.02"}

// edgarImportant reports whether a filing sends an immediate alert: an annual or quarterly report
// (10-K, 10-Q, 20-F, 40-F and their transition forms), an 8-K with one of edgarAlertItems, or a
// Schedule 13D (5% with intent to influence control). Amendments (/A) and foreign issuers' 6-K,
// which some file several times a week, do not.
func edgarImportant(form, items string) bool {
	switch form {
	case "10-K", "10-KT", "10-Q", "10-QT", "20-F", "40-F", "SC 13D", "SCHEDULE 13D":
		return true
	case "8-K":
		for _, item := range strings.Split(items, ",") {
			if slices.Contains(edgarAlertItems, strings.TrimSpace(item)) {
				return true
			}
		}
	}
	return false
}

// edgarRecentFilings is how many filings the submissions index lists at most: a copy holding that
// many may have lost older ones of its window.
const edgarRecentFilings = 1000

// edgarAdverse is the adverse kind (NoticeOffering, NoticeAudit, NoticeDesignation) of a stored
// filing by its form and its title, which names the 8-K items (edgarDisclosureTitle), "" for none:
// what the auto-trading judgment sleeve vetoes entries on (docs/trading.md 9). A late annual or
// quarterly report (NT 10-K, NT 10-Q) and Item 4.02 (earlier statements not to be relied on) are the
// audit kind, Item 1.03 (bankruptcy) and Item 3.01 (failing a listing rule, delisting) the listing
// kind, Item 3.02 (an unregistered sale of shares) the offering kind. A registered offering (424B,
// S-1, S-3) is not read: the form does not tell shares from debt.
func edgarAdverse(form, title string) string {
	switch strings.TrimSuffix(form, "/A") {
	case "NT 10-K", "NT 10-Q":
		return NoticeAudit
	case "8-K":
		has := func(item string) bool { return strings.Contains(title, edgar8KItems[item]) }
		switch {
		case has("4.02"):
			return NoticeAudit
		case has("1.03"), has("3.01"):
			return NoticeDesignation
		case has("3.02"):
			return NoticeOffering
		}
	}
	return ""
}

func edgarDisclosureKind(form, items string) string {
	switch strings.TrimSuffix(form, "/A") {
	case "8-K":
		if strings.Contains(items, "2.02") {
			return disclosureEarnings
		}
		return disclosureCurrent
	case "6-K":
		return disclosureCurrent
	case "10-K", "10-KT", "10-Q", "10-QT", "20-F", "40-F":
		return disclosurePeriodic
	case "3", "4", "5", "144", "SC 13D", "SC 13G", "SCHEDULE 13D", "SCHEDULE 13G":
		return disclosureOwnership
	}
	return disclosureOther
}

// edgarDisclosureTitle is "<name> (<form>)", with the 8-K items or the report period.
func edgarDisclosureTitle(form, items, reportDate string) string {
	base := strings.TrimSuffix(form, "/A")
	name, ok := edgarFormTitles[base]
	if !ok {
		return form
	}
	if base != form {
		name += " 정정"
	}
	title := fmt.Sprintf("%s (%s)", name, form)
	switch edgarDisclosureKind(form, items) {
	case disclosureEarnings, disclosureCurrent:
		var labels []string
		for _, item := range strings.Split(items, ",") {
			if label, ok := edgar8KItems[strings.TrimSpace(item)]; ok {
				labels = append(labels, label)
			}
		}
		// 9.01 only lists the exhibits of the other items.
		if len(labels) > 1 && labels[len(labels)-1] == edgar8KItems["9.01"] {
			labels = labels[:len(labels)-1]
		}
		if len(labels) > 0 {
			title += ": " + strings.Join(labels, ", ")
		}
	case disclosurePeriodic:
		if reportDate != "" {
			title += " · " + reportDate + " 기준"
		}
	}
	return title
}

// edgarDisclosures turns the submissions index of cik into timeline entries from since on, plus the
// projected releases of edgarEarnings.
func edgarDisclosures(symbol string, cik int, sub edgarSubmissions, since, today string) []StockDisclosure {
	r := sub.Filings.Recent
	at := func(list []string, i int) string {
		if i < len(list) {
			return strings.TrimSpace(list[i])
		}
		return ""
	}
	var out []StockDisclosure
	for i, form := range r.Form {
		accession := at(r.Accession, i)
		date := at(r.FilingDate, i)
		if accession == "" || date == "" {
			continue
		}
		var accepted *string
		// The acceptance time is UTC; the entry's date is the New York date it became public.
		if t, err := time.Parse(time.RFC3339, at(r.Accepted, i)); err == nil {
			accepted = new(t.UTC().Format(time.RFC3339))
			date = t.In(newYork).Format(shared.DateLayout)
		}
		if date < since {
			continue
		}
		items := at(r.Items, i)
		folder := fmt.Sprintf("https://www.sec.gov/Archives/edgar/data/%d/%s/", cik, strings.ReplaceAll(accession, "-", ""))
		link := folder + accession + "-index.htm"
		if doc := at(r.Document, i); doc != "" {
			link = folder + doc
		}
		out = append(out, StockDisclosure{
			ID: accession, Date: date, At: accepted, Kind: edgarDisclosureKind(form, items),
			Title: edgarDisclosureTitle(form, items, at(r.ReportDate, i)), Form: form, URL: &link, Source: "edgar",
			Important: edgarImportant(form, items),
		})
	}
	for _, e := range edgarEarnings(symbol, sub, today) {
		out = append(out, StockDisclosure{
			ID: "edgar:" + e.Date, Date: e.Date, Kind: disclosureEarnings, Title: "실적 발표 예상 (지난해 같은 분기 기준)",
			Estimated: true, Timing: e.Timing, Source: "edgar",
		})
	}
	return out
}

// disclosures fetches the timeline of a US symbol; filer false: SEC lists no company under the ticker
// (ETFs, funds).
func (e *edgarSource) disclosures(ctx context.Context, symbol string, now time.Time) ([]StockDisclosure, bool, error) {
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
	return edgarDisclosures(symbol, cik, sub, disclosureWindow(symbol, now), marketToday(symbol, now)), true, nil
}
