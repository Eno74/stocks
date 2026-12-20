package discord

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Made-up IDs and interaction token.
const (
	testOwner = "200000000000000002"
	testApp   = "300000000000000003"
	testGuild = "400000000000000004"
	testIntTk = "made-up-interaction-token"
)

// commandRig answers interactions for testOwner with one /정지 command that records its option.
func commandRig(t *testing.T, owner string) (*Commands, *[]*http.Request, *[]string, *[]string) {
	t.Helper()
	c, _, reqs, bodies := fakeDiscord(t, status(http.StatusOK, `{"id":"1"}`))
	var ran []string
	cmds := NewCommands(context.Background(), c, owner, []Command{{
		Name: "정지", Description: "made-up", Option: &Option{Name: "사유", Description: "made-up", MaxLength: 200},
		Run: func(_ context.Context, option string) string { ran = append(ran, option); return "정지했습니다" },
	}})
	return cmds, reqs, bodies, &ran
}

// post sends one interaction and decodes the answer.
func post(t *testing.T, h http.Handler, body string) (int, response) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/discord/interactions", strings.NewReader(body)))
	var got response
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("answer %q: %v", rec.Body.String(), err)
		}
	}
	return rec.Code, got
}

func command(user, name, option string) string {
	return `{"type":2,"application_id":"` + testApp + `","token":"` + testIntTk + `","member":{"user":{"id":"` + user + `"}},` +
		`"data":{"name":"` + name + `","options":[{"name":"사유","type":3,"value":"` + option + `"}]}}`
}

func TestCommandsAnswerThePing(t *testing.T) {
	cmds, reqs, _, _ := commandRig(t, testOwner)
	if code, got := post(t, cmds, `{"type":1}`); code != http.StatusOK || got.Type != responsePong {
		t.Fatalf("ping = %d %+v", code, got)
	}
	if code, _ := post(t, cmds, `{"type":3}`); code != http.StatusBadRequest {
		t.Fatalf("a component interaction = %d", code)
	}
	if code, _ := post(t, cmds, `not json`); code != http.StatusBadRequest {
		t.Fatalf("garbage = %d", code)
	}
	if len(*reqs) != 0 {
		t.Fatalf("%d calls to Discord", len(*reqs))
	}
}

func TestCommandsRefuseAnyoneButTheOwner(t *testing.T) {
	for _, tc := range []struct{ name, owner, user string }{
		{"another user", testOwner, "500000000000000005"},
		{"no owner set", "", testOwner},
		{"no user", testOwner, ""},
	} {
		cmds, reqs, _, ran := commandRig(t, tc.owner)
		code, got := post(t, cmds, command(tc.user, "정지", "x"))
		cmds.wg.Wait()
		if code != http.StatusOK || got.Type != responseMessage || got.Data == nil || got.Data.Flags != flagEphemeral ||
			!strings.Contains(got.Data.Content, "소유자만") {
			t.Errorf("%s: answer %d %+v", tc.name, code, got)
		}
		if len(*ran) != 0 || len(*reqs) != 0 {
			t.Errorf("%s: ran %q, %d calls to Discord", tc.name, *ran, len(*reqs))
		}
	}
	// A user field (a direct message) is checked the same way.
	cmds, _, _, ran := commandRig(t, testOwner)
	post(t, cmds, `{"type":2,"application_id":"`+testApp+`","token":"`+testIntTk+`","user":{"id":"500000000000000005"},"data":{"name":"정지"}}`)
	cmds.wg.Wait()
	if len(*ran) != 0 {
		t.Fatalf("ran %q for another user", *ran)
	}
}

func TestOwnerCommandDefersThenEditsTheReply(t *testing.T) {
	cmds, reqs, bodies, ran := commandRig(t, testOwner)
	code, got := post(t, cmds, command(testOwner, "정지", "  점검  "))
	if code != http.StatusOK || got.Type != responseDeferred || got.Data == nil || got.Data.Flags != flagEphemeral {
		t.Fatalf("answer %d %+v", code, got)
	}
	cmds.wg.Wait()
	if len(*ran) != 1 || (*ran)[0] != "점검" {
		t.Fatalf("ran %q", *ran)
	}
	if len(*reqs) != 1 {
		t.Fatalf("%d calls to Discord", len(*reqs))
	}
	r := (*reqs)[0]
	if r.Method != http.MethodPatch || r.URL.Path != "/webhooks/"+testApp+"/"+testIntTk+"/messages/@original" || r.Header.Get("Authorization") != "" {
		t.Fatalf("reply sent as %s %s (Authorization %q)", r.Method, r.URL.Path, r.Header.Get("Authorization"))
	}
	var m message
	if err := json.Unmarshal([]byte((*bodies)[0]), &m); err != nil || m.Content != "정지했습니다" || m.AllowedMentions.Parse == nil {
		t.Fatalf("reply body %q", (*bodies)[0])
	}

	// An unknown command is answered at once; a token that could leave the path is refused.
	if _, got := post(t, cmds, command(testOwner, "재개", "")); got.Type != responseMessage || !strings.Contains(got.Data.Content, "모르는 명령") {
		t.Fatalf("unknown command = %+v", got)
	}
	bad := strings.Replace(command(testOwner, "정지", ""), testIntTk, "../../channels/1", 1)
	if code, _ := post(t, cmds, bad); code != http.StatusBadRequest {
		t.Fatalf("a token with a path = %d", code)
	}
	cmds.wg.Wait()
	if len(*ran) != 1 {
		t.Fatalf("ran %q", *ran)
	}
}

func TestClipKeepsDiscordsLimit(t *testing.T) {
	if got := clip(strings.Repeat("가", maxContent+5)); len([]rune(got)) != maxContent || !strings.HasSuffix(got, "…") {
		t.Fatalf("clip = %d runes", len([]rune(got)))
	}
	if got := clip("짧음"); got != "짧음" {
		t.Fatalf("clip = %q", got)
	}
}

func TestRegisterCommandsInTheChannelsServer(t *testing.T) {
	c, calls, reqs, bodies := fakeDiscord(t,
		status(http.StatusOK, `{"id":"`+testApp+`"}`),
		status(http.StatusOK, `{"id":"`+testChannel+`","guild_id":"`+testGuild+`"}`),
		status(http.StatusOK, `[]`))
	cmds := []Command{
		{Name: "정지", Description: "halt", Option: &Option{Name: "사유", Description: "why", MaxLength: 200}},
		{Name: "상태", Description: "status"},
	}
	if err := c.RegisterCommands(context.Background(), cmds); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Fatalf("%d calls", calls.Load())
	}
	want := []string{"GET /applications/@me", "GET /channels/" + testChannel, "PUT /applications/" + testApp + "/guilds/" + testGuild + "/commands"}
	for i, r := range *reqs {
		if got := r.Method + " " + r.URL.Path; got != want[i] || r.Header.Get("Authorization") != "Bot "+testToken {
			t.Errorf("call %d = %s (Authorization %q), want %s", i, got, r.Header.Get("Authorization"), want[i])
		}
	}
	var list []commandJSON
	if err := json.Unmarshal([]byte((*bodies)[2]), &list); err != nil || len(list) != 2 || list[0].Name != "정지" ||
		len(list[0].Options) != 1 || list[0].Options[0].Required || list[0].Options[0].MaxLength != 200 || len(list[1].Options) != 0 ||
		len(list[1].Contexts) != 1 || list[1].Contexts[0] != 0 {
		t.Fatalf("commands = %s", (*bodies)[2])
	}
}

func TestRegisterCommandsNeedsAServerChannel(t *testing.T) {
	c, _, _, _ := fakeDiscord(t,
		status(http.StatusOK, `{"id":"`+testApp+`"}`),
		status(http.StatusOK, `{"id":"`+testChannel+`"}`))
	err := c.RegisterCommands(context.Background(), []Command{{Name: "상태", Description: "status"}})
	if err == nil || !strings.Contains(err.Error(), "not a server channel") || strings.Contains(err.Error(), testToken) {
		t.Fatalf("err = %v", err)
	}
}
