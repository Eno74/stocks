package stocks

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
	"unicode"

	"stocks/internal/shared"
)

// Discord alerts for breaking news (#30): a headline of the watchlist's head (the morning summary's
// symbols) that breakingTitle marks goes to the morning summary's channel within about
// newsAlertEvery of the fetch that stores it. No new source: the headlines are the KIS ones the news
// card already collects (stock_news, stock_news.go), whichever path fetched them.
//
// Breaking means (docs/discord-summary.md '속보 알림'):
//   - keyword: the title carries a breaking tag (breakingMarkers) in brackets, "[속보]", "(1보)",
//     "<긴급>", or as a lead-in, "BREAKING: …";
//   - source: the two KIS headline feeds the news card reads, any press;
//   - freshness: published within newsAlertFresh of the check.
//
// During newsHours the loop fetches the head's headlines again each check (one KIS request a symbol);
// outside them it reads what the news card fetched. A headline alerts once: sent articles are stored
// (discord_news_alerts) by article and by title without its tags, so the same story under several
// related symbols or from several presses goes out once, and a restart repeats none. A failed send
// records nothing and pauses the loop for alertFailPause. Symbols and titles stay out of the log.

const (
	newsAlertEvery = 5 * time.Minute
	// newsAlertFresh is how long after its time a breaking headline still alerts; newsAlertSkew lets
	// a headline stamped a little ahead of the server clock in.
	newsAlertFresh = time.Hour
	newsAlertSkew  = 10 * time.Minute
	// newsAlertKeep is how long a sent alert is remembered; past newsAlertFresh it cannot repeat.
	newsAlertKeep          = 7 * 24 * time.Hour
	newsAlertRefreshBudget = 2 * time.Minute
	newsAlertsBudget       = 3500
	newsPressMax           = 20
)

// breakingMarkers are the tags that make a headline breaking, lower case without spaces. "2보" and
// later updates of a story do not count, nor do "단독" (exclusive) or "특징주".
var breakingMarkers = []string{"속보", "긴급", "1보", "breaking", "breakingnews", "flash", "urgent"}

// newsBrackets pairs the brackets a tag may sit in.
var newsBrackets = map[rune]rune{'[': ']', '(': ')', '<': '>', '【': '】', '〈': '〉', '《': '》', '〔': '〕', '「': '」'}

// NewsAlerts returns the loop of the breaking-news alerts, which posts with post (the JSON of a
// Discord create-message request) until ctx ends; link is the page the message title links to. ok
// is false without the KIS key: no headlines are collected then.
func (s *Server) NewsAlerts(link string, post func(context.Context, []byte) error) (loop func(context.Context), ok bool) {
	if s.news == nil {
		return nil, false
	}
	r := &newsAlertRun{s: s, link: link, post: post}
	return func(ctx context.Context) {
		ticker := time.NewTicker(newsAlertEvery)
		defer ticker.Stop()
		for {
			r.tick(ctx, time.Now())
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}, true
}

// newsAlertRun is the breaking-news alert loop of one process.
type newsAlertRun struct {
	s    *Server
	link string
	post func(context.Context, []byte) error
	// paused is the end of the wait after a failed send.
	paused time.Time
}

// breakingItem is a breaking headline no alert has reported. symbols are the watchlist symbols it
// is stored under (one article can relate to several), names their names.
type breakingItem struct {
	key, titleKey string
	symbols       []string
	names         []string
	StockNewsItem
}

// tick refreshes the head's headlines within their news hours and posts the breaking ones not
// alerted yet.
func (r *newsAlertRun) tick(ctx context.Context, now time.Time) {
	if now.Before(r.paused) {
		return
	}
	symbols, err := r.s.filingSymbols(ctx)
	if err != nil {
		log.Printf("news alerts: %v", err)
		return
	}
	if len(symbols) == 0 {
		return
	}
	var due []string
	for _, sym := range symbols {
		if newsHours(sym, now) {
			due = append(due, sym)
		}
	}
	if len(due) > 0 {
		fetchCtx, cancel := context.WithTimeout(ctx, newsAlertRefreshBudget)
		r.s.news.refresh(fetchCtx, due, now, newsAlertEvery/2)
		cancel()
	}
	fired, err := r.s.breakingNews(ctx, symbols, now)
	if err != nil {
		log.Printf("news alerts: %v", err)
		return
	}
	if len(fired) == 0 {
		return
	}
	var named []string
	for _, f := range fired {
		named = append(named, f.symbols...)
	}
	names := r.s.stocks.stockNames(ctx, uniqueSymbols(named))
	for i := range fired {
		for _, sym := range fired[i].symbols {
			fired[i].names = append(fired[i].names, nameOr(names[sym], sym))
		}
	}
	body, err := json.Marshal(newsAlertMessage(now, r.link, fired))
	if err != nil {
		log.Printf("news alerts: %v", err)
		return
	}
	if err := r.post(ctx, body); err != nil {
		r.paused = now.Add(alertFailPause)
		log.Printf("news alerts not sent: %v", err)
		return
	}
	if err := r.s.recordNews(ctx, now, fired); err != nil {
		// Unrecorded alerts would go out again on the next check; wait as after a failed send.
		r.paused = now.Add(alertFailPause)
		log.Printf("news alerts sent, not recorded: %v", err)
		return
	}
	log.Printf("news alerts sent: %d", len(fired))
}

// newsHours reports whether now is within the hours symbol's market makes news worth fetching for,
// Monday to Friday: 07:00–20:00 Seoul (pre-market to the end of NXT), 04:00–20:00 New York
// (pre-market to the end of after-hours).
func newsHours(symbol string, now time.Time) bool {
	local := now.In(stockLocation(symbol))
	if wd := local.Weekday(); wd == time.Saturday || wd == time.Sunday {
		return false
	}
	from := 4
	if stockMarketOf(symbol) == "KR" {
		from = 7
	}
	return local.Hour() >= from && local.Hour() < 20
}

// breakingNews are the stored headlines of symbols that breakingTitle marks, stamped within
// newsAlertFresh of now and reported by no alert, oldest first. A headline stored under several
// symbols, or repeating the title of another in the same check, is one item naming those symbols
// in the order of symbols.
func (s *Server) breakingNews(ctx context.Context, symbols []string, now time.Time) ([]breakingItem, error) {
	list, err := json.Marshal(symbols)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, symbol, at, title, press FROM stock_news
		WHERE symbol IN (SELECT value FROM json_each(?)) AND at >= ? AND at <= ? ORDER BY at, symbol, id`,
		string(list), now.Add(-newsAlertFresh).UTC().Format(time.RFC3339), now.Add(newsAlertSkew).UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	var found []breakingItem
	for rows.Next() {
		var it StockNewsItem
		if err := rows.Scan(&it.ID, &it.Symbol, &it.At, &it.Title, &it.Press); err != nil {
			rows.Close()
			return nil, err
		}
		rest, breaking := breakingTitle(it.Title)
		if !breaking {
			continue
		}
		key := stockMarketOf(it.Symbol) + ":" + it.ID
		found = append(found, breakingItem{key: key, titleKey: newsTitleKey(rest, key), symbols: []string{it.Symbol}, StockNewsItem: it})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Merge the copies of an article (and of a title), then drop what an earlier alert sent.
	var out []breakingItem
	seen := map[string]int{} // key or titleKey -> index in out, -1 when sent before
	for _, f := range found {
		i, dup := seen[f.key]
		if !dup {
			i, dup = seen[f.titleKey]
		}
		if dup {
			if i >= 0 && !slices.Contains(out[i].symbols, f.Symbol) {
				out[i].symbols = append(out[i].symbols, f.Symbol)
			}
			seen[f.key] = i
			continue
		}
		var sent int
		if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM discord_news_alerts WHERE news_key = ? OR title_key = ?`,
			f.key, f.titleKey).Scan(&sent); err != nil {
			return nil, err
		}
		i = -1
		if sent == 0 {
			out = append(out, f)
			i = len(out) - 1
		}
		seen[f.key], seen[f.titleKey] = i, i
	}
	for i := range out {
		slices.SortFunc(out[i].symbols, func(a, b string) int { return slices.Index(symbols, a) - slices.Index(symbols, b) })
	}
	return out, nil
}

// breakingTitle reports whether title is breaking news and returns it without its breaking tags.
func breakingTitle(title string) (rest string, breaking bool) {
	var b strings.Builder
	runes := []rune(strings.TrimSpace(title))
	for i := 0; i < len(runes); i++ {
		if closer, ok := newsBrackets[runes[i]]; ok {
			if j := slices.Index(runes[i+1:], closer); j >= 0 && breakingTag(string(runes[i+1:i+1+j])) {
				breaking = true
				i += j + 1
				continue
			}
		}
		b.WriteRune(runes[i])
	}
	rest = strings.TrimSpace(b.String())
	// A lead-in tag: "속보: …", "BREAKING: …".
	if head, tail, ok := strings.Cut(rest, ":"); ok && breakingTag(head) {
		return strings.TrimSpace(tail), true
	}
	return rest, breaking
}

// breakingTag reports whether the text of a tag names breaking news: one of breakingMarkers, alone
// or among others ("속보·단독").
func breakingTag(tag string) bool {
	tag = strings.ToLower(strings.Join(strings.Fields(tag), ""))
	for _, part := range strings.FieldsFunc(tag, func(r rune) bool { return strings.ContainsRune("·ㆍ,/|", r) }) {
		if slices.Contains(breakingMarkers, part) {
			return true
		}
	}
	return false
}

// newsTitleKey is the title stripped of everything but letters and digits, lower case, so the same
// story from another press or with other punctuation matches; key stands in for a title without any.
func newsTitleKey(title, key string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(title) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return key
	}
	return b.String()
}

// recordNews stores the sent alerts, together, and forgets those older than newsAlertKeep.
func (s *Server) recordNews(ctx context.Context, now time.Time, fired []breakingItem) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, f := range fired {
		if _, err := tx.ExecContext(ctx, `INSERT INTO discord_news_alerts (news_key, title_key, sent_at) VALUES (?, ?, ?)
			ON CONFLICT (news_key) DO NOTHING`, f.key, f.titleKey, now.UnixMilli()); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM discord_news_alerts WHERE sent_at < ?`, now.Add(-newsAlertKeep).UnixMilli()); err != nil {
		return err
	}
	return tx.Commit()
}

// newsAlertMessage is the Discord message of one check: one embed with every headline, newest first.
func newsAlertMessage(now time.Time, link string, fired []breakingItem) discordMessage {
	lines := make([]string, 0, len(fired))
	for i := len(fired) - 1; i >= 0; i-- {
		lines = append(lines, newsAlertLine(fired[i]))
	}
	out := discordMessage{Embeds: []discordEmbed{{
		Title:       fmt.Sprintf("속보 %d건", len(fired)),
		URL:         link,
		Description: fitLines(nil, lines, newsAlertsBudget, "건"),
		Color:       0xf97316,
		Footer:      &discordFooter{Text: "시각은 서울 기준 · 한국투자증권 뉴스 제목(기사 링크 없음)"},
		Timestamp:   now.UTC().Format(time.RFC3339),
	}}}
	out.AllowedMentions.Parse = []string{}
	return out
}

// newsAlertLine is "**name·name** HH:MM title · press", the title as the press wrote it.
func newsAlertLine(f breakingItem) string {
	names := make([]string, 0, len(f.names))
	for _, n := range f.names {
		names = append(names, discordText(n, morningNameMax))
	}
	clock := ""
	if at, err := time.Parse(time.RFC3339, f.At); err == nil {
		clock = at.In(shared.Seoul).Format("15:04") + " "
	}
	line := "**" + strings.Join(names, "·") + "** " + clock + discordText(f.Title, morningTitleMax)
	if press := strings.TrimSpace(f.Press); press != "" {
		line += " · " + discordText(press, newsPressMax)
	}
	return line
}
