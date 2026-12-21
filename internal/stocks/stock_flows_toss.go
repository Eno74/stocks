package stocks

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"time"

	"stocks/internal/shared"
)

// tossFlowPage is the most days one Toss trading-trend answer holds.
const tossFlowPage = 100

// creditTrades is the daily margin loan balance (신용융자, Toss credit-trades) of the domestic symbol up
// to the Seoul date to, newest first, at most tossFlowPage days: the balance in shares and its percent
// of the listed shares (Toss sends a fraction). Toss publishes a day the next morning. A symbol Toss
// does not know answers no rows.
func (c *tossClient) creditTrades(ctx context.Context, symbol, _, to string) ([]flowRow, error) {
	path := "/api/v1/stocks/" + symbol + "/credit-trades"
	var page struct {
		Records []struct {
			Date       string `json:"date"`
			MarginLoan *struct {
				Balance string  `json:"balanceQuantity"`
				Rate    *string `json:"balanceRate"`
			} `json:"marginLoan"`
		} `json:"records"`
	}
	err := c.call(ctx, path, url.Values{"count": {strconv.Itoa(tossFlowPage)}, "until": {to}}, &page)
	if errors.Is(err, errStockNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]flowRow, 0, len(page.Records))
	for _, r := range page.Records {
		if _, err := time.Parse(shared.DateLayout, r.Date); err != nil {
			return nil, badToss(path)
		}
		if r.MarginLoan == nil {
			continue
		}
		balance, err := sentimentNumber(r.MarginLoan.Balance)
		if err != nil || balance < 0 {
			return nil, badToss(path)
		}
		row := flowRow{date: r.Date, credit: new(balance)}
		if r.MarginLoan.Rate != nil {
			rate, err := sentimentNumber(*r.MarginLoan.Rate)
			if err != nil || rate < 0 {
				return nil, badToss(path)
			}
			row.creditRate = new(rate * 100)
		}
		out = append(out, row)
	}
	return out, nil
}
