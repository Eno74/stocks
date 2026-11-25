package economy

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"dashboard/internal/shared"
)

// ECOS 731Y001 (주요국 통화의 대원화환율, daily) item 0000001: won per US dollar, the Seoul market's
// closing base rate (매매기준율).
const (
	usdKrwStat = "731Y001"
	usdKrwItem = "0000001"
	// usdKrwDays is the span of the history, as long as the index sparklines'.
	usdKrwDays = 92
)

// RatePoint is one daily won-dollar rate; Date is YYYY-MM-DD in Seoul.
type RatePoint struct {
	Date  string  `json:"date"`
	Value float64 `json:"value"`
}

type ecosStatisticSearch struct {
	StatisticSearch *struct {
		Row []struct {
			Time  string `json:"TIME"`
			Value string `json:"DATA_VALUE"`
		} `json:"row"`
	} `json:"StatisticSearch"`
	Result *struct {
		Code string `json:"CODE"`
	} `json:"RESULT"`
}

var usdKrwCache struct {
	sync.Mutex
	key       string
	fetchedAt time.Time
	points    []RatePoint
	failed    bool
}

func resetUsdKrwCache() {
	usdKrwCache.Lock()
	usdKrwCache.key = ""
	usdKrwCache.fetchedAt = time.Time{}
	usdKrwCache.points = nil
	usdKrwCache.failed = false
	usdKrwCache.Unlock()
}

func fetchUsdKrw(r *http.Request, base, apiKey string, now time.Time) ([]RatePoint, error) {
	end := now.In(shared.Seoul)
	start := end.AddDate(0, 0, -usdKrwDays)
	// The API key is part of the path; neither the URL nor the request error may be logged.
	u := base + "/api/StatisticSearch/" + url.PathEscape(apiKey) + "/json/kr/1/" + strconv.Itoa(usdKrwDays+1) + "/" +
		usdKrwStat + "/D/" + start.Format("20060102") + "/" + end.Format("20060102") + "/" + usdKrwItem
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, u, nil)
	if err != nil {
		return nil, ErrUpstream
	}
	resp, err := economyClient.Do(req)
	if err != nil {
		log.Printf("ecos usd/krw: request failed")
		return nil, ErrUpstream
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		log.Printf("ecos usd/krw: status %d", resp.StatusCode)
		return nil, ErrUpstream
	}
	var body ecosStatisticSearch
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		log.Printf("ecos usd/krw: bad body")
		return nil, ErrUpstream
	}
	// Errors (invalid key, quota) and an empty span come back as HTTP 200 with a RESULT code.
	if body.StatisticSearch == nil {
		code := ""
		if body.Result != nil {
			code = body.Result.Code
		}
		log.Printf("ecos usd/krw: no rows (code %q)", code)
		return nil, ErrUpstream
	}
	out := make([]RatePoint, 0, len(body.StatisticSearch.Row))
	for _, row := range body.StatisticSearch.Row {
		raw := strings.ReplaceAll(strings.TrimSpace(row.Value), ",", "")
		if raw == "" {
			continue // a day ECOS lists without a rate
		}
		day, err := time.Parse("20060102", strings.TrimSpace(row.Time))
		v, verr := strconv.ParseFloat(raw, 64)
		if err != nil || verr != nil || v <= 0 {
			log.Printf("ecos usd/krw: bad row")
			return nil, ErrUpstream
		}
		out = append(out, RatePoint{Date: day.Format(shared.DateLayout), Value: v})
	}
	return out, nil
}

// GetUsdKrwHistory serves the daily won-dollar closing rates of the last usdKrwDays days, oldest first
// (read-only, cached one hour). Needs ECOS_API_KEY; upstream base URL: ECOS_BASE_URL.
func GetUsdKrwHistory(w http.ResponseWriter, r *http.Request, _ int64) {
	apiKey := strings.TrimSpace(os.Getenv("ECOS_API_KEY"))
	if apiKey == "" {
		http.Error(w, "usd/krw history not configured", http.StatusServiceUnavailable)
		return
	}
	base := shared.EnvOr("ECOS_BASE_URL", EcosDefaultBase)
	// The key is in the cache key so a replaced key never serves the old answer.
	key := base + "|" + apiKey

	points, ok := usdKrwPoints(r, base, apiKey, key)
	if !ok {
		http.Error(w, "economy upstream failed", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(points)
}

// usdKrwPoints returns the cached history, fetching it when stale; the lock is held during the fetch
// so concurrent requests reach ECOS once.
func usdKrwPoints(r *http.Request, base, apiKey, key string) ([]RatePoint, bool) {
	usdKrwCache.Lock()
	defer usdKrwCache.Unlock()
	ttl := economyCacheTTL
	if usdKrwCache.failed {
		ttl = economyFailureTTL
	}
	if usdKrwCache.key == key && time.Since(usdKrwCache.fetchedAt) < ttl {
		return usdKrwCache.points, !usdKrwCache.failed
	}
	points, err := fetchUsdKrw(r, base, apiKey, time.Now())
	if r.Context().Err() == nil {
		usdKrwCache.key = key
		usdKrwCache.fetchedAt = time.Now()
		usdKrwCache.failed = err != nil
		if err == nil {
			usdKrwCache.points = points
		}
	}
	return points, err == nil
}
