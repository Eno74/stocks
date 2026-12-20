package stocks

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"stocks/internal/shared"
)

// 공공데이터포털 (free key DATA_GO_KR_API_KEY): domestic dividend record dates (금융위원회_주식배당정보,
// getDiviInfo_V2) and mandatory lock-up releases (금융위원회_주식발행정보, getLockUpRetuInfo_V3). The
// data is the Korea Securities Depository's, under KOGL type 2 (attribution, non-commercial); the web
// shows the attribution. The key needs 활용신청 for both datasets. Symbols are looked up by the ISIN
// Toss reports; the lock-up dataset is searched by the company's registration number (crno), which
// getItemBasiInfo_V3 gives for the ISIN. The key travels in the query string and is never logged.
// market_sentiment.go reads two more datasets of the same key through rows.

const (
	dataGoKrTTL      = 24 * time.Hour
	dataGoKrGap      = 100 * time.Millisecond
	dataGoKrPageSize = 1000
	dataGoKrMaxPages = 5
)

// dataGoKrUnregisteredCode is the gateway's answer to a key whose 활용신청 for the dataset is not
// approved (yet); errDataGoKrUnregistered reports it.
const dataGoKrUnregisteredCode = "SERVICE_KEY_IS_NOT_REGISTERED_ERROR"

var errDataGoKrUnregistered = fmt.Errorf("%w: 활용신청 not approved", errStockEventUpstream)

type dataGoKrSource struct {
	base, key string
	gap       time.Duration
	stocks    *stocksService
	crnos     map[string]string // ISIN -> crno; collector goroutine only
}

func newDataGoKrSource(st *stocksService) *dataGoKrSource {
	key := strings.TrimSpace(os.Getenv("DATA_GO_KR_API_KEY"))
	// The portal shows an encoded and a decoded key; accept either and send the decoded one encoded once.
	if strings.Contains(key, "%") {
		if decoded, err := url.QueryUnescape(key); err == nil {
			key = decoded
		}
	}
	return &dataGoKrSource{
		base:   shared.EnvOr("DATA_GO_KR_BASE_URL", "https://apis.data.go.kr"),
		key:    key,
		gap:    dataGoKrGap,
		stocks: st,
		crnos:  map[string]string{},
	}
}

func (g *dataGoKrSource) id() string       { return "datagokr" }
func (g *dataGoKrSource) configured() bool { return g.key != "" }

type dataGoKrPage struct {
	Response struct {
		Header struct {
			ResultCode string `json:"resultCode"`
		} `json:"header"`
		Body struct {
			TotalCount json.Number     `json:"totalCount"`
			Items      json.RawMessage `json:"items"`
		} `json:"body"`
	} `json:"response"`
}

// dataGoKrItems decodes body.items.item, which is an array, a single object, or missing when empty.
func dataGoKrItems(raw json.RawMessage) ([]map[string]string, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return nil, nil // "" or null: no rows
	}
	var wrap struct {
		Item json.RawMessage `json:"item"`
	}
	if err := json.Unmarshal(raw, &wrap); err != nil {
		return nil, err
	}
	item := bytes.TrimSpace(wrap.Item)
	if len(item) == 0 {
		return nil, nil
	}
	decode := func(b []byte) (map[string]string, error) {
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			return nil, err
		}
		out := make(map[string]string, len(m))
		for k, v := range m {
			out[k] = strings.TrimSpace(fmt.Sprint(v))
		}
		return out, nil
	}
	if item[0] == '{' {
		one, err := decode(item)
		return []map[string]string{one}, err
	}
	var many []json.RawMessage
	if err := json.Unmarshal(item, &many); err != nil {
		return nil, err
	}
	out := make([]map[string]string, 0, len(many))
	for _, b := range many {
		m, err := decode(b)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

// rows pages through one operation (path below /1160100/).
func (g *dataGoKrSource) rows(ctx context.Context, path string, q url.Values, maxPages int) ([]map[string]string, error) {
	var out []map[string]string
	for page := 1; page <= maxPages; page++ {
		if err := shared.Sleep(ctx, g.gap); err != nil {
			return nil, err
		}
		q.Set("serviceKey", g.key)
		q.Set("resultType", "json")
		q.Set("pageNo", strconv.Itoa(page))
		data, status, err := fetchStockEventResponse(ctx, stockEventsClient, g.base+"/1160100/"+path+"?"+q.Encode(), nil)
		if err != nil {
			return nil, err
		}
		// The gateway answers a key without 활용신청 for the dataset with this code, in XML or JSON.
		if bytes.Contains(data, []byte(dataGoKrUnregisteredCode)) {
			return nil, errDataGoKrUnregistered
		}
		if status != http.StatusOK {
			return nil, fmt.Errorf("%w: status %d", errStockEventUpstream, status)
		}
		var body dataGoKrPage
		// Other gateway errors (unregistered key) come as XML even with resultType=json.
		if json.Unmarshal(data, &body) != nil {
			return nil, fmt.Errorf("%w: not JSON (key or 활용신청)", errStockEventUpstream)
		}
		if code := body.Response.Header.ResultCode; code != "00" {
			return nil, fmt.Errorf("%w: resultCode %q", errStockEventUpstream, code)
		}
		items, err := dataGoKrItems(body.Response.Body.Items)
		if err != nil {
			return nil, fmt.Errorf("%w: malformed items", errStockEventUpstream)
		}
		out = append(out, items...)
		total, _ := body.Response.Body.TotalCount.Int64()
		if len(items) == 0 || int64(page*dataGoKrPageSize) >= total {
			break
		}
	}
	return out, nil
}

func dataGoKrDate(s string) (string, bool) {
	t, err := time.Parse("20060102", s)
	if err != nil {
		return "", false
	}
	return t.Format(shared.DateLayout), true
}

// dataGoKrDividends keeps record dates from today on; a record date reported twice keeps the newest basDt.
func dataGoKrDividends(symbol, isin string, rows []map[string]string, today string) []StockEvent {
	type pick struct {
		basDt string
		event StockEvent
	}
	byDate := map[string]pick{}
	for _, r := range rows {
		if r["isinCd"] != isin {
			continue
		}
		date, ok := dataGoKrDate(r["dvdnBasDt"])
		if !ok || date < today {
			continue
		}
		e := StockEvent{Symbol: symbol, Kind: "dividend", Date: date, Source: "datagokr"}
		if amount, err := strconv.ParseFloat(r["stckGenrDvdnAmt"], 64); err == nil && amount > 0 {
			e.Amount = &amount
		}
		if prev, ok := byDate[date]; !ok || r["basDt"] > prev.basDt {
			byDate[date] = pick{basDt: r["basDt"], event: e}
		}
	}
	out := make([]StockEvent, 0, len(byDate))
	for _, p := range byDate {
		out = append(out, p.event)
	}
	return out
}

// dataGoKrLockups sums the shares released per return date from today on, for the symbol's ISIN.
func dataGoKrLockups(symbol, isin string, rows []map[string]string, today string) []StockEvent {
	shares := map[string]float64{}
	var order []string
	for _, r := range rows {
		if r["isinCd"] != "" && r["isinCd"] != isin {
			continue
		}
		date, ok := dataGoKrDate(r["rsrnDt"])
		if !ok || date < today {
			continue
		}
		if _, seen := shares[date]; !seen {
			order = append(order, date)
		}
		n, _ := strconv.ParseFloat(r["rsrnStckCnt"], 64)
		shares[date] += n
	}
	out := make([]StockEvent, 0, len(order))
	for _, date := range order {
		e := StockEvent{Symbol: symbol, Kind: "lockup", Date: date, Source: "datagokr"}
		if n := shares[date]; n > 0 {
			e.Shares = &n
		}
		out = append(out, e)
	}
	return out
}

func (g *dataGoKrSource) refresh(ctx context.Context, c *eventCollector, kr, _ []string, now time.Time) error {
	var due []string
	for _, sym := range kr {
		if c.due(ctx, "datagokr", sym, dataGoKrTTL, now) {
			due = append(due, sym)
		}
	}
	if len(due) == 0 {
		return nil
	}
	infos := g.stocks.stockInfosOf(ctx, due)
	fetched, failed := 0, 0
	defer func() {
		log.Printf("stock events datagokr: %d symbols fetched, %d failed", fetched, failed)
	}()
	for _, sym := range due {
		isin := infos[sym].IsinCode
		if isin == "" {
			// Toss did not answer or does not list the symbol: retry later rather than store nothing.
			c.fail("datagokr", sym, now)
			failed++
			continue
		}
		today := marketToday(sym, now)
		events, err := g.symbolEvents(ctx, sym, isin, today)
		if err != nil {
			c.fail("datagokr", sym, now)
			failed++
			log.Printf("stock events datagokr: %v", err)
			continue
		}
		if err := c.save(ctx, "datagokr", sym, events, now); err != nil {
			return err
		}
		fetched++
	}
	return nil
}

func (g *dataGoKrSource) symbolEvents(ctx context.Context, sym, isin, today string) ([]StockEvent, error) {
	rowsPerPage := strconv.Itoa(dataGoKrPageSize)
	rows, err := g.rows(ctx, "GetStocDiviInfoService_V2/getDiviInfo_V2",
		url.Values{"numOfRows": {rowsPerPage}, "isinCd": {isin}}, dataGoKrMaxPages)
	if err != nil {
		return nil, err
	}
	events := dataGoKrDividends(sym, isin, rows, today)
	crno, ok := g.crnos[isin]
	if !ok {
		basics, err := g.rows(ctx, "GetStocIssuInfoService_V3/getItemBasiInfo_V3",
			url.Values{"numOfRows": {"1"}, "isinCd": {isin}}, 1)
		if err != nil {
			return nil, err
		}
		if len(basics) > 0 {
			crno = basics[0]["crno"]
		}
		g.crnos[isin] = crno
	}
	if crno == "" {
		return events, nil
	}
	rows, err = g.rows(ctx, "GetStocIssuInfoService_V3/getLockUpRetuInfo_V3",
		url.Values{"numOfRows": {rowsPerPage}, "crno": {crno}}, dataGoKrMaxPages)
	if err != nil {
		return nil, err
	}
	return append(events, dataGoKrLockups(sym, isin, rows, today)...), nil
}
