// Command server is the stocks service: sign-in, /api/stocks/* with its market data collectors,
// /api/trading/* with the trading engine (paper, or live behind its locks), and the built page.
// `server backtest ...` runs the grade backtest over a database file instead (with -strategy, the
// trading strategies' backtest), `server replay ...` runs the trading engine's decision records of a
// database file again, and `server import ...` copies the stock data of a dashboard backup into a
// stocks database.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"stocks/internal/auth"
	"stocks/internal/economy"
	"stocks/internal/ratelimit"
	"stocks/internal/stocks"
	"stocks/internal/store"
	"stocks/internal/trading"
)

// server holds what the routes need.
type server struct {
	webDir string // built page directory; empty serves no page

	auth    *auth.Server   // /api/auth/* and the session check of every other route
	stocks  *stocks.Server // /api/stocks/* and the market data collectors
	trading *trading.API   // /api/trading/*
	discord http.Handler   // the Discord slash commands; nil when off
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()

	// The page. Method and /api checks live in serveStatic because a method-qualified "GET /"
	// would conflict with the "/api/" catch-all.
	mux.HandleFunc("/", s.serveStatic)

	// Sign-in is one login plus one callback per attempt, limited per client.
	s.auth.Register(mux, ratelimit.New(20, time.Minute))
	authed := s.auth.Authed

	// Watchlists are per account; the only account that signs in is the owner.
	s.stocks.Register(mux, authed)
	// Auto-trading: its state, the owner's halt and resume, its ledger and limits.
	s.trading.Register(mux, authed)
	// Bank of Korea ECOS figures of the home tab.
	mux.HandleFunc("GET /api/economy/indicators", authed(economy.GetIndicators))
	mux.HandleFunc("GET /api/economy/usdkrw", authed(economy.GetUsdKrwHistory))

	// The stocks bot's slash commands: Discord's servers post them, signed with the application's key,
	// instead of a page. Without them the route answers 503.
	commands := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "discord commands not configured", http.StatusServiceUnavailable)
	})
	if s.discord != nil {
		commands = s.discord.ServeHTTP
	}
	mux.HandleFunc("POST "+auth.DiscordPath, s.auth.Discord(ratelimit.New(60, time.Minute), commands))

	// The dashboard server's summary card: the owner's watchlist, read-only, behind the summary
	// token instead of a session. No other route accepts that token.
	mux.HandleFunc("GET /api/summary", s.auth.Summary(ratelimit.New(60, time.Minute), s.stocks.GetSummary))

	// An unknown API path is a 404, never the page.
	mux.HandleFunc("/api/", http.NotFound)

	return s.auth.Guard(mux)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func main() {
	// `backtest` runs the grade backtest, or with -strategy the trading strategies' backtest, over a
	// database file and exits; it serves nothing.
	if len(os.Args) > 1 && os.Args[1] == "backtest" {
		backtest := stocks.RunBacktestCommand
		if strategyBacktest(os.Args[2:]) {
			backtest = runStrategyBacktest
		}
		if err := backtest(os.Args[2:], os.Stdout); err != nil {
			log.Fatalf("backtest: %v", err)
		}
		return
	}
	// `replay` runs the decision records of a database file again and exits; it serves nothing.
	if len(os.Args) > 1 && os.Args[1] == "replay" {
		if err := runReplay(os.Args[2:], os.Stdout); err != nil {
			log.Fatalf("replay: %v", err)
		}
		return
	}
	// `import` copies a dashboard backup's stock tables into a stocks database and exits.
	if len(os.Args) > 1 && os.Args[1] == "import" {
		if err := runImport(os.Args[2:], os.Stdout); err != nil {
			log.Fatalf("import: %v", err)
		}
		return
	}
	if err := run(); err != nil {
		log.Fatalf("stocks: %v", err)
	}
}

func run() error {
	addr := envOr("STOCKS_ADDR", "127.0.0.1:8092")
	// Nothing in a production build; a dev build checks the address and fills in its defaults (dev.go).
	if err := prepareBuild(addr); err != nil {
		return err
	}
	path := envOr("STOCKS_DB", store.DefaultPath)
	db, err := store.Open(path)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer db.Close()

	market, startCollectors, clients, err := newMarket(db)
	if err != nil {
		return err
	}
	// Errors from here name the variable, never its value.
	signIn, err := auth.New(db, auth.Config{
		PublicURL:        os.Getenv("STOCKS_PUBLIC_URL"),
		ClientID:         os.Getenv("GOOGLE_CLIENT_ID"),
		ClientSecret:     os.Getenv("GOOGLE_CLIENT_SECRET"),
		Allowed:          market.Allowed,
		SummaryToken:     os.Getenv("STOCKS_SUMMARY_TOKEN"),
		DiscordPublicKey: os.Getenv("STOCKS_DISCORD_PUBLIC_KEY"),
	})
	if err != nil {
		return fmt.Errorf("STOCKS_PUBLIC_URL: %w", err)
	}
	if err := checkBuild(signIn); err != nil {
		return err
	}
	if !market.Enabled() {
		log.Print("STOCKS_OWNER_EMAIL is empty: nobody can sign in")
	}
	if !signIn.SummaryEnabled() {
		log.Print("STOCKS_SUMMARY_TOKEN is empty or shorter than 32 characters: GET /api/summary is off")
	}
	discordLoops := discordJobs(market, os.Getenv("STOCKS_PUBLIC_URL"))
	engine, alerts, runEngine := newTrading(db, clients.toss, market, os.Getenv("STOCKS_PUBLIC_URL"))
	holidays := marketCalendar(db, clients.toss, alerts)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	startCollectors(ctx)
	go runDailyBackups(db, envOr("STOCKS_BACKUP_DIR", filepath.Join(filepath.Dir(path), "backups")))
	for _, loop := range discordLoops {
		go loop(ctx)
	}
	// The API takes book B's daily summary before the engine checks.
	api := trading.NewAPI(db, engine, alerts, webSession)
	api.MinDays = abMinDays()
	if alerts != nil {
		go alerts.Run(ctx)
	}
	if runEngine {
		go engine.Run(ctx)
	}
	if holidays != nil {
		go holidays.Run(ctx)
	}

	if weekly := weeklyReview(market, api, os.Getenv("STOCKS_PUBLIC_URL")); weekly != nil {
		go weekly(ctx)
	}
	s := &server{webDir: envOr("STOCKS_WEB_DIR", defaultWebDir), auth: signIn, stocks: market, trading: api,
		discord: discordCommands(ctx, signIn, api.Chat(tradingLink(os.Getenv("STOCKS_PUBLIC_URL"))))}
	// Timeouts stop slow clients from holding connections. WriteTimeout covers the slowest answer,
	// a first disclosure fetch; the live price stream sets its own deadline per event.
	srv := &http.Server{
		Handler:           s.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	log.Printf("listening on %s", listener.Addr())
	served := make(chan error, 1)
	go func() { served <- srv.Serve(listener) }()

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	// Open price streams never finish on their own; close them after a short wait.
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		log.Printf("shutdown: %v", err)
	}
	return srv.Close()
}
