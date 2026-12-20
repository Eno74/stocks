//go:build dev

package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"stocks/internal/auth"
	"stocks/internal/brokerapi/toss"
	"stocks/internal/shared"
	"stocks/internal/stocks"
	"stocks/internal/trading"
)

// This file exists only in a build made with -tags dev (see also internal/auth/dev.go and
// internal/stocks/demo_dev.go). It adds a login that needs no Google client and, with STOCKS_DEMO=1,
// a market made of made-up data, so the whole page can be driven on a developer's machine.

func demo() bool { return os.Getenv("STOCKS_DEMO") != "" }

// prepareBuild keeps a dev build on the loopback interface and fills in what a local run does not
// set: the public URL of the listening port and, in demo mode, a database of its own that starts empty.
func prepareBuild(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("STOCKS_ADDR: %w", err)
	}
	if !shared.IsLoopback(host) {
		return errors.New("a dev build listens on loopback only; set STOCKS_ADDR to 127.0.0.1:<port>")
	}
	log.Print("DEV BUILD: never deploy this binary.")
	if os.Getenv("STOCKS_PUBLIC_URL") == "" {
		if err := os.Setenv("STOCKS_PUBLIC_URL", "http://localhost:"+port); err != nil {
			return err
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
// dev login signs in as the owner. The demo hands out no broker client, so nothing else reaches a
// provider (paper trading stays off).
func newMarket(db *sql.DB) (*stocks.Server, func(context.Context), brokerClients, error) {
	if demo() {
		log.Print("DEMO: every price, filing and figure is made up; no provider is called.")
		market, err := stocks.NewDemo(db)
		if err != nil {
			return nil, nil, brokerClients{}, fmt.Errorf("demo: %w", err)
		}
		auth.DevAccount = stocks.DemoAccount
		return market, market.StartDemo, brokerClients{}, nil
	}
	auth.DevAccount = strings.TrimSpace(os.Getenv("STOCKS_OWNER_EMAIL"))
	clients := newBrokerClients()
	market := stocks.New(db, clients.market())
	return market, market.Start, clients, nil
}

// newTrading is, in demo mode, the demo's auto-trading engine on a ledger of made-up orders, which
// never runs and sends no alert; otherwise what a production build runs, without the live mode: a dev
// build builds no order capability.
func newTrading(db *sql.DB, tc *toss.Client, market *stocks.Server, publicURL string) (*trading.Engine, *trading.Alerts, bool) {
	if demo() {
		engine, err := trading.NewDemoEngine(db, time.Now())
		if err != nil {
			log.Printf("demo trading: %v", err)
			return nil, nil, false
		}
		return engine, nil, false
	}
	engine, alerts := tradingEngine(db, tc, market, publicURL, nil)
	return engine, alerts, engine != nil
}

// checkBuild lets a dev build start without a Google client; the dev login replaces it.
func checkBuild(*auth.Server) error { return nil }
