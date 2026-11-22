package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// membersTestServer is stocksTestServer (Toss server keys on, KIS off) with b@example.com as a stocks
// member; it returns the owner's and the member's handlers.
func membersTestServer(t *testing.T, brokerKey bool) (*server, http.Handler, http.Handler, *fakeBroker, *fakeBroker) {
	t.Helper()
	t.Setenv("DASHBOARD_STOCKS_MEMBERS", " B@example.com ")
	key := ""
	if brokerKey {
		key = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x2a}, 32))
	}
	t.Setenv("DASHBOARD_BROKER_KEY", key)
	s, owner, toss, kis := stocksTestServer(t, true, false)
	member := withSession(s.routes(), signInForTest(t, s, "sub-b", "b@example.com"))
	return s, owner, member, toss, kis
}

func TestStocksMembersGate(t *testing.T) {
	s, _, member, _, _ := membersTestServer(t, true)
	expect(t, do(member, http.MethodGet, "/api/stocks/watchlist", ""), http.StatusOK)
	stranger := withSession(s.routes(), signInForTest(t, s, "sub-c", "c@example.com"))
	expect(t, do(stranger, http.MethodGet, "/api/stocks/watchlist", ""), http.StatusForbidden)
	expect(t, do(stranger, http.MethodPut, "/api/stocks/links/toss", `{"appKey":"k","appSecret":"s","account":""}`), http.StatusForbidden)

	// A member removed from DASHBOARD_STOCKS_MEMBERS can still see and delete the key it saved.
	expect(t, do(member, http.MethodPut, "/api/stocks/links/toss", `{"appKey":"k","appSecret":"s","account":""}`), http.StatusNoContent)
	t.Setenv("DASHBOARD_STOCKS_MEMBERS", "")
	s.stocks = newStocksService(s.db)
	expect(t, do(member, http.MethodGet, "/api/stocks/portfolio", ""), http.StatusForbidden)
	if got := body(t, member, http.MethodGet, "/api/stocks/links", "", http.StatusOK); !strings.Contains(got, `"broker":"toss","source":"user"`) {
		t.Fatalf("removed member links = %s", got)
	}
	expect(t, do(member, http.MethodDelete, "/api/stocks/links/toss", ""), http.StatusNoContent)
}

func TestStocksPerUserScope(t *testing.T) {
	s, owner, member, _, _ := membersTestServer(t, false)
	ctx := context.Background()
	expect(t, do(owner, http.MethodPut, "/api/stocks/watchlist", `["005930"]`), http.StatusNoContent)
	expect(t, do(member, http.MethodPut, "/api/stocks/watchlist", `["MSFT"]`), http.StatusNoContent)

	// The server Toss key reads the owner's accounts only.
	var p Portfolio
	getStocksJSON(t, member, "/api/stocks/portfolio", &p)
	if p.Brokers.Toss || p.Brokers.KIS || len(p.Accounts) != 0 || !near(p.UsdKrw, 1400.5) {
		t.Fatalf("member portfolio = %+v", p)
	}
	getStocksJSON(t, owner, "/api/stocks/portfolio", &p)
	if !p.Brokers.Toss || len(p.Accounts) != 1 || p.Accounts[0].ID != "toss:1" {
		t.Fatalf("owner portfolio = %+v", p)
	}
	var trades StockTradeList
	getStocksJSON(t, member, "/api/stocks/trades", &trades)
	if len(trades.Trades) != 0 || len(trades.Failed) != 0 {
		t.Fatalf("member trades = %+v", trades)
	}

	// Shared collectors fetch the union; each account's own list stays its own.
	us, err := s.trackedSymbols(ctx, "US")
	if err != nil || fmt.Sprint(us) != "[AAPL MSFT]" {
		t.Fatalf("union US = %v, %v", us, err)
	}
	var memberUID int64
	if err := s.db.QueryRow(`SELECT id FROM users WHERE email = 'b@example.com'`).Scan(&memberUID); err != nil {
		t.Fatal(err)
	}
	mine, err := s.userTrackedSymbols(ctx, memberUID, "US")
	if err != nil || fmt.Sprint(mine) != "[MSFT]" {
		t.Fatalf("member US = %v, %v", mine, err)
	}

	// A snapshot of the owner's symbol exists, but the member does not track it.
	opinion, target := "buy", 90000.0
	if err := s.storeConsensus(ctx, "005930", &ConsensusSnapshot{Date: "2026-11-20", Source: "test", Opinion: &opinion, TargetPrice: &target, Brokers: []BrokerConsensus{}}); err != nil {
		t.Fatal(err)
	}
	if c := getConsensus(t, owner, "005930"); c.Latest == nil {
		t.Fatalf("owner consensus = %+v", c)
	}
	if c := getConsensus(t, member, "005930"); c.Latest != nil || len(c.Changes) != 0 || len(c.EPSHistory) != 0 {
		t.Fatalf("member sees the owner's consensus: %+v", c)
	}

	// Events answer the account's own symbols only, from the same shared fetches.
	now := time.Now()
	for _, sym := range []string{"005930", "MSFT"} {
		e := StockEvent{Symbol: sym, Kind: "dividend", Date: addDate(marketToday(sym, now), 10), Source: "dart"}
		if err := s.events.save(ctx, "dart", sym, []StockEvent{e}, now); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		who  http.Handler
		want string
	}{{owner, "005930"}, {member, "MSFT"}} {
		var events StockEventList
		getStocksJSON(t, c.who, "/api/stocks/events", &events)
		if len(events.Events) != 1 || events.Events[0].Symbol != c.want {
			t.Fatalf("events = %+v, want only %s", events.Events, c.want)
		}
	}
}

func TestStockLinks(t *testing.T) {
	s, owner, member, serverToss, kis := membersTestServer(t, true)
	userToss := newFakeTossFor(t, "uid-b", "usecret-b")
	links := s.stocks.links.(*brokerLinks)
	links.tossBase = userToss.srv.URL

	if got := body(t, member, http.MethodGet, "/api/stocks/links", "", http.StatusOK); got != `{"storable":true,"links":[]}` {
		t.Fatalf("empty links = %s", got)
	}
	if got := body(t, owner, http.MethodGet, "/api/stocks/links", "", http.StatusOK); got != `{"storable":true,"links":[{"broker":"toss","source":"server","accountHint":null,"updatedAt":null}]}` {
		t.Fatalf("owner links = %s", got)
	}

	for _, c := range []struct {
		who    http.Handler
		broker string
		in     string
		status int
	}{
		{member, "toss", `{"appKey":"uid-b","appSecret":"usecret-b","account":"12345678-01"}`, http.StatusBadRequest},
		{member, "toss", `{"appKey":"uid b","appSecret":"usecret-b","account":""}`, http.StatusBadRequest},
		{member, "toss", `{"appKey":"","appSecret":"usecret-b","account":""}`, http.StatusBadRequest},
		// KIS keys can place orders, so they are refused until a KIS reader exists, whatever the body.
		{member, "kis", `{"appKey":"kkey-b","appSecret":"ksecret-b","account":"87654321-01"}`, http.StatusNotImplemented},
		{member, "kis", `not json`, http.StatusNotImplemented},
		{member, "nh", `{"appKey":"k","appSecret":"s","account":""}`, http.StatusNotFound},
		// The server's market-data key and the owner's server-linked broker are refused.
		{member, "toss", `{"appKey":"tid","appSecret":"x","account":""}`, http.StatusConflict},
		{owner, "toss", `{"appKey":"other","appSecret":"x","account":""}`, http.StatusConflict},
		{member, "toss", `{"appKey":"uid-b","appSecret":"usecret-b","account":""}`, http.StatusNoContent},
	} {
		if rec := do(c.who, http.MethodPut, "/api/stocks/links/"+c.broker, c.in); rec.Code != c.status {
			t.Fatalf("PUT %s %s = %d %s", c.broker, c.in, rec.Code, rec.Body.String())
		}
	}
	var kisRows int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM stock_broker_links WHERE broker = 'kis'`).Scan(&kisRows); err != nil || kisRows != 0 {
		t.Fatalf("kis rows after refused PUT = %d, %v", kisRows, err)
	}

	listed := body(t, member, http.MethodGet, "/api/stocks/links", "", http.StatusOK)
	if !strings.HasPrefix(listed, `{"storable":true,"links":[{"broker":"toss","source":"user","accountHint":null,"updatedAt":"`) ||
		strings.Contains(listed, `"kis"`) {
		t.Fatalf("member links = %s", listed)
	}
	rows, err := s.db.Query(`SELECT credentials FROM stock_broker_links`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var sealed []byte
		if err := rows.Scan(&sealed); err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"uid-b", "usecret-b"} {
			if bytes.Contains(sealed, []byte(secret)) || strings.Contains(listed, secret) {
				t.Fatalf("%q stored or listed in plain text", secret)
			}
		}
	}
	rows.Close()

	// A KIS row saved before KIS was refused stays listed, is never called and shows as pending.
	var memberUID int64
	if err := s.db.QueryRow(`SELECT id FROM users WHERE email = 'b@example.com'`).Scan(&memberUID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO stock_broker_links (user_id, broker, credentials, account_hint, updated_at) VALUES (?, 'kis', ?, '4321', 1)`,
		memberUID, links.seal(memberUID, "kis", []byte(`{}`))); err != nil {
		t.Fatal(err)
	}
	links.forget(memberUID)

	// The member's Toss key reads the member's accounts; the stored KIS link is not called.
	var p Portfolio
	getStocksJSON(t, member, "/api/stocks/portfolio", &p)
	if !p.Brokers.Toss || !p.Brokers.KIS || len(p.Accounts) != 2 || p.Accounts[0].ID != "toss:1" || len(p.Accounts[0].Holdings) != 1 ||
		p.Accounts[1].ID != "kis" || p.Accounts[1].Name != "한국투자증권 ··4321" || p.Accounts[1].Error == nil || *p.Accounts[1].Error != "pending" {
		t.Fatalf("member portfolio = %+v", p)
	}
	if userToss.tokenCount() != 1 || serverToss.header("/api/v1/holdings") != nil || kis.tokenCount() != 0 {
		t.Fatalf("tokens user %d kis %d, server holdings called: %v", userToss.tokenCount(), kis.tokenCount(), serverToss.header("/api/v1/holdings") != nil)
	}

	// A ciphertext is bound to its user and broker.
	var sealed []byte
	if err := s.db.QueryRow(`SELECT credentials FROM stock_broker_links WHERE broker = 'toss'`).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if _, err := links.open(memberUID, "toss", sealed); err != nil {
		t.Fatalf("open own credential: %v", err)
	}
	if _, err := links.open(memberUID+1, "toss", sealed); err == nil {
		t.Fatal("credential opened for another user")
	}
	if _, err := links.open(memberUID, "kis", sealed); err == nil {
		t.Fatal("credential opened for another broker")
	}

	expect(t, do(member, http.MethodDelete, "/api/stocks/links/toss", ""), http.StatusNoContent)
	expect(t, do(member, http.MethodDelete, "/api/stocks/links/toss", ""), http.StatusNotFound)
	getStocksJSON(t, member, "/api/stocks/portfolio", &p)
	if p.Brokers.Toss || len(p.Accounts) != 1 || p.Accounts[0].ID != "kis" {
		t.Fatalf("portfolio after unlink = %+v", p)
	}
}

func TestStockLinksWithoutKey(t *testing.T) {
	_, _, member, _, _ := membersTestServer(t, false)
	if got := body(t, member, http.MethodGet, "/api/stocks/links", "", http.StatusOK); got != `{"storable":false,"links":[]}` {
		t.Fatalf("links = %s", got)
	}
	expect(t, do(member, http.MethodPut, "/api/stocks/links/toss", `{"appKey":"uid-b","appSecret":"usecret-b","account":""}`), http.StatusServiceUnavailable)
}
