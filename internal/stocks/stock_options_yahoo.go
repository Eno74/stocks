package stocks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"stocks/internal/shared"
)

// The option collector reads Yahoo's option chains (/v7/finance/options/<symbol>), the same
// unofficial source as the daily history (stock_history_yahoo.go): no key and no contract, for the
// owner's own research only. The chain needs a session: a cookie from Yahoo's cookie host and the
// crumb Yahoo issues for it, kept in memory and fetched again when Yahoo refuses it.
//
// It runs after the US candle collection of a New York trading day, once per tracked US symbol and
// day, and only while Yahoo's quote is that day's close: a later run (a restart the next morning)
// finds the quotes of the next session and leaves the day out. A symbol without listed options or
// without priced quotes around 30 days is skipped. Any other failure ends the run, logged once until
// a run succeeds; nothing else reads the rows.

const (
	// yahooCookieURL answers with the session cookie the crumb belongs to (its status is 404).
	yahooCookieURL = "https://fc.yahoo.com/"
	// optionGap spaces the option calls: up to four per symbol (the first chain, two around 30 days,
	// the expiry after earnings).
	optionGap = time.Second
)

var (
	// errYahooRefused is a crumb or chain call Yahoo answered 401 or 403: the session is stale.
	errYahooRefused = errors.New("yahoo: session refused")
	// errOptionsSkipped is a symbol with no listed options, no quote of the day or no priced 30 days.
	errOptionsSkipped = errors.New("options: nothing to store")
)

type optionCollector struct {
	s         *Server
	base      string
	cookieURL string
	gap       time.Duration
	last      time.Time // previous call
	// cookie and crumb are the Yahoo session; empty until the first chain call.
	cookie, crumb string
	failing       bool
}

func newOptionCollector(s *Server) *optionCollector {
	return &optionCollector{s: s, base: shared.EnvOr("YAHOO_BASE_URL", "https://query1.finance.yahoo.com"),
		cookieURL: yahooCookieURL, gap: optionGap}
}

// yahooOptionChain is one chain answer: the underlying's quote, every listed expiry, and the calls
// and puts of one of them.
type yahooOptionChain struct {
	price      float64
	marketTime int64   // Unix seconds of the regular-session price
	earnings   []int64 // Unix seconds of the earnings dates Yahoo reports, any order
	estimated  bool    // Yahoo marks the earnings date an estimate
	expiries   []int64 // Unix seconds of 00:00 UTC of each expiry date, ascending
	expiry     int64
	calls      []optionQuote
	puts       []optionQuote
}

// collect stores the snapshots of the tracked US symbols for the New York trading day settled at now.
// Symbols stay out of the log.
func (c *optionCollector) collect(ctx context.Context, now time.Time) {
	day := settledDate(newYork, now)
	if d, err := time.ParseInLocation(shared.DateLayout, day, newYork); err != nil || !nyseTradingDay(d.Add(12*time.Hour)) {
		return
	}
	symbols, err := c.s.trackedSymbols(ctx, "US")
	if err != nil {
		log.Printf("options: symbols: %v", err)
		return
	}
	stored, skipped := 0, 0
	for _, sym := range symbols {
		var done bool
		if err := c.s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM stock_option_snapshots WHERE symbol = ? AND date = ?)`,
			sym, day).Scan(&done); err != nil {
			log.Printf("options: read: %v", err)
			return
		}
		if done {
			continue
		}
		snap, err := c.snapshot(ctx, strings.ReplaceAll(sym, ".", "-"), day)
		if err == nil {
			err = storeOptionSnapshot(ctx, c.s, sym, snap)
		}
		switch {
		case err == nil:
			stored++
		case errors.Is(err, errOptionsSkipped), errors.Is(err, errYahooNotListed):
			skipped++
		default:
			if ctx.Err() != nil {
				return
			}
			if !c.failing {
				log.Printf("options: %v; skipped until Yahoo answers again", err)
				c.failing = true
			}
			return
		}
	}
	if err := pruneOptionSnapshots(ctx, c.s, symbols); err != nil {
		log.Printf("options: prune: %v", err)
	}
	if c.failing {
		log.Print("options: Yahoo answering again")
		c.failing = false
	}
	if len(symbols) > 0 {
		log.Printf("options %s: %d symbols, %d stored, %d skipped", day, len(symbols), stored, skipped)
	}
}

// snapshot reads ysym's chains for day's close.
func (c *optionCollector) snapshot(ctx context.Context, ysym, day string) (OptionSnapshot, error) {
	first, err := c.chain(ctx, ysym, 0)
	if err != nil {
		return OptionSnapshot{}, err
	}
	if time.Unix(first.marketTime, 0).In(newYork).Format(shared.DateLayout) != day || !finitePositive(first.price) {
		return OptionSnapshot{}, errOptionsSkipped
	}
	chains := map[int64]yahooOptionChain{first.expiry: first}
	chainOf := func(expiry int64) (yahooOptionChain, error) {
		if ch, ok := chains[expiry]; ok {
			return ch, nil
		}
		ch, err := c.chain(ctx, ysym, expiry)
		if err == nil && ch.expiry != expiry {
			err = errors.New("options: chain of another expiry")
		}
		if err != nil {
			return ch, err
		}
		chains[expiry] = ch
		return ch, nil
	}
	expiryDate := func(ts int64) string { return time.Unix(ts, 0).UTC().Format(shared.DateLayout) }

	// The expiries just before (at least optionMinDays away) and after optionTargetDays.
	var nearTs, farTs int64
	for _, ts := range first.expiries {
		switch days := dayDiff(day, expiryDate(ts)); {
		case days >= optionMinDays && days <= optionTargetDays:
			nearTs = ts
		case days > optionTargetDays && farTs == 0:
			farTs = ts
		}
	}
	var near, far *optionSmile
	for _, it := range []struct {
		ts  int64
		out **optionSmile
	}{{nearTs, &near}, {farTs, &far}} {
		if it.ts == 0 {
			continue
		}
		ch, err := chainOf(it.ts)
		if err != nil {
			return OptionSnapshot{}, err
		}
		if sm, ok := smileOf(ch.calls, ch.puts, float64(dayDiff(day, expiryDate(it.ts)))/365); ok {
			*it.out = &sm
		}
	}
	iv, skew, ok := constantMaturity(near, far)
	if !ok {
		return OptionSnapshot{}, errOptionsSkipped
	}
	out := OptionSnapshot{Date: day, Price: first.price, IV: iv, Skew: skew}

	earnings := ""
	for _, ts := range first.earnings {
		d := time.Unix(ts, 0).In(newYork).Format(shared.DateLayout)
		if ts > 0 && d >= day && d <= addDate(day, optionEarningsDays) && (earnings == "" || d < earnings) {
			earnings = d
		}
	}
	if earnings == "" {
		return out, nil
	}
	out.EarningsDate, out.EarningsEstimated = &earnings, first.estimated
	// The release may come after the close, so an expiry on its date may not see it.
	i := slices.IndexFunc(first.expiries, func(ts int64) bool { return expiryDate(ts) > earnings })
	if i < 0 {
		return out, nil
	}
	ch, err := chainOf(first.expiries[i])
	if err != nil {
		return OptionSnapshot{}, err
	}
	if move, ok := straddleMove(ch.calls, ch.puts); ok {
		out.Move, out.MoveExpiry = &move, new(expiryDate(first.expiries[i]))
	}
	return out, nil
}

// chain asks Yahoo for ysym's chain of expiry (0: the nearest), starting a session first when there is
// none and once more when Yahoo refuses the one it has.
func (c *optionCollector) chain(ctx context.Context, ysym string, expiry int64) (yahooOptionChain, error) {
	fresh := false
	if c.crumb == "" {
		if err := c.session(ctx); err != nil {
			return yahooOptionChain{}, err
		}
		fresh = true
	}
	q := url.Values{"crumb": {c.crumb}}
	if expiry != 0 {
		q.Set("date", strconv.FormatInt(expiry, 10))
	}
	data, status, err := c.get(ctx, c.base+"/v7/finance/options/"+url.PathEscape(ysym)+"?"+q.Encode())
	switch {
	case err != nil:
		return yahooOptionChain{}, fmt.Errorf("options: %w", err)
	case (status == http.StatusUnauthorized || status == http.StatusForbidden) && !fresh:
		c.cookie, c.crumb = "", ""
		return c.chain(ctx, ysym, expiry)
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return yahooOptionChain{}, errYahooRefused
	case status == http.StatusNotFound:
		return yahooOptionChain{}, errYahooNotListed
	case status != http.StatusOK:
		return yahooOptionChain{}, fmt.Errorf("options: status %d", status)
	}
	return parseYahooOptions(data)
}

// session gets a cookie and its crumb.
func (c *optionCollector) session(ctx context.Context) error {
	c.cookie, c.crumb = "", ""
	if err := shared.Sleep(ctx, time.Until(c.last.Add(c.gap))); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cookieURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", yahooUserAgent)
	_, _, header, err := readStockResponse(req)
	c.last = time.Now()
	if err != nil {
		return fmt.Errorf("cookie: %w", err)
	}
	var pairs []string
	for _, ck := range (&http.Response{Header: header}).Cookies() {
		pairs = append(pairs, ck.Name+"="+ck.Value)
	}
	if len(pairs) == 0 {
		return errors.New("cookie: none set")
	}
	c.cookie = strings.Join(pairs, "; ")
	data, status, err := c.get(ctx, c.base+"/v1/test/getcrumb")
	switch {
	case err != nil:
		return fmt.Errorf("crumb: %w", err)
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return errYahooRefused
	case status != http.StatusOK:
		return fmt.Errorf("crumb: status %d", status)
	}
	crumb := strings.TrimSpace(string(data))
	if crumb == "" || len(crumb) > 64 || strings.ContainsAny(crumb, " <{\"") {
		return errors.New("crumb: unreadable answer")
	}
	c.crumb = crumb
	return nil
}

// get sends a GET with the session cookie, spaced by the collector's gap. It asks for no content type:
// the crumb is plain text and Yahoo answers 406 to an Accept it cannot meet. Errors carry no URL.
func (c *optionCollector) get(ctx context.Context, target string) ([]byte, int, error) {
	if err := shared.Sleep(ctx, time.Until(c.last.Add(c.gap))); err != nil {
		return nil, 0, err
	}
	defer func() { c.last = time.Now() }()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", yahooUserAgent)
	req.Header.Set("Cookie", c.cookie)
	data, status, _, err := readStockResponse(req)
	return data, status, err
}

// parseYahooOptions reads one chain answer. An answer without a result is a symbol Yahoo does not
// list; one without expiries has no options.
func parseYahooOptions(data []byte) (yahooOptionChain, error) {
	type contract struct {
		Strike float64 `json:"strike"`
		Bid    float64 `json:"bid"`
		Ask    float64 `json:"ask"`
	}
	var env struct {
		OptionChain struct {
			Result []struct {
				ExpirationDates []int64 `json:"expirationDates"`
				Quote           struct {
					RegularMarketPrice     float64 `json:"regularMarketPrice"`
					RegularMarketTime      int64   `json:"regularMarketTime"`
					EarningsTimestamp      int64   `json:"earningsTimestamp"`
					EarningsTimestampStart int64   `json:"earningsTimestampStart"`
					IsEarningsDateEstimate bool    `json:"isEarningsDateEstimate"`
				} `json:"quote"`
				Options []struct {
					ExpirationDate int64      `json:"expirationDate"`
					Calls          []contract `json:"calls"`
					Puts           []contract `json:"puts"`
				} `json:"options"`
			} `json:"result"`
		} `json:"optionChain"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return yahooOptionChain{}, errors.New("options: unreadable answer")
	}
	if len(env.OptionChain.Result) == 0 {
		return yahooOptionChain{}, errYahooNotListed
	}
	r := env.OptionChain.Result[0]
	if len(r.ExpirationDates) == 0 || len(r.Options) == 0 {
		return yahooOptionChain{}, errOptionsSkipped
	}
	o := r.Options[0]
	quotes := func(in []contract) []optionQuote {
		out := make([]optionQuote, 0, len(in))
		for _, x := range in {
			out = append(out, optionQuote{x.Strike, x.Bid, x.Ask})
		}
		return out
	}
	expiries := slices.Clone(r.ExpirationDates)
	slices.Sort(expiries)
	return yahooOptionChain{
		price: r.Quote.RegularMarketPrice, marketTime: r.Quote.RegularMarketTime,
		earnings:  []int64{r.Quote.EarningsTimestamp, r.Quote.EarningsTimestampStart},
		estimated: r.Quote.IsEarningsDateEstimate,
		expiries:  expiries, expiry: o.ExpirationDate, calls: quotes(o.Calls), puts: quotes(o.Puts),
	}, nil
}
