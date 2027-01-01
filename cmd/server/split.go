package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"stocks/internal/trading"
)

// The owner's way to the doubts whether a symbol split (docs/trading.md 8 '봇의 분할 조사'): `server split` asks
// the running server over a Unix socket of its own (STOCKS_SPLIT_SOCKET), which only the account the server
// runs as can open, on the same machine. The socket answers the two requests of trading.API.SplitRoutes and
// nothing else; no other address of the server answers them.

// splitSocketEnv names the socket for the server and for the command alike.
const splitSocketEnv = "STOCKS_SPLIT_SOCKET"

// splitCommandTimeout is how long the command waits for the server, which may be in a check.
const splitCommandTimeout = 60 * time.Second

const splitUsage = `usage: server split list
       server split watch
       server split release -symbol S -doubt D -reason "..." -evidence URL [-evidence URL ...]

list     the symbols whose orders wait because they may have split, as JSON
watch    read-only changes as JSON lines; only this output may go to the bot
release  says that the doubt D of S (the "doubt" of list) is no split; prints what was released

list and release exit with 1 and print {"error": ..., "status": ...} on failure. watch keeps polling
after a failed query. All exit with 2 when the command line is wrong.`

// listenSplits listens on the socket at path for SplitRoutes; page is the page's socket.
func listenSplits(path, page string) (net.Listener, error) {
	if path == page {
		return nil, errors.New("it is the socket of the page")
	}
	l, err := listenSocket(path)
	if err != nil {
		return nil, err
	}
	return ownListener{l, os.Getuid(), peerUID}, nil
}

// ownListener lets in the connections of the account uid alone. The socket's mode (0600) does so already;
// this holds if the mode or the directory's is ever loosened.
type ownListener struct {
	net.Listener
	uid  int
	peer func(net.Conn) (int, error)
}

func (l ownListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if uid, err := l.peer(c); err == nil && uid == l.uid {
			return c, nil
		}
		log.Printf("%s: a connection of another account is closed", splitSocketEnv)
		_ = c.Close()
	}
}

// splitHook is the bot's address of STOCKS_TRADING_SPLIT_WEBHOOK (an http or https URL); nil, why logged by
// variable name, without one.
func splitHook() *trading.SplitHook {
	const name = "STOCKS_TRADING_SPLIT_WEBHOOK"
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return nil
	}
	if u, err := url.Parse(raw); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		log.Print(name + " is not an http or https URL: nobody is told of a doubt whether a symbol split")
		return nil
	}
	return trading.NewSplitHook(raw)
}

type links []string

func (l *links) String() string     { return strings.Join(*l, " ") }
func (l *links) Set(v string) error { *l = append(*l, v); return nil }

// splitClient reaches only the configured Unix socket. Even a redirect to a
// different path on that very socket is not part of the command.
func splitClient(socket string) *http.Client {
	return &http.Client{
		Timeout:       splitCommandTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				c, err := d.DialContext(ctx, "unix", socket)
				if err != nil {
					return nil, err
				}
				if uid, err := peerUID(c); err != nil || uid != os.Getuid() {
					_ = c.Close()
					return nil, errors.New("not the server's account")
				}
				return c, nil
			},
		},
	}
}

// runSplit is `server split`; it returns the exit code.
func runSplit(args []string, stdout, stderr io.Writer) int {
	usage := func() int {
		fmt.Fprintln(stderr, splitUsage)
		return 2
	}
	if len(args) == 0 {
		return usage()
	}
	method, path := http.MethodGet, "/splits"
	var body io.Reader
	switch args[0] {
	case "list", "watch":
		if len(args) > 1 {
			return usage()
		}
	case "release":
		var v trading.Verdict
		flags := flag.NewFlagSet("split release", flag.ContinueOnError)
		flags.SetOutput(stderr)
		flags.Usage = func() { fmt.Fprintln(stderr, splitUsage) }
		flags.StringVar(&v.Symbol, "symbol", "", "")
		flags.StringVar(&v.Doubt, "doubt", "", "")
		flags.StringVar(&v.Reason, "reason", "", "")
		flags.Var((*links)(&v.Evidence), "evidence", "")
		if flags.Parse(args[1:]) != nil {
			return 2
		}
		if flags.NArg() > 0 {
			return usage()
		}
		sent, err := json.Marshal(v)
		if err != nil {
			return failSplit(stdout, 0, err.Error())
		}
		method, path, body = http.MethodPost, "/splits/release", bytes.NewReader(sent)
	default:
		return usage()
	}
	socket := os.Getenv(splitSocketEnv)
	if socket == "" {
		if args[0] == "watch" {
			return failSplit(stdout, 0, "unavailable")
		}
		return failSplit(stdout, 0, splitSocketEnv+" is empty: run it where the server runs, with its environment")
	}
	client := splitClient(socket)
	defer client.CloseIdleConnections()
	if args[0] == "watch" {
		return watchSplits(client, os.Stdin, stdout)
	}
	req, err := http.NewRequest(method, "http://splits"+path, body)
	if err != nil {
		return failSplit(stdout, 0, err.Error())
	}
	res, err := client.Do(req)
	if err != nil {
		return failSplit(stdout, 0, "the server did not answer: "+err.Error())
	}
	defer res.Body.Close()
	answer, err := io.ReadAll(res.Body)
	switch {
	case err != nil:
		return failSplit(stdout, 0, "the server did not answer in full: "+err.Error())
	case res.StatusCode != http.StatusOK:
		return failSplit(stdout, res.StatusCode, strings.TrimSpace(string(answer)))
	}
	var out bytes.Buffer
	if err := json.Indent(&out, answer, "", "  "); err != nil {
		return failSplit(stdout, 0, "the server's answer is no JSON")
	}
	fmt.Fprintln(stdout, strings.TrimSpace(out.String()))
	return 0
}

// failSplit prints why the command failed, with the server's HTTP status when it answered one.
func failSplit(stdout io.Writer, status int, why string) int {
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(struct {
		Error  string `json:"error"`
		Status int    `json:"status,omitempty"`
	}{why, status})
	return 1
}
