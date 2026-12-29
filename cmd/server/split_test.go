package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stocks/internal/trading"
)

// splitServer serves h on a socket as the server does and points the command at it.
func splitServer(t *testing.T, h http.Handler, uid int) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "s") // a socket's path is short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "split.sock")
	l, err := listenSplits(path, filepath.Join(dir, "stocks.sock"))
	if err != nil {
		t.Fatal(err)
	}
	own := l.(ownListener)
	own.uid = uid
	srv := newHTTPServer(h)
	go func() { _ = srv.Serve(own) }()
	t.Cleanup(func() { _ = srv.Close() })
	t.Setenv(splitSocketEnv, path)
	return path
}

func split(args ...string) (code int, stdout, stderr string) {
	var out, errs bytes.Buffer
	code = runSplit(args, &out, &errs)
	return code, out.String(), errs.String()
}

func TestSplitCommand(t *testing.T) {
	var got trading.Verdict
	mux := http.NewServeMux()
	mux.HandleFunc("GET /splits", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"doubts":[]}`) })
	mux.HandleFunc("POST /splits/release", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		if got.Symbol == "A000002" {
			http.Error(w, "이미 끝난 의심입니다", http.StatusConflict)
			return
		}
		_, _ = io.WriteString(w, `{"released":{}}`)
	})
	path := splitServer(t, mux, os.Getuid())
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the socket's mode = %v, %v", fi.Mode(), err)
	}
	if code, out, _ := split("list"); code != 0 || !strings.Contains(out, `"doubts": []`) {
		t.Fatalf("list = %d %s", code, out)
	}
	code, out, _ := split("release", "-symbol", "A000001", "-doubt", "3:5000", "-reason", "공시에 분할이 없음", "-evidence", "https://example.com/1",
		"-evidence", "https://example.com/2")
	if code != 0 || !strings.Contains(out, "released") || got.Symbol != "A000001" || got.Doubt != "3:5000" || got.Reason != "공시에 분할이 없음" || len(got.Evidence) != 2 {
		t.Fatalf("release = %d %s, sent %+v", code, out, got)
	}
	code, out, _ = split("release", "-symbol", "A000002", "-doubt", "3:5000", "-reason", "x", "-evidence", "https://example.com/1")
	var failed struct {
		Error  string
		Status int
	}
	if err := json.Unmarshal([]byte(out), &failed); code != 1 || err != nil || failed.Error != "이미 끝난 의심입니다" || failed.Status != http.StatusConflict {
		t.Fatalf("a refusal = %d %s (%v)", code, out, err)
	}
	for _, args := range [][]string{nil, {"hold"}, {"resume"}, {"list", "x"}, {"release", "x"}, {"release", "-live"}} {
		if code, out, errs := split(args...); code != 2 || out != "" || !strings.Contains(errs, "usage") {
			t.Errorf("%q = %d %q %q", args, code, out, errs)
		}
	}
	t.Setenv(splitSocketEnv, "")
	if code, out, _ := split("list"); code != 1 || !strings.Contains(out, splitSocketEnv) {
		t.Errorf("without a socket = %d %s", code, out)
	}
	t.Setenv(splitSocketEnv, path+".gone")
	if code, out, _ := split("list"); code != 1 || !strings.Contains(out, "did not answer") {
		t.Errorf("without a server = %d %s", code, out)
	}
}

// Another account gets no answer, even where the file's mode would let it in, and the server goes on.
func TestSplitSocketIsTheServersAccountsAlone(t *testing.T) {
	asked := 0
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { asked++ })
	path := splitServer(t, h, os.Getuid()+1)
	for range 3 {
		if code, _, _ := split("list"); code != 1 {
			t.Fatalf("another account's request = %d", code)
		}
	}
	if asked != 0 {
		t.Fatalf("%d requests of another account were served", asked)
	}
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) && err == nil {
		t.Fatalf("the connection stays open: %v", err)
	}
	if _, err := peerUID(c); err != nil {
		t.Fatalf("the peer's uid: %v", err)
	}
	if _, err := listenSplits(path, path); err == nil {
		t.Fatal("the page's socket was taken")
	}
}

// Neither of the server's other addresses answers the bot's requests.
func TestSplitRoutesAreOnTheirSocketOnly(t *testing.T) {
	s, _ := newTestServer(t, "")
	for name, h := range map[string]http.Handler{"tailnet": s.routes(), "local": s.localRoutes()} {
		for _, path := range []string{"/splits", "/splits/release"} {
			for _, method := range []string{"GET", "POST"} {
				if rec := do(h, method, path, `{}`, testLogin, ""); rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), "doubts") {
					t.Errorf("%s %s on the %s address = %d %s", method, path, name, rec.Code, rec.Body.String())
				}
			}
		}
	}
}

func TestSplitHookAddress(t *testing.T) {
	var logged bytes.Buffer
	was := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(was)
	for raw, on := range map[string]bool{"": false, " ": false, "ftp://example.com/secret": false, "secret": false, "https://example.com/secret": true} {
		t.Setenv("STOCKS_TRADING_SPLIT_WEBHOOK", raw)
		if got := splitHook(); (got != nil) != on {
			t.Errorf("%q = %v", raw, got)
		}
	}
	if strings.Contains(logged.String(), "secret") {
		t.Errorf("the address is in the log: %s", logged.String())
	}
}
