package stocks

import (
	"context"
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
	out, err := s.watchlistOf(r.Context(), uid)
	if err != nil {
		shared.InternalError(w, "list stock watchlist", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

// watchlistOf is the account's watchlist in display order; never nil.
func (s *Server) watchlistOf(ctx context.Context, uid int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT symbol FROM stock_watchlist WHERE user_id = ? ORDER BY position`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var symbol string
		if err := rows.Scan(&symbol); err != nil {
			return nil, err
		}
		out = append(out, symbol)
	}
	return out, rows.Err()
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
