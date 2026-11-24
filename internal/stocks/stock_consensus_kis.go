package stocks

import (
	"context"
	"encoding/json"
	"math"
	"net/url"
	"slices"
	"strings"
	"time"

	"dashboard/internal/shared"
)

// KIS broker consensus, domestic stocks only: the KIS Open API has no opinion, target price or
// estimate quotation for overseas stocks. Two market-data quotations per symbol:
//   - invest-opinion (국내주식 종목투자의견): every broker report on the stock between two dates,
//     newest first, at most one page of 100 rows: date, broker name, opinion text and target price.
//   - estimate-perform (국내주식 종목추정실적): the KIS research center's own monthly estimates of
//     about 160 stocks; every other stock answers empty columns.
//
// invest-opbysec (국내주식 증권사별 투자의견) lists one broker's reports across all stocks, keyed by
// broker member code, so per symbol it adds nothing to invest-opinion and is not called.

const (
	kisOpinionPath  = "/uapi/domestic-stock/v1/quotations/invest-opinion"
	kisOpinionTR    = "FHKST663300C0"
	kisEstimatePath = "/uapi/domestic-stock/v1/quotations/estimate-perform"
	kisEstimateTR   = "HHKST668300C0"
	// kisOpinionDays: a broker whose newest report on the stock is older is out of the consensus. 90
	// days, the usual consensus window: older targets were set against a price that may have moved a
	// lot since (005930 fell from about 340,000 to 180,900 won between June and November 2026).
	kisOpinionDays = 90
	// kisEstimateRows are the indicator rows of estimate-perform output3: EBITDA, EPS, EPS growth,
	// PER, EV/EBITDA, ROE, debt ratio, interest coverage. kisEstimateEPS is the EPS row.
	kisEstimateRows = 8
	kisEstimateEPS  = 1
	// kisEstimateScale: estimate-perform sends every figure times ten (EPS "66610.0" is 6,661 won).
	kisEstimateScale = 10
)

// kisOpinions maps the opinion texts brokers use, lower-cased without spaces, to stockOpinions.
// Anything else (such as "Not Rated") is no opinion; its target price still counts.
var kisOpinions = map[string]string{
	"strongbuy": "strong-buy", "적극매수": "strong-buy", "강력매수": "strong-buy",
	"buy": "buy", "매수": "buy", "tradingbuy": "buy", "outperform": "buy", "overweight": "buy", "비중확대": "buy",
	"hold": "hold", "중립": "hold", "neutral": "hold", "marketperform": "hold", "보유": "hold",
	"sell": "sell", "매도": "sell", "underperform": "sell", "underweight": "sell", "비중축소": "sell",
	"strongsell": "strong-sell", "적극매도": "strong-sell",
}

func kisOpinion(text string) *string {
	if o, ok := kisOpinions[strings.ToLower(strings.Join(strings.Fields(text), ""))]; ok {
		return &o
	}
	return nil
}

// kisConsensus is the consensusProvider over the server's KIS key.
type kisConsensus struct{ kis *kisClient }

func (kisConsensus) name() string { return "kis" }

func (kisConsensus) covers(symbol string) bool { return stockMarketOf(symbol) == "KR" }

// consensus is the newest report of every broker within kisOpinionDays, their mean opinion and target,
// and the 12-month forward EPS of the KIS research estimate. A stock without reports or estimate
// answers a snapshot of nulls: the source covers it and has nothing on it.
func (p kisConsensus) consensus(ctx context.Context, symbol string) (*ConsensusSnapshot, error) {
	now := time.Now().In(shared.Seoul)
	brokers, err := p.kis.brokerOpinions(ctx, symbol, now)
	if err != nil {
		return nil, err
	}
	eps, err := p.kis.forwardEPS(ctx, symbol, now)
	if err != nil {
		return nil, err
	}
	snap := &ConsensusSnapshot{EPS12M: eps, Brokers: brokers}
	snap.Opinion, snap.TargetPrice = meanConsensus(brokers)
	return snap, nil
}

// consensusAsOf is consensus as it stood at the end of day: the newest report of every broker within
// kisOpinionDays before it and their mean opinion and target. estimate-perform answers only the
// current estimate, so EPS12M is nil.
func (p kisConsensus) consensusAsOf(ctx context.Context, symbol string, day time.Time) (*ConsensusSnapshot, error) {
	brokers, err := p.kis.brokerOpinions(ctx, symbol, day.In(shared.Seoul))
	if err != nil {
		return nil, err
	}
	snap := &ConsensusSnapshot{Brokers: brokers}
	snap.Opinion, snap.TargetPrice = meanConsensus(brokers)
	return snap, nil
}

// meanConsensus is the mean broker opinion on the stockOpinions scale, rounded to the nearest step,
// and the mean broker target rounded to the won; nil where no broker gives one.
func meanConsensus(brokers []BrokerConsensus) (*string, *float64) {
	var opinion *string
	var target *float64
	var score, sum float64
	var opinions, targets int
	for _, b := range brokers {
		if b.Opinion != nil {
			score += float64(slices.Index(stockOpinions, *b.Opinion))
			opinions++
		}
		if b.TargetPrice != nil {
			sum += *b.TargetPrice
			targets++
		}
	}
	if opinions > 0 {
		opinion = &stockOpinions[int(math.Round(score/float64(opinions)))]
	}
	if targets > 0 {
		target = new(math.Round(sum / float64(targets)))
	}
	return opinion, target
}

// brokerOpinions returns the newest report of each broker on symbol within kisOpinionDays of now,
// sorted by broker name. A target price of 0 is a report without one.
func (c *kisClient) brokerOpinions(ctx context.Context, symbol string, now time.Time) ([]BrokerConsensus, error) {
	q := url.Values{
		"FID_COND_MRKT_DIV_CODE": {"J"},
		"FID_COND_SCR_DIV_CODE":  {"16633"},
		"FID_INPUT_ISCD":         {symbol},
		"FID_INPUT_DATE_1":       {now.AddDate(0, 0, -kisOpinionDays).Format(kisDay)},
		"FID_INPUT_DATE_2":       {now.Format(kisDay)},
	}
	body, err := c.call(ctx, kisOpinionPath, kisOpinionTR, q)
	if err != nil {
		return nil, err
	}
	var res struct {
		Output []struct {
			Date    string `json:"stck_bsop_date"`
			Broker  string `json:"mbcr_name"`
			Opinion string `json:"invt_opnn"`
			Target  string `json:"hts_goal_prc"`
		} `json:"output"`
	}
	if json.Unmarshal(body, &res) != nil {
		return nil, badKis(kisOpinionPath)
	}
	newest := map[string]string{} // broker → date of the kept report
	until := now.Format(kisDay)
	var out []BrokerConsensus
	for _, r := range res.Output {
		name := strings.TrimSpace(r.Broker)
		day, err := time.Parse(kisDay, r.Date)
		if err != nil || name == "" {
			return nil, badKis(kisOpinionPath)
		}
		if r.Date > until {
			continue // a report after the day asked for (consensusAsOf) must not count
		}
		var p numParser
		target := p.num(r.Target)
		if p.err != nil || target < 0 {
			return nil, badKis(kisOpinionPath)
		}
		b := BrokerConsensus{Broker: name, Opinion: kisOpinion(r.Opinion), ReportDate: new(day.Format(shared.DateLayout))}
		if target > 0 {
			b.TargetPrice = &target
		}
		// Rows come newest first; on the same date the first row wins.
		if d, seen := newest[name]; seen {
			if r.Date <= d {
				continue
			}
			out = slices.DeleteFunc(out, func(o BrokerConsensus) bool { return o.Broker == name })
		}
		newest[name] = r.Date
		out = append(out, b)
	}
	slices.SortFunc(out, func(a, b BrokerConsensus) int { return strings.Compare(a.Broker, b.Broker) })
	if out == nil {
		out = []BrokerConsensus{}
	}
	return out, nil
}

type kisEstimateRow struct {
	D1 string `json:"data1"`
	D2 string `json:"data2"`
	D3 string `json:"data3"`
	D4 string `json:"data4"`
	D5 string `json:"data5"`
}

func (r kisEstimateRow) values() []string { return []string{r.D1, r.D2, r.D3, r.D4, r.D5} }

// forwardEPS is the 12-month forward EPS of the KIS research estimate of symbol, or nil when KIS
// research does not estimate the stock. It blends the fiscal year running at the estimate date with
// the next one by the share of the running year still ahead, taken at the estimate date rather than
// today: the value then moves only when KIS revises its estimate (about monthly), not every day.
func (c *kisClient) forwardEPS(ctx context.Context, symbol string, now time.Time) (*float64, error) {
	body, err := c.call(ctx, kisEstimatePath, kisEstimateTR, url.Values{"SHT_CD": {symbol}})
	if err != nil {
		return nil, err
	}
	var res struct {
		Output1 struct {
			Code    string `json:"sht_cd"`
			EstDate string `json:"estdate"`
		} `json:"output1"`
		Output3 []kisEstimateRow `json:"output3"`
		Output4 []struct {
			Dt string `json:"dt"`
		} `json:"output4"`
	}
	if json.Unmarshal(body, &res) != nil {
		return nil, badKis(kisEstimatePath)
	}
	if strings.TrimSpace(res.Output1.Code) == "" || len(res.Output3) == 0 {
		return nil, nil
	}
	if len(res.Output3) < kisEstimateRows {
		// Some estimated stocks answer a shorter indicator table (2026-11: three rows for 11 of the grade
		// universe's large caps) whose EPS row cannot be told apart: no estimate, not a failed snapshot.
		return nil, nil
	}
	if len(res.Output3) != kisEstimateRows || len(res.Output4) == 0 || len(res.Output4) > len(kisEstimateRow{}.values()) {
		return nil, badKis(kisEstimatePath)
	}
	at := now
	if d := strings.TrimSpace(res.Output1.EstDate); d != "" {
		if at, err = time.ParseInLocation(kisDay, d, shared.Seoul); err != nil {
			return nil, badKis(kisEstimatePath)
		}
	}
	// ends[i] is the first day after fiscal year i ("2026.12E" ends before 2027-01-01).
	ends := make([]time.Time, len(res.Output4))
	for i, col := range res.Output4 {
		d, err := time.ParseInLocation("2006.01", strings.TrimSuffix(strings.TrimSpace(col.Dt), "E"), shared.Seoul)
		if err != nil || i > 0 && !d.After(ends[i-1].AddDate(0, -1, 0)) {
			return nil, badKis(kisEstimatePath)
		}
		ends[i] = d.AddDate(0, 1, 0)
	}
	cur := slices.IndexFunc(ends, func(end time.Time) bool { return end.After(at) })
	if cur < 0 || cur+1 >= len(ends) {
		return nil, nil // no estimate reaches 12 months past the estimate date
	}
	var p numParser
	row := res.Output3[kisEstimateEPS].values()
	thisYear, nextYear := p.num(row[cur])/kisEstimateScale, p.num(row[cur+1])/kisEstimateScale
	if p.err != nil {
		return nil, badKis(kisEstimatePath)
	}
	// A stale estimate dated before the running year started counts that year whole.
	ahead := min(1, ends[cur].Sub(at).Hours()/ends[cur].Sub(ends[cur].AddDate(-1, 0, 0)).Hours())
	return new(math.Round(ahead*thisYear + (1-ahead)*nextYear)), nil
}
