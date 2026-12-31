// Command server is the stocks service: the tailnet login check, /api/stocks/* with its market data collectors,
// /api/trading/* with the trading engine (paper, or live behind its locks), and the built page.
// `server backtest ...` runs the grade backtest over a database file instead (with -strategy, the
// trading strategies' backtest), `server synthetic ...` writes that backtest's stand-in histories to a
// file, `server replay ...` runs the trading engine's decision records of a database file again,
// `server import ...` copies the stock data of a dashboard backup into a stocks database, and
// `server split ...` asks the running server about the symbols that may have split (split.go).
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

	auth    *auth.Server   // the tailnet login check of every route but the summary
	stocks  *stocks.Server // /api/stocks/* and the market data collectors
	trading *trading.API   // /api/trading/*
	discord http.Handler   // the Discord slash commands; nil when off
}

// routes is the page and the API, served on the Unix socket tailscale serve proxies to
// (STOCKS_TAILNET_SOCKET): every request, the page's files included, needs the allowed tailnet login,
// except the summary, which its token opens (summaryRoute) for the dashboard server at the tailnet
// address, and the outside reviewer's routes, which the review key opens (reviewRoutes).
func (s *server) routes() http.Handler {
	mux := http.NewServeMux()

	// The page. Method and /api checks live in serveStatic because a method-qualified "GET /"
	// would conflict with the "/api/" catch-all.
	mux.HandleFunc("/", s.serveStatic)

	s.auth.Register(mux)
	authed := s.auth.Authed

	// Watchlists are per account; the only account is the owner's.
	s.stocks.Register(mux, authed)
	// Auto-trading: its state, the owner's halt and resume, its ledger and limits.
	s.trading.Register(mux, authed)
	// Bank of Korea ECOS figures of the home tab.
	mux.HandleFunc("GET /api/economy/indicators", authed(economy.GetIndicators))
	mux.HandleFunc("GET /api/economy/usdkrw", authed(economy.GetUsdKrwHistory))

	// An unknown API path is a 404, never the page.
	mux.HandleFunc("/api/", http.NotFound)

	page, summary, reviewer := s.auth.Gate(mux), s.summaryRoute(), s.reviewRoutes()
	return s.auth.Guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case summaryPath:
			summary.ServeHTTP(w, r)
		case auth.ReviewPath, auth.AnswerPath, auth.ReviewRequestPath:
			reviewer.ServeHTTP(w, r)
		default:
			page.ServeHTTP(w, r)
		}
	}))
}

// reviewRoutes are the outside reviewer's routes (docs/trading.md 9 '평가 거부권'): its verdicts on a
// week's candidates and its answers to the owner's Discord questions, behind the review key instead of
// a tailnet login. Nothing else opens with that key.
func (s *server) reviewRoutes() http.Handler {
	limit := ratelimit.New(60, time.Minute)
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+auth.ReviewRequestPath, s.auth.Reviewer(limit, s.trading.PostReviewRequest))
	mux.HandleFunc("POST "+auth.ReviewPath, s.auth.Reviewer(limit, s.trading.PostReviews))
	mux.HandleFunc("POST "+auth.AnswerPath, s.auth.Reviewer(limit, s.trading.PostAnswer))
	mux.HandleFunc("/", http.NotFound)
	return mux
}

// summaryPath is the one route another server reads: the dashboard server's summary card.
const summaryPath = "/api/summary"

// summaryRoute is the summary card's route: the owner's watchlist, read-only, behind the summary
// token instead of a tailnet login.
func (s *server) summaryRoute() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+summaryPath, s.auth.Summary(ratelimit.New(60, time.Minute), s.stocks.GetSummary))
	mux.HandleFunc("/", http.NotFound)
	return mux
}

// localRoutes is what the local port (STOCKS_ADDR) serves in a production build, and nothing else: no
// tailnet login is ever taken from a TCP connection, whoever made it.
//   - POST /api/discord/interactions: the stocks bot's slash commands, which Discord posts to the
//     public address (the Cloudflare tunnel forwards it here), signed with the application's key;
//   - GET /api/summary, to a client on the same machine only (the dashboard server).
//
// A request the tunnel forwarded (cloudflared sets CF-Connecting-IP and CF-Ray on every one) gets the
// interactions route alone: everything else is not public.
func (s *server) localRoutes() http.Handler {
	commands := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "discord commands not configured", http.StatusServiceUnavailable)
	})
	if s.discord != nil {
		commands = s.discord.ServeHTTP
	}
	interactions := s.auth.Discord(ratelimit.New(60, time.Minute), commands)
	summary := s.summaryRoute()
	return s.auth.Guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == auth.DiscordPath && r.Method == http.MethodPost:
			interactions(w, r)
		case r.URL.Path == summaryPath && !viaTunnel(r):
			summary.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
}

// viaTunnel reports whether the Cloudflare tunnel forwarded r. Only ever used to refuse: a client that
// sends these headers itself only shuts itself out.
func viaTunnel(r *http.Request) bool {
	return r.Header.Get("CF-Connecting-IP") != "" || r.Header.Get("CF-Ray") != ""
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
	// `synthetic` writes the backtest's stand-in histories to a CSV file and exits; it serves nothing.
	if len(os.Args) > 1 && os.Args[1] == "synthetic" {
		if err := runSynthetic(os.Args[2:], os.Stdout); err != nil {
			log.Fatalf("synthetic: %v", err)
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
	// `split` lists or ends the doubts of the running server and exits; it opens no database.
	if len(os.Args) > 1 && os.Args[1] == "split" {
		os.Exit(runSplit(os.Args[2:], os.Stdout, os.Stderr))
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
	access, err := auth.New(db, auth.Config{
		PublicURL:    os.Getenv("STOCKS_PUBLIC_URL"),
		Login:        os.Getenv("STOCKS_TAILNET_LOGIN"),
		Account:      os.Getenv("STOCKS_OWNER_EMAIL"),
		SummaryToken: os.Getenv("STOCKS_SUMMARY_TOKEN"),
		// The outside reviewer's routes and the signature of its webhook (docs/trading.md 9).
		ReviewKey: os.Getenv("STOCKS_TRADING_REVIEW_KEY"),
		// The Discord slash commands' route, the one public path (through the Cloudflare tunnel).
		DiscordPublicKey: os.Getenv("STOCKS_DISCORD_PUBLIC_KEY"),
	})
	if err != nil {
		return err
	}
	socket := os.Getenv("STOCKS_TAILNET_SOCKET")
	if err := checkBuild(socket); err != nil {
		return err
	}
	if !market.Enabled() {
		log.Print("STOCKS_OWNER_EMAIL is empty: nobody can use the page")
	}
	if !access.SummaryEnabled() {
		log.Print("STOCKS_SUMMARY_TOKEN is empty or shorter than 32 characters: GET /api/summary is off")
	}
	discordLoops := discordJobs(market, os.Getenv("STOCKS_PUBLIC_URL"))
	hook := reviewHook(os.Getenv("STOCKS_PUBLIC_URL"))
	if err := trading.PrepareReviews(db, hook, time.Now()); err != nil {
		return fmt.Errorf("prepare review requests: %w", err)
	}
	hookSplits := splitHook()
	engine, alerts, selector, runEngine := newTrading(db, clients.toss, market, os.Getenv("STOCKS_PUBLIC_URL"), hook)
	engine.TellSplits(hookSplits)
	holidays := marketCalendar(db, clients.toss, alerts)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	startCollectors(ctx)
	go runDailyBackups(db, envOr("STOCKS_BACKUP_DIR", filepath.Join(filepath.Dir(path), "backups")))
	for _, loop := range discordLoops {
		go loop(ctx)
	}
	// The API takes book B's daily summary before the engine checks.
	api := trading.NewAPI(db, engine, alerts, webIdentity)
	api.Bar = ownerBar()
	api.Universe, api.Questions = selector, trading.NewQuestions(db, hook, alerts)
	// The alerts and the Discord replies name stocks as the page does: 이름(코드).
	api.Names = market.StockNames
	api.Account = realAccount(clients.toss)
	if alerts != nil {
		alerts.Names = market.StockNames
		go alerts.Run(ctx)
	}
	if runEngine {
		go hookSplits.Run(ctx)
		go engine.Run(ctx)
		if selector != nil {
			go selector.Run(ctx)
		}
	}
	if holidays != nil {
		go holidays.Run(ctx)
	}

	if weekly := weeklyReview(market, api, os.Getenv("STOCKS_PUBLIC_URL")); weekly != nil {
		go weekly(ctx)
	}
	s := &server{webDir: envOr("STOCKS_WEB_DIR", defaultWebDir), auth: access, stocks: market, trading: api,
		discord: discordCommands(ctx, access, api.Chat(tradingLink(os.Getenv("STOCKS_PUBLIC_URL"))), api.Questions)}

	local, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	servers := []*http.Server{newHTTPServer(localHandler(s))}
	listeners := []net.Listener{local}
	log.Printf("listening on %s", local.Addr())
	if socket != "" {
		tailnet, err := listenSocket(socket)
		if err != nil {
			_ = local.Close()
			return fmt.Errorf("STOCKS_TAILNET_SOCKET: %w", err)
		}
		servers = append(servers, newHTTPServer(s.routes()))
		listeners = append(listeners, tailnet)
		log.Print("listening on STOCKS_TAILNET_SOCKET for tailscale serve")
	}
	if path := os.Getenv(splitSocketEnv); path != "" && engine != nil {
		// Without it the bot ends no doubt, and the daily bars or the splits' data do as ever.
		if splits, err := listenSplits(path, socket); err != nil {
			log.Printf("%s: %v: `split` does not answer", splitSocketEnv, err)
		} else {
			servers, listeners = append(servers, newHTTPServer(api.SplitRoutes())), append(listeners, splits)
			log.Printf("listening on %s for `split`", splitSocketEnv)
		}
	}
	served := make(chan error, len(servers))
	for i, srv := range servers {
		go func() { served <- srv.Serve(listeners[i]) }()
	}

	select {
	case err := <-served:
		for _, srv := range servers {
			_ = srv.Close()
		}
		return err
	case <-ctx.Done():
	}
	// Open price streams never finish on their own; close them after a short wait.
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var errs []error
	for _, srv := range servers {
		if err := srv.Shutdown(shutdown); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			log.Printf("shutdown: %v", err)
		}
		errs = append(errs, srv.Close())
	}
	return errors.Join(errs...)
}

// newHTTPServer serves h. Timeouts stop slow clients from holding connections. WriteTimeout covers
// the slowest answer, a first disclosure fetch; the live price stream sets its own deadline per event.
func newHTTPServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

// listenSocket listens on the Unix socket at path, the address tailscale serve proxies to, replacing
// the socket a previous run left there. The socket is the owner's alone (0600) and its directory is
// meant to be too (docs/container-cutover.md): only this account and root, which runs tailscaled, can
// connect, so a request on it comes from tailscale serve and its Tailscale-User-Login is tailscale's.
func listenSocket(path string) (net.Listener, error) {
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode().Type() != os.ModeSocket {
			return nil, errors.New("the path exists and is not a socket")
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = l.Close()
		return nil, err
	}
	return l, nil
}
