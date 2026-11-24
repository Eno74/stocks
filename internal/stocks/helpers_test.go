package stocks

import (
	"net/http"
	"testing"

	"dashboard/internal/store"
	"dashboard/internal/testutil"
)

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
