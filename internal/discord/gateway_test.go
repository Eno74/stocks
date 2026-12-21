package discord

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// The bot clears the Interactions Endpoint URL, identifies on the gateway without intents, answers
// the owner's command that arrives there, and resumes its session after a drop.
func TestGatewayAnswersCommandsAndResumes(t *testing.T) {
	c, _, reqs, bodies := fakeDiscord(t, status(http.StatusOK, `{}`))
	ran := make(chan string, 1)
	cmds := NewCommands(context.Background(), c, testOwner, []Command{{
		Name: "정지", Description: "made-up", Option: &Option{Name: "사유", Description: "made-up", MaxLength: 200},
		Run: func(_ context.Context, option string) string { ran <- option; return "정지했습니다" },
	}})
	answered := make(chan struct{})
	var conns atomic.Int32
	sent := make(chan gatewayPayload, 4)
	var wsURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := r.Context()
		write := func(p string) { _ = conn.Write(ctx, websocket.MessageText, []byte(p)) }
		write(`{"op":10,"d":{"heartbeat_interval":45000}}`)
		p, err := read(ctx, conn)
		if err != nil {
			return
		}
		sent <- p
		if conns.Add(1) == 1 {
			write(`{"op":0,"t":"READY","s":1,"d":{"session_id":"made-up-session","resume_gateway_url":"` + wsURL + `"}}`)
			write(`{"op":0,"t":"INTERACTION_CREATE","s":2,"d":` + command(testOwner, "정지", "점검") + `}`)
			select {
			case <-answered:
			case <-ctx.Done():
				return
			}
			_ = conn.Close(4000, "made-up drop")
			return
		}
		write(`{"op":0,"t":"RESUMED","s":3,"d":null}`)
		<-ctx.Done()
	}))
	t.Cleanup(srv.Close)
	wsURL = "ws" + strings.TrimPrefix(srv.URL, "http")
	t.Setenv("DISCORD_GATEWAY_URL", srv.URL+"/?v=10&encoding=json")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		cmds.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	identify := <-sent
	var id struct {
		Token   string `json:"token"`
		Intents *int   `json:"intents"`
	}
	if identify.Op != opIdentify || json.Unmarshal(identify.D, &id) != nil || id.Token != testToken || id.Intents == nil || *id.Intents != 0 {
		t.Fatalf("identify = %+v", identify)
	}
	select {
	case option := <-ran:
		if option != "점검" {
			t.Fatalf("ran with %q", option)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the command did not run")
	}
	close(answered)
	resume := <-sent
	var rs struct {
		SessionID string `json:"session_id"`
		Seq       int64  `json:"seq"`
	}
	if resume.Op != opResume || json.Unmarshal(resume.D, &rs) != nil || rs.SessionID != "made-up-session" || rs.Seq != 2 {
		t.Fatalf("resume = %+v %s", resume, resume.D)
	}
	cancel()
	<-done
	if r := (*reqs)[0]; r.Method != http.MethodPatch || r.URL.Path != "/applications/@me" || r.Header.Get("Authorization") != "Bot "+testToken ||
		(*bodies)[0] != `{"interactions_endpoint_url":null}` {
		t.Fatalf("first call %s %s %q", r.Method, r.URL.Path, (*bodies)[0])
	}
	if got := callback(t, reqs, bodies, 1); got.Type != responseDeferred {
		t.Fatalf("answer %+v", got)
	}
	if len(*reqs) != 3 || (*reqs)[2].Method != http.MethodPatch {
		t.Fatalf("%d calls to Discord, want the reply's edit last", len(*reqs))
	}
}

// A refused token stops the connection instead of retrying.
func TestGatewayStopsOnARefusedToken(t *testing.T) {
	cmds, _, _, _ := commandRig(t, testOwner)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"op":10,"d":{"heartbeat_interval":45000}}`))
		_, _, _ = conn.Read(r.Context())
		_ = conn.Close(4004, "Authentication failed.")
	}))
	t.Cleanup(srv.Close)
	t.Setenv("DISCORD_GATEWAY_URL", srv.URL)
	done := make(chan struct{})
	go func() {
		defer close(done)
		cmds.Run(context.Background())
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the gateway kept reconnecting after 4004")
	}
}
