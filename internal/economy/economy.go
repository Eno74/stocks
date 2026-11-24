// Package economy serves the Bank of Korea ECOS key statistics (GET /api/economy/indicators).
package economy

import (
	"encoding/json"
	"errors"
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

const (
	EcosDefaultBase   = "https://ecos.bok.or.kr"
	economyCacheTTL   = time.Hour
	economyFailureTTL = 2 * time.Minute
)

var economyClient = &http.Client{Timeout: 15 * time.Second}

var ErrUpstream = errors.New("economy upstream failure")

// EconomyIndicator is one row of the Bank of Korea ECOS "100 key statistics" list.
type EconomyIndicator struct {
	Category string `json:"category"`
	Name     string `json:"name"`
	// Value is null when ECOS has no number for the latest period.
	Value *float64 `json:"value"`
	Unit  string   `json:"unit"`
	// Period is the ECOS period as given: YYYY, YYYYQn, YYYYMM or YYYYMMDD.
	Period string `json:"period"`
}

type ecosKeyStatistics struct {
	KeyStatisticList *struct {
		Row []struct {
			ClassName   string `json:"CLASS_NAME"`
			KeystatName string `json:"KEYSTAT_NAME"`
			DataValue   string `json:"DATA_VALUE"`
			Cycle       string `json:"CYCLE"`
			UnitName    string `json:"UNIT_NAME"`
		} `json:"row"`
	} `json:"KeyStatisticList"`
	Result *struct {
		Code string `json:"CODE"`
	} `json:"RESULT"`
}

var economyCache struct {
	sync.Mutex
	key        string
	fetchedAt  time.Time
	indicators []EconomyIndicator
	failed     bool
}

func resetEconomyCache() {
	economyCache.Lock()
	economyCache.key = ""
	economyCache.fetchedAt = time.Time{}
	economyCache.indicators = nil
	economyCache.failed = false
	economyCache.Unlock()
}

func fetchEcosKeyStatistics(r *http.Request, base, apiKey string) ([]EconomyIndicator, error) {
	// The API key is part of the path; neither the URL nor the request error may be logged.
	u := base + "/api/KeyStatisticList/" + url.PathEscape(apiKey) + "/json/kr/1/200"
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, u, nil)
	if err != nil {
		return nil, ErrUpstream
	}
	resp, err := economyClient.Do(req)
	if err != nil {
		log.Printf("ecos key statistics: request failed")
		return nil, ErrUpstream
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		log.Printf("ecos key statistics: status %d", resp.StatusCode)
		return nil, ErrUpstream
	}
	var body ecosKeyStatistics
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		log.Printf("ecos key statistics: bad body")
		return nil, ErrUpstream
	}
	// Errors (invalid key, quota) come back as HTTP 200 with a RESULT code.
	if body.KeyStatisticList == nil || len(body.KeyStatisticList.Row) == 0 {
		code := ""
		if body.Result != nil {
			code = body.Result.Code
		}
		log.Printf("ecos key statistics: no rows (code %q)", code)
		return nil, ErrUpstream
	}
	out := make([]EconomyIndicator, 0, len(body.KeyStatisticList.Row))
	for _, row := range body.KeyStatisticList.Row {
		name := strings.TrimSpace(row.KeystatName)
		if name == "" {
			continue
		}
		ind := EconomyIndicator{
			Category: strings.TrimSpace(row.ClassName),
			Name:     name,
			Unit:     strings.TrimSpace(row.UnitName),
			Period:   strings.TrimSpace(row.Cycle),
		}
		if v, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(row.DataValue), ",", ""), 64); err == nil {
			ind.Value = &v
		}
		out = append(out, ind)
	}
	return out, nil
}

// GetIndicators serves the latest ECOS key statistics (read-only, cached one hour).
// Needs ECOS_API_KEY; upstream base URL: ECOS_BASE_URL.
func GetIndicators(w http.ResponseWriter, r *http.Request, _ int64) {
	apiKey := strings.TrimSpace(os.Getenv("ECOS_API_KEY"))
	if apiKey == "" {
		http.Error(w, "economy indicators not configured", http.StatusServiceUnavailable)
		return
	}
	base := shared.EnvOr("ECOS_BASE_URL", EcosDefaultBase)
	// The key is in the cache key so a replaced key never serves the old answer.
	key := base + "|" + apiKey

	indicators, ok := economyIndicators(r, base, apiKey, key)
	if !ok {
		http.Error(w, "economy upstream failed", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(indicators)
}

// economyIndicators returns the cached list, fetching it when stale. The lock is held
// during the fetch so concurrent requests reach ECOS once, but not while responding.
func economyIndicators(r *http.Request, base, apiKey, key string) ([]EconomyIndicator, bool) {
	economyCache.Lock()
	defer economyCache.Unlock()
	ttl := economyCacheTTL
	if economyCache.failed {
		ttl = economyFailureTTL
	}
	if economyCache.key == key && time.Since(economyCache.fetchedAt) < ttl {
		return economyCache.indicators, !economyCache.failed
	}
	indicators, err := fetchEcosKeyStatistics(r, base, apiKey)
	if r.Context().Err() == nil {
		economyCache.key = key
		economyCache.fetchedAt = time.Now()
		economyCache.failed = err != nil
		if err == nil {
			economyCache.indicators = indicators
		}
	}
	return indicators, err == nil
}
