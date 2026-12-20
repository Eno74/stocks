package stocks

import (
	"context"
	"slices"
	"strings"
	"time"

	"stocks/internal/shared"
)

// OpenDART disclosure list (list.json) for the disclosure timeline: one list per disclosure type
// (pblntf_ty), so the type DART files a report under decides its kind. DART gives the receipt date
// only, so no entry has a time. Fund (G), asset-backed (H) and other types do not concern a listed
// company's shareholders and are not asked.

// dartDisclosureTypes are the asked pblntf_ty codes in order: A 정기공시, I 거래소공시, B 주요사항보고,
// D 지분공시, C 발행공시, E 기타공시, F 외부감사관련, J 공정위공시.
var dartDisclosureTypes = []string{"A", "I", "B", "D", "C", "E", "F", "J"}

const dartViewerURL = "https://dart.fss.or.kr/dsaf001/main.do?rcpNo="

// dartDisclosureKind is the timeline kind of a report DART lists under type ty.
func dartDisclosureKind(ty, name string) string {
	switch ty {
	case "A":
		return disclosurePeriodic
	case "I", "B":
		// Preliminary results, the 30% (15% for large companies) results change and the results notice.
		if strings.Contains(name, "실적") || strings.Contains(name, "손익구조") {
			return disclosureEarnings
		}
		return disclosureCurrent
	case "D":
		return disclosureOwnership
	}
	return disclosureOther
}

// dartAlertWords mark the exchange disclosures (type I) that send an immediate alert: results,
// capital changes, large contracts, dividends and buybacks, control changes and trading or listing
// trouble. Other exchange notices (IR events, fair disclosures of plans, corrections of minor
// items) wait for the morning summary.
var dartAlertWords = []string{
	"실적", "손익구조", "공급계약", "유상증자", "무상증자", "감자", "합병", "분할", "자기주식", "소각", "배당",
	"전환사채", "신주인수권부사채", "교환사채", "최대주주변경", "공개매수", "조회공시", "매매거래정지",
	"관리종목", "상장폐지", "불성실공시", "횡령", "배임", "소송", "부도", "회생", "영업정지",
}

// dartImportant reports whether a report DART lists under type ty sends an immediate alert: every
// periodic report (A: 사업·반기·분기보고서) and 주요사항보고서 (B: 유상증자, 감자, 합병·분할,
// 자기주식, 사채 발행, 소송, 부도, 회생 …), and the exchange disclosures (I) dartAlertWords name.
// A filing that only adds or corrects attachments ("[첨부추가]", "[첨부정정]") does not.
func dartImportant(ty, name string) bool {
	if strings.HasPrefix(name, "[첨부") {
		return false
	}
	switch ty {
	case "A", "B":
		return true
	case "I":
		for _, w := range dartAlertWords {
			if strings.Contains(name, w) {
				return true
			}
		}
	}
	return false
}

// dartAdverse is the adverse kind (NoticeOffering, NoticeAudit, NoticeHalt, NoticeDesignation) a
// report's name stands for, "" for none: what the auto-trading judgment sleeve vetoes entries on
// (docs/trading.md 9). An audit or review opinion that is not clean or its inquiry, an administrative
// issue, an investment warning or risk designation, a delisting cause or an unfaithful-disclosure
// designation (not their release, waiver or exclusion), a trading halt (not its release alone, and not
// the technical halt of a bonus issue, split or merger of shares), and the company's own decision of a
// paid-in capital increase (not a subsidiary's). The name does not tell which way a guidance or a
// results change went, nor the opinion of a filed audit report, so none of them is read.
func dartAdverse(name string) string {
	has := func(words ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(name, w) })
	}
	switch {
	case has("종속회사", "자회사의"):
		return ""
	case has("비적정", "감사범위제한", "의견거절", "의견부적정") || has("감사의견", "검토의견") && has("거절", "부적정", "한정"):
		return NoticeAudit
	case has("관리종목", "투자경고", "투자위험", "투자주의환기", "상장폐지사유", "상장폐지결정", "상장적격성", "불성실공시") &&
		!has("해제", "미지정", "제외", "해외증권시장"):
		return NoticeDesignation
	case has("매매거래정지") && (has("정지및") || !has("정지해제")) && !has("무상증자", "분할", "병합"):
		return NoticeHalt
	case has("유상증자결정", "유무상증자결정"):
		return NoticeOffering
	}
	return ""
}

// dartDisclosures turns the lists by type into timeline entries, plus the projected releases of
// dartEarnings from the exchange (I) and periodic (A) lists.
func dartDisclosures(symbol string, byType map[string][]dartFiling, today string) []StockDisclosure {
	var out []StockDisclosure
	seen := map[string]bool{}
	for _, ty := range dartDisclosureTypes {
		for _, f := range byType[ty] {
			if f.receipt == "" || seen[f.receipt] {
				continue
			}
			seen[f.receipt] = true
			name := strings.Join(strings.Fields(f.name), " ")
			out = append(out, StockDisclosure{
				ID: f.receipt, Date: f.date, Kind: dartDisclosureKind(ty, name), Title: name,
				URL: new(dartViewerURL + f.receipt), Source: "dart", Important: dartImportant(ty, name),
			})
		}
	}
	for _, e := range dartEarnings(symbol, byType["I"], byType["A"], today) {
		out = append(out, StockDisclosure{
			ID: "dart:" + e.Date, Date: e.Date, Kind: disclosureEarnings, Title: "실적 발표 예상 (지난해 같은 분기 기준)",
			Estimated: true, Source: "dart",
		})
	}
	return out
}

// disclosures fetches the timeline of a domestic symbol; filer false: DART has no company under it.
func (d *dartSource) disclosures(ctx context.Context, symbol string, now time.Time) ([]StockDisclosure, bool, error) {
	corp, ok, err := d.corpCode(ctx, symbol, now)
	if err != nil || !ok {
		return nil, false, err
	}
	to := now.In(shared.Seoul)
	from, _ := time.ParseInLocation(shared.DateLayout, disclosureWindow(symbol, now), shared.Seoul)
	byType := map[string][]dartFiling{}
	for _, ty := range dartDisclosureTypes {
		list, err := d.reports(ctx, corp, ty, from, to)
		if err != nil {
			return nil, true, err
		}
		byType[ty] = list
	}
	return dartDisclosures(symbol, byType, marketToday(symbol, now)), true, nil
}
