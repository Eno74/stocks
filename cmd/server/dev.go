//go:build dev

package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"stocks/internal/auth"
	"stocks/internal/brokerapi/toss"
	"stocks/internal/shared"
	"stocks/internal/stocks"
	"stocks/internal/trading"
)

// This file exists only in a build made with -tags dev (see also internal/auth/dev.go and
// internal/stocks/demo_dev.go). It serves the page on the local port to a browser on the same machine
// as the tailnet login, without tailscale serve, and with STOCKS_DEMO=1 a market made of made-up data,
// so the whole page can be driven on a developer's machine.

func demo() bool { return os.Getenv("STOCKS_DEMO") != "" }

// prepareBuild keeps a dev build on the loopback interface and fills in what a local run does not
// set: the public URL of the listening port, a tailnet login and, in demo mode, a database of its own
// that starts empty.
func prepareBuild(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("STOCKS_ADDR: %w", err)
	}
	if !shared.IsLoopback(host) {
		return errors.New("a dev build listens on loopback only; set STOCKS_ADDR to 127.0.0.1:<port>")
	}
	log.Print("DEV BUILD: never deploy this binary.")
	for key, value := range map[string]string{"STOCKS_PUBLIC_URL": "http://localhost:" + port, "STOCKS_TAILNET_LOGIN": "dev@example.com"} {
		if os.Getenv(key) == "" {
			if err := os.Setenv(key, value); err != nil {
				return err
			}
		}
	}
	if demo() && os.Getenv("STOCKS_DB") == "" {
		// A directory of its own: the daily backup is written next to the database.
		dir := filepath.Join(os.TempDir(), "stocks-demo")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		path := filepath.Join(dir, "stocks.db")
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if err := os.Remove(path + suffix); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		return os.Setenv("STOCKS_DB", path)
	}
	return nil
}

// newMarket is the demo market with STOCKS_DEMO=1, the real providers otherwise. Either way the
// local browser uses the owner's account. The demo hands out no broker client, so nothing else reaches a
// provider (paper trading stays off).
func newMarket(db *sql.DB) (*stocks.Server, func(context.Context), brokerClients, error) {
	if demo() {
		log.Print("DEMO: every price, filing and figure is made up; no provider is called.")
		market, err := stocks.NewDemo(db)
		if err != nil {
			return nil, nil, brokerClients{}, fmt.Errorf("demo: %w", err)
		}
		return market, market.StartDemo, brokerClients{}, nil
	}
	clients := newBrokerClients()
	market := stocks.New(db, clients.market())
	return market, market.Start, clients, nil
}

// newTrading is, in demo mode, the demo's auto-trading engine on a ledger of made-up orders, which
// never runs and sends no alert; otherwise what a production build runs, without the live mode: a dev
// build builds no order capability.
func newTrading(db *sql.DB, tc *toss.Client, market *stocks.Server, publicURL string,
	hook *trading.ReviewHook) (*trading.Engine, *trading.Alerts, *trading.Selector, bool) {
	if demo() {
		engine, selector, err := trading.NewDemoEngine(db, time.Now())
		if err != nil {
			log.Printf("demo trading: %v", err)
			return nil, nil, nil, false
		}
		return engine, nil, selector, false
	}
	engine, alerts, selector := tradingEngine(db, tc, market, publicURL, nil, hook)
	return engine, alerts, selector, engine != nil
}

// realAccount is, in demo mode, a made-up account; otherwise the owner's real Toss account (tossAccount).
func realAccount(tc *toss.Client) *trading.RealAccount {
	if demo() {
		return trading.DemoAccount()
	}
	return tossAccount(tc)
}

// checkBuild lets a dev build start without the tailnet socket: the local port serves the page.
func checkBuild(string) error { return nil }

// localHandler is what the local port serves in a dev build: the Discord interactions as in a
// production build, and the page, the API and the summary as on the tailnet socket, with the tailnet
// login added to a browser on the same machine (auth.Server.DevIdentity).
func localHandler(s *server) http.Handler {
	local, page := s.localRoutes(), s.auth.DevIdentity(s.routes())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == auth.DiscordPath {
			local.ServeHTTP(w, r)
			return
		}
		page.ServeHTTP(w, r)
	})
}
