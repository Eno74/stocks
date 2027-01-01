package trading

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"time"

	"stocks/internal/shared"
)

const questionWindow = 24 * time.Hour

var requestIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

type reviewNotice struct {
	RequestID string `json:"requestId"`
}

// PrepareReviews retires pending work from the other protocol before the server starts accepting
// requests. A rollback cannot revive it. The runs, verdicts and questions themselves are history.
func PrepareReviews(db *sql.DB, hook *ReviewHook, now time.Time) error {
	_, err := db.Exec(`DELETE FROM trading_review_requests WHERE ? OR (request_id IS NOT NULL) != ? OR due <= ?`,
		!hook.on(), hook != nil && hook.Lookup, now.UnixMilli())
	return err
}

// issue publishes exactly one scope (a week with its candidates frozen at issue, or a question).
// There is no open request until the webhook succeeds. No DB lock is held across the network call.
func (h *ReviewHook) issue(ctx context.Context, db *sql.DB, request any, now time.Time) error {
	var id, snapshot, week, questionID any
	var due time.Time
	switch req := request.(type) {
	case reviewRequest:
		b, err := json.Marshal(req.Candidates)
		if err != nil {
			return err
		}
		week, snapshot, due = req.Week, string(b), req.Due
	case questionRequest:
		questionID, due = req.ID, now.Add(questionWindow)
	default:
		return errors.New("unknown review request")
	}
	if h.Lookup {
		var raw [16]byte
		rand.Read(raw[:])
		notice := reviewNotice{RequestID: hex.EncodeToString(raw[:])}
		id, request = notice.RequestID, notice
	}
	body, err := json.Marshal(request)
	if err != nil {
		return err
	}
	h.sending.RLock()
	defer h.sending.RUnlock()
	if err := h.post(ctx, body); err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM trading_review_requests WHERE due <= ?`, now.UnixMilli()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO trading_review_requests (request_id, week, candidates, question_id, due)
		VALUES (?, ?, ?, ?, ?)`, id, week, snapshot, questionID, due.UnixMilli()); err != nil {
		return err
	}
	if week != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE trading_universe_runs SET review_due = ? WHERE week = ?`, due.UnixMilli(), week); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// waitForIssue lets a fast recipient that has already acknowledged a notification read its commit.
func (h *ReviewHook) waitForIssue() {
	h.sending.Lock()
	h.sending.Unlock()
}

func (h *ReviewHook) accepts(id string) bool {
	return h.on() && ((!h.Lookup && id == "") || (h.Lookup && requestIDPattern.MatchString(id)))
}

// PostReviewRequest reads one pending request behind the same review key as the two replies. Neither
// the notification nor the lookup response supplies a callback URL or instructions.
func (a *API) PostReviewRequest(w http.ResponseWriter, r *http.Request) {
	var notice reviewNotice
	if !decodeUpTo(w, r, &notice, 256) || !requestIDPattern.MatchString(notice.RequestID) {
		http.Error(w, "bad request id", http.StatusBadRequest)
		return
	}
	q := a.Questions
	if q == nil || !q.hook.accepts(notice.RequestID) {
		http.NotFound(w, r)
		return
	}
	q.hook.waitForIssue()
	var week, candidates, symbol, question sql.NullString
	var id sql.NullInt64
	var due int64
	err := q.db.QueryRowContext(r.Context(), `SELECT r.week, r.candidates, r.question_id, q.symbol, q.question, r.due
		FROM trading_review_requests r LEFT JOIN trading_universe_runs u ON u.week = r.week
		LEFT JOIN trading_questions q ON q.id = r.question_id
		WHERE r.request_id = ? AND r.due > ? AND ((u.review_due = r.due AND u.closed_at IS NULL)
		OR (q.id IS NOT NULL AND q.answered_at IS NULL))`, notice.RequestID, a.now().UnixMilli()).
		Scan(&week, &candidates, &id, &symbol, &question, &due)
	if errors.Is(err, sql.ErrNoRows) || (week.Valid && a.Universe == nil) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		shared.InternalError(w, "read review request", err)
		return
	}
	deadline := time.UnixMilli(due).In(shared.Seoul)
	if week.Valid {
		shared.WriteJSON(w, http.StatusOK, struct {
			reviewNotice
			Kind       string          `json:"kind"`
			Week       string          `json:"week"`
			Due        time.Time       `json:"due"`
			Candidates json.RawMessage `json:"candidates"`
		}{notice, "universe_review", week.String, deadline, json.RawMessage(candidates.String)})
		return
	}
	shared.WriteJSON(w, http.StatusOK, struct {
		reviewNotice
		Kind     string    `json:"kind"`
		ID       int64     `json:"id"`
		Due      time.Time `json:"due"`
		Symbol   string    `json:"symbol"`
		Question string    `json:"question"`
	}{notice, "question", id.Int64, deadline, symbol.String, question.String})
}
