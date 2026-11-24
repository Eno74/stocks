package stocks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"dashboard/internal/shared"
)

const maxManualAccounts = 20

// ManualAccount is a brokerage account kept by hand.
type ManualAccount struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// ManualTradeInput is a hand-entered trade; amounts are in the symbol's currency.
type ManualTradeInput struct {
	AccountID int64   `json:"accountId"`
	Date      string  `json:"date"`
	Symbol    string  `json:"symbol"`
	Side      string  `json:"side"`
	Quantity  float64 `json:"quantity"`
	Price     float64 `json:"price"`
	Fee       float64 `json:"fee"`
}

// ManualTrade is the stored trade; the embedded input encodes as flat fields.
type ManualTrade struct {
	ID int64 `json:"id"`
	ManualTradeInput
}

// manualPosition is an open holding of a manual account; Cost is the moving-average book cost.
type manualPosition struct {
	AccountID int64
	Symbol    string
	Quantity  float64
	Cost      float64
}

type position struct {
	Quantity, Cost float64
}

var errOversold = errors.New("sell exceeds holdings")

// applyManualTrade applies one trade by the moving-average method; false means the sell exceeds the holding.
func applyManualTrade(p position, side string, q, price, fee float64) (position, bool) {
	if side == "buy" {
		p.Quantity += q
		p.Cost += q*price + fee
	} else {
		if q > p.Quantity+1e-9 {
			return p, false
		}
		p.Cost -= p.Cost / p.Quantity * q
		p.Quantity -= q
		if p.Quantity < 1e-9 {
			p.Quantity, p.Cost = 0, 0
		}
	}
	p.Quantity = math.Round(p.Quantity*1e6) / 1e6
	return p, true
}

func validAccountName(name string) (string, bool) {
	name = strings.TrimSpace(name)
	n := utf8.RuneCountInString(name)
	if n < 1 || n > 40 {
		return "", false
	}
	for _, c := range name {
		if unicode.IsControl(c) {
			return "", false
		}
	}
	return name, true
}

func validAmount(v float64) bool { return v > 0 && v <= 1e9 }

func validManualTrade(in ManualTradeInput, today time.Time) bool {
	d, err := time.Parse("2006-01-02", in.Date)
	if err != nil || d.Format("2006-01-02") != in.Date {
		return false
	}
	if in.Date < "1990-01-01" || in.Date > today.Format("2006-01-02") {
		return false
	}
	if !stockSymbolRe.MatchString(in.Symbol) || (in.Side != "buy" && in.Side != "sell") {
		return false
	}
	q := in.Quantity
	// The quantity must be a whole number of millionths and at least one, so it never rounds to zero shares.
	if !validAmount(q) || math.Round(q*1e6) < 1 || math.Abs(q*1e6-math.Round(q*1e6)) >= 1e-6 {
		return false
	}
	return validAmount(in.Price) && in.Fee >= 0 && in.Fee <= 1e9
}

// decodeStockBody decodes one JSON value of at most maxStockBody bytes and rejects trailing JSON.
func decodeStockBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxStockBody))
	if err := dec.Decode(v); err != nil {
		return false
	}
	var extra json.RawMessage
	return dec.Decode(&extra) == io.EOF
}

func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return 0, false
	}
	return id, true
}

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func ownsAccount(ctx context.Context, q queryer, id, uid int64) (bool, error) {
	var one int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM stock_accounts WHERE id = ? AND user_id = ?`, id, uid).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *Server) manualAccountsOf(ctx context.Context, uid int64) ([]ManualAccount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name FROM stock_accounts WHERE user_id = ? ORDER BY id`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ManualAccount{}
	for rows.Next() {
		var a ManualAccount
		if err := rows.Scan(&a.ID, &a.Name); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

const manualTradeColumns = `t.id, t.account_id, t.traded_on, t.symbol, t.side, t.quantity, t.price, t.fee`

func scanManualTrade(sc interface{ Scan(...any) error }) (ManualTrade, error) {
	var t ManualTrade
	err := sc.Scan(&t.ID, &t.AccountID, &t.Date, &t.Symbol, &t.Side, &t.Quantity, &t.Price, &t.Fee)
	return t, err
}

func (s *Server) manualTradesOf(ctx context.Context, uid int64) ([]ManualTrade, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+manualTradeColumns+` FROM stock_trades t
		JOIN stock_accounts a ON a.id = t.account_id WHERE a.user_id = ? ORDER BY t.traded_on DESC, t.id DESC`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ManualTrade{}
	for rows.Next() {
		t, err := scanManualTrade(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// manualPositions: open positions (Quantity > 0) of every manual account, ordered by AccountID then Symbol.
func (s *Server) manualPositions(ctx context.Context, uid int64) ([]manualPosition, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+manualTradeColumns+` FROM stock_trades t
		JOIN stock_accounts a ON a.id = t.account_id WHERE a.user_id = ?
		ORDER BY t.account_id, t.symbol, t.traded_on, t.id`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []manualPosition{}
	var cur manualPosition
	var p position
	flush := func() {
		if cur.Symbol != "" && p.Quantity > 0 {
			cur.Quantity, cur.Cost = p.Quantity, p.Cost
			out = append(out, cur)
		}
	}
	for rows.Next() {
		t, err := scanManualTrade(rows)
		if err != nil {
			return nil, err
		}
		if t.AccountID != cur.AccountID || t.Symbol != cur.Symbol {
			flush()
			cur = manualPosition{AccountID: t.AccountID, Symbol: t.Symbol}
			p = position{}
		}
		// Stored ledgers never oversell (checkManualPosition), so the flag is ignored here.
		p, _ = applyManualTrade(p, t.Side, t.Quantity, t.Price, t.Fee)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	flush()
	return out, nil
}

// checkManualPosition replays one account/symbol ledger and returns errOversold if any sell exceeds the holding.
func checkManualPosition(ctx context.Context, tx *sql.Tx, accountID int64, symbol string) error {
	rows, err := tx.QueryContext(ctx, `SELECT side, quantity, price, fee FROM stock_trades
		WHERE account_id = ? AND symbol = ? ORDER BY traded_on, id`, accountID, symbol)
	if err != nil {
		return err
	}
	defer rows.Close()
	var p position
	for rows.Next() {
		var side string
		var q, price, fee float64
		if err := rows.Scan(&side, &q, &price, &fee); err != nil {
			return err
		}
		var ok bool
		if p, ok = applyManualTrade(p, side, q, price, fee); !ok {
			return errOversold
		}
	}
	return rows.Err()
}

func (s *Server) listStockAccounts(w http.ResponseWriter, r *http.Request, uid int64) {
	out, err := s.manualAccountsOf(r.Context(), uid)
	if err != nil {
		shared.InternalError(w, "list stock accounts", err)
		return
	}
	shared.WriteJSON(w, http.StatusOK, out)
}

func decodeAccountName(w http.ResponseWriter, r *http.Request) (string, bool) {
	var in struct {
		Name string `json:"name"`
	}
	if !decodeStockBody(w, r, &in) {
		http.Error(w, "invalid account", http.StatusBadRequest)
		return "", false
	}
	name, ok := validAccountName(in.Name)
	if !ok {
		http.Error(w, "invalid account name", http.StatusBadRequest)
		return "", false
	}
	return name, true
}

func (s *Server) createStockAccount(w http.ResponseWriter, r *http.Request, uid int64) {
	name, ok := decodeAccountName(w, r)
	if !ok {
		return
	}
	// One statement checks the limit and inserts, so concurrent requests cannot both pass the count.
	res, err := s.db.ExecContext(r.Context(), `INSERT INTO stock_accounts (user_id, name)
		SELECT ?, ? WHERE (SELECT COUNT(*) FROM stock_accounts WHERE user_id = ?) < ?`, uid, name, uid, maxManualAccounts)
	if err != nil {
		shared.InternalError(w, "create stock account", err)
		return
	}
	if n, err := res.RowsAffected(); err != nil {
		shared.InternalError(w, "create stock account", err)
		return
	} else if n == 0 {
		http.Error(w, "too many accounts", http.StatusBadRequest)
		return
	}
	id, err := res.LastInsertId()
	if err != nil {
		shared.InternalError(w, "create stock account", err)
		return
	}
	shared.WriteJSON(w, http.StatusCreated, ManualAccount{ID: id, Name: name})
}

func (s *Server) renameStockAccount(w http.ResponseWriter, r *http.Request, uid int64) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	name, ok := decodeAccountName(w, r)
	if !ok {
		return
	}
	res, err := s.db.ExecContext(r.Context(), `UPDATE stock_accounts SET name = ? WHERE id = ? AND user_id = ?`, name, id, uid)
	if err != nil {
		shared.InternalError(w, "rename stock account", err)
		return
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err != nil {
			shared.InternalError(w, "rename stock account", err)
			return
		}
		http.Error(w, "account not found", http.StatusNotFound)
		return
	}
	shared.WriteJSON(w, http.StatusOK, ManualAccount{ID: id, Name: name})
}

// deleteStockAccount removes the account; its trades go with it by FK cascade.
func (s *Server) deleteStockAccount(w http.ResponseWriter, r *http.Request, uid int64) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	res, err := s.db.ExecContext(r.Context(), `DELETE FROM stock_accounts WHERE id = ? AND user_id = ?`, id, uid)
	if err != nil {
		shared.InternalError(w, "delete stock account", err)
		return
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err != nil {
			shared.InternalError(w, "delete stock account", err)
			return
		}
		http.Error(w, "account not found", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func decodeManualTrade(w http.ResponseWriter, r *http.Request) (ManualTradeInput, bool) {
	var in ManualTradeInput
	if !decodeStockBody(w, r, &in) || !validManualTrade(in, time.Now().In(shared.Seoul)) {
		http.Error(w, "invalid trade", http.StatusBadRequest)
		return in, false
	}
	return in, true
}

// finishLedgerTx checks the touched ledgers and commits; it writes the error response and returns false on failure.
func finishLedgerTx(w http.ResponseWriter, r *http.Request, tx *sql.Tx, what string, ledgers ...ManualTradeInput) bool {
	for _, l := range ledgers {
		if err := checkManualPosition(r.Context(), tx, l.AccountID, l.Symbol); err != nil {
			if errors.Is(err, errOversold) {
				http.Error(w, "sell exceeds holdings", http.StatusConflict)
			} else {
				shared.InternalError(w, what, err)
			}
			return false
		}
	}
	if err := tx.Commit(); err != nil {
		shared.InternalError(w, what, err)
		return false
	}
	return true
}

func (s *Server) createManualTrade(w http.ResponseWriter, r *http.Request, uid int64) {
	in, ok := decodeManualTrade(w, r)
	if !ok {
		return
	}
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		shared.InternalError(w, "create manual trade", err)
		return
	}
	defer tx.Rollback()
	if owned, err := ownsAccount(r.Context(), tx, in.AccountID, uid); err != nil || !owned {
		if err != nil {
			shared.InternalError(w, "create manual trade", err)
			return
		}
		http.Error(w, "account not found", http.StatusNotFound)
		return
	}
	res, err := tx.ExecContext(r.Context(), `INSERT INTO stock_trades (account_id, traded_on, symbol, side, quantity, price, fee)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, in.AccountID, in.Date, in.Symbol, in.Side, in.Quantity, in.Price, in.Fee)
	if err != nil {
		shared.InternalError(w, "create manual trade", err)
		return
	}
	id, err := res.LastInsertId()
	if err != nil {
		shared.InternalError(w, "create manual trade", err)
		return
	}
	if !finishLedgerTx(w, r, tx, "create manual trade", in) {
		return
	}
	shared.WriteJSON(w, http.StatusCreated, ManualTrade{ID: id, ManualTradeInput: in})
}

// ownedTrade reads a trade of uid inside tx; ok=false means it wrote 404 or 500.
func ownedTrade(w http.ResponseWriter, r *http.Request, tx *sql.Tx, id, uid int64, what string) (ManualTrade, bool) {
	t, err := scanManualTrade(tx.QueryRowContext(r.Context(), `SELECT `+manualTradeColumns+` FROM stock_trades t
		JOIN stock_accounts a ON a.id = t.account_id WHERE t.id = ? AND a.user_id = ?`, id, uid))
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "trade not found", http.StatusNotFound)
		return t, false
	}
	if err != nil {
		shared.InternalError(w, what, err)
		return t, false
	}
	return t, true
}

func (s *Server) updateManualTrade(w http.ResponseWriter, r *http.Request, uid int64) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	in, ok := decodeManualTrade(w, r)
	if !ok {
		return
	}
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		shared.InternalError(w, "update manual trade", err)
		return
	}
	defer tx.Rollback()
	old, ok := ownedTrade(w, r, tx, id, uid, "update manual trade")
	if !ok {
		return
	}
	if owned, err := ownsAccount(r.Context(), tx, in.AccountID, uid); err != nil || !owned {
		if err != nil {
			shared.InternalError(w, "update manual trade", err)
			return
		}
		http.Error(w, "account not found", http.StatusNotFound)
		return
	}
	if _, err := tx.ExecContext(r.Context(), `UPDATE stock_trades SET account_id = ?, traded_on = ?, symbol = ?, side = ?,
		quantity = ?, price = ?, fee = ? WHERE id = ?`, in.AccountID, in.Date, in.Symbol, in.Side, in.Quantity, in.Price, in.Fee, id); err != nil {
		shared.InternalError(w, "update manual trade", err)
		return
	}
	if !finishLedgerTx(w, r, tx, "update manual trade", old.ManualTradeInput, in) {
		return
	}
	shared.WriteJSON(w, http.StatusOK, ManualTrade{ID: id, ManualTradeInput: in})
}

func (s *Server) deleteManualTrade(w http.ResponseWriter, r *http.Request, uid int64) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		shared.InternalError(w, "delete manual trade", err)
		return
	}
	defer tx.Rollback()
	old, ok := ownedTrade(w, r, tx, id, uid, "delete manual trade")
	if !ok {
		return
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM stock_trades WHERE id = ?`, id); err != nil {
		shared.InternalError(w, "delete manual trade", err)
		return
	}
	if !finishLedgerTx(w, r, tx, "delete manual trade", old.ManualTradeInput) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
