package main

import (
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"slices"
	"time"
)

// splitNotice is the entire disclosure to the reader. Do not embed DoubtView:
// even its opaque-looking doubt reference includes the current price.
type splitNotice struct {
	ID         int64     `json:"id"`
	Symbol     string    `json:"symbol"`
	Market     string    `json:"market"`
	Why        string    `json:"why"`
	Since      time.Time `json:"since"`
	Releasable bool      `json:"releasable"`
}

var splitSymbol = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.\-]{0,11}$`)

// currentSplits returns nil for an unavailable list, never for an empty one.
// No request data comes from the wake-up signal. No server error crosses the pipe.
func currentSplits(client *http.Client) []splitNotice {
	res, err := client.Get("http://splits/splits")
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil
	}
	var list struct {
		Doubts []struct {
			ID         int64
			Symbol     string
			Market     *string
			Why        string
			Since      time.Time
			Releasable *bool
		}
	}
	body := &io.LimitedReader{R: res.Body, N: 4 << 20}
	dec := json.NewDecoder(body)
	if dec.Decode(&list) != nil || list.Doubts == nil || dec.Decode(new(struct{})) != io.EOF || body.N == 0 {
		return nil
	}
	out := make([]splitNotice, len(list.Doubts))
	for i, d := range list.Doubts {
		if d.ID <= 0 || !splitSymbol.MatchString(d.Symbol) || d.Since.IsZero() || d.Market == nil || d.Releasable == nil {
			return nil
		}
		if i > 0 && d.Symbol <= out[i-1].Symbol {
			return nil
		}
		// A missing quote leaves the market blank and prevents release.
		if *d.Market != "KR" && *d.Market != "US" && (*d.Market != "" || *d.Releasable) {
			return nil
		}
		if d.Why != "missing" && d.Why != "mismatch" && d.Why != "broker" {
			return nil
		}
		out[i] = splitNotice{d.ID, d.Symbol, *d.Market, d.Why, d.Since.UTC(), *d.Releasable}
	}
	return out
}

// splitHints collapses arbitrary input into a single pending wake-up. EOF
// disconnects the optional sender, not the independent periodic checks.
func splitHints(in io.Reader, wake chan<- struct{}) {
	var buf [4096]byte
	for {
		n, err := in.Read(buf[:])
		if n > 0 {
			select {
			case wake <- struct{}{}:
			default:
			}
		}
		if err != nil {
			return
		}
	}
}

// watchSplits runs in the operator's process. Only stdout goes to the bot,
// never the socket, the command line or the environment. The server returns
// doubts in symbol order, so a replayed hint cannot trigger a second notice.
func watchSplits(client *http.Client, in io.Reader, out io.Writer) int {
	wake := make(chan struct{}, 1)
	go splitHints(in, wake)
	enc := json.NewEncoder(out)
	var prev []splitNotice
	for first := true; ; first = false {
		now := currentSplits(client)
		if first || (prev == nil) != (now == nil) || !slices.Equal(prev, now) {
			var err error
			if now == nil {
				err = enc.Encode(struct {
					Error string `json:"error"`
				}{"unavailable"})
			} else {
				err = enc.Encode(struct {
					Doubts []splitNotice `json:"doubts"`
				}{now})
			}
			if err != nil {
				return 1
			}
			prev = now
		}
		time.Sleep(time.Minute)
		select {
		case <-wake:
		case <-time.After(9 * time.Minute):
		}
	}
}
