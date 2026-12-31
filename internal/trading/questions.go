package trading

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf8"
)

// maxQuestion is the longest question the owner may ask in Discord.
const maxQuestion = 500

// ErrAnswered refuses a second answer to a question.
var ErrAnswered = errors.New("trading: the question is answered")

// Questions hands the owner's Discord questions about a stock (/질문) to the outside reviewer's webhook
// (ReviewHook, the same as the weekly review's) and posts its answers, which come back to AnswerRoute
// with the review key, to the trading channel.
type Questions struct {
	db     *sql.DB
	hook   *ReviewHook
	alerts *Alerts
	now    func() time.Time
}

// NewQuestions asks through hook (off: no question is handed on) and posts the answers through alerts.
func NewQuestions(db *sql.DB, hook *ReviewHook, alerts *Alerts) *Questions {
	return &Questions{db: db, hook: hook, alerts: alerts, now: time.Now}
}

// questionRequest is the webhook's body for a question.
type questionRequest struct {
	Kind      string `json:"kind"` // "question"
	ID        int64  `json:"id"`
	Symbol    string `json:"symbol"`
	Question  string `json:"question"`
	AnswerURL string `json:"answerUrl,omitempty"`
	Rules     string `json:"rules"`
}

const answerRules = `답은 POST로 보낸다: {"id": <id>, "answer": "<1500자까지>"}, Authorization: Bearer <평가 키>. ` +
	"한 질문에 한 번만 받고, 거래 채널에 질문과 함께 올린다."

// Ask hands text, "<symbol> <question>", to the reviewer and answers the reply the owner sees.
func (q *Questions) Ask(ctx context.Context, text string) string {
	symbol, question, _ := strings.Cut(strings.TrimSpace(text), " ")
	question, ok := oneLine(question, maxQuestion)
	symbol = strings.ToUpper(symbol)
	if !symbolRe.MatchString(symbol) || !ok {
		return "종목과 질문을 함께 적습니다. 예: `/질문 NVDA 다음 분기 실적에서 볼 것은?`"
	}
	if q == nil || !q.hook.on() {
		return "평가자(STOCKS_TRADING_REVIEW_WEBHOOK, STOCKS_TRADING_REVIEW_KEY)가 설정되지 않아 질문을 넘기지 못했습니다."
	}
	now := q.now()
	var id int64
	if err := q.db.QueryRowContext(ctx, `INSERT INTO trading_questions (symbol, question, asked_at) VALUES (?, ?, ?) RETURNING id`,
		symbol, question, now.UnixMilli()).Scan(&id); err != nil {
		log.Printf("trading: question: %v", err)
		return "질문을 저장하지 못했습니다."
	}
	req := questionRequest{Kind: "question", ID: id, Symbol: symbol, Question: question, Rules: answerRules}
	if q.hook.Link != "" {
		req.AnswerURL = strings.TrimSuffix(q.hook.Link, "/") + AnswerRoute
	}
	if err := q.hook.issue(ctx, q.db, req, now); err != nil {
		log.Printf("trading: question %d: %v", id, err)
		return fmt.Sprintf("질문 #%d을 평가자에게 넘기지 못했습니다.", id)
	}
	return fmt.Sprintf("질문 #%d(%s)을 평가자에게 넘겼습니다. 답은 거래 채널에 올라옵니다.", id, symbol)
}

// cleanAnswer is text without control characters but line breaks, cut to maxAnswer runes; ok is false
// when nothing is left.
func cleanAnswer(text string) (string, bool) {
	text = strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r < ' ' || r == 0x7f:
			return -1
		}
		return r
	}, strings.TrimSpace(text))
	if utf8.RuneCountInString(text) > maxAnswer {
		text = string([]rune(text)[:maxAnswer])
	}
	return text, text != ""
}

// Answer records and posts the first answer to the issued question only.
func (q *Questions) Answer(ctx context.Context, requestID string, id int64, answer string) error {
	if !q.hook.accepts(requestID) {
		return ErrUniverse
	}
	answer, ok := cleanAnswer(answer)
	if !ok {
		return fmt.Errorf("%w: an answer is required", ErrUniverse)
	}
	q.hook.waitForIssue()
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	at := q.now()
	var symbol, question string
	var answered sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT q.symbol, q.question, q.answered_at FROM trading_questions q
		JOIN trading_review_requests r ON r.question_id = q.id
		WHERE q.id = ? AND r.request_id IS NULLIF(?, '') AND r.due > ?`, id, requestID, at.UnixMilli()).
		Scan(&symbol, &question, &answered)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUniverse
	}
	if err != nil {
		return err
	}
	if answered.Valid {
		return ErrAnswered
	}
	if _, err := tx.ExecContext(ctx, `UPDATE trading_questions SET answer = ?, answered_at = ? WHERE id = ?`,
		answer, at.UnixMilli(), id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	q.alerts.send(fmt.Sprintf("질문 #%d %s", id, stockMark(symbol)), "**질문** "+question+"\n**답** "+answer, colorResume, at, false)
	return nil
}
