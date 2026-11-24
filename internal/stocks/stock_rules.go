package stocks

import (
	"database/sql"
	"errors"
	"math"
	"net/http"

	"dashboard/internal/shared"
)

// Rules an account keeps over its manual holdings: a stop-loss line, a weight cap, no new buys a few
// days before earnings and a minimum cash weight. The server only stores them; the stocks page computes
// each status (정상/근접/적용 중) from the portfolio, prices and stock events and shows it there. No
// alert leaves the dashboard and no order is placed.

const (
	maxStockRules = 50
	// maxBlackoutDays bounds 'earningsBlackout'; stock events reach far enough ahead for it.
	maxBlackoutDays = 60
	// maxRuleCash bounds the won cash of a 'cashFloor' rule (10 trillion won).
	maxRuleCash = 1e13
)

// StockRuleInput is the body of POST and PATCH. Symbol nil covers every holding (every tracked symbol
// for earningsBlackout); Cash is set only for cashFloor.
type StockRuleInput struct {
	Kind   string   `json:"kind"`
	Symbol *string  `json:"symbol"`
	Value  float64  `json:"value"`
	Cash   *float64 `json:"cash"`
}

// StockRule is one stored rule; the embedded input encodes as flat fields.
type StockRule struct {
	ID int64 `json:"id"`
	StockRuleInput
}

func validStockRule(in StockRuleInput) bool {
	v := in.Value
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return false
	}
	if in.Symbol != nil && !stockSymbolRe.MatchString(*in.Symbol) {
		return false
	}
	if (in.Kind == "cashFloor") != (in.Cash != nil) {
		return false
	}
	switch in.Kind {
	case "stopLoss", "cashFloor":
		if v >= 100 {
			return false
		}
	case "weightCap":
		if v > 100 {
			return false
		}
	case "earningsBlackout":
		if v != math.Trunc(v) || v > maxBlackoutDays {
			return false
		}
	default:
		return false
	}
	if in.Kind == "cashFloor" {
		c := *in.Cash
		return in.Symbol == nil && c >= 0 && c <= maxRuleCash
	}
	return true
}

func decodeStockRule(w http.ResponseWriter, r *http.Request) (StockRuleInput, bool) {
	var in StockRuleInput
	if !decodeStockBody(w, r, &in) || !validStockRule(in) {
		http.Error(w, "invalid rule", http.StatusBadRequest)
		return in, false
	}
	return in, true
}

// ruleSymbol is the stored symbol column, empty for every symbol.
func ruleSymbol(in StockRuleInput) string {
	if in.Symbol == nil {
		return ""
	}
	return *in.Symbol
}

func scanStockRule(sc interface{ Scan(...any) error }) (StockRule, error) {
	var rule StockRule
	var symbol string
	var cash sql.NullFloat64
	if err := sc.Scan(&rule.ID, &rule.Kind, &symbol, &rule.Value, &cash); err != nil {
		return rule, err
	}
	if symbol != "" {
		rule.Symbol = &symbol
	}
	if cash.Valid {
		rule.Cash = &cash.Float64
	}
	return rule, nil
}

func (s *Server) listStockRules(w http.ResponseWriter, r *http.Request, uid int64) {
	rows, err := s.db.QueryContext(r.Context(), `SELECT id, kind, symbol, value, cash FROM stock_rules WHERE user_id = ? ORDER BY id`, uid)
	if err != nil {
		shared.InternalError(w, "list stock rules", err)
		return
	}
	defer rows.Close()
	out := []StockRule{}
	for rows.Next() {
		rule, err := scanStockRule(rows)
		if err != nil {
			shared.InternalError(w, "list stock rules", err)
			return
		}
		out = append(out, rule)
	}
	if err := rows.Err(); err != nil {
		shared.InternalError(w, "list stock rules", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

// ruleExists reports whether uid already has a rule of the same kind and symbol other than id.
func (s *Server) ruleExists(r *http.Request, uid int64, in StockRuleInput, id int64) (bool, error) {
	var one int
	err := s.db.QueryRowContext(r.Context(), `SELECT 1 FROM stock_rules WHERE user_id = ? AND kind = ? AND symbol = ? AND id != ?`,
		uid, in.Kind, ruleSymbol(in), id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *Server) createStockRule(w http.ResponseWriter, r *http.Request, uid int64) {
	in, ok := decodeStockRule(w, r)
	if !ok {
		return
	}
	// One statement checks the limit and the duplicate and inserts, so concurrent requests cannot both pass.
	res, err := s.db.ExecContext(r.Context(), `INSERT INTO stock_rules (user_id, kind, symbol, value, cash)
		SELECT ?1, ?2, ?3, ?4, ?5
		WHERE (SELECT COUNT(*) FROM stock_rules WHERE user_id = ?1) < ?6
		AND NOT EXISTS (SELECT 1 FROM stock_rules WHERE user_id = ?1 AND kind = ?2 AND symbol = ?3)`,
		uid, in.Kind, ruleSymbol(in), in.Value, in.Cash, maxStockRules)
	if err != nil {
		shared.InternalError(w, "create stock rule", err)
		return
	}
	n, err := res.RowsAffected()
	if err != nil {
		shared.InternalError(w, "create stock rule", err)
		return
	}
	if n == 0 {
		exists, err := s.ruleExists(r, uid, in, 0)
		switch {
		case err != nil:
			shared.InternalError(w, "create stock rule", err)
		case exists:
			http.Error(w, "rule exists", http.StatusConflict)
		default:
			http.Error(w, "too many rules", http.StatusBadRequest)
		}
		return
	}
	id, err := res.LastInsertId()
	if err != nil {
		shared.InternalError(w, "create stock rule", err)
		return
	}
	shared.WriteJSON(w, http.StatusCreated, StockRule{ID: id, StockRuleInput: in})
}

// updateStockRule replaces the whole rule; another rule of the same kind and symbol is a 409.
func (s *Server) updateStockRule(w http.ResponseWriter, r *http.Request, uid int64) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	in, ok := decodeStockRule(w, r)
	if !ok {
		return
	}
	res, err := s.db.ExecContext(r.Context(), `UPDATE stock_rules SET kind = ?1, symbol = ?2, value = ?3, cash = ?4
		WHERE id = ?5 AND user_id = ?6
		AND NOT EXISTS (SELECT 1 FROM stock_rules WHERE user_id = ?6 AND kind = ?1 AND symbol = ?2 AND id != ?5)`,
		in.Kind, ruleSymbol(in), in.Value, in.Cash, id, uid)
	if err != nil {
		shared.InternalError(w, "update stock rule", err)
		return
	}
	n, err := res.RowsAffected()
	if err != nil {
		shared.InternalError(w, "update stock rule", err)
		return
	}
	if n == 0 {
		exists, err := s.ruleExists(r, uid, in, id)
		if err != nil {
			shared.InternalError(w, "update stock rule", err)
			return
		}
		var one int
		err = s.db.QueryRowContext(r.Context(), `SELECT 1 FROM stock_rules WHERE id = ? AND user_id = ?`, id, uid).Scan(&one)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			http.Error(w, "rule not found", http.StatusNotFound)
		case err != nil:
			shared.InternalError(w, "update stock rule", err)
		case exists:
			http.Error(w, "rule exists", http.StatusConflict)
		default:
			shared.InternalError(w, "update stock rule", errors.New("no row updated"))
		}
		return
	}
	shared.WriteJSON(w, http.StatusOK, StockRule{ID: id, StockRuleInput: in})
}

func (s *Server) deleteStockRule(w http.ResponseWriter, r *http.Request, uid int64) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	res, err := s.db.ExecContext(r.Context(), `DELETE FROM stock_rules WHERE id = ? AND user_id = ?`, id, uid)
	if err != nil {
		shared.InternalError(w, "delete stock rule", err)
		return
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err != nil {
			shared.InternalError(w, "delete stock rule", err)
			return
		}
		http.Error(w, "rule not found", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
