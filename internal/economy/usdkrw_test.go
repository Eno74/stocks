package economy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"dashboard/internal/testutil"
)

func TestUsdKrwHistory(t *testing.T) {
	requests := 0
	var gotPath string
	body := `{"StatisticSearch":{"list_total_count":2,"row":[
		{"STAT_CODE":"731Y001","TIME":"20261123","DATA_VALUE":"1,452.3"},
		{"STAT_CODE":"731Y001","TIME":"20261124","DATA_VALUE":"1448.1"}
	]}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		gotPath = r.URL.Path
		w.Write([]byte(body))
	}))
	defer srv.Close()
	t.Setenv("ECOS_BASE_URL", srv.URL)
	resetUsdKrwCache()
	t.Cleanup(resetUsdKrwCache)
	h := testutil.AsUser(testutil.Authed(GetUsdKrwHistory), 1)

	t.Setenv("ECOS_API_KEY", "")
	testutil.Expect(t, testutil.Do(h, "GET", "/api/economy/usdkrw", ""), http.StatusServiceUnavailable)

	t.Setenv("ECOS_API_KEY", "k1")
	rec := testutil.Do(h, "GET", "/api/economy/usdkrw", "")
	testutil.Expect(t, rec, http.StatusOK)
	if !strings.HasPrefix(gotPath, "/api/StatisticSearch/k1/json/kr/1/93/731Y001/D/") || !strings.HasSuffix(gotPath, "/0000001") {
		t.Errorf("path = %q", gotPath)
	}
	var got []RatePoint
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != (RatePoint{"2026-11-23", 1452.3}) || got[1] != (RatePoint{"2026-11-24", 1448.1}) {
		t.Fatalf("points = %+v", got)
	}

	before := requests
	testutil.Expect(t, testutil.Do(h, "GET", "/api/economy/usdkrw", ""), http.StatusOK)
	if requests != before {
		t.Errorf("cached request reached upstream")
	}

	// A replaced key is fetched again; ECOS reports errors as HTTP 200 with RESULT.
	body = `{"RESULT":{"CODE":"INFO-100","MESSAGE":"인증키가 유효하지 않습니다."}}`
	t.Setenv("ECOS_API_KEY", "k2")
	testutil.Expect(t, testutil.Do(h, "GET", "/api/economy/usdkrw", ""), http.StatusBadGateway)

	// A day without a rate is left out; a malformed row fails the whole answer.
	resetUsdKrwCache()
	body = `{"StatisticSearch":{"row":[{"TIME":"20261123","DATA_VALUE":""},{"TIME":"20261124","DATA_VALUE":"1448.1"}]}}`
	rec = testutil.Do(h, "GET", "/api/economy/usdkrw", "")
	testutil.Expect(t, rec, http.StatusOK)
	if got = nil; json.NewDecoder(rec.Body).Decode(&got) != nil || len(got) != 1 || got[0].Date != "2026-11-24" {
		t.Fatalf("points = %+v", got)
	}
	resetUsdKrwCache()
	body = `{"StatisticSearch":{"row":[{"TIME":"2026-11-24","DATA_VALUE":"1448.1"}]}}`
	testutil.Expect(t, testutil.Do(h, "GET", "/api/economy/usdkrw", ""), http.StatusBadGateway)
}
