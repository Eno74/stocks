package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const openSplit = `{"doubts":[{"id":7,"symbol":"ZZZZ","market":"US","why":"missing","since":"2026-01-02T00:00:00Z","releasable":true,` +
	`"doubt":"7:42.5","price":42.5,"name":"private","currency":"USD","blocked":"private","known":{"price":82},` +
	`"books":[{"shares":30,"change":9999,"account":"private"}],"url":"https://example.com/private","extra":"private"}]}`

func TestSplitWatchOnlyReadsTheFixedSocketPath(t *testing.T) {
	for _, arg := range []string{"release", "-symbol", "/splits/release", "https://example.com/private"} {
		if code, out, errs := split("watch", arg); code != 2 || out != "" || strings.Contains(errs, "private") {
			t.Errorf("watch accepted or echoed an argument: %d %q %q", code, out, errs)
		}
	}
	t.Setenv(splitSocketEnv, "")
	if code, out, _ := split("watch"); code != 1 || out != "{\"error\":\"unavailable\"}\n" {
		t.Errorf("unconfigured watcher: %d %s", code, out)
	}
	calls := make(chan string, 1)
	path := splitServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.RequestURI != "/splits" || r.ContentLength != 0 {
			t.Errorf("unexpected request: %s %s", r.Method, r.RequestURI)
			http.NotFound(w, r)
			return
		}
		select {
		case response := <-calls:
			if response == "redirect" {
				http.Redirect(w, r, "/splits/release", http.StatusTemporaryRedirect)
			} else {
				_, _ = io.WriteString(w, response)
			}
		default:
			t.Error("unexpected extra request")
		}
	}), os.Getuid())
	client := splitClient(path)
	defer client.CloseIdleConnections()
	calls <- "redirect"
	if currentSplits(client) != nil {
		t.Error("followed a redirect")
	}
	calls <- strings.NewReplacer(`"US"`, `""`, `true`, `false`).Replace(openSplit)
	if got := currentSplits(client); len(got) != 1 || got[0].Symbol != "ZZZZ" || got[0].Market != "" || got[0].Releasable {
		t.Fatalf("missing quote hid the doubt: %+v", got)
	}
	calls <- `{"doubts":[]}`
	if got := currentSplits(client); got == nil || len(got) != 0 {
		t.Errorf("empty list: %#v", got)
	}
	if got := currentSplits(splitClient(path + ".gone")); got != nil {
		t.Errorf("unreachable socket cleared doubts: %#v", got)
	}
}

type splitTransport func(*http.Request) (*http.Response, error)

func (f splitTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSplitWatchInvalidListIsNotEmpty(t *testing.T) {
	for i, body := range []string{
		`{}`, `{"doubts":null}`, `{"doubts":[{}]}`, openSplit + `{}`, openSplit[:len(openSplit)-1],
		strings.Replace(openSplit, `"releasable":true,`, "", 1),
		strings.Replace(openSplit, "ZZZZ", "ZZZZ;release", 1),
		strings.Replace(openSplit, "missing", "https://example.com/private", 1),
		strings.Replace(openSplit, `"US"`, `"private"`, 1),
		`{"doubts":[]}` + strings.Repeat(" ", 4<<20),
	} {
		client := &http.Client{Transport: splitTransport(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}
		if got := currentSplits(client); got != nil {
			t.Errorf("invalid response %d disclosed %+v", i, got)
		}
	}
}

// Close the simulated output pipe on its last write to stop the command.
type splitPipe struct {
	bytes.Buffer
	left int
}

func (p *splitPipe) Write(b []byte) (int, error) {
	p.left--
	if p.left == 0 {
		return 0, io.ErrClosedPipe
	}
	return p.Buffer.Write(b)
}

func TestSplitWatchRechecksHintsAndRecoversWithoutHints(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const empty = `{"doubts":[]}`
		const safe = `{"doubts":[{"id":7,"symbol":"ZZZZ","market":"US","why":"missing","since":"2026-01-02T00:00:00Z","releasable":true}]}`
		const unavailable = `{"error":"unavailable"}`
		// The sender lies about both opens and closes, then disappears.
		in := strings.NewReader(strings.Repeat(`{"event":"closed","id":7}{"event":"opened","symbol":"FAKE"} POST /splits/release; echo private`, 1000))
		responses := []string{openSplit, strings.ReplaceAll(openSplit, "42.5", "39.1"), "private", "private", openSplit,
			strings.Replace(openSplit, `"id":7`, `"id":8`, 1), empty, empty, openSplit}
		var calls []int
		start := time.Now()
		client := &http.Client{Transport: splitTransport(func(r *http.Request) (*http.Response, error) {
			if r.Method != "GET" || r.URL.String() != "http://splits/splits" || r.Body != nil || len(calls) >= len(responses) {
				t.Fatalf("unexpected request %d: %s %s", len(calls), r.Method, r.URL)
			}
			body := responses[len(calls)]
			calls = append(calls, int(time.Since(start)/time.Minute))
			status := 200
			if body == "private" {
				status = 503
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}
		pipe := &splitPipe{left: 6}
		if code := watchSplits(client, in, pipe); code != 1 {
			t.Fatalf("closed pipe exit = %d", code)
		}
		if want := []int{0, 1, 11, 21, 31, 41, 51, 61, 71}; !slices.Equal(calls, want) {
			t.Fatalf("polls at minutes %v, want %v", calls, want)
		}
		lines := strings.Split(strings.TrimSpace(pipe.String()), "\n")
		want := []string{safe, unavailable, safe, strings.Replace(safe, `"id":7`, `"id":8`, 1), empty}
		if len(lines) != len(want) {
			t.Fatalf("alerts = %q", lines)
		}
		for i := range want {
			var got, expected any
			if json.Unmarshal([]byte(lines[i]), &got) != nil || json.Unmarshal([]byte(want[i]), &expected) != nil || !reflect.DeepEqual(got, expected) {
				t.Errorf("alert %d: got %s, want %s", i, lines[i], want[i])
			}
		}
	})
}
