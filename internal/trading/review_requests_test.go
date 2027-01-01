package trading

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func lookupRig(t *testing.T) (*selectorRig, *API) {
	t.Helper()
	r := newSelectorRig(t, true)
	r.s.hook.Lookup = true
	r.s.alerts = NewAlerts(nil, "")
	q := NewQuestions(r.db, r.s.hook, r.s.alerts)
	q.now = r.s.now
	return r, &API{Universe: r.s, Questions: q, now: r.s.now}
}

func (r *selectorRig) notice(index int) string {
	r.t.Helper()
	var msg reviewNotice
	if len(r.sent) <= index || json.Unmarshal(r.sent[index], &msg) != nil || !requestIDPattern.MatchString(msg.RequestID) ||
		string(r.sent[index]) != `{"requestId":"`+msg.RequestID+`"}` {
		r.t.Fatalf("expected an ID-only notification at %d", index)
	}
	return msg.RequestID
}

func reviewerPOST(h http.HandlerFunc, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest("POST", "/", strings.NewReader(body)))
	return w
}

func expectReview(t *testing.T, h http.HandlerFunc, body string, status int) string {
	t.Helper()
	w := reviewerPOST(h, body)
	if w.Code != status {
		t.Fatalf("got %d (%s), want %d", w.Code, w.Body, status)
	}
	return w.Body.String()
}

func submitTwice(t *testing.T, h http.HandlerFunc, body string, success int) {
	t.Helper()
	start := make(chan struct{})
	result := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() {
			<-start
			result <- reviewerPOST(h, body)
		}()
	}
	close(start)
	first, second := <-result, <-result
	if second.Code == success {
		first, second = second, first
	}
	if first.Code != success || second.Code != http.StatusConflict {
		t.Fatalf("concurrent submissions: %d and %d", first.Code, second.Code)
	}
	if success == http.StatusOK && strings.TrimSpace(first.Body.String()) != `{"recorded":2,"closed":true}` {
		t.Fatalf("recorded: %s", first.Body)
	}
}

const lookupVerdicts = `"week":"2026-12-21","reviews":[{"symbol":"A000001","verdict":"hold","reason":"risk"},{"symbol":"A000002","verdict":"pass","reason":"ok"}]`

func TestReviewRequestRoundTrip(t *testing.T) {
	r, api := lookupRig(t)
	ctx := context.Background()
	r.step()
	for _, text := range []string{"a000001 first question", "a000002 second question"} {
		if got := api.Questions.Ask(ctx, text); !strings.Contains(got, "거래 채널") {
			t.Fatal(got)
		}
	}
	week, question := r.notice(0), r.notice(1)
	if err := r.s.SetOverride(ctx, "A000003", overrideInclude, "later", webActor, r.clock); err != nil {
		t.Fatal(err)
	}
	// Neither a late inclusion nor any fields from a forged notification can change the snapshot.
	lookup := api.PostReviewRequest
	wk := expectReview(t, lookup, string(r.sent[0]), 200)
	var pick reviewRequest
	if json.Unmarshal([]byte(wk), &pick) != nil || pick.Kind != "universe_review" || pick.Week != "2026-12-21" ||
		!pick.Due.Equal(r.clock.Add(reviewWindow)) || len(pick.Candidates) != 2 || pick.Candidates[0].Symbol != "A000001" ||
		pick.Candidates[1].Symbol != "A000002" || !strings.Contains(wk, week) || strings.Contains(wk, "reviewUrl") {
		t.Fatalf("week lookup: %s", wk)
	}
	q := expectReview(t, lookup, string(r.sent[1]), 200)
	var asked questionRequest
	if json.Unmarshal([]byte(q), &asked) != nil || asked.Kind != "question" || asked.ID != 1 || asked.Symbol != "A000001" ||
		asked.Question != "first question" || !strings.Contains(q, question) || strings.Contains(q, "answerUrl") {
		t.Fatalf("question lookup: %s", q)
	}
	for _, bad := range []string{`{}`, `{"requestId":"../answers"}`, `{"requestId":"` + strings.Repeat("A", 32) + `"}`,
		`{"requestId":"` + question + `","question":"fake","url":"https://example.com"}`} {
		expectReview(t, lookup, bad, 400)
	}
	unknown := strings.Repeat("0", 32)
	expectReview(t, lookup, `{"requestId":"`+unknown+`"}`, 404)
	review := `{"requestId":"` + week + `",` + lookupVerdicts + `}`
	answer := `{"requestId":"` + question + `","id":1,"answer":"first answer"}`
	for _, id := range []string{"", unknown, question} {
		expectReview(t, api.PostReviews, strings.Replace(review, week, id, 1), 409)
	}
	for _, id := range []string{"", unknown, week, r.notice(2)} {
		expectReview(t, api.PostAnswer, strings.Replace(answer, question, id, 1), 400)
	}
	expectReview(t, api.PostReviews, `{`+lookupVerdicts+`}`, 409)
	expectReview(t, api.PostAnswer, `{"id":1,"answer":"fake"}`, 400)
	expectReview(t, api.PostReviews, strings.Replace(review, "2026-12-21", "2026-12-28", 1), 409)
	for _, symbol := range []string{"A000003", "A000001"} {
		expectReview(t, api.PostReviews, strings.Replace(review, "A000002", symbol, 1), 400)
	}
	expectReview(t, api.PostReviews, strings.Split(review, `},{`)[0]+`}]}`, 400)
	expectReview(t, api.PostAnswer, strings.Replace(answer, `"id":1`, `"id":2`, 1), 400)
	if reviews, err := r.s.reviews(ctx, pick.Week); err != nil || len(reviews) != 0 {
		t.Fatalf("rejected reviews leaked: %v %v", reviews, err)
	}
	submitTwice(t, api.PostReviews, review, 200)
	submitTwice(t, api.PostAnswer, answer, 204)
	expectReview(t, api.PostReviews, strings.Replace(review, "risk", "changed", 1), 409)
	expectReview(t, api.PostAnswer, strings.Replace(answer, "first answer", "changed", 1), 409)
	for _, msg := range r.sent[:2] {
		expectReview(t, lookup, string(msg), 404)
	}
	if got := r.view(); got.Holds["A000001"] != "risk" || !got.Include["A000003"] {
		t.Fatalf("view: %+v", got)
	}
	var stored string
	if err := r.db.QueryRow(`SELECT answer FROM trading_questions WHERE id = 1`).Scan(&stored); err != nil || stored != "first answer" {
		t.Fatalf("stored answer: %q (%v)", stored, err)
	}
	queue := r.s.alerts.queue
	if len(queue) != 2 {
		t.Fatalf("Discord messages: %d", len(queue))
	}
	for _, want := range []string{"risk", "first question"} {
		body := string(r.s.alerts.body(ctx, (<-queue).msg))
		if !strings.Contains(body, want) || (want == "first question" && !strings.Contains(body, "first answer")) {
			t.Fatalf("Discord message: %s", body)
		}
	}
}

func TestReviewRequestOverrideChanges(t *testing.T) {
	for _, lookup := range []bool{false, true} {
		for _, action := range []string{overrideInclude, overrideExclude} {
			t.Run(fmt.Sprintf("lookup=%t/%s", lookup, action), func(t *testing.T) {
				r, api := lookupRig(t)
				r.s.hook.Lookup = lookup
				ctx := context.Background()
				const week = "2026-12-21"
				override := func(action string) {
					t.Helper()
					if err := r.s.SetOverride(ctx, "A000003", action, "owner", webActor, r.clock); err != nil {
						t.Fatal(err)
					}
				}
				if action == overrideExclude {
					override(overrideInclude)
				}
				r.step()
				prefix := `{"week":"` + week + `","reviews":[`
				if lookup {
					prefix = `{"requestId":"` + r.notice(0) + `",` + prefix[1:]
				}
				const first = `{"symbol":"A000001","verdict":"pass","reason":"first"}`
				const second = `{"symbol":"A000002","verdict":"pass","reason":"second"}`
				const extra = `{"symbol":"A000003","verdict":"hold","reason":"extra"}`
				const changed = `{"symbol":"A000001","verdict":"hold","reason":"changed"}`
				const picks = first + "," + second
				const all = picks + "," + extra
				submit := func(batch string, code int, closed bool) {
					t.Helper()
					body := expectReview(t, api.PostReviews, prefix+batch+`]}`, code)
					if code == 200 && !strings.Contains(body, fmt.Sprintf(`"closed":%t`, closed)) {
						t.Fatalf("submission: %s", body)
					}
					var applied bool
					if err := r.db.QueryRow(`SELECT closed_at IS NOT NULL FROM trading_universe_runs WHERE week = ?`, week).Scan(&applied); err != nil || applied != closed {
						t.Fatalf("applied = %t, want %t (%v)", applied, closed, err)
					}
				}
				if !lookup && action == overrideExclude {
					submit(extra, 200, false)
				}
				override(action)
				switch {
				case lookup && action == overrideInclude:
					submit(all, 400, false)
					submit(picks, 200, true)
				case lookup && action == overrideExclude:
					submit(picks, 400, false)
					submit(all, 200, true)
				case action == overrideInclude:
					submit(picks, 200, false)
					submit(changed, 200, false)
					submit(extra, 200, true)
				default:
					submit(strings.Replace(extra, `"extra"`, `"rejected"`, 1), 400, false)
					// The old verdict for A000003 cannot substitute for A000002.
					submit(first, 200, false)
					submit(changed+","+second, 200, true)
				}
				reviews, err := r.s.reviews(ctx, week)
				if err != nil || reviews["A000002"].Reason != "second" {
					t.Fatalf("stored reviews: %+v (%v)", reviews, err)
				}
				if lookup && reviews["A000001"].Reason != "first" || !lookup && reviews["A000001"].Reason != "changed" {
					t.Fatalf("first verdict: %+v", reviews["A000001"])
				}
				wantExtra := !lookup || action == overrideExclude
				if v, ok := reviews["A000003"]; ok != wantExtra || ok && v.Reason != "extra" {
					t.Fatalf("extra verdict: %+v (present %t)", v, ok)
				}
			})
		}
	}
}

func TestReviewRequestDeadlineAndFailedDelivery(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("failed=%t", fail), func(t *testing.T) {
			r, api := lookupRig(t)
			r.fail = fail
			r.step()
			got := api.Questions.Ask(context.Background(), "a000001 question")
			if strings.Contains(got, "넘기지 못했습니다") != fail {
				t.Fatal(got)
			}
			start := r.clock
			if !fail {
				r.clock = start.Add(reviewWindow)
			}
			expectReview(t, api.PostReviewRequest, string(r.sent[0]), 404)
			expectReview(t, api.PostReviews, `{"requestId":"`+r.notice(0)+`",`+lookupVerdicts+`}`, 409)
			if v := r.view(); v.Week != "2026-12-21" || len(v.Holds) != 0 {
				t.Fatalf("fallback: %+v", v)
			}
			if !fail {
				r.clock = start.Add(questionWindow)
			}
			expectReview(t, api.PostReviewRequest, string(r.sent[1]), 404)
			expectReview(t, api.PostAnswer, `{"requestId":"`+r.notice(1)+`","id":1,"answer":"late"}`, 400)
		})
	}
}

func TestReviewRequestCutoverAndRollback(t *testing.T) {
	for _, lookup := range []bool{false, true} {
		t.Run(fmt.Sprintf("fromLookup=%t", lookup), func(t *testing.T) {
			r, api := lookupRig(t)
			hook := r.s.hook
			hook.Lookup = lookup
			r.step()
			api.Questions.Ask(context.Background(), "a000001 before")
			week, question := "", ""
			if lookup {
				week, question = r.notice(0), r.notice(1)
			}
			for _, mode := range []bool{lookup, !lookup, lookup} {
				hook.Lookup = mode
				if err := PrepareReviews(r.db, hook, r.clock); err != nil {
					t.Fatal(err)
				}
				r.step()
			}
			if len(r.sent) != 2 {
				t.Fatal("reissued old work")
			}
			expectReview(t, api.PostReviews, `{"requestId":"`+week+`",`+lookupVerdicts+`}`, 409)
			expectReview(t, api.PostAnswer, `{"requestId":"`+question+`","id":1,"answer":"stale"}`, 400)
			api.Questions.Ask(context.Background(), "a000002 after")
			body := `{"id":2,"answer":"fresh"}`
			if lookup {
				expectReview(t, api.PostReviewRequest, string(r.sent[0]), 404)
				expectReview(t, api.PostReviewRequest, string(r.sent[1]), 404)
				body = `{"requestId":"` + r.notice(2) + `","id":2,"answer":"fresh"}`
			} else if !strings.Contains(string(r.sent[2]), `"question":"after"`) {
				t.Fatal("lost inline webhook")
			}
			expectReview(t, api.PostAnswer, body, 204)
		})
	}
}
