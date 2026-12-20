package stocks

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"stocks/internal/shared"
)

// FINRA short sale volume: the US stand-in of the investor flows, which no free US feed splits by
// investor type. FINRA publishes, after each US trading day (about 18:00 New York), one public file
// (CNMSshvolYYYYMMDD.txt, no key) with the short and total volume its facilities reported for every
// symbol: off-exchange trades only, so the share is "short volume among FINRA-reported trades", not of
// all trades, and it counts market makers' hedging shorts too. The grades use its 20-day share before
// each graded day as the US flow factor, lower being more favorable (heavy short selling tends to
// precede weaker returns). The US candle collection syncs it for every collected US symbol (tracked
// and grade universe), right before the US grades run.

const (
	// shortVolumeKeepDays is the span kept and backfilled, as flowKeepDays for the KR flows.
	shortVolumeKeepDays = flowKeepDays
	// shortVolumeGap spaces the file downloads (about 560 KB each).
	shortVolumeGap = time.Second
	// shortVolumeMaxFiles bounds the downloads of one sync: a first backfill is about 155 files.
	shortVolumeMaxFiles = 200
)

type shortVolumeCollector struct {
	s    *Server
	base string
	gap  time.Duration
	// tried are symbols whose rows were backfilled (or attempted) by this process, so a symbol FINRA
	// does not list is not re-downloaded every run.
	tried map[string]bool
}

func newShortVolumeCollector(s *Server) *shortVolumeCollector {
	return &shortVolumeCollector{s: s, base: shared.EnvOr("FINRA_SHORT_VOLUME_BASE_URL", "https://cdn.finra.org/equity/regsho/daily"),
		gap: shortVolumeGap, tried: map[string]bool{}}
}

// finraSymbol is symbol as FINRA writes it ("BRK.B" → "BRK/B").
func finraSymbol(symbol string) string { return strings.ReplaceAll(symbol, ".", "/") }

// parseShortVolume reads one CNMS file: Date|Symbol|ShortVolume|ShortExemptVolume|TotalVolume|Market.
// It returns the rows of want (FINRA symbol → ours) keyed by our symbol.
func parseShortVolume(data []byte, want map[string]string) (map[string][2]float64, error) {
	out := map[string][2]float64{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	header := true
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		cols := strings.Split(line, "|")
		if header {
			if len(cols) < 5 || cols[1] != "Symbol" || cols[2] != "ShortVolume" || cols[4] != "TotalVolume" {
				return nil, fmt.Errorf("%w: unexpected short volume header", errStockEventUpstream)
			}
			header = false
			continue
		}
		if len(cols) < 5 {
			continue // trailer or malformed line
		}
		sym, ok := want[cols[1]]
		if !ok {
			continue
		}
		short, err1 := strconv.ParseFloat(cols[2], 64)
		total, err2 := strconv.ParseFloat(cols[4], 64)
		if err1 != nil || err2 != nil || short < 0 || total <= 0 || short > total*1.000001 {
			continue
		}
		out[sym] = [2]float64{short, total}
	}
	if header {
		return nil, fmt.Errorf("%w: empty short volume file", errStockEventUpstream)
	}
	return out, sc.Err()
}

// sync stores the files of the US trading days from shortVolumeKeepDays ago to the newest settled
// one that have no rows yet and, for collected symbols with no rows at all (newly collected), every
// day of that span. A day without a file (a holiday, or not published yet) is skipped and asked again
// next time. It returns the rows written.
func (c *shortVolumeCollector) sync(ctx context.Context, now time.Time) (int, error) {
	symbols, err := c.s.collectedSymbols(ctx, "US")
	if err != nil || len(symbols) == 0 {
		return 0, err
	}
	end := settledDate(newYork, now)
	from := now.In(newYork).AddDate(0, 0, -shortVolumeKeepDays).Format(shared.DateLayout)
	have := map[string]bool{} // dates with rows
	rows, err := c.s.db.QueryContext(ctx, `SELECT DISTINCT date FROM stock_short_volume WHERE date >= ?`, from)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			rows.Close()
			return 0, err
		}
		have[d] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	withRows := map[string]bool{}
	rows, err = c.s.db.QueryContext(ctx, `SELECT DISTINCT symbol FROM stock_short_volume WHERE date >= ?`, from)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var sym string
		if err := rows.Scan(&sym); err != nil {
			rows.Close()
			return 0, err
		}
		withRows[sym] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	var fresh []string // collected symbols to backfill over the whole span
	for _, sym := range symbols {
		if !withRows[sym] && !c.tried[sym] {
			fresh = append(fresh, sym)
			c.tried[sym] = true
		}
	}
	// Whole span for new symbols when there are any, else only the days without a file yet.
	backfill := len(fresh) > 0 && len(have) > 0
	want := map[string]string{}
	for _, sym := range symbols {
		want[finraSymbol(sym)] = sym
	}
	written, files := 0, 0
	for d, _ := time.Parse(shared.DateLayout, end); d.Format(shared.DateLayout) >= from; d = d.AddDate(0, 0, -1) {
		date := d.Format(shared.DateLayout)
		if d.Weekday() == time.Saturday || d.Weekday() == time.Sunday || have[date] && !backfill {
			continue
		}
		if files >= shortVolumeMaxFiles {
			break
		}
		if files > 0 {
			if err := shared.Sleep(ctx, c.gap); err != nil {
				return written, err
			}
		}
		files++
		data, status, err := fetchStockEventResponse(ctx, stockEventsClient, c.base+"/CNMSshvol"+strings.ReplaceAll(date, "-", "")+".txt", nil)
		if err != nil {
			return written, err
		}
		if status == http.StatusForbidden || status == http.StatusNotFound {
			continue // no file: not a trading day, or not published yet
		}
		if status != http.StatusOK {
			return written, fmt.Errorf("%w: status %d", errStockEventUpstream, status)
		}
		keep := want
		if have[date] {
			// A day already stored only adds the new symbols.
			keep = map[string]string{}
			for _, sym := range fresh {
				keep[finraSymbol(sym)] = sym
			}
		}
		got, err := parseShortVolume(data, keep)
		if err != nil {
			return written, err
		}
		n, err := c.store(ctx, date, got)
		written += n
		if err != nil {
			return written, err
		}
	}
	if _, err := c.prune(ctx, symbols, from); err != nil {
		return written, err
	}
	return written, nil
}

func (c *shortVolumeCollector) store(ctx context.Context, date string, got map[string][2]float64) (int, error) {
	if len(got) == 0 {
		return 0, nil
	}
	tx, err := c.s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for sym, v := range got {
		if _, err := tx.ExecContext(ctx, `INSERT INTO stock_short_volume (symbol, date, short_volume, total_volume) VALUES (?, ?, ?, ?)
			ON CONFLICT (symbol, date) DO UPDATE SET short_volume = excluded.short_volume, total_volume = excluded.total_volume`,
			sym, date, v[0], v[1]); err != nil {
			return 0, err
		}
	}
	return len(got), tx.Commit()
}

// prune deletes the rows dated before keepFrom and those of symbols not in collected.
func (c *shortVolumeCollector) prune(ctx context.Context, collected []string, keepFrom string) (int64, error) {
	list, err := json.Marshal(append([]string{}, collected...))
	if err != nil {
		return 0, err
	}
	res, err := c.s.db.ExecContext(ctx, `DELETE FROM stock_short_volume
		WHERE date < ? OR symbol NOT IN (SELECT value FROM json_each(?))`, keepFrom, string(list))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// readShortVolume returns symbol's stored rows dated from on, oldest first, as flow rows of the grades:
// net is minus the short volume, traded the total, so their ratio is minus the short share (higher,
// that is less short selling, is more favorable like the KR net buying).
func readShortVolume(ctx context.Context, q queryer, symbol, from string) ([]gradeFlow, error) {
	rows, err := q.QueryContext(ctx, `SELECT date, short_volume, total_volume FROM stock_short_volume
		WHERE symbol = ? AND date >= ? ORDER BY date`, symbol, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []gradeFlow
	for rows.Next() {
		var date string
		var short, total float64
		if err := rows.Scan(&date, &short, &total); err != nil {
			return nil, err
		}
		day, err := dayNumber(date)
		if err != nil {
			return nil, err
		}
		out = append(out, gradeFlow{day: day, net: -short, traded: total})
	}
	return out, rows.Err()
}

// syncAndLog runs one sync and logs its count; the US candle collection calls it before grading.
func (c *shortVolumeCollector) syncAndLog(ctx context.Context, now time.Time) {
	n, err := c.sync(ctx, now)
	if err != nil {
		log.Printf("short volume: %d rows written, %v", n, err)
		return
	}
	log.Printf("short volume: %d rows written", n)
}
