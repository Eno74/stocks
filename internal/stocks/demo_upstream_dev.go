//go:build dev

package stocks

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	kisapi "stocks/internal/brokerapi/kis"
	"stocks/internal/shared"
)

// The demo upstream stands in for the market data providers in a dev build: Toss (prices, candles, trades,
// listings, FX), the KIS overseas index chart and the two ECOS calls of the home tab. It listens on
// loopback and makes every number up: prices are a seeded random walk per symbol, the same on every
// call and every restart. Nothing here is real market data.

// demoListing is one made-up company of the demo watchlist.
type demoListing struct {
	symbol, name, market string
}

// demoListings are fictional companies: made-up prices and filings must not carry a real name or a
// real code. A KRX short code never has a letter in its second place and a US listed ticker never has
// a digit, so no code here can belong to a listed stock.
var demoListings = []demoListing{
	{"0DEMO1", "가람전자", "KOSPI"},
	{"0DEMO2", "누리반도체", "KOSPI"},
	{"0DEMO3", "다온바이오", "KOSDAQ"},
	{"0DEMO4", "라온모빌리티", "KOSPI"},
	{"0DEMO5", "마루에너지", "KOSPI"},
	{"0DEMO6", "보람소프트", "KOSDAQ"},
	{"ACM1", "Acme Robotics", "NASDAQ"},
	{"BRZ1", "Brazil Nut Foods", "NYSE"},
	{"CYN1", "Cyan Cloud Systems", "NASDAQ"},
	{"DLT1", "Delta Semiconductors", "NASDAQ"},
	{"EVG1", "Evergreen Power", "NYSE"},
	{"FLX1", "Flux Motors", "NASDAQ"},
}

// demoETFs are the made-up ETFs of the trading demo (internal/trading/demo_dev.go): Toss lists them as
// domestic ETFs and the KIS ETF quotation answers a made-up NAV a little under their walk's price.
var demoETFs = []demoListing{
	{"0DTF01", "가람 미국대형주", "KOSPI"},
	{"0DTF02", "가람 단기채권", "KOSPI"},
	{"0DTF03", "가람 코리아대형주", "KOSPI"},
	{"0DTF04", "누리 미국대형주", "KOSPI"},
}

func demoSymbols(market string) []string {
	var out []string
	for _, l := range demoListings {
		if (market == "KR") == krSymbolRe.MatchString(l.symbol) {
			out = append(out, l.symbol)
		}
	}
	return out
}

// demoEpoch is where every walk starts, so a bar keeps its value as the days go by.
var demoEpoch = time.Date(2023, 1, 2, 0, 0, 0, 0, time.UTC)

type demoBar struct {
	day                            time.Time // market-local midnight
	open, high, low, close, volume float64
}

type demoUpstream struct {
	url string

	mu     sync.Mutex
	series map[string][]demoBar // key -> bars up to the day they were built for
	built  map[string]string    // key -> that day
}

func demoSeed(key string) *rand.Rand {
	h := fnv.New64a()
	h.Write([]byte(key))
	return rand.New(rand.NewPCG(h.Sum64(), 0x5eed))
}

// demoStart is the first price of a walk and its yearly drift and daily volatility.
func demoStart(key string, index bool) (price, drift, vol float64) {
	r := demoSeed("start:" + key)
	switch {
	case index:
		base := map[string]float64{"KOSPI": 2400, "KOSDAQ": 780, "SPX": 4100, "COMP": 12500, ".DJI": 33500}[key]
		return base, 0.09, 0.009
	case krSymbolRe.MatchString(key):
		return math.Round((20000+r.Float64()*180000)/100) * 100, -0.05 + r.Float64()*0.30, 0.012 + r.Float64()*0.014
	default:
		return 40 + r.Float64()*360, -0.05 + r.Float64()*0.35, 0.012 + r.Float64()*0.016
	}
}

// demoMarketLoading is the market of key's walk and how much of its daily shock is that market's
// common factor, so that the walks of one market move together as listed stocks do.
func demoMarketLoading(key string, index bool) (market string, loading float64) {
	market = "US"
	if krSymbolRe.MatchString(key) || (index && (key == "KOSPI" || key == "KOSDAQ")) {
		market = "KR"
	}
	if index {
		return market, 0.95
	}
	return market, 0.3 + demoSeed("loading:"+key).Float64()*0.5
}

func roundPrice(v float64, krw bool) float64 {
	if krw {
		return math.Round(v/100) * 100
	}
	return math.Round(v*100) / 100
}

// bars is the daily walk of key from demoEpoch to now's market day, oldest first: one bar per weekday.
// The last bar is the running day and moves with the minute of now.
func (u *demoUpstream) bars(key string, index bool, loc *time.Location, now time.Time) []demoBar {
	local := now.In(loc)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	u.mu.Lock()
	defer u.mu.Unlock()
	stamp := today.Format(shared.DateLayout)
	if u.built[key] != stamp {
		price, drift, vol := demoStart(key, index)
		krw := !index && krSymbolRe.MatchString(key)
		r := demoSeed("walk:" + key)
		// Every walk of a market draws the same factor on the same weekday.
		market, loading := demoMarketLoading(key, index)
		factor, own := demoSeed("factor:"+market), math.Sqrt(1-loading*loading)
		var out []demoBar
		for d := time.Date(demoEpoch.Year(), demoEpoch.Month(), demoEpoch.Day(), 0, 0, 0, 0, loc); !d.After(today); d = d.AddDate(0, 0, 1) {
			if d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
				continue
			}
			open := price * (1 + r.NormFloat64()*vol*0.3)
			shock := loading*factor.NormFloat64() + own*r.NormFloat64()
			closing := open * math.Exp(drift/252+shock*vol)
			high := math.Max(open, closing) * (1 + math.Abs(r.NormFloat64())*vol*0.4)
			low := math.Min(open, closing) * (1 - math.Abs(r.NormFloat64())*vol*0.4)
			volume := math.Round(200000 + r.Float64()*1800000)
			if !index {
				open, closing, high, low = roundPrice(open, krw), roundPrice(closing, krw), roundPrice(high, krw), roundPrice(low, krw)
			}
			out = append(out, demoBar{d, open, high, low, closing, volume})
			price = closing
		}
		u.series[key], u.built[key] = out, stamp
	}
	out := slices.Clone(u.series[key])
	// The running day drifts from its open towards its close through the session.
	if n := len(out); n > 0 && out[n-1].day.Equal(today) {
		last := &out[n-1]
		done := math.Min(1, math.Max(0, (local.Sub(today).Hours()-9)/6.5))
		running := last.open + (last.close-last.open)*done
		if !index {
			running = roundPrice(running, krSymbolRe.MatchString(key))
		}
		last.close = running
		last.high, last.low = math.Max(last.open, running), math.Min(last.open, running)
		last.volume = math.Round(last.volume * math.Max(done, 0.05))
	}
	return out
}

func demoNum(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// startDemoUpstream serves the demo upstream on a loopback port until the process ends.
func startDemoUpstream() (*demoUpstream, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	u := &demoUpstream{url: "http://" + listener.Addr().String(), series: map[string][]demoBar{}, built: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /toss/oauth2/token", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"access_token":"demo","token_type":"Bearer","expires_in":86400}`)
	})
	mux.HandleFunc("GET /toss/api/v1/stocks", u.tossStocks)
	mux.HandleFunc("GET /toss/api/v1/stocks/all", u.tossListed)
	mux.HandleFunc("GET /toss/api/v1/prices", u.tossPrices)
	mux.HandleFunc("GET /toss/api/v1/candles", u.tossCandles)
	mux.HandleFunc("GET /toss/ws", u.tossStream)
	mux.HandleFunc("GET /toss/api/v1/market-indicators/prices", u.tossIndicatorPrices)
	mux.HandleFunc("GET /toss/api/v1/market-indicators/{code}/candles", u.tossIndicatorCandles)
	mux.HandleFunc("GET /toss/api/v1/exchange-rate", func(w http.ResponseWriter, _ *http.Request) {
		demoResult(w, map[string]string{"baseCurrency": "USD", "quoteCurrency": "KRW", "rate": "1392.5", "midRate": "1392.5"})
	})
	mux.HandleFunc("POST /kis/oauth2/tokenP", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"access_token":"demo","token_type":"Bearer","expires_in":86400}`)
	})
	mux.HandleFunc("GET /kis"+kisapi.IndexChartPath, u.kisIndexChart)
	mux.HandleFunc("GET /kis"+kisapi.ETFPricePath, u.kisETFPrice)
	// Every other KIS quotation is not emulated: the tables it would fill are seeded instead.
	mux.HandleFunc("/kis/", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"rt_cd":"1","msg_cd":"DEMO","msg1":"not emulated"}`)
	})
	mux.HandleFunc("GET /ecos/api/KeyStatisticList/", u.ecosKeyStatistics)
	mux.HandleFunc("GET /ecos/api/StatisticSearch/", u.ecosUsdKrw)
	// The weekly review's AI sentences: a fixed made-up answer whatever the numbers.
	mux.HandleFunc("POST /deepseek/chat/completions", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]string{"content": "이번 주 주문은 정기 적립과 현금 묶음에 몰렸고 거절은 가격 범위 검사 하나뿐이었습니다.\n" +
				"묶음 사이 수익률 차이가 크지 않아 특별히 먼저 볼 묶음은 없습니다.\n다음 주 휴장일과 지표 발표일의 주문 계획을 미리 확인하면 됩니다."}}},
			"usage": map[string]int{"prompt_tokens": 640, "completion_tokens": 120, "total_tokens": 760},
		})
	})
	go func() { _ = http.Serve(listener, mux) }()
	return u, nil
}

func demoResult(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"result": v})
}

// demoKnown reports whether the demo lists symbol: its own companies and the grade universe.
func demoKnown(symbol string) (demoListing, bool) {
	for _, l := range slices.Concat(demoListings, demoETFs) {
		if l.symbol == symbol {
			return l, true
		}
	}
	market := "NASDAQ"
	if krSymbolRe.MatchString(symbol) {
		market = "KOSPI"
	}
	if slices.Contains(gradeUniverses[stockMarketOf(symbol)], symbol) {
		return demoListing{symbol, "비교군 " + symbol, market}, true
	}
	return demoListing{}, false
}

func (u *demoUpstream) tossStocks(w http.ResponseWriter, r *http.Request) {
	out := []tossStockInfo{}
	for _, sym := range strings.Split(r.URL.Query().Get("symbols"), ",") {
		if l, ok := demoKnown(sym); ok {
			kind := "STOCK"
			if slices.Contains(demoETFs, l) {
				kind = tossETF
			}
			out = append(out, tossStockInfo{Symbol: l.symbol, Name: l.name, Market: l.market, Currency: stockCurrencyOf(l.symbol), Status: "ACTIVE",
				ListDate: "2015-03-02", SecurityType: kind})
		}
	}
	demoResult(w, out)
}

func (u *demoUpstream) tossListed(w http.ResponseWriter, r *http.Request) {
	out := []map[string]string{}
	for _, l := range demoListings {
		if l.market == r.URL.Query().Get("market") {
			out = append(out, map[string]string{"symbol": l.symbol, "name": l.name})
		}
	}
	demoResult(w, out)
}

// demoPrice is the last price of a walk and when it traded: now during the session, the close after it.
func demoPrice(symbol string, bars []demoBar, now time.Time) map[string]string {
	last := bars[len(bars)-1]
	at := last.day.Add(15*time.Hour + 30*time.Minute)
	if now.Before(at) && now.After(last.day.Add(9*time.Hour)) {
		at = now.Truncate(time.Second)
	}
	return map[string]string{"symbol": symbol, "timestamp": at.Format(time.RFC3339), "lastPrice": demoNum(last.close)}
}

func (u *demoUpstream) tossPrices(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	out := []map[string]string{}
	for _, sym := range strings.Split(r.URL.Query().Get("symbols"), ",") {
		if _, ok := demoKnown(sym); ok {
			out = append(out, demoPrice(sym, u.bars(sym, false, stockLocation(sym), now), now))
		}
	}
	demoResult(w, out)
}

func (u *demoUpstream) tossIndicatorPrices(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	out := []map[string]string{}
	for _, code := range strings.Split(r.URL.Query().Get("symbols"), ",") {
		if slices.Contains(candleIndexCodes, code) {
			out = append(out, demoPrice(code, u.bars(code, true, shared.Seoul, now), now))
		}
	}
	demoResult(w, out)
}

// demoCandlePage answers one Toss candle page: the count newest bars before the cursor, newest first.
func demoCandlePage(w http.ResponseWriter, r *http.Request, bars []demoBar) {
	q := r.URL.Query()
	count, err := strconv.Atoi(q.Get("count"))
	if err != nil || count < 1 || count > 200 {
		http.Error(w, `{"error":{"code":"invalid-request"}}`, http.StatusBadRequest)
		return
	}
	if before := q.Get("before"); before != "" {
		cut, err := time.Parse(time.RFC3339, before)
		if err != nil {
			http.Error(w, `{"error":{"code":"invalid-request"}}`, http.StatusBadRequest)
			return
		}
		n, _ := slices.BinarySearchFunc(bars, cut, func(b demoBar, t time.Time) int { return b.day.Compare(t) })
		bars = bars[:n]
	}
	type candle struct {
		Timestamp string `json:"timestamp"`
		Open      string `json:"openPrice"`
		High      string `json:"highPrice"`
		Low       string `json:"lowPrice"`
		Close     string `json:"closePrice"`
		Volume    string `json:"volume"`
	}
	page := struct {
		Candles    []candle `json:"candles"`
		NextBefore *string  `json:"nextBefore"`
	}{Candles: []candle{}}
	for i := len(bars) - 1; i >= 0 && len(page.Candles) < count; i-- {
		b := bars[i]
		page.Candles = append(page.Candles, candle{b.day.Format(time.RFC3339), demoNum(b.open), demoNum(b.high), demoNum(b.low), demoNum(b.close), demoNum(b.volume)})
	}
	if len(bars) > count {
		next := bars[len(bars)-count].day.Format(time.RFC3339)
		page.NextBefore = &next
	}
	demoResult(w, page)
}

// demoMinuteBars splits the running day of a walk into one-minute bars up to now.
func demoMinuteBars(key string, day demoBar, now time.Time, krw bool) []demoBar {
	open := day.day.Add(9 * time.Hour)
	minutes := int(math.Min(390, now.Sub(open).Minutes()))
	if minutes <= 0 {
		return nil
	}
	r := demoSeed("minute:" + key + day.day.Format(shared.DateLayout))
	out := make([]demoBar, 0, minutes)
	price := day.open
	for i := range minutes {
		// Pulled towards the day's running close, so the last bar meets the quote.
		target := day.open + (day.close-day.open)*float64(i+1)/float64(minutes)
		next := roundPrice(target+(price-target)*0.6+r.NormFloat64()*day.open*0.0006, krw)
		if i == minutes-1 {
			next = day.close
		}
		out = append(out, demoBar{open.Add(time.Duration(i) * time.Minute), price, math.Max(price, next), math.Min(price, next), next, math.Round(500 + r.Float64()*4000)})
		price = next
	}
	return out
}

func (u *demoUpstream) tossCandles(w http.ResponseWriter, r *http.Request) {
	symbol := r.URL.Query().Get("symbol")
	if _, ok := demoKnown(symbol); !ok {
		http.Error(w, `{"error":{"code":"not-found"}}`, http.StatusNotFound)
		return
	}
	now := time.Now()
	bars := u.bars(symbol, false, stockLocation(symbol), now)
	if r.URL.Query().Get("interval") == "1m" {
		// Minute bars exist for the running day only.
		bars = demoMinuteBars(symbol, bars[len(bars)-1], now, krSymbolRe.MatchString(symbol))
	}
	demoCandlePage(w, r, bars)
}

func (u *demoUpstream) tossIndicatorCandles(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("code")
	if !slices.Contains(candleIndexCodes, code) {
		http.Error(w, `{"error":{"code":"not-found"}}`, http.StatusNotFound)
		return
	}
	demoCandlePage(w, r, u.bars(code, true, shared.Seoul, time.Now()))
}

// kisETFPrice answers KIS's ETF quotation of a demo ETF: its walk's last price over a made-up NAV
// (the nth ETF 0.15n% under it), the previous NAV and a tracking error.
func (u *demoUpstream) kisETFPrice(w http.ResponseWriter, r *http.Request) {
	symbol := r.URL.Query().Get("FID_INPUT_ISCD")
	i := slices.IndexFunc(demoETFs, func(l demoListing) bool { return l.symbol == symbol })
	if i < 0 {
		fmt.Fprint(w, `{"rt_cd":"1","msg_cd":"DEMO","msg1":"not a demo ETF"}`)
		return
	}
	bars := u.bars(symbol, false, shared.Seoul, time.Now())
	last, prev := bars[len(bars)-1], bars[len(bars)-2]
	nav := math.Round(last.close*(1-0.0015*float64(i+1))*100) / 100
	prevNAV := math.Round(prev.close*(1-0.0015*float64(i+1))*100) / 100
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"rt_cd": "0", "msg_cd": "MCA00000", "output": map[string]string{
		"stck_prpr": demoNum(math.Round(last.close)), "nav": demoNum(nav), "prdy_last_nav": demoNum(prevNAV), "trc_errt": "0.12"}})
}

// kisIndexChart answers the overseas index daily chart: the latest quote and the kisIndexPageSize
// newest bars up to FID_INPUT_DATE_2.
func (u *demoUpstream) kisIndexChart(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	code := q.Get("FID_INPUT_ISCD")
	to, err := time.ParseInLocation(kisDay, q.Get("FID_INPUT_DATE_2"), newYork)
	if err != nil || !slices.Contains([]string{"SPX", "COMP", ".DJI"}, code) {
		fmt.Fprint(w, `{"rt_cd":"1","msg_cd":"DEMO","msg1":"unknown index"}`)
		return
	}
	bars := u.bars(code, true, newYork, time.Now())
	last, prev := bars[len(bars)-1], bars[len(bars)-2]
	change := last.close - prev.close
	sign := "2"
	if change < 0 {
		sign = "5"
	}
	type row struct {
		Date   string `json:"stck_bsop_date"`
		Open   string `json:"ovrs_nmix_oprc"`
		High   string `json:"ovrs_nmix_hgpr"`
		Low    string `json:"ovrs_nmix_lwpr"`
		Close  string `json:"ovrs_nmix_prpr"`
		Volume string `json:"acml_vol"`
	}
	rows := []row{}
	for i := len(bars) - 1; i >= 0 && len(rows) < kisIndexPageSize; i-- {
		if b := bars[i]; !b.day.After(to) {
			rows = append(rows, row{b.day.Format(kisDay), fmt.Sprintf("%.2f", b.open), fmt.Sprintf("%.2f", b.high), fmt.Sprintf("%.2f", b.low), fmt.Sprintf("%.2f", b.close), demoNum(b.volume)})
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"rt_cd": "0", "msg_cd": "MCA00000",
		"output1": map[string]string{
			"ovrs_nmix_prpr": fmt.Sprintf("%.2f", last.close), "ovrs_nmix_prdy_vrss": fmt.Sprintf("%.2f", math.Abs(change)),
			"prdy_vrss_sign": sign, "prdy_ctrt": fmt.Sprintf("%.2f", math.Abs(change/prev.close*100)),
		},
		"output2": rows,
	})
}

func (u *demoUpstream) ecosKeyStatistics(w http.ResponseWriter, _ *http.Request) {
	day := time.Now().In(shared.Seoul).AddDate(0, 0, -1)
	type row struct {
		Class string `json:"CLASS_NAME"`
		Name  string `json:"KEYSTAT_NAME"`
		Value string `json:"DATA_VALUE"`
		Cycle string `json:"CYCLE"`
		Unit  string `json:"UNIT_NAME"`
	}
	daily, monthly := day.Format("20060102"), day.AddDate(0, -1, 0).Format("200601")
	_ = json.NewEncoder(w).Encode(map[string]any{"KeyStatisticList": map[string]any{"row": []row{
		{"시장금리", "한국은행 기준금리", "2.75", daily, "%"},
		{"시장금리", "국고채수익률(3년)", "2.94", daily, "%"},
		{"환율", "원/달러 환율(종가)", "1,391.20", daily, "원"},
		{"소비자/생산자 물가", "소비자물가지수", "118.42", monthly, "2020=100"},
	}}})
}

func (u *demoUpstream) ecosUsdKrw(w http.ResponseWriter, _ *http.Request) {
	type row struct {
		Time  string `json:"TIME"`
		Value string `json:"DATA_VALUE"`
	}
	rows := []row{}
	r := demoSeed("usdkrw")
	rate := 1370.0
	end := time.Now().In(shared.Seoul)
	for d := end.AddDate(0, 0, -92); !d.After(end); d = d.AddDate(0, 0, 1) {
		if d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
			continue
		}
		rate += r.NormFloat64() * 4
		rows = append(rows, row{d.Format("20060102"), fmt.Sprintf("%.1f", rate)})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"StatisticSearch": map[string]any{"row": rows}})
}

// tossStream stands in for the Toss trade stream: it confirms every declared trade topic and then, four
// times a second, sends a made-up trade of one declared symbol whose demo session is open (weekdays 09:00 to
// 15:30 in its market, as the walks have it), a few ticks around the walk's running price.
func (u *demoUpstream) tossStream(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	ctx := r.Context()
	var mu sync.Mutex
	var topics []string
	go func() {
		defer conn.CloseNow()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var items []tossDeclareItem
			if json.Unmarshal(data, &items) != nil {
				continue // PING
			}
			subscribed := []string{}
			for _, it := range items {
				for _, code := range it.Codes {
					subscribed = append(subscribed, it.Type+":"+code)
				}
			}
			mu.Lock()
			topics = subscribed
			mu.Unlock()
			ack, _ := json.Marshal(map[string]any{"type": "subscriptions", "subscribed": subscribed})
			if conn.Write(ctx, websocket.MessageText, ack) != nil {
				return
			}
		}
	}()
	r2 := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 0x7ade))
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		mu.Lock()
		if len(topics) == 0 {
			mu.Unlock()
			continue
		}
		topic := topics[r2.IntN(len(topics))]
		mu.Unlock()
		_, sym, ok := tossTopicSymbol(topic)
		if !ok {
			continue
		}
		now := time.Now()
		local := now.In(stockLocation(sym))
		minute := local.Hour()*60 + local.Minute()
		if local.Weekday() == time.Saturday || local.Weekday() == time.Sunday || minute < 9*60 || minute >= 15*60+30 {
			continue
		}
		bars := u.bars(sym, false, stockLocation(sym), now)
		krw := krSymbolRe.MatchString(sym)
		step, volume := 0.01, float64(1+r2.IntN(300))
		if krw {
			step, volume = 100, float64(1+r2.IntN(1500))
		}
		price := roundPrice(bars[len(bars)-1].close+float64(r2.IntN(5)-2)*step, krw)
		msg, _ := json.Marshal(map[string]any{"type": "message", "topic": topic, "data": map[string]string{
			"price": demoNum(price), "volume": demoNum(volume), "timestamp": now.Format("2006-01-02T15:04:05.000Z07:00"),
		}})
		if conn.Write(ctx, websocket.MessageText, msg) != nil {
			return
		}
	}
}
