package stocks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"stocks/internal/shared"
)

// Reported short positions (공매도 순보유잔고) from the KRX data portal's public short-selling pages
// (공매도 종합 포털, 개별종목 공매도 순보유잔고, screen MDCSTAT305), which need no login: one answer lists every
// stock of one market on one day with the summed positions of the holders that reached the reporting
// threshold (0.01% of the listed shares, or KRW 1 billion), in shares, KRW and percent of the listed
// shares. Holders report two trading days later, so a day is published about T+2 and a day not
// published yet answers no rows. ETFs are not listed.
//
// The portal's other statistics (investor detail, program trading) need a login and are not read. This
// is the page's own JSON endpoint, not a documented API: the collector asks two markets a day, spaced
// by krxGap, and a changed answer only fails the run (logged, no alert).

const (
	krxShortPositionBld = "dbms/MDC_OUT/STAT/srt/MDCSTAT30501_OUT"
	krxGap              = time.Second
	krxBodyLimit        = 4 << 20
)

// krxShortMarkets are the portal's market codes of KOSPI and KOSDAQ.
var krxShortMarkets = []string{"1", "2"}

type krxSource struct {
	base string
	gap  time.Duration
	last time.Time // previous call; the flows collector calls from one goroutine
}

func newKrxSource() *krxSource {
	return &krxSource{base: shared.EnvOr("KRX_DATA_BASE_URL", "https://data.krx.co.kr"), gap: krxGap}
}

// krxShortPosition is one stock's reported short position: shares, KRW and percent of the listed shares
// (nil when KRX leaves it blank).
type krxShortPosition struct {
	balance     float64
	value, rate *float64
}

// shortPositions reads the reported short positions of every stock of market ("1" KOSPI, "2" KOSDAQ) on
// the Seoul date date, by symbol; empty when the day is not published (or not a trading day).
func (k *krxSource) shortPositions(ctx context.Context, market, date string) (map[string]krxShortPosition, error) {
	if err := shared.Sleep(ctx, time.Until(k.last.Add(k.gap))); err != nil {
		return nil, err
	}
	defer func() { k.last = time.Now() }()
	form := url.Values{"bld": {krxShortPositionBld}, "locale": {"ko_KR"}, "searchType": {"1"}, "mktTpCd": {market},
		"trdDd": {strings.ReplaceAll(date, "-", "")}, "share": {"1"}, "money": {"1"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, k.base+"/comm/bldAttendant/getJsonData.cmd", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	req.Header.Set("Referer", k.base+"/comm/srt/srtLoader/index.cmd?screenId=MDCSTAT305")
	req.Header.Set("User-Agent", yahooUserAgent)
	data, status, _, err := readStockResponse(req)
	switch {
	case err != nil:
		return nil, fmt.Errorf("krx short positions: %w", err)
	case status != http.StatusOK:
		return nil, fmt.Errorf("krx short positions: status %d", status)
	case len(data) > krxBodyLimit:
		return nil, errors.New("krx short positions: answer too large")
	}
	var body struct {
		Rows *[]struct {
			Symbol  string `json:"ISU_CD"`
			Balance string `json:"BAL_QTY"`
			Value   string `json:"BAL_AMT"`
			Rate    string `json:"BAL_RTO"`
		} `json:"OutBlock_1"`
	}
	// A login wall or an error page is not JSON with the block.
	if json.Unmarshal(data, &body) != nil || body.Rows == nil {
		return nil, errors.New("krx short positions: unreadable answer")
	}
	out := make(map[string]krxShortPosition, len(*body.Rows))
	for _, r := range *body.Rows {
		balance, err := krxNumber(r.Balance)
		value, err2 := krxNumber(r.Value)
		rate, err3 := krxNumber(r.Rate)
		if err != nil || err2 != nil || err3 != nil || balance == nil || *balance < 0 || !stockSymbolRe.MatchString(r.Symbol) {
			return nil, errors.New("krx short positions: malformed row")
		}
		out[r.Symbol] = krxShortPosition{balance: *balance, value: value, rate: rate}
	}
	return out, nil
}

// krxNumber parses a portal number ("2,104,938", "0.04"); blank or "-" is nil.
func krxNumber(s string) (*float64, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "-" {
		return nil, nil
	}
	v, err := sentimentNumber(s)
	if err != nil {
		return nil, err
	}
	return &v, nil
}
