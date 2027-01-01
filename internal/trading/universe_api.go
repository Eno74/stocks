package trading

import (
	"errors"
	"net/http"

	"stocks/internal/shared"
)

// The routes of the stocks sleeve's rule-picked candidates (universe.go): the owner's view and
// overrides behind the tailnet login (Register), and the outside reviewer's verdicts and answers behind
// the review key (internal/auth; ReviewRoute, AnswerRoute), which cmd/server routes to PostReviews and
// PostAnswer.

// maxReviewBody is the largest body the reviewer may post: a week's verdicts with their reasons.
const maxReviewBody = 64 << 10

// getUniverse answers the rule selection: the newest week's pick and the one in effect with the
// reviewer's verdicts, the owner's overrides and their recent changes; 503 when no stocks sleeve's
// candidates are picked by a rule.
func (a *API) getUniverse(w http.ResponseWriter, r *http.Request, _ int64) {
	if a.Universe == nil {
		http.Error(w, "no stocks sleeve picks its candidates by rule", http.StatusServiceUnavailable)
		return
	}
	st, err := a.Universe.Status(r.Context())
	if err != nil {
		shared.InternalError(w, "read the universe", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, st)
}

// overrideBody sets or clears the owner's override of a stock.
type overrideBody struct {
	Symbol string `json:"symbol"`
	Action string `json:"action"` // include, exclude or clear
	Reason string `json:"reason"`
}

// putOverride sets the owner's override of a stock (덮어쓰기), which the engine follows from its next
// read of the selection without a restart; each change is audited.
func (a *API) putOverride(w http.ResponseWriter, r *http.Request, uid int64) {
	var in overrideBody
	if !decodeBody(w, r, &in) {
		http.Error(w, "bad override", http.StatusBadRequest)
		return
	}
	if a.Universe == nil {
		http.Error(w, "no stocks sleeve picks its candidates by rule", http.StatusServiceUnavailable)
		return
	}
	switch err := a.Universe.SetOverride(r.Context(), in.Symbol, in.Action, in.Reason, a.actor(r, uid), a.now()); {
	case errors.Is(err, ErrUniverse):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case err != nil:
		shared.InternalError(w, "set an override", err)
	default:
		st, err := a.Universe.Status(r.Context())
		if err != nil {
			shared.InternalError(w, "read the universe", err)
			return
		}
		shared.WriteJSON(w, http.StatusOK, st)
	}
}

// reviewBody is the reviewer's verdicts on a week's candidates.
type reviewBody struct {
	RequestID string        `json:"requestId"`
	Week      string        `json:"week"`
	Reviews   []ReviewInput `json:"reviews"`
}

// PostReviews records the outside reviewer's verdicts (POST ReviewRoute, behind the review key): 400
// for a body that does not read, a stock out of the week's candidates or a verdict that is not pass or
// hold; 409 once the week's review is closed; 503 without a rule selection. It answers how many
// verdicts it recorded and whether the week's pick took effect.
func (a *API) PostReviews(w http.ResponseWriter, r *http.Request) {
	var in reviewBody
	if !decodeUpTo(w, r, &in, maxReviewBody) {
		http.Error(w, "bad reviews", http.StatusBadRequest)
		return
	}
	if a.Universe == nil {
		http.Error(w, "no stocks sleeve picks its candidates by rule", http.StatusServiceUnavailable)
		return
	}
	n, closed, err := a.Universe.Review(r.Context(), in.RequestID, in.Week, in.Reviews)
	switch {
	case errors.Is(err, ErrReviewClosed):
		http.Error(w, "the week's review is not open", http.StatusConflict)
	case errors.Is(err, ErrUniverse):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case err != nil:
		shared.InternalError(w, "record reviews", err)
	default:
		shared.WriteJSON(w, http.StatusOK, struct {
			Recorded int  `json:"recorded"`
			Closed   bool `json:"closed"`
		}{n, closed})
	}
}

// answerBody is the reviewer's answer to a Discord question.
type answerBody struct {
	RequestID string `json:"requestId"`
	ID        int64  `json:"id"`
	Answer    string `json:"answer"`
}

// PostAnswer records the outside reviewer's answer to a question and posts it to the trading channel
// (POST AnswerRoute, behind the review key): 400 for a body that does not read, an unknown question or
// an empty answer; 409 for a second answer; 503 without questions.
func (a *API) PostAnswer(w http.ResponseWriter, r *http.Request) {
	var in answerBody
	if !decodeUpTo(w, r, &in, maxReviewBody) {
		http.Error(w, "bad answer", http.StatusBadRequest)
		return
	}
	if a.Questions == nil {
		http.Error(w, "questions not configured", http.StatusServiceUnavailable)
		return
	}
	switch err := a.Questions.Answer(r.Context(), in.RequestID, in.ID, in.Answer); {
	case errors.Is(err, ErrAnswered):
		http.Error(w, "the question is answered", http.StatusConflict)
	case errors.Is(err, ErrUniverse):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case err != nil:
		shared.InternalError(w, "record an answer", err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
