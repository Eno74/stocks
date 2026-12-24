package stocks

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	kisapi "stocks/internal/brokerapi/kis"
	"stocks/internal/shared"
)

// News headlines (#22): the titles, press and time KIS gives for the tracked symbols, read-only market
// data. KIS sends no article URL, so none is stored or shown.
//   - KR: 종합 시황/공시(제목) (news-title, FHKST01011800) answers the 40 newest titles near the code;
//     only those that list the code among their related stocks (iscd1..iscd10) are kept.
//   - US: 해외뉴스종합(제목) (overseas news-title, HHPSTH60100C1) answers the 10 newest titles of a
//     symbol on its exchange and nothing on another, so the exchange is found by trying kisExchanges.
//
// Headlines are fetched when a session reads them and the symbol's last fetch is older than newsTTL,
// in a background run, so a page view never waits for KIS. Rows older than newsKeepDays and those of
// symbols no account tracks any more are deleted after each run. Some presses send advertisements down
// the same feed; the certain ones (newsAd) are left out when the headlines are read.

const (
	kisNewsTR         = "FHKST01011800"
	kisOverseasNewsTR = "HHPSTH60100C1"
	newsTTL           = 30 * time.Minute
	// newsKickGap spaces the background runs requests start.
	newsKickGap  = 5 * time.Minute
	newsKeepDays = 14
	// newsPerSymbol and newsMerged cap the answer for one symbol and for all of an account's.
	newsPerSymbol = 20
	newsMerged    = 30
	kisNewsTime   = "20060102150405"
)

// StockNewsItem is one headline. At is RFC 3339 (KIS gives Seoul time).
type StockNewsItem struct {
	ID     string `json:"id"`
	Symbol string `json:"symbol"`
	Name   string `json:"name"`
	Title  string `json:"title"`
	Press  string `json:"press"`
	At     string `json:"at"`
}

// StockNewsList answers GET /api/stocks/news. Configured: the KIS key is set. Tracked: the session
// account tracks the asked symbol (always true for the account-wide list). FetchedAt: the oldest last
// fetch of the listed symbols, null before every one has been fetched once.
type StockNewsList struct {
	Configured bool            `json:"configured"`
	Tracked    bool            `json:"tracked"`
	FetchedAt  *string         `json:"fetchedAt"`
	Items      []StockNewsItem `json:"items"`
}

type newsCollector struct {
	s   *Server
	kis *kisClient

	runMu     sync.Mutex        // one run at a time; guards exchanges
	exchanges map[string]string // US symbol -> KIS exchange with headlines; "" none found

	mu       sync.Mutex
	fetched  map[string]time.Time // symbol -> last successful fetch
	kickedAt time.Time
	autoKick bool // false in tests, which run collect themselves
}

func newNewsCollector(s *Server) *newsCollector {
	return &newsCollector{s: s, kis: s.stocks.kis, exchanges: map[string]string{}, fetched: map[string]time.Time{}, autoKick: true}
}

// stale lists the symbols without a fetch within ttl of now.
func (c *newsCollector) stale(symbols []string, now time.Time, ttl time.Duration) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, sym := range symbols {
		if at, ok := c.fetched[sym]; !ok || now.Sub(at) >= ttl {
			out = append(out, sym)
		}
	}
	return out
}

// fetchedAt is the oldest last fetch of symbols, or nil when one has none.
func (c *newsCollector) fetchedAt(symbols []string) *string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var oldest time.Time
	for _, sym := range symbols {
		at, ok := c.fetched[sym]
		if !ok {
			return nil
		}
		if oldest.IsZero() || at.Before(oldest) {
			oldest = at
		}
	}
	if oldest.IsZero() {
		return nil
	}
	return new(oldest.UTC().Format(time.RFC3339))
}

// kick starts a background run unless one started within newsKickGap.
func (c *newsCollector) kick() {
	c.mu.Lock()
	due := c.autoKick && time.Since(c.kickedAt) >= newsKickGap
	if due {
		c.kickedAt = time.Now()
	}
	c.mu.Unlock()
	if due {
		go c.collect(context.Background(), time.Now())
	}
}

// collect fetches the headlines of every tracked symbol not fetched within newsTTL, then prunes. It
// returns how many symbols failed. Symbols stay out of the log: they reveal holdings.
func (c *newsCollector) collect(ctx context.Context, now time.Time) int {
	if !c.runMu.TryLock() {
		return 0
	}
	defer c.runMu.Unlock()
	tracked, err := c.tracked(ctx)
	if err != nil {
		log.Printf("news: tracked symbols: %v", err)
		return 1
	}
	fetched, failed := c.fetch(ctx, c.stale(tracked, now, newsTTL), now)
	if ctx.Err() != nil {
		return failed
	}
	pruned, err := pruneNews(ctx, c.s.db, tracked, now)
	if err != nil {
		log.Printf("news: prune: %v", err)
		failed++
	}
	log.Printf("news: %d symbols, %d fetched, %d failed, %d rows pruned", len(tracked), fetched, failed, pruned)
	return failed
}

// refresh fetches the headlines of those of symbols not fetched within ttl, unless a run is fetching
// already, then prunes. It returns how many failed; only failures are logged, as counts.
func (c *newsCollector) refresh(ctx context.Context, symbols []string, now time.Time, ttl time.Duration) int {
	if !c.runMu.TryLock() {
		return 0
	}
	defer c.runMu.Unlock()
	due := c.stale(symbols, now, ttl)
	if len(due) == 0 {
		return 0
	}
	_, failed := c.fetch(ctx, due, now)
	if ctx.Err() == nil {
		tracked, err := c.tracked(ctx)
		if err == nil {
			_, err = pruneNews(ctx, c.s.db, tracked, now)
		}
		if err != nil {
			log.Printf("news: prune: %v", err)
		}
	}
	if failed > 0 {
		log.Printf("news: %d of %d symbols not fetched", failed, len(due))
	}
	return failed
}

// tracked are the symbols any account tracks, KR then US.
func (c *newsCollector) tracked(ctx context.Context) ([]string, error) {
	var out []string
	for _, market := range []string{"KR", "US"} {
		got, err := c.s.trackedSymbols(ctx, market)
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	return out, nil
}

// fetch asks KIS for the headlines of symbols and stores them; the caller holds runMu. When ctx
// ends it stops, counting the symbol it was fetching as failed.
func (c *newsCollector) fetch(ctx context.Context, symbols []string, now time.Time) (fetched, failed int) {
	for _, sym := range symbols {
		items, err := c.headlines(ctx, sym)
		if err == nil {
			err = storeNews(ctx, c.s.db, sym, items)
		}
		if err != nil {
			failed++
			if ctx.Err() != nil {
				return fetched, failed
			}
			continue
		}
		c.mu.Lock()
		c.fetched[sym] = now
		c.mu.Unlock()
		fetched++
	}
	return fetched, failed
}

// headlines asks KIS for the newest headlines of sym.
func (c *newsCollector) headlines(ctx context.Context, sym string) ([]StockNewsItem, error) {
	if stockMarketOf(sym) == "KR" {
		return c.kis.domesticNews(ctx, sym)
	}
	if ex, ok := c.exchanges[sym]; ok {
		if ex == "" {
			return nil, nil
		}
		return c.kis.overseasNews(ctx, sym, ex)
	}
	for _, ex := range kisExchanges {
		items, err := c.kis.overseasNews(ctx, sym, ex.code)
		if err != nil {
			return nil, err
		}
		if len(items) > 0 {
			c.exchanges[sym] = ex.code
			return items, nil
		}
	}
	c.exchanges[sym] = "" // until restart: KIS has no headlines for it on any exchange
	return nil, nil
}

// kisNewsAt parses a KIS date (YYYYMMDD) and time (HHMMSS) in Seoul.
func kisNewsAt(date, clock string) (string, bool) {
	t, err := time.ParseInLocation(kisNewsTime, strings.TrimSpace(date)+strings.TrimSpace(clock), shared.Seoul)
	if err != nil {
		return "", false
	}
	return t.UTC().Format(time.RFC3339), true
}

// domesticNews returns the headlines of a domestic code that name it among their related stocks.
func (c *kisClient) domesticNews(ctx context.Context, code string) ([]StockNewsItem, error) {
	q := url.Values{
		"FID_NEWS_OFER_ENTP_CODE": {""}, "FID_COND_MRKT_CLS_CODE": {""}, "FID_INPUT_ISCD": {code}, "FID_TITL_CNTT": {""},
		"FID_INPUT_DATE_1": {""}, "FID_INPUT_HOUR_1": {""}, "FID_RANK_SORT_CLS_CODE": {""}, "FID_INPUT_SRNO": {""},
	}
	data, err := c.call(ctx, kisapi.NewsPath, kisNewsTR, q)
	if err != nil {
		return nil, err
	}
	var body struct {
		Output []map[string]string `json:"output"`
	}
	if json.Unmarshal(data, &body) != nil {
		return nil, badKis(kisapi.NewsPath)
	}
	var out []StockNewsItem
	for _, r := range body.Output {
		related := false
		for i := 1; i <= 10 && !related; i++ {
			related = strings.TrimSpace(r["iscd"+strconv.Itoa(i)]) == code
		}
		if !related {
			continue
		}
		at, ok := kisNewsAt(r["data_dt"], r["data_tm"])
		id, title := strings.TrimSpace(r["cntt_usiq_srno"]), strings.TrimSpace(r["hts_pbnt_titl_cntt"])
		if !ok || id == "" || title == "" {
			return nil, badKis(kisapi.NewsPath)
		}
		out = append(out, StockNewsItem{ID: id, Symbol: code, Title: title, Press: strings.TrimSpace(r["dorg"]), At: at})
	}
	return out, nil
}

// overseasNews returns the headlines KIS lists for a US symbol on the exchange.
func (c *kisClient) overseasNews(ctx context.Context, symbol, exchange string) ([]StockNewsItem, error) {
	kisSym := kisOverseasSymbol(symbol)
	q := url.Values{
		"INFO_GB": {""}, "CLASS_CD": {""}, "NATION_CD": {"US"}, "EXCHANGE_CD": {exchange}, "SYMB": {kisSym},
		"DATA_DT": {""}, "DATA_TM": {""}, "CTS": {""},
	}
	data, err := c.call(ctx, kisapi.OverseasNewsPath, kisOverseasNewsTR, q)
	if err != nil {
		return nil, err
	}
	var body struct {
		Output []struct {
			Key    string `json:"news_key"`
			Date   string `json:"data_dt"`
			Time   string `json:"data_tm"`
			Source string `json:"source"`
			Symbol string `json:"symb"`
			Title  string `json:"title"`
		} `json:"outblock1"`
	}
	if json.Unmarshal(data, &body) != nil {
		return nil, badKis(kisapi.OverseasNewsPath)
	}
	var out []StockNewsItem
	for _, r := range body.Output {
		if strings.TrimSpace(r.Symbol) != kisSym {
			continue
		}
		at, ok := kisNewsAt(r.Date, r.Time)
		id, title := strings.TrimSpace(r.Key), strings.TrimSpace(r.Title)
		if !ok || id == "" || title == "" {
			return nil, badKis(kisapi.OverseasNewsPath)
		}
		out = append(out, StockNewsItem{ID: id, Symbol: symbol, Title: title, Press: strings.TrimSpace(r.Source), At: at})
	}
	return out, nil
}

// storeNews inserts the headlines of symbol; one already stored keeps its row.
func storeNews(ctx context.Context, db *sql.DB, symbol string, items []StockNewsItem) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, it := range items {
		if _, err := tx.ExecContext(ctx, `INSERT INTO stock_news (symbol, id, at, title, press) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (symbol, id) DO UPDATE SET at = excluded.at, title = excluded.title, press = excluded.press`,
			symbol, it.ID, it.At, it.Title, it.Press); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// pruneNews deletes the headlines older than newsKeepDays and those of symbols not in tracked.
func pruneNews(ctx context.Context, db *sql.DB, tracked []string, now time.Time) (int64, error) {
	list, err := json.Marshal(append([]string{}, tracked...))
	if err != nil {
		return 0, err
	}
	keepFrom := now.AddDate(0, 0, -newsKeepDays).UTC().Format(time.RFC3339)
	res, err := db.ExecContext(ctx, `DELETE FROM stock_news
		WHERE at < ? OR symbol NOT IN (SELECT value FROM json_each(?))`, keepFrom, string(list))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// newsAdRes are the wordings of the advertisements the press sends as headlines: loans to buy stocks
// with, chat rooms and signal services. Each names the offer and the pitch together, so an article about
// such loans, rooms or services ("스탁론 연체율 상승", "텔레그램 무료 리딩방 사기 주의") stays.
var newsAdRes = []*regexp.Regexp{
	regexp.MustCompile(`예수금\s*부족\s*\?.*(충전|대출|스탁론)`),
	regexp.MustCompile(`(텔레그램|카카오톡|카톡|단톡방|오픈채팅).*무료\s*(공개|입장|제공|체험)\s*!`),
	regexp.MustCompile(`정보\s*하나로\s*결정\s*!`),
	regexp.MustCompile(`(?i)(event|이벤트).*종목\s*추천.*무료\s*체험`),
}

// newsAd reports whether title is certainly an advertisement.
func newsAd(title string) bool {
	return slices.ContainsFunc(newsAdRes, func(re *regexp.Regexp) bool { return re.MatchString(title) })
}

// readNews returns the newest limit headlines of symbols that are not advertisements, newest first.
func readNews(ctx context.Context, q queryer, symbols []string, limit int) ([]StockNewsItem, error) {
	list, err := json.Marshal(append([]string{}, symbols...))
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT id, symbol, at, title, press FROM stock_news
		WHERE symbol IN (SELECT value FROM json_each(?)) ORDER BY at DESC, symbol, id`, string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StockNewsItem{}
	for len(out) < limit && rows.Next() {
		var it StockNewsItem
		if err := rows.Scan(&it.ID, &it.Symbol, &it.At, &it.Title, &it.Press); err != nil {
			return nil, err
		}
		if !newsAd(it.Title) {
			out = append(out, it)
		}
	}
	return out, rows.Err()
}

// getStockNews answers from the stored headlines: those of ?symbol= when the session account tracks
// it, otherwise the newest of every symbol it tracks. Stale symbols start a background fetch.
func (s *Server) getStockNews(w http.ResponseWriter, r *http.Request, uid int64) {
	symbol := r.URL.Query().Get("symbol")
	if symbol != "" && !stockSymbolRe.MatchString(symbol) {
		http.Error(w, "invalid symbol", http.StatusBadRequest)
		return
	}
	var tracked []string
	for _, market := range []string{"KR", "US"} {
		got, err := s.userTrackedSymbols(r.Context(), uid, market)
		if err != nil {
			shared.InternalError(w, "read tracked symbols", err)
			return
		}
		tracked = append(tracked, got...)
	}
	out := StockNewsList{Configured: s.news != nil, Tracked: true, Items: []StockNewsItem{}}
	symbols, limit := tracked, newsMerged
	if symbol != "" {
		out.Tracked = slices.Contains(tracked, symbol)
		symbols, limit = nil, newsPerSymbol
		if out.Tracked {
			symbols = []string{symbol}
		}
	}
	if len(symbols) > 0 {
		items, err := readNews(r.Context(), s.db, symbols, limit)
		if err != nil {
			shared.InternalError(w, "read news", err)
			return
		}
		names := s.stocks.stockNames(r.Context(), symbols)
		for i := range items {
			items[i].Name = nameOr(names[items[i].Symbol], items[i].Symbol)
		}
		out.Items = items
		if s.news != nil {
			out.FetchedAt = s.news.fetchedAt(symbols)
			if len(s.news.stale(symbols, time.Now(), newsTTL)) > 0 {
				s.news.kick()
			}
		}
	}
	shared.WriteJSON(w, http.StatusOK, out)
}
