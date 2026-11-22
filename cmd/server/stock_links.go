package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Brokerage account linking. Market data (quotes, candles, indices, FX, search, consensus, events) is
// shared by every stocks account and fetched with the server's own keys in stocksService. Holdings and
// fills are personal: they only come through accountLinks, always for one user.
//
// A user's broker accounts come from two places:
//   - server keys: TOSS_* and KIS_* read the stocks owner's (DASHBOARD_STOCKS_EMAIL) own accounts, as
//     before accounts could be linked, so that data stays the owner's;
//   - stored links: credentials a user saved with PUT /api/stocks/links/{broker}, sealed with
//     DASHBOARD_BROKER_KEY (AES-256-GCM, AAD 'stock_broker_links:<user_id>:<broker>').
//
// A stored Toss link reads holdings and fills with the user's own key. KIS keys cannot be issued
// read-only (they can place orders), so PUT refuses KIS until a KIS account reader exists; KIS rows
// saved before that refusal are kept, never called, and answer error "pending". Every broker call is
// a read (GET balances and filled orders); neither client has an order call.

const (
	maxStockLinkSecret = 512
	stockLinkPending   = "pending"
)

// StockLink is one broker link of an account. Source "server": the server's environment keys read the
// stocks owner's accounts; "user": credentials this account saved. Keys never leave the server.
type StockLink struct {
	Broker      string  `json:"broker"`
	Source      string  `json:"source"`
	AccountHint *string `json:"accountHint"`
	UpdatedAt   *string `json:"updatedAt"`
}

// StockLinkList answers GET /api/stocks/links. Storable is false when DASHBOARD_BROKER_KEY is unset.
type StockLinkList struct {
	Storable bool        `json:"storable"`
	Links    []StockLink `json:"links"`
}

// StockLinkInput is the body of PUT /api/stocks/links/{broker}. Account is empty for Toss, whose key
// covers every account of its owner.
type StockLinkInput struct {
	AppKey    string `json:"appKey"`
	AppSecret string `json:"appSecret"`
	Account   string `json:"account"`
}

var (
	errLinkStorage  = errors.New("broker links not configured")
	errLinkConflict = errors.New("broker already linked with this key")
	errLinkNotFound = errors.New("broker link not found")
)

// storableBrokers are the brokers PUT /api/stocks/links accepts. KIS stays out until its account
// reader exists: its keys can place orders and would be stored with no use.
var storableBrokers = map[string]bool{"toss": true}

// accountLinks yields the brokerage accounts linked to one user. Shared collectors read every stocks
// user's holdings through it to build the union of tracked symbols.
type accountLinks interface {
	// holdings lists uid's linked broker accounts; a failed account carries Error and no holdings.
	holdings(ctx context.Context, uid int64) ([]PortfolioAccount, error)
	// fills lists uid's broker fills of the last stockTradeDays and the account IDs that failed.
	fills(ctx context.Context, uid int64) (brokerFillsEntry, error)
	list(ctx context.Context, uid int64) (StockLinkList, error)
	// save stores a validated credential of a storableBrokers broker: errLinkStorage without a key,
	// errLinkConflict when server keys already link that broker or the key is a server key.
	save(ctx context.Context, uid int64, broker string, in StockLinkInput) error
	remove(ctx context.Context, uid int64, broker string) error
}

type heldEntry struct {
	at       time.Time
	accounts []PortfolioAccount
}

type storedToss struct {
	updated int64
	client  *tossClient
}

// brokerLinks is the accountLinks of the server: server keys for the owner plus stored links.
type brokerLinks struct {
	db       *sql.DB
	key      cipher.AEAD // nil: DASHBOARD_BROKER_KEY unset; links can be neither saved nor read
	owner    string      // lowercase DASHBOARD_STOCKS_EMAIL
	toss     *tossClient // server keys, shared with market data; nil when unset
	kis      *kisClient
	tossBase string

	mu      sync.Mutex            // guards the maps below, never held during a broker call
	fetches map[int64]*sync.Mutex // one account fetch, save or removal per user at a time
	held    map[int64]heldEntry
	filled  map[int64]brokerFillsEntry
	clients map[int64]storedToss // a user's stored Toss client, reused while the credential is unchanged
}

func newBrokerLinks(db *sql.DB, owner string, toss *tossClient, kis *kisClient) *brokerLinks {
	return &brokerLinks{
		db: db, key: loadBrokerKey(), owner: owner, toss: toss, kis: kis,
		tossBase: envOr("TOSS_BASE_URL", "https://openapi.tossinvest.com"),
		fetches:  map[int64]*sync.Mutex{}, held: map[int64]heldEntry{}, filled: map[int64]brokerFillsEntry{},
		clients: map[int64]storedToss{},
	}
}

// lockUser serializes uid's fetches and writes, so one user's slow broker never stalls another's.
func (b *brokerLinks) lockUser(uid int64) func() {
	b.mu.Lock()
	l, ok := b.fetches[uid]
	if !ok {
		l = &sync.Mutex{}
		b.fetches[uid] = l
	}
	b.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// loadBrokerKey reads DASHBOARD_BROKER_KEY; a missing or malformed key disables stored links only.
func loadBrokerKey() cipher.AEAD {
	raw := os.Getenv("DASHBOARD_BROKER_KEY")
	if raw == "" {
		log.Print("stocks: DASHBOARD_BROKER_KEY unset, broker links disabled")
		return nil
	}
	key, err := base64.StdEncoding.DecodeString(raw)
	if err != nil || len(key) != 32 {
		log.Print("stocks: DASHBOARD_BROKER_KEY must be base64 of 32 random bytes, broker links disabled")
		return nil
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil
	}
	return gcm
}

func stockLinkAAD(uid int64, broker string) []byte {
	return []byte("stock_broker_links:" + strconv.FormatInt(uid, 10) + ":" + broker)
}

func (b *brokerLinks) seal(uid int64, broker string, plain []byte) []byte {
	nonce := make([]byte, b.key.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		panic("secure random source unavailable")
	}
	return b.key.Seal(nonce, nonce, plain, stockLinkAAD(uid, broker))
}

func (b *brokerLinks) open(uid int64, broker string, sealed []byte) (StockLinkInput, error) {
	var in StockLinkInput
	if b.key == nil {
		return in, errLinkStorage
	}
	n := b.key.NonceSize()
	if len(sealed) < n {
		return in, errors.New("invalid credential ciphertext")
	}
	plain, err := b.key.Open(nil, sealed[:n], sealed[n:], stockLinkAAD(uid, broker))
	if err != nil {
		return in, err
	}
	err = json.Unmarshal(plain, &in)
	return in, err
}

// validStockLink checks a Toss credential before it is sealed: printable ASCII keys without spaces and
// no account number.
func validStockLink(in StockLinkInput) bool {
	for _, v := range []string{in.AppKey, in.AppSecret} {
		if v == "" || len(v) > maxStockLinkSecret {
			return false
		}
		for i := range len(v) {
			if v[i] < 0x21 || v[i] > 0x7e {
				return false
			}
		}
	}
	return in.Account == ""
}

func (b *brokerLinks) isOwner(ctx context.Context, uid int64) (bool, error) {
	if b.owner == "" {
		return false, nil
	}
	var email string
	err := b.db.QueryRowContext(ctx, `SELECT email FROM users WHERE id = ?`, uid).Scan(&email)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil && strings.EqualFold(email, b.owner), err
}

// serverLinked reports whether the server keys already read broker for this user.
func (b *brokerLinks) serverLinked(owner bool, broker string) bool {
	return owner && (broker == "toss" && b.toss != nil || broker == "kis" && b.kis != nil)
}

// userBrokers are the clients that read one user's accounts.
type userBrokers struct {
	toss       *tossClient
	tossBroken bool // a stored Toss credential could not be opened (key unset or changed)
	kis        *kisClient
	kisPending *string // a stored KIS link, not read yet: its account hint
}

// resolve picks uid's clients; callers hold uid's lockUser.
func (b *brokerLinks) resolve(ctx context.Context, uid int64) (userBrokers, error) {
	var u userBrokers
	owner, err := b.isOwner(ctx, uid)
	if err != nil {
		return u, err
	}
	if owner {
		u.toss, u.kis = b.toss, b.kis
	}
	rows, err := b.db.QueryContext(ctx, `SELECT broker, credentials, account_hint, updated_at FROM stock_broker_links WHERE user_id = ?`, uid)
	if err != nil {
		return u, err
	}
	defer rows.Close()
	for rows.Next() {
		var broker, hint string
		var sealed []byte
		var updated int64
		if err := rows.Scan(&broker, &sealed, &hint, &updated); err != nil {
			return u, err
		}
		if b.serverLinked(owner, broker) {
			continue // save refuses this pair; server keys win if the owner's key changed afterwards
		}
		switch broker {
		case "toss":
			b.mu.Lock()
			c, ok := b.clients[uid]
			b.mu.Unlock()
			if ok && c.updated == updated {
				u.toss = c.client
				continue
			}
			cred, err := b.open(uid, broker, sealed)
			if err != nil {
				log.Printf("stock links: user %d toss: credential unreadable", uid)
				u.tossBroken = true
				continue
			}
			client := newTossClient(cred.AppKey, cred.AppSecret, b.tossBase)
			b.mu.Lock()
			b.clients[uid] = storedToss{updated: updated, client: client}
			b.mu.Unlock()
			u.toss = client
		case "kis":
			u.kisPending = &hint
		}
	}
	return u, rows.Err()
}

func tossFailedAccount() PortfolioAccount {
	return PortfolioAccount{ID: "toss", Broker: "toss", Name: "토스증권", Holdings: []StockHolding{}, Error: upstreamError()}
}

func (b *brokerLinks) holdings(ctx context.Context, uid int64) ([]PortfolioAccount, error) {
	defer b.lockUser(uid)()
	b.mu.Lock()
	e, ok := b.held[uid]
	b.mu.Unlock()
	if ok && time.Since(e.at) < stockHoldingsTTL {
		return e.accounts, nil
	}
	u, err := b.resolve(ctx, uid)
	if err != nil {
		return nil, err
	}
	var toss []PortfolioAccount
	var kis *PortfolioAccount
	var wg sync.WaitGroup
	switch {
	case u.toss != nil:
		wg.Go(func() { toss = tossHoldings(ctx, u.toss) })
	case u.tossBroken:
		toss = []PortfolioAccount{tossFailedAccount()}
	}
	switch {
	case u.kis != nil:
		wg.Go(func() {
			acc := kisHoldings(ctx, u.kis)
			kis = &acc
		})
	case u.kisPending != nil:
		pending := stockLinkPending
		kis = &PortfolioAccount{ID: "kis", Broker: "kis", Name: "한국투자증권 ··" + *u.kisPending, Holdings: []StockHolding{}, Error: &pending}
	}
	wg.Wait()
	accounts := toss
	if kis != nil {
		accounts = append(accounts, *kis)
	}
	b.mu.Lock()
	b.held[uid] = heldEntry{at: time.Now(), accounts: accounts}
	b.mu.Unlock()
	return accounts, nil
}

func tossHoldings(ctx context.Context, c *tossClient) []PortfolioAccount {
	accounts, err := c.brokerageAccounts(ctx)
	if err != nil {
		return []PortfolioAccount{tossFailedAccount()}
	}
	out := make([]PortfolioAccount, 0, len(accounts))
	for _, a := range accounts {
		acc := PortfolioAccount{ID: fmt.Sprintf("toss:%d", a.Seq), Broker: "toss", Name: "토스증권 ··" + lastDigits(a.No), Holdings: []StockHolding{}}
		if holdings, err := c.holdings(ctx, a.Seq); err != nil {
			acc.Error = upstreamError()
		} else {
			acc.Holdings = holdings
		}
		out = append(out, acc)
	}
	return out
}

// kisHoldings is one account: a failure of either the domestic or the overseas balance fails it whole.
func kisHoldings(ctx context.Context, c *kisClient) PortfolioAccount {
	acc := PortfolioAccount{ID: "kis", Broker: "kis", Name: "한국투자증권 ··" + lastDigits(c.cano), Holdings: []StockHolding{}}
	holdings, err := c.domesticHoldings(ctx)
	if err == nil {
		var overseas []StockHolding
		overseas, err = c.overseasHoldings(ctx)
		holdings = append(holdings, overseas...)
	}
	if err != nil {
		acc.Error = upstreamError()
		return acc
	}
	acc.Holdings = holdings
	return acc
}

func (b *brokerLinks) fills(ctx context.Context, uid int64) (brokerFillsEntry, error) {
	defer b.lockUser(uid)()
	b.mu.Lock()
	e, ok := b.filled[uid]
	b.mu.Unlock()
	if ok && time.Since(e.at) < stockFillsTTL {
		return e, nil
	}
	u, err := b.resolve(ctx, uid)
	if err != nil {
		return brokerFillsEntry{}, err
	}
	now := time.Now()
	var tossTrades, kisTrades []StockTrade
	var tossFailed []string
	var kisErr error
	var wg sync.WaitGroup
	switch {
	case u.toss != nil:
		wg.Go(func() {
			kr := now.In(seoul)
			tossTrades, tossFailed = tossFills(ctx, u.toss, kr.AddDate(0, 0, 1-stockTradeDays).Format(dateLayout), kr.Format(dateLayout))
		})
	case u.tossBroken:
		tossFailed = []string{"toss"}
	}
	if u.kis != nil {
		wg.Go(func() { kisTrades, kisErr = kisFills(ctx, u.kis, now) })
	}
	wg.Wait()
	failed := append([]string{}, tossFailed...)
	trades := tossTrades
	if kisErr != nil {
		failed = append(failed, "kis")
	} else {
		trades = append(trades, kisTrades...)
	}
	e = brokerFillsEntry{at: now, trades: trades, failed: failed}
	b.mu.Lock()
	b.filled[uid] = e
	b.mu.Unlock()
	return e, nil
}

func tossFills(ctx context.Context, c *tossClient, from, to string) ([]StockTrade, []string) {
	accounts, err := c.brokerageAccounts(ctx)
	if err != nil {
		return nil, []string{"toss"}
	}
	var trades []StockTrade
	var failed []string
	for _, a := range accounts {
		got, err := c.closedOrders(ctx, a.Seq, from, to)
		if err != nil {
			failed = append(failed, fmt.Sprintf("toss:%d", a.Seq))
			continue
		}
		trades = append(trades, got...)
	}
	return trades, failed
}

// kisFills fetches domestic (Seoul dates) and overseas (New York dates) fills of the trade window.
func kisFills(ctx context.Context, c *kisClient, now time.Time) ([]StockTrade, error) {
	const kisDay = "20060102"
	kr, ny := now.In(seoul), now.In(newYork)
	trades, err := c.domesticFills(ctx, kr.AddDate(0, 0, 1-stockTradeDays).Format(kisDay), kr.Format(kisDay))
	if err != nil {
		return nil, err
	}
	overseas, err := c.overseasFills(ctx, ny.AddDate(0, 0, 1-stockTradeDays).Format(kisDay), ny.Format(kisDay))
	if err != nil {
		return nil, err
	}
	return append(trades, overseas...), nil
}

func (b *brokerLinks) list(ctx context.Context, uid int64) (StockLinkList, error) {
	out := StockLinkList{Storable: b.key != nil, Links: []StockLink{}}
	owner, err := b.isOwner(ctx, uid)
	if err != nil {
		return out, err
	}
	if b.serverLinked(owner, "toss") {
		out.Links = append(out.Links, StockLink{Broker: "toss", Source: "server"})
	}
	if b.serverLinked(owner, "kis") {
		hint := lastDigits(b.kis.cano)
		out.Links = append(out.Links, StockLink{Broker: "kis", Source: "server", AccountHint: &hint})
	}
	rows, err := b.db.QueryContext(ctx, `SELECT broker, account_hint, updated_at FROM stock_broker_links WHERE user_id = ? ORDER BY broker DESC`, uid)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var broker, hint string
		var updated int64
		if err := rows.Scan(&broker, &hint, &updated); err != nil {
			return out, err
		}
		if b.serverLinked(owner, broker) {
			continue
		}
		link := StockLink{Broker: broker, Source: "user"}
		if hint != "" {
			link.AccountHint = &hint
		}
		at := time.UnixMilli(updated).UTC().Format(time.RFC3339)
		link.UpdatedAt = &at
		out.Links = append(out.Links, link)
	}
	return out, rows.Err()
}

func (b *brokerLinks) save(ctx context.Context, uid int64, broker string, in StockLinkInput) error {
	if b.key == nil {
		return errLinkStorage
	}
	owner, err := b.isOwner(ctx, uid)
	if err != nil {
		return err
	}
	// A server key saved again would share and revoke the market-data token.
	if b.serverLinked(owner, broker) || b.toss != nil && in.AppKey == b.toss.id {
		return errLinkConflict
	}
	plain, err := json.Marshal(in)
	if err != nil {
		return err
	}
	defer b.lockUser(uid)()
	if _, err := b.db.ExecContext(ctx, `INSERT INTO stock_broker_links (user_id, broker, credentials, account_hint, updated_at)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT (user_id, broker) DO UPDATE SET credentials = excluded.credentials,
		account_hint = excluded.account_hint, updated_at = excluded.updated_at`,
		uid, broker, b.seal(uid, broker, plain), "", nowMillis()); err != nil {
		return err
	}
	b.forget(uid)
	return nil
}

func (b *brokerLinks) remove(ctx context.Context, uid int64, broker string) error {
	defer b.lockUser(uid)()
	res, err := b.db.ExecContext(ctx, `DELETE FROM stock_broker_links WHERE user_id = ? AND broker = ?`, uid, broker)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err == nil {
			err = errLinkNotFound
		}
		return err
	}
	b.forget(uid)
	return nil
}

// forget drops uid's cached accounts, fills and stored client; callers hold uid's lockUser.
func (b *brokerLinks) forget(uid int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.held, uid)
	delete(b.filled, uid)
	delete(b.clients, uid)
}

// ---- handlers ----

func stockLinkBroker(w http.ResponseWriter, r *http.Request) (string, bool) {
	broker := r.PathValue("broker")
	if broker != "toss" && broker != "kis" {
		http.NotFound(w, r)
		return "", false
	}
	return broker, true
}

// getStockLinks and deleteStockLink run under authed, not stocksAuthed: an account removed from the
// stocks members must still see and delete the key it saved.
func (s *server) getStockLinks(w http.ResponseWriter, r *http.Request, uid int64) {
	if s.stocks == nil {
		http.Error(w, "stocks not enabled", http.StatusForbidden)
		return
	}
	out, err := s.stocks.links.list(r.Context(), uid)
	if err != nil {
		internalError(w, "read stock links", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) putStockLink(w http.ResponseWriter, r *http.Request, uid int64) {
	broker, ok := stockLinkBroker(w, r)
	if !ok {
		return
	}
	// Refused before the body is decoded, so an order-capable KIS key is never parsed or stored.
	if !storableBrokers[broker] {
		http.Error(w, "broker links not supported for this broker yet", http.StatusNotImplemented)
		return
	}
	var in StockLinkInput
	if !decodeStockBody(w, r, &in) || !validStockLink(in) {
		http.Error(w, "invalid credential", http.StatusBadRequest)
		return
	}
	switch err := s.stocks.links.save(r.Context(), uid, broker, in); {
	case errors.Is(err, errLinkStorage):
		http.Error(w, errLinkStorage.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, errLinkConflict):
		http.Error(w, errLinkConflict.Error(), http.StatusConflict)
	case err != nil:
		internalError(w, "save stock link", err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// deleteStockLink: see getStockLinks.
func (s *server) deleteStockLink(w http.ResponseWriter, r *http.Request, uid int64) {
	if s.stocks == nil {
		http.Error(w, "stocks not enabled", http.StatusForbidden)
		return
	}
	broker, ok := stockLinkBroker(w, r)
	if !ok {
		return
	}
	switch err := s.stocks.links.remove(r.Context(), uid, broker); {
	case errors.Is(err, errLinkNotFound):
		http.NotFound(w, r)
	case err != nil:
		internalError(w, "delete stock link", err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
