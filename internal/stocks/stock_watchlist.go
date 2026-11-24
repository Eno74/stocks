package stocks

import (
	"encoding/json"
	"io"
	"net/http"

	"dashboard/internal/shared"
)

const (
	maxStockWatchlist = 50
	maxStockBody      = 16 << 10
)

func (s *Server) getStockWatchlist(w http.ResponseWriter, r *http.Request, uid int64) {
	rows, err := s.db.QueryContext(r.Context(), `SELECT symbol FROM stock_watchlist WHERE user_id = ? ORDER BY position`, uid)
	if err != nil {
		shared.InternalError(w, "list stock watchlist", err)
		return
	}
	defer rows.Close()

	out := []string{}
	for rows.Next() {
		var symbol string
		if err := rows.Scan(&symbol); err != nil {
			shared.InternalError(w, "scan stock watchlist", err)
			return
		}
		out = append(out, symbol)
	}
	if err := rows.Err(); err != nil {
		shared.InternalError(w, "list stock watchlist", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

// putStockWatchlist replaces the whole list; array order is the display order.
func (s *Server) putStockWatchlist(w http.ResponseWriter, r *http.Request, uid int64) {
	var in []string
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxStockBody))
	if err := dec.Decode(&in); err != nil || in == nil {
		http.Error(w, "body must be a list of symbols", http.StatusBadRequest)
		return
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		http.Error(w, "body must be a list of symbols", http.StatusBadRequest)
		return
	}
	if len(in) > maxStockWatchlist {
		http.Error(w, "too many symbols", http.StatusBadRequest)
		return
	}
	seen := make(map[string]bool, len(in))
	for _, symbol := range in {
		if !stockSymbolRe.MatchString(symbol) {
			http.Error(w, "invalid symbol", http.StatusBadRequest)
			return
		}
		if seen[symbol] {
			http.Error(w, "duplicate symbol", http.StatusBadRequest)
			return
		}
		seen[symbol] = true
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		shared.InternalError(w, "replace stock watchlist", err)
		return
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(r.Context(), `DELETE FROM stock_watchlist WHERE user_id = ?`, uid); err != nil {
		shared.InternalError(w, "replace stock watchlist", err)
		return
	}
	for i, symbol := range in {
		if _, err := tx.ExecContext(r.Context(),
			`INSERT INTO stock_watchlist (user_id, position, symbol) VALUES (?, ?, ?)`, uid, i, symbol); err != nil {
			shared.InternalError(w, "replace stock watchlist", err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		shared.InternalError(w, "replace stock watchlist", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
