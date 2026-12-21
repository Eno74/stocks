package toss

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"stocks/internal/brokerapi"
)

// Assets is the read-only asset capability of the client (docs/trading.md 3): what one account holds
// (GET /api/v1/holdings) and, when it was made without an account, the account list
// (GET /api/v1/accounts), read once to find the one brokerage account. It reaches nothing else: no
// order, buying-power, transaction or conditional-order path. Of the account list it reads the
// sequence numbers and types only, never the account numbers. It shares the client's token with
// Market and Trader.
type Assets struct {
	c       *Client
	mu      sync.Mutex
	account string // the account header's value; "" until the account list named it
}

// Assets returns the asset capability of the account accountSeq, or of the one brokerage account the
// account list names when accountSeq is ""; ErrAccount when accountSeq is not a number.
func (c *Client) Assets(accountSeq string) (*Assets, error) {
	if accountSeq != "" && !ValidAccount(accountSeq) {
		return nil, ErrAccount
	}
	return &Assets{c: c, account: accountSeq}, nil
}

// ErrNoAccount is an account list without exactly one brokerage account: TOSS_ACCOUNT_SEQ must name it.
var ErrNoAccount = errors.New("toss account list has no single brokerage account")

// get GETs path, which carries the account header when account is set, and decodes result into out.
// Only the account list (without the header) and the holdings (with it) are sent; anything else is
// ErrPathNotAllowed before a token is issued. A refused answer or a malformed one is
// brokerapi.ErrUpstream.
func (a *Assets) get(ctx context.Context, path, account string, out any) error {
	if (path != "/api/v1/accounts" || account != "") && (path != "/api/v1/holdings" || account == "") {
		log.Printf("toss GET %s: refused, outside the asset allowlist", path)
		return ErrPathNotAllowed
	}
	data, status, _, err := a.c.send(ctx, call{method: http.MethodGet, path: path, account: account, again: true, label: "GET " + path})
	if err != nil {
		return err
	}
	if status/100 != 2 {
		hint := ""
		if status == http.StatusForbidden {
			hint = " (allowed IP?)"
		}
		log.Printf("toss GET %s: status %d %s%s", path, status, errorCode(data), hint)
		return brokerapi.ErrUpstream
	}
	return decodeResult("GET "+path, data, out)
}

// accountSeq is the account to read: the one given, else the one brokerage account of the account
// list, remembered once found.
func (a *Assets) accountSeq(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.account != "" {
		return a.account, nil
	}
	var res []struct {
		Seq  json.Number `json:"accountSeq"`
		Type string      `json:"accountType"`
	}
	if err := a.get(ctx, "/api/v1/accounts", "", &res); err != nil {
		return "", err
	}
	var found []string
	for _, r := range res {
		if r.Type == "BROKERAGE" && ValidAccount(r.Seq.String()) {
			found = append(found, r.Seq.String())
		}
	}
	if len(found) != 1 {
		log.Printf("toss GET /api/v1/accounts: %d brokerage accounts, set TOSS_ACCOUNT_SEQ", len(found))
		return "", ErrNoAccount
	}
	a.account = found[0]
	return a.account, nil
}

// Money is an amount of the account in each currency: won of the KRX stocks, dollars of the US ones.
type Money struct{ KRW, USD float64 }

// Position is one stock the account holds as Toss values it, in its Currency: Quantity shares (Toss
// sells fractions), their average purchase price, the latest price, what they cost, their market value
// and the profit on it before selling costs, and today's profit. Rates are fractions (0.1 is 10%).
type Position struct {
	Symbol, Name     string
	Market, Currency string // "KR" and "KRW", or "US" and "USD"
	Quantity         float64
	AvgPrice, Price  float64
	Cost, Value      float64
	PnL, PnLRate     float64
	DayPnL, DayRate  float64
}

// Portfolio is what an account holds (KRX and US stocks; Toss leaves options and bonds out): its
// positions and their sums by currency, with Toss's rates of the whole, every dollar amount in won at
// the current rate.
type Portfolio struct {
	Positions                []Position
	Cost, Value, PnL, DayPnL Money
	PnLRate, DayRate         float64
}

type moneyJSON struct {
	KRW string `json:"krw"`
	USD string `json:"usd"`
}

// decimals reads Toss's decimal strings, negative ones included, and remembers whether one did not
// read (an empty one among them).
type decimals struct{ bad bool }

func (d *decimals) of(s string) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		d.bad = true
		return 0
	}
	return v
}

func (d *decimals) money(m moneyJSON) Money { return Money{KRW: d.of(m.KRW), USD: d.of(m.USD)} }

// Holdings reads what the account holds (GET /api/v1/holdings), whoever bought it. ErrNoAccount when
// no account was given and the account list does not name exactly one brokerage account.
func (a *Assets) Holdings(ctx context.Context) (Portfolio, error) {
	account, err := a.accountSeq(ctx)
	if err != nil {
		return Portfolio{}, err
	}
	var res struct {
		Cost  moneyJSON `json:"totalPurchaseAmount"`
		Value struct {
			Amount moneyJSON `json:"amount"`
		} `json:"marketValue"`
		PnL struct {
			Amount moneyJSON `json:"amount"`
			Rate   string    `json:"rate"`
		} `json:"profitLoss"`
		Day struct {
			Amount moneyJSON `json:"amount"`
			Rate   string    `json:"rate"`
		} `json:"dailyProfitLoss"`
		Items []struct {
			Symbol   string `json:"symbol"`
			Name     string `json:"name"`
			Market   string `json:"marketCountry"`
			Currency string `json:"currency"`
			Quantity string `json:"quantity"`
			Price    string `json:"lastPrice"`
			AvgPrice string `json:"averagePurchasePrice"`
			Value    struct {
				Cost   string `json:"purchaseAmount"`
				Amount string `json:"amount"`
			} `json:"marketValue"`
			PnL struct {
				Amount string `json:"amount"`
				Rate   string `json:"rate"`
			} `json:"profitLoss"`
			Day struct {
				Amount string `json:"amount"`
				Rate   string `json:"rate"`
			} `json:"dailyProfitLoss"`
		} `json:"items"`
	}
	if err := a.get(ctx, "/api/v1/holdings", account, &res); err != nil {
		return Portfolio{}, err
	}
	var d decimals
	p := Portfolio{Cost: d.money(res.Cost), Value: d.money(res.Value.Amount), PnL: d.money(res.PnL.Amount),
		DayPnL: d.money(res.Day.Amount), PnLRate: d.of(res.PnL.Rate), DayRate: d.of(res.Day.Rate)}
	if d.bad {
		log.Print("toss GET /api/v1/holdings: malformed summary")
		return Portfolio{}, brokerapi.ErrUpstream
	}
	p.Positions = make([]Position, 0, len(res.Items))
	for _, it := range res.Items {
		pos := Position{Symbol: it.Symbol, Name: strings.TrimSpace(it.Name), Market: it.Market, Currency: it.Currency,
			Quantity: d.of(it.Quantity), Price: d.of(it.Price), AvgPrice: d.of(it.AvgPrice), Cost: d.of(it.Value.Cost),
			Value: d.of(it.Value.Amount), PnL: d.of(it.PnL.Amount), PnLRate: d.of(it.PnL.Rate), DayPnL: d.of(it.Day.Amount),
			DayRate: d.of(it.Day.Rate)}
		known := it.Market == "KR" && it.Currency == "KRW" || it.Market == "US" && it.Currency == "USD"
		if d.bad || it.Symbol == "" || !known {
			log.Print("toss GET /api/v1/holdings: malformed holding")
			return Portfolio{}, brokerapi.ErrUpstream
		}
		if pos.Name == "" {
			pos.Name = pos.Symbol
		}
		p.Positions = append(p.Positions, pos)
	}
	return p, nil
}
