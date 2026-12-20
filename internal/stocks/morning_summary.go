package stocks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"stocks/internal/shared"
)

// Discord morning summary: on each KRX trading day at the summary time (Seoul, 08:30 unless
// STOCKS_DISCORD_SUMMARY_TIME says otherwise) one message goes to the owner's channel, built only
// from what the service already has: the owner's summary (summaryOf: watchlist prices with the
// change against the close before, grades, market weather), the watchlist's filings since the
// previous summary and the theses judged since it, with the owner's thesis scorecard under them
// (stock_thesis_scorecard.go), and the AI filing summaries written since it (filing_digest.go),
// whose day's run goes first when STOCKS_DEEPSEEK_API_KEY is set. A summary that cannot go out
// within morningLate of its time is skipped that day. The Seoul date of each sent summary is stored
// (discord_summaries), so a restart never sends a day twice; a failed send is logged and not
// tried again by the same process. Symbols and message text stay out of the log.

const (
	morningDefaultTime = "08:30"
	// morningLate is how long after the summary time a summary still goes out (a restart, a slow
	// disclosure fetch); after it the day is skipped.
	morningLate = time.Hour
	// morningLookback bounds how far back filings count after days without a summary.
	morningLookback = 7 * 24 * time.Hour
	// morningFetchBudget bounds the refresh of stale disclosure copies before the summary.
	morningFetchBudget = 3 * time.Minute

	// Discord allows 4096 characters in one embed's description and 6000 in all of a message's
	// embeds; the AI summaries take what the other embeds leave, up to their budget.
	morningItemsBudget       = 2000
	morningDisclosuresBudget = 2500
	morningThesesBudget      = 1200
	morningDigestsBudget     = 1500
	discordMessageMax        = 6000
	morningNameMax           = 40
	morningTitleMax          = 120
)

// MorningTime is the Seoul time of day the morning summary is sent.
type MorningTime struct{ hour, minute int }

// morningTimeRe is HH:MM or H:MM, 24-hour.
var morningTimeRe = regexp.MustCompile(`^([01]?[0-9]|2[0-3]):([0-5][0-9])$`)

// ParseMorningTime reads STOCKS_DISCORD_SUMMARY_TIME: "HH:MM" (24-hour, Seoul), empty for 08:30.
func ParseMorningTime(v string) (MorningTime, error) {
	return parseClock(v, morningDefaultTime, "STOCKS_DISCORD_SUMMARY_TIME")
}

// parseClock reads the Seoul time of day of the variable name: "HH:MM" (24-hour), empty for fallback.
func parseClock(v, fallback, name string) (MorningTime, error) {
	if v = strings.TrimSpace(v); v == "" {
		v = fallback
	}
	parts := morningTimeRe.FindStringSubmatch(v)
	if parts == nil {
		return MorningTime{}, errors.New(name + " is not HH:MM")
	}
	hour, _ := strconv.Atoi(parts[1])
	minute, _ := strconv.Atoi(parts[2])
	return MorningTime{hour, minute}, nil
}

func (t MorningTime) String() string { return fmt.Sprintf("%02d:%02d", t.hour, t.minute) }

// MorningSummaryStatus answers GET /api/stocks/morning-summary for the home's 아침 요약 card. On: this
// server sends the Discord morning summary, at Time (Seoul "HH:MM"; nil while off). SentAt: when the
// newest summary went out (RFC 3339), nil before the first one.
type MorningSummaryStatus struct {
	On     bool    `json:"on"`
	Time   *string `json:"time"`
	SentAt *string `json:"sentAt"`
}

// getMorningSummary serves GET /api/stocks/morning-summary from the loop's setting and discord_summaries.
func (s *Server) getMorningSummary(w http.ResponseWriter, r *http.Request, _ int64) {
	out := MorningSummaryStatus{}
	if at := s.morningAt.Load(); at != nil {
		out.On, out.Time = true, new(at.String())
	}
	var sentAt int64
	switch err := s.db.QueryRowContext(r.Context(), `SELECT sent_at FROM discord_summaries ORDER BY date DESC LIMIT 1`).Scan(&sentAt); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		shared.InternalError(w, "morning summary status", err)
		return
	default:
		out.SentAt = new(time.UnixMilli(sentAt).UTC().Format(time.RFC3339))
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

// morningRun is the summary loop of one process.
type morningRun struct {
	s    *Server
	at   MorningTime
	link string // STOCKS_PUBLIC_URL, the title's link; empty for none
	post func(context.Context, []byte) error
	// handled is the Seoul date this process sent, found sent or gave up on.
	handled string
}

// RunMorningSummary sends the morning summary with post (the JSON of a Discord create-message
// request) until ctx ends. It looks once a minute; link is the page the title links to.
func (s *Server) RunMorningSummary(ctx context.Context, at MorningTime, link string, post func(context.Context, []byte) error) {
	s.morningAt.Store(&at)
	r := &morningRun{s: s, at: at, link: link, post: post}
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		r.tick(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// tick sends today's summary when now is a KRX trading day within morningLate after the summary
// time and no summary of today is stored.
func (r *morningRun) tick(ctx context.Context, now time.Time) {
	local := now.In(shared.Seoul)
	today := local.Format(shared.DateLayout)
	if r.handled == today || !krxTradingDay(local) {
		return
	}
	start := time.Date(local.Year(), local.Month(), local.Day(), r.at.hour, r.at.minute, 0, 0, shared.Seoul)
	if now.Before(start) || !now.Before(start.Add(morningLate)) {
		return
	}
	var sent int
	if err := r.s.db.QueryRowContext(ctx, `SELECT count(*) FROM discord_summaries WHERE date = ?`, today).Scan(&sent); err != nil {
		log.Printf("morning summary: %v", err)
		return
	}
	r.handled = today
	if sent > 0 {
		return
	}
	m, err := r.s.morningOf(ctx, now, start)
	if err != nil {
		log.Printf("morning summary: %v", err)
		return
	}
	body, err := json.Marshal(morningMessage(m, r.link))
	if err != nil {
		log.Printf("morning summary: %v", err)
		return
	}
	if err := r.post(ctx, body); err != nil {
		log.Printf("morning summary not sent: %v", err)
		return
	}
	if err := r.s.recordMorning(ctx, today, now, m.seen); err != nil {
		log.Printf("morning summary sent, not recorded: %v", err)
		return
	}
	log.Print("morning summary sent")
}

// morning is what one summary says.
type morning struct {
	now         time.Time
	summary     Summary
	disclosures []morningDisclosure
	// digests are the AI filing summaries written since the previous summary.
	digests []morningDigest
	theses  []morningThesis
	// score is the owner's thesis scorecard, read when there are judged theses to show.
	score *ThesisScore
	// seen are the judged theses to record as reported once the summary is sent.
	seen []int64
}

type morningDisclosure struct {
	name string
	item StockDisclosure
}

type morningThesis struct {
	name, currency, direction, status, deadline string
	target                                      float64
	date                                        *string
	price                                       *float64
}

// morningOf assembles the summary of now; start is today's summary time.
func (s *Server) morningOf(ctx context.Context, now, start time.Time) (morning, error) {
	m := morning{now: now}
	var err error
	if m.summary, err = s.summaryOf(ctx, now); err != nil {
		return m, err
	}
	from, first, err := s.morningFrom(ctx, now, start)
	if err != nil {
		return m, err
	}
	if m.disclosures, err = s.morningDisclosures(ctx, m.summary.Items, from, now); err != nil {
		return m, err
	}
	if s.digests != nil {
		s.digests.daily(ctx, now)
		if m.digests, err = s.morningDigests(ctx, m.summary.Items, from); err != nil {
			return m, err
		}
	}
	uid, found, err := s.ownerID(ctx)
	if err != nil || !found {
		return m, err
	}
	m.theses, m.seen, err = s.morningTheses(ctx, uid, first, from.In(shared.Seoul).Format(shared.DateLayout))
	if err != nil || len(m.theses) == 0 {
		return m, err
	}
	card, err := s.thesisScorecard(ctx, uid, now)
	if err != nil {
		return m, err
	}
	m.score = &card.Total
	return m, nil
}

// morningFrom is the start of what this summary reports: the previous summary's send time, or for
// the first summary the previous trading day's summary time; never before morningLookback.
func (s *Server) morningFrom(ctx context.Context, now, start time.Time) (from time.Time, first bool, err error) {
	var sentAt int64
	switch err = s.db.QueryRowContext(ctx, `SELECT sent_at FROM discord_summaries ORDER BY date DESC LIMIT 1`).Scan(&sentAt); {
	case errors.Is(err, sql.ErrNoRows):
		first = true
		from = start.AddDate(0, 0, -1)
		for i := 0; i < 10 && !krxTradingDay(from); i++ {
			from = from.AddDate(0, 0, -1)
		}
	case err != nil:
		return from, false, err
	default:
		from = time.UnixMilli(sentAt)
	}
	if limit := now.Add(-morningLookback); from.Before(limit) {
		from = limit
	}
	return from, first, nil
}

// morningDisclosures are the watchlist's filings that became public in [from, now), newest first.
// A stale stored copy is fetched again first while morningFetchBudget lasts; projected releases
// are not filings and do not count.
func (s *Server) morningDisclosures(ctx context.Context, items []SummaryItem, from, now time.Time) ([]morningDisclosure, error) {
	d := s.disclosures
	if d == nil {
		return nil, nil
	}
	budget, cancel := context.WithTimeout(ctx, morningFetchBudget)
	defer cancel()
	var out []morningDisclosure
	for _, it := range items {
		if stockMarketOf(it.Symbol) == "KR" && !d.dart.configured() {
			continue
		}
		st, err := d.loadFresh(ctx, budget, it.Symbol, now)
		if err != nil {
			return nil, err
		}
		if st == nil {
			continue
		}
		fromDay, today := marketToday(it.Symbol, from), marketToday(it.Symbol, now)
		for _, x := range st.items {
			if !x.Estimated && disclosedIn(x, from, now, fromDay, today) {
				out = append(out, morningDisclosure{name: it.Name, item: x})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b morningDisclosure) int { return strings.Compare(b.item.Date, a.item.Date) })
	return out, nil
}

// disclosedIn reports whether a filing became public in [from, now): by its acceptance time when
// the source gives one, else by its market-local date in [fromDay, today). A date-only filing of
// today waits for the next summary, which also covers the rest of today.
func disclosedIn(x StockDisclosure, from, now time.Time, fromDay, today string) bool {
	if x.At != nil {
		if at, err := time.Parse(time.RFC3339, *x.At); err == nil {
			return !at.Before(from) && at.Before(now)
		}
	}
	return x.Date >= fromDay && x.Date < today
}

// morningTheses are the owner's achieved and expired theses no summary has reported, by deciding
// date. seen is every one of them; the first summary only shows those decided on or after
// fromDate and records the older ones as reported without showing them.
func (s *Server) morningTheses(ctx context.Context, uid int64, first bool, fromDate string) (shown []morningThesis, seen []int64, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, currency, direction, target_price, deadline, status, resolved_date, resolved_price
		FROM stock_theses WHERE user_id = ? AND status IN ('achieved', 'expired')
		AND id NOT IN (SELECT thesis_id FROM discord_summary_theses)
		ORDER BY coalesce(resolved_date, deadline), id`, uid)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var t morningThesis
		var date sql.NullString
		var price sql.NullFloat64
		if err := rows.Scan(&id, &t.name, &t.currency, &t.direction, &t.target, &t.deadline, &t.status, &date, &price); err != nil {
			return nil, nil, err
		}
		seen = append(seen, id)
		decided := t.deadline
		if date.Valid {
			t.date, decided = &date.String, date.String
		}
		if price.Valid {
			t.price = &price.Float64
		}
		if !first || decided >= fromDate {
			shown = append(shown, t)
		}
	}
	return shown, seen, rows.Err()
}

// recordMorning stores today's summary as sent and its theses as reported, together.
func (s *Server) recordMorning(ctx context.Context, today string, now time.Time, seen []int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO discord_summaries (date, sent_at) VALUES (?, ?)`, today, now.UnixMilli()); err != nil {
		return err
	}
	for _, id := range seen {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO discord_summary_theses (thesis_id) VALUES (?)`, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ---- the message ----

// discordMessage is the create-message request: embeds only, no mention pings anyone.
type discordMessage struct {
	Embeds          []discordEmbed `json:"embeds"`
	AllowedMentions struct {
		Parse []string `json:"parse"`
	} `json:"allowed_mentions"`
}

type discordEmbed struct {
	Title       string         `json:"title"`
	URL         string         `json:"url,omitempty"`
	Description string         `json:"description"`
	Color       int            `json:"color"`
	Footer      *discordFooter `json:"footer,omitempty"`
	Timestamp   string         `json:"timestamp,omitempty"`
}

type discordFooter struct {
	Text string `json:"text"`
}

var koreanWeekdays = [...]string{"일", "월", "화", "수", "목", "금", "토"}

var summaryWeatherText = map[string]string{"clear": "☀️ 맑음", "partly": "⛅ 구름 조금", "rain": "🌧️ 비"}

// morningMessage is the Discord message of m: the watchlist embed, then one for new filings and
// one for judged theses when there are any.
func morningMessage(m morning, link string) discordMessage {
	local := m.now.In(shared.Seoul)
	var lines []string
	if m.summary.Weather != nil {
		lines = append(lines, "시장 날씨 "+summaryWeatherText[*m.summary.Weather], "")
	}
	if len(m.summary.Items) == 0 {
		lines = append(lines, "관심 종목이 없습니다.")
	}
	items := make([]string, 0, len(m.summary.Items))
	for _, it := range m.summary.Items {
		items = append(items, summaryItemLine(it))
	}
	watch := discordEmbed{
		Title:       fmt.Sprintf("아침 요약 · %d월 %d일 (%s)", local.Month(), local.Day(), koreanWeekdays[local.Weekday()]),
		URL:         link,
		Description: fitLines(lines, items, morningItemsBudget, "종목"),
		Color:       0x3b82f6,
		Timestamp:   m.now.UTC().Format(time.RFC3339),
	}
	if m.summary.AsOf != nil {
		if at, err := time.Parse(time.RFC3339, *m.summary.AsOf); err == nil {
			at = at.In(shared.Seoul)
			watch.Footer = &discordFooter{Text: fmt.Sprintf("가격 기준 %d월 %d일 %02d:%02d (서울)", at.Month(), at.Day(), at.Hour(), at.Minute())}
		}
	}
	out := discordMessage{Embeds: []discordEmbed{watch}}
	out.AllowedMentions.Parse = []string{}

	if len(m.disclosures) > 0 {
		lines := make([]string, 0, len(m.disclosures))
		for _, d := range m.disclosures {
			lines = append(lines, morningDisclosureLine(d))
		}
		out.Embeds = append(out.Embeds, discordEmbed{
			Title:       fmt.Sprintf("새 공시 %d건", len(m.disclosures)),
			Description: fitLines(nil, lines, morningDisclosuresBudget, "건"),
			Color:       0x8b5cf6,
		})
	}
	if len(m.theses) > 0 {
		lines := make([]string, 0, len(m.theses))
		for _, t := range m.theses {
			lines = append(lines, thesisLine(t))
		}
		theses := discordEmbed{
			Title:       fmt.Sprintf("가설 판정 %d건", len(m.theses)),
			Description: fitLines(nil, lines, morningThesesBudget, "건"),
			Color:       0x10b981,
		}
		if m.score != nil {
			theses.Footer = &discordFooter{Text: scoreLine(*m.score)}
		}
		out.Embeds = append(out.Embeds, theses)
	}
	if len(m.digests) > 0 {
		lines := make([]string, 0, len(m.digests))
		for _, d := range m.digests {
			lines = append(lines, morningDigestLine(d))
		}
		digests := discordEmbed{
			Title:  fmt.Sprintf("AI 공시 요약 %d건", len(m.digests)),
			Color:  0x64748b,
			Footer: &discordFooter{Text: "DeepSeek이 공시 제목만 보고 쓴 요약이라 틀릴 수 있습니다. 원문은 새 공시와 종목 탭에서 확인하세요."},
		}
		// What the other embeds leave of the message limit, with room for the "외 N건" line.
		left := discordMessageMax - embedChars(out.Embeds) - embedChars([]discordEmbed{digests}) - 50
		if budget := min(morningDigestsBudget, left); budget > 100 {
			digests.Description = fitLines(nil, lines, budget, "건")
			at := 1
			if len(m.disclosures) > 0 {
				at = 2
			}
			out.Embeds = slices.Insert(out.Embeds, at, digests)
		}
	}
	return out
}

// embedChars counts what Discord counts against a message's limit: titles, descriptions, footers.
func embedChars(embeds []discordEmbed) int {
	n := 0
	for _, e := range embeds {
		n += utf8.RuneCountInString(e.Title) + utf8.RuneCountInString(e.Description)
		if e.Footer != nil {
			n += utf8.RuneCountInString(e.Footer.Text)
		}
	}
	return n
}

// fitLines joins head and as many of lines as fit in budget characters, then "외 N<unit>" for the rest.
func fitLines(head, lines []string, budget int, unit string) string {
	out := slices.Clone(head)
	used := 0
	for _, l := range out {
		used += utf8.RuneCountInString(l) + 1
	}
	const reserve = 16 // the "외 N건" line
	for i, l := range lines {
		n := utf8.RuneCountInString(l) + 1
		if used+n > budget-reserve {
			out = append(out, fmt.Sprintf("외 %d%s", len(lines)-i, unit))
			break
		}
		out = append(out, l)
		used += n
	}
	return strings.Join(out, "\n")
}

func summaryItemLine(it SummaryItem) string {
	line := "**" + discordText(it.Name, morningNameMax) + "** " + priceText(it.Price, it.Currency)
	if it.ChangeRate != nil {
		switch r := *it.ChangeRate; {
		case r > 0:
			line += fmt.Sprintf(" 🔺%.2f%%", r)
		case r < 0:
			line += fmt.Sprintf(" 🔻%.2f%%", -r)
		default:
			line += " 0.00%"
		}
	}
	if it.Grade != nil {
		line += " · 등급 " + gradeText(*it.Grade)
	}
	return line
}

func morningDisclosureLine(d morningDisclosure) string {
	title := d.item.Title
	if d.item.Form != "" {
		title = d.item.Form + " " + title
	}
	text := discordText(title, morningTitleMax)
	if d.item.URL != nil && (strings.HasPrefix(*d.item.URL, "https://") || strings.HasPrefix(*d.item.URL, "http://")) {
		text = "[" + text + "](" + linkEscaper.Replace(*d.item.URL) + ")"
	}
	return fmt.Sprintf("**%s** %s %s", discordText(d.name, morningNameMax), shortDate(d.item.Date), text)
}

func thesisLine(t morningThesis) string {
	direction := "상승"
	if t.direction == "down" {
		direction = "하락"
	}
	var outcome string
	switch {
	case t.status == thesisAchieved && t.date != nil && t.price != nil:
		outcome = fmt.Sprintf("✅ %s 종가 %s에 달성", shortDate(*t.date), priceText(t.price, t.currency))
	case t.status == thesisAchieved:
		outcome = "✅ 달성"
	case t.date != nil && t.price != nil:
		outcome = fmt.Sprintf("⌛ %s 종가 %s에서 기한 만료", shortDate(*t.date), priceText(t.price, t.currency))
	default:
		outcome = fmt.Sprintf("⌛ 기한 %s까지 거래일 없이 만료", t.deadline)
	}
	return fmt.Sprintf("**%s** %s 목표 %s — %s", discordText(t.name, morningNameMax), direction, priceText(&t.target, t.currency), outcome)
}

// scoreLine is the scorecard's one line: "누적 적중 7/12건 (58%) · 평균 +4.2% · 지수 대비 +1.3%p (9건)".
func scoreLine(sc ThesisScore) string {
	line := fmt.Sprintf("누적 적중 %d/%d건 (%.0f%%)", sc.Achieved, sc.Judged, *sc.HitRate*100)
	if sc.MeanReturn != nil {
		line += fmt.Sprintf(" · 평균 %+.1f%%", *sc.MeanReturn*100)
	}
	if sc.MeanExcess != nil {
		line += fmt.Sprintf(" · 지수 대비 %+.1f%%p (%d건)", *sc.MeanExcess*100, sc.Indexed)
	}
	return line
}

// gradeText is the grade as the page writes it: +2, 0, −1.
func gradeText(g int) string {
	switch {
	case g > 0:
		return "+" + strconv.Itoa(g)
	case g < 0:
		return "−" + strconv.Itoa(-g)
	}
	return "0"
}

// priceText is 71,200원 or $123.45; — when unknown.
func priceText(p *float64, currency string) string {
	if p == nil || math.IsNaN(*p) || math.IsInf(*p, 0) {
		return "—"
	}
	if currency == "KRW" {
		return groupThousands(strconv.FormatFloat(math.Round(*p), 'f', 0, 64)) + "원"
	}
	s := strconv.FormatFloat(*p, 'f', 2, 64)
	whole, frac, _ := strings.Cut(s, ".")
	return "$" + groupThousands(whole) + "." + frac
}

func groupThousands(digits string) string {
	sign := ""
	if strings.HasPrefix(digits, "-") {
		sign, digits = "-", digits[1:]
	}
	var b strings.Builder
	for i, c := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return sign + b.String()
}

// shortDate is 12/02 of 2026-12-02.
func shortDate(date string) string {
	if len(date) != len(shared.DateLayout) {
		return date
	}
	return date[5:7] + "/" + date[8:10]
}

var (
	markdownEscaper = strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "~", `\~`, "`", "\\`", "|", `\|`,
		">", `\>`, "[", `\[`, "]", `\]`, "(", `\(`, ")", `\)`, "#", `\#`, "@", "@\u200b", "\r", " ", "\n", " ")
	linkEscaper = strings.NewReplacer("(", "%28", ")", "%29", " ", "%20", "<", "%3C", ">", "%3E")
)

// discordText is s cut to max characters with Discord markdown escaped, so a name or a filing title
// shows as written and cannot format or link anything.
func discordText(s string, max int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max-1]) + "…"
	}
	return markdownEscaper.Replace(s)
}
