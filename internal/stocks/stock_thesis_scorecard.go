package stocks

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"stocks/internal/shared"
)

// Thesis scorecard (#17): GET /api/stocks/theses/scorecard sums up the account's judged theses
// (achieved and expired; open and canceled ones are only counted). It reads the stored rows and
// the stored index closes and calls no upstream beyond the cached Toss listing of domestic symbols
// (KOSPI or KOSDAQ, the compared index).
//
// Per judged thesis:
//   - Hit: achieved. An expiry is a miss, also one without a trading day in its window.
//   - Return: from the start price to the deciding close (resolved_price, on the start price's basis),
//     in the thesis' direction: a down thesis that fell 5% returned +5%. An expiry without a deciding
//     close has none.
//   - Index: the compared index (reactionIndex) over the same span, in the thesis' direction. Its base
//     is the index close of the start date when the thesis was written after that day's regular close,
//     else the index close before the start date (an approximation for a thesis written during the
//     session, whose start price is an intraday quote); its end is the index close of the deciding
//     date. None without both closes.
//   - Excess: return minus index, both in the thesis' direction.
//
// Groups: direction, term (calendar days from the start date to the deadline) and the month of the
// decision (the deciding date, or the deadline for an expiry without one); recent is the newest
// thesisScoreRecent decisions.

const (
	thesisScoreRecent = 10
	thesisScoreMonths = 6
)

// thesisScoreTerms are the term groups: up to maxDays calendar days, the last one unbounded.
var thesisScoreTerms = []struct {
	key     string
	maxDays int
}{{"1m", 31}, {"3m", 92}, {"6m", 183}, {"1y", 366}, {"long", 0}}

// ThesisScore sums up a set of judged theses. Means are nil when nothing was measured.
type ThesisScore struct {
	Judged     int      `json:"judged"`     // achieved and expired
	Achieved   int      `json:"achieved"`   // hits
	HitRate    *float64 `json:"hitRate"`    // achieved / judged
	Measured   int      `json:"measured"`   // judged with a deciding close
	MeanReturn *float64 `json:"meanReturn"` // mean return over measured, in each thesis' direction
	Indexed    int      `json:"indexed"`    // measured with the index closes at both ends
	MeanIndex  *float64 `json:"meanIndex"`  // mean index return over indexed, in each thesis' direction
	MeanExcess *float64 `json:"meanExcess"` // mean return minus index over indexed
	Beat       int      `json:"beat"`       // indexed with a positive excess

	sumReturn, sumIndex, sumExcess float64
}

// ThesisScoreGroup is the score of one group: a direction (up, down), a term (1m, 3m, 6m, 1y,
// long) or a month (YYYY-MM).
type ThesisScoreGroup struct {
	Key string `json:"key"`
	ThesisScore
}

// ThesisScorecard answers GET /api/stocks/theses/scorecard. Months are the last thesisScoreMonths
// calendar months in Seoul, oldest first, with or without decisions.
type ThesisScorecard struct {
	Total      ThesisScore        `json:"total"`
	Recent     ThesisScore        `json:"recent"`
	Directions []ThesisScoreGroup `json:"directions"`
	Terms      []ThesisScoreGroup `json:"terms"`
	Months     []ThesisScoreGroup `json:"months"`
	Open       int                `json:"open"`
	Canceled   int                `json:"canceled"`
}

// scoredThesis is what the scorecard reads of one judged thesis.
type scoredThesis struct {
	direction string
	decided   string // the deciding date, or the deadline for an expiry without one
	days      int    // calendar days from the start date to the deadline
	achieved  bool
	ret       *float64 // nil without a deciding close
	index     *float64 // nil without both index closes
}

func (sc *ThesisScore) add(t scoredThesis) {
	sc.Judged++
	if t.achieved {
		sc.Achieved++
	}
	if t.ret == nil {
		return
	}
	sc.Measured++
	sc.sumReturn += *t.ret
	if t.index == nil {
		return
	}
	sc.Indexed++
	sc.sumIndex += *t.index
	sc.sumExcess += *t.ret - *t.index
	if *t.ret > *t.index {
		sc.Beat++
	}
}

// finish sets the rates and means from the counts and sums.
func (sc *ThesisScore) finish() {
	if sc.Judged > 0 {
		sc.HitRate = new(float64(sc.Achieved) / float64(sc.Judged))
	}
	if sc.Measured > 0 {
		sc.MeanReturn = new(sc.sumReturn / float64(sc.Measured))
	}
	if sc.Indexed > 0 {
		n := float64(sc.Indexed)
		sc.MeanIndex, sc.MeanExcess = new(sc.sumIndex/n), new(sc.sumExcess/n)
	}
}

// thesisTermKey is the term group of a thesis of days calendar days.
func thesisTermKey(days int) string {
	for _, g := range thesisScoreTerms {
		if g.maxDays == 0 || days <= g.maxDays {
			return g.key
		}
	}
	return thesisScoreTerms[len(thesisScoreTerms)-1].key
}

// scoreTheses sums up list into the scorecard of the month of today (YYYY-MM-DD). The newest
// decisions come by decided date; ties keep list's order.
func scoreTheses(list []scoredThesis, today string) ThesisScorecard {
	out := ThesisScorecard{
		Directions: []ThesisScoreGroup{{Key: "up"}, {Key: "down"}},
		Terms:      make([]ThesisScoreGroup, len(thesisScoreTerms)),
		Months:     make([]ThesisScoreGroup, thesisScoreMonths),
	}
	for i, g := range thesisScoreTerms {
		out.Terms[i].Key = g.key
	}
	month, _ := time.Parse(shared.DateLayout, today[:8]+"01")
	for i := range thesisScoreMonths {
		out.Months[i].Key = month.AddDate(0, i-thesisScoreMonths+1, 0).Format("2006-01")
	}
	group := func(groups []ThesisScoreGroup, key string) *ThesisScore {
		for i := range groups {
			if groups[i].Key == key {
				return &groups[i].ThesisScore
			}
		}
		return nil
	}
	sorted := slices.Clone(list)
	slices.SortStableFunc(sorted, func(a, b scoredThesis) int { return strings.Compare(b.decided, a.decided) })
	for i, t := range sorted {
		scores := []*ThesisScore{&out.Total, group(out.Directions, t.direction), group(out.Terms, thesisTermKey(t.days)),
			group(out.Months, t.decided[:7])}
		if i < thesisScoreRecent {
			scores = append(scores, &out.Recent)
		}
		for _, sc := range scores {
			if sc != nil {
				sc.add(t)
			}
		}
	}
	out.Total.finish()
	out.Recent.finish()
	for _, groups := range [][]ThesisScoreGroup{out.Directions, out.Terms, out.Months} {
		for i := range groups {
			groups[i].finish()
		}
	}
	return out
}

// judgedThesis is a judged thesis as stored.
type judgedThesis struct {
	symbol, direction, status string
	startDate, deadline       string
	startAt                   int64
	startPrice                float64
	resolvedDate              sql.NullString
	resolvedPrice             sql.NullFloat64
}

// indexReturn is the index's return over the span of t on closes (oldest first, one per date); ok is
// false without the base or the end close.
func indexReturn(t judgedThesis, closes []dailyClose) (float64, bool) {
	if !t.resolvedDate.Valid || len(closes) == 0 {
		return 0, false
	}
	// The start date's own close counts when the thesis was written at or after it.
	through := t.startDate
	if at, err := regularClose(t.symbol, t.startDate); err != nil || time.UnixMilli(t.startAt).Before(at) {
		through = addDate(t.startDate, -1)
	}
	b := sort.Search(len(closes), func(i int) bool { return closes[i].date > through }) - 1
	if b < 0 || closes[b].close <= 0 || dayDiff(closes[b].date, t.startDate) > reactionMaxGap {
		return 0, false
	}
	e, found := slices.BinarySearchFunc(closes, t.resolvedDate.String, func(c dailyClose, d string) int { return strings.Compare(c.date, d) })
	if !found {
		return 0, false
	}
	return closes[e].close/closes[b].close - 1, true
}

// thesisScorecard is the scorecard of uid's theses at now.
func (s *Server) thesisScorecard(ctx context.Context, uid int64, now time.Time) (ThesisScorecard, error) {
	var out ThesisScorecard
	rows, err := s.db.QueryContext(ctx, `SELECT symbol, direction, status, start_date, deadline, start_at, start_price,
		resolved_date, resolved_price FROM stock_theses WHERE user_id = ? ORDER BY id DESC`, uid)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var judged []judgedThesis
	var open, canceled int
	for rows.Next() {
		var t judgedThesis
		if err := rows.Scan(&t.symbol, &t.direction, &t.status, &t.startDate, &t.deadline, &t.startAt, &t.startPrice,
			&t.resolvedDate, &t.resolvedPrice); err != nil {
			return out, err
		}
		switch t.status {
		case thesisOpen:
			open++
		case thesisCanceled:
			canceled++
		default:
			judged = append(judged, t)
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	rows.Close()

	// The compared index of each symbol and how far back each index is read.
	var domestic []string
	for _, t := range judged {
		if stockMarketOf(t.symbol) == "KR" {
			domestic = append(domestic, t.symbol)
		}
	}
	markets := s.stocks.stockInfosOf(ctx, domestic)
	indexOf := func(symbol string) string { return reactionIndex(symbol, markets[symbol].Market) }
	since := map[string]string{}
	for _, t := range judged {
		index, from := indexOf(t.symbol), addDate(t.startDate, -reactionMaxGap-1)
		if cur, ok := since[index]; !ok || from < cur {
			since[index] = from
		}
	}
	indexCloses := map[string][]dailyClose{}
	for index, from := range since {
		if indexCloses[index], err = loadDailyCloses(ctx, s.db, indexClosesQuery, index, from); err != nil {
			return out, err
		}
	}

	list := make([]scoredThesis, 0, len(judged))
	for _, t := range judged {
		sign := 1.0
		if t.direction == "down" {
			sign = -1
		}
		st := scoredThesis{direction: t.direction, decided: t.deadline, days: dayDiff(t.startDate, t.deadline), achieved: t.status == thesisAchieved}
		if t.resolvedDate.Valid {
			st.decided = t.resolvedDate.String
		}
		if t.resolvedPrice.Valid && t.startPrice > 0 {
			st.ret = new(sign * (t.resolvedPrice.Float64/t.startPrice - 1))
			if idx, ok := indexReturn(t, indexCloses[indexOf(t.symbol)]); ok {
				st.index = new(sign * idx)
			}
		}
		list = append(list, st)
	}
	out = scoreTheses(list, now.In(shared.Seoul).Format(shared.DateLayout))
	out.Open, out.Canceled = open, canceled
	return out, nil
}

// getThesisScorecard serves GET /api/stocks/theses/scorecard: the account's own theses only.
func (s *Server) getThesisScorecard(w http.ResponseWriter, r *http.Request, uid int64) {
	out, err := s.thesisScorecard(r.Context(), uid, time.Now())
	if err != nil {
		shared.InternalError(w, "thesis scorecard", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}
