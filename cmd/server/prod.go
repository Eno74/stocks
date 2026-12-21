//go:build !dev

package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"strings"

	"stocks/internal/brokerapi/toss"
	"stocks/internal/stocks"
	"stocks/internal/trading"
)

// prepareBuild has nothing to prepare in a production build.
func prepareBuild(string) error { return nil }

// newMarket is the stocks server on the real providers, the function that starts its collectors and
// the broker clients it uses.
func newMarket(db *sql.DB) (*stocks.Server, func(context.Context), brokerClients, error) {
	clients := newBrokerClients()
	market := stocks.New(db, clients.market())
	return market, market.Start, clients, nil
}

// newTrading is the auto-trading engine of STOCKS_TRADING_MODE (tradingEngine) and its alerts, and
// whether the engine runs: it does whenever there is one. Only this build can run it in live mode.
func newTrading(db *sql.DB, tc *toss.Client, market *stocks.Server, publicURL string,
	hook *trading.ReviewHook) (*trading.Engine, *trading.Alerts, *trading.Selector, bool) {
	engine, alerts, selector := tradingEngine(db, tc, market, publicURL, armLive, hook)
	return engine, alerts, selector, engine != nil
}

// realAccount is the owner's real Toss account (tossAccount).
func realAccount(tc *toss.Client) *trading.RealAccount { return tossAccount(tc) }

// armLive checks TOSS_ACCOUNT_SEQ, the one account live orders go to, and returns what builds the live
// adapter. The function it returns is the only place of the server that builds an order capability
// (toss.Trader); a live engine calls it once the owner allowed live orders on the web.
func armLive(tc *toss.Client) (func() (trading.Adapter, error), error) {
	account := strings.TrimSpace(os.Getenv("TOSS_ACCOUNT_SEQ"))
	if !toss.ValidAccount(account) {
		return nil, errors.New("TOSS_ACCOUNT_SEQ is empty or not an account sequence number")
	}
	wsURL := toss.StreamURLFromEnv()
	return func() (trading.Adapter, error) {
		trader, err := tc.Trader(account)
		if err != nil {
			return nil, err
		}
		return trading.NewTossBroker(trader, wsURL), nil
	}, nil
}

// checkBuild refuses to start a production build that nobody could open: the page is served on the
// tailnet socket alone.
func checkBuild(socket string) error {
	if socket == "" {
		return errors.New("STOCKS_TAILNET_SOCKET is empty: the page would be served nowhere")
	}
	return nil
}

// localHandler is what the local port serves: the summary and the Discord interactions (localRoutes).
func localHandler(s *server) http.Handler { return s.localRoutes() }
