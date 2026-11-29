package stocks

import (
	"context"
	"strings"
	"time"

	"dashboard/internal/shared"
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
				URL: new(dartViewerURL + f.receipt), Source: "dart",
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
