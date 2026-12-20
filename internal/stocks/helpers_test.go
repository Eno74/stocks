package stocks

import (
	"net/http"
	"testing"

	kisapi "stocks/internal/brokerapi/kis"
	tossapi "stocks/internal/brokerapi/toss"
	"stocks/internal/store"
	"stocks/internal/testutil"
)

// envBrokers builds the broker clients from the environment as cmd/server does, without KIS pacing.
func envBrokers() Brokers {
	var b Brokers
	if c := tossapi.FromEnv(); c != nil {
		b.Toss = c.Market()
	}
	if c := kisapi.FromEnv(); c != nil {
		c.Gap = 0
		b.KIS = c.Market()
	}
	return b
}

// newTestToss is a Toss client of the fake at base.
func newTestToss(base string) *tossClient {
	return newTossClient(tossapi.New("tid", "tsecret", base).Market())
}

// newTestKis is a KIS client of the fake at base, without pacing or throttle waits.
func newTestKis(base string) *kisClient {
	c := kisapi.New("k", "s", base)
	c.Gap, c.ThrottleWait = 0, 0
	return &kisClient{market: c.Market()}
}

// routes is the stocks part of the server's mux, with the session check replaced by testutil.Authed.
func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	s.Register(mux, testutil.Authed)
	return mux
}

// newTestServer opens the database at path and signs in a@example.com, as the server's tests do.
func newTestServer(t *testing.T, path string) (*Server, http.Handler) {
	t.Helper()
	db, err := store.Open(path)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s := &Server{db: db}
	return s, testutil.AsUser(s.routes(), testutil.AddUser(t, db, "sub-a", "a@example.com"))
}
