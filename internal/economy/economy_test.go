package economy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"dashboard/internal/testutil"
)

func TestEconomyIndicators(t *testing.T) {
	requests := 0
	var gotPath string
	body := `{"KeyStatisticList":{"list_total_count":3,"row":[
		{"CLASS_NAME":"시장금리","KEYSTAT_NAME":"한국은행 기준금리","DATA_VALUE":"2.5","CYCLE":"20251119","UNIT_NAME":"% "},
		{"CLASS_NAME":"환율","KEYSTAT_NAME":"원/달러 환율(종가)","DATA_VALUE":"1,452.3","CYCLE":"20251118","UNIT_NAME":"원"},
		{"CLASS_NAME":"물가","KEYSTAT_NAME":"소비자물가지수","DATA_VALUE":"","CYCLE":"202510","UNIT_NAME":"2020=100"}
	]}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		gotPath = r.URL.Path
		w.Write([]byte(body))
	}))
	defer srv.Close()
	t.Setenv("ECOS_BASE_URL", srv.URL)
	resetEconomyCache()
	t.Cleanup(resetEconomyCache)
	h := testutil.AsUser(testutil.Authed(GetIndicators), 1)

	t.Setenv("ECOS_API_KEY", "")
	testutil.Expect(t, testutil.Do(h, "GET", "/api/economy/indicators", ""), http.StatusServiceUnavailable)

	t.Setenv("ECOS_API_KEY", "k1")
	rec := testutil.Do(h, "GET", "/api/economy/indicators", "")
	testutil.Expect(t, rec, http.StatusOK)
	if gotPath != "/api/KeyStatisticList/k1/json/kr/1/200" {
		t.Errorf("path = %q", gotPath)
	}
	var got []EconomyIndicator
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Name != "한국은행 기준금리" || *got[0].Value != 2.5 || got[0].Unit != "%" ||
		*got[1].Value != 1452.3 || got[2].Value != nil || got[2].Period != "202510" {
		t.Fatalf("indicators = %+v", got)
	}

	before := requests
	testutil.Expect(t, testutil.Do(h, "GET", "/api/economy/indicators", ""), http.StatusOK)
	if requests != before {
		t.Errorf("cached request reached upstream")
	}

	// A replaced key is fetched again; ECOS reports errors as HTTP 200 with RESULT.
	body = `{"RESULT":{"CODE":"INFO-100","MESSAGE":"인증키가 유효하지 않습니다."}}`
	t.Setenv("ECOS_API_KEY", "k2")
	rec = testutil.Do(h, "GET", "/api/economy/indicators", "")
	testutil.Expect(t, rec, http.StatusBadGateway)
	if strings.Contains(rec.Body.String(), "인증키") {
		t.Errorf("upstream message leaked: %q", rec.Body.String())
	}
	before = requests
	testutil.Expect(t, testutil.Do(h, "GET", "/api/economy/indicators", ""), http.StatusBadGateway)
	if requests != before {
		t.Errorf("cached failure reached upstream")
	}
}
