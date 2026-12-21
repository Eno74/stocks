package discord

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// Made-up IDs and interaction token.
const (
	testOwner = "200000000000000002"
	testApp   = "300000000000000003"
	testGuild = "400000000000000004"
	testIntTk = "made-up-interaction-token"
	testInt   = "600000000000000006"
)

// commandRig answers interactions for testOwner with one /정지 command that records its option.
func commandRig(t *testing.T, owner string) (*Commands, *[]*http.Request, *[]string, *[]string) {
	t.Helper()
	c, _, reqs, bodies := fakeDiscord(t, status(http.StatusOK, `{}`))
	var ran []string
	cmds := NewCommands(context.Background(), c, owner, []Command{{
		Name: "정지", Description: "made-up", Option: &Option{Name: "사유", Description: "made-up", MaxLength: 200},
		Run: func(_ context.Context, option string) string { ran = append(ran, option); return "정지했습니다" },
	}})
	return cmds, reqs, bodies, &ran
}

func command(user, name, option string) string {
	return `{"id":"` + testInt + `","type":2,"application_id":"` + testApp + `","token":"` + testIntTk + `","member":{"user":{"id":"` + user + `"}},` +
		`"data":{"name":"` + name + `","options":[{"name":"사유","type":3,"value":"` + option + `"}]}}`
}

// callback is the answer posted for the interaction of the i-th call to Discord.
func callback(t *testing.T, reqs *[]*http.Request, bodies *[]string, i int) response {
	t.Helper()
	if len(*reqs) <= i {
		t.Fatalf("%d calls to Discord, want more than %d", len(*reqs), i)
	}
	r := (*reqs)[i]
	if r.Method != http.MethodPost || r.URL.Path != "/interactions/"+testInt+"/"+testIntTk+"/callback" || r.Header.Get("Authorization") != "" {
		t.Fatalf("answer sent as %s %s (Authorization %q)", r.Method, r.URL.Path, r.Header.Get("Authorization"))
	}
	var got response
	if err := json.Unmarshal([]byte((*bodies)[i]), &got); err != nil {
		t.Fatalf("answer %q: %v", (*bodies)[i], err)
	}
	return got
}

func TestCommandsIgnoreWhatTheyDoNotAnswer(t *testing.T) {
	cmds, reqs, _, _ := commandRig(t, testOwner)
	for _, raw := range []string{
		`not json`,
		`{"id":"` + testInt + `","type":3,"token":"` + testIntTk + `"}`, // a button
		strings.Replace(command(testOwner, "정지", ""), testIntTk, "../../channels/1", 1),
		strings.Replace(command(testOwner, "정지", ""), testInt, "../1", 1),
		strings.Replace(command(testOwner, "정지", ""), testApp, "app", 1),
	} {
		cmds.interact(json.RawMessage(raw))
	}
	cmds.wg.Wait()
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
		cmds, reqs, bodies, ran := commandRig(t, tc.owner)
		cmds.interact(json.RawMessage(command(tc.user, "정지", "x")))
		cmds.wg.Wait()
		got := callback(t, reqs, bodies, 0)
		if got.Type != responseMessage || got.Data == nil || got.Data.Flags != flagEphemeral || !strings.Contains(got.Data.Content, "소유자만") {
			t.Errorf("%s: answer %+v", tc.name, got)
		}
		if len(*ran) != 0 || len(*reqs) != 1 {
			t.Errorf("%s: ran %q, %d calls to Discord", tc.name, *ran, len(*reqs))
		}
	}
	// A user field (a direct message) is checked the same way.
	cmds, _, _, ran := commandRig(t, testOwner)
	cmds.interact(json.RawMessage(`{"id":"` + testInt + `","type":2,"application_id":"` + testApp + `","token":"` + testIntTk +
		`","user":{"id":"500000000000000005"},"data":{"name":"정지"}}`))
	cmds.wg.Wait()
	if len(*ran) != 0 {
		t.Fatalf("ran %q for another user", *ran)
	}
}

func TestOwnerCommandDefersThenEditsTheReply(t *testing.T) {
	cmds, reqs, bodies, ran := commandRig(t, testOwner)
	cmds.interact(json.RawMessage(command(testOwner, "정지", "  점검  ")))
	cmds.wg.Wait()
	if got := callback(t, reqs, bodies, 0); got.Type != responseDeferred || got.Data == nil || got.Data.Flags != flagEphemeral {
		t.Fatalf("answer %+v", got)
	}
	if len(*ran) != 1 || (*ran)[0] != "점검" {
		t.Fatalf("ran %q", *ran)
	}
	if len(*reqs) != 2 {
		t.Fatalf("%d calls to Discord", len(*reqs))
	}
	r := (*reqs)[1]
	if r.Method != http.MethodPatch || r.URL.Path != "/webhooks/"+testApp+"/"+testIntTk+"/messages/@original" || r.Header.Get("Authorization") != "" {
		t.Fatalf("reply sent as %s %s (Authorization %q)", r.Method, r.URL.Path, r.Header.Get("Authorization"))
	}
	var m message
	if err := json.Unmarshal([]byte((*bodies)[1]), &m); err != nil || m.Content != "정지했습니다" || m.AllowedMentions.Parse == nil {
		t.Fatalf("reply body %q", (*bodies)[1])
	}

	// An unknown command is answered at once.
	cmds.interact(json.RawMessage(command(testOwner, "재개", "")))
	cmds.wg.Wait()
	if got := callback(t, reqs, bodies, 2); got.Type != responseMessage || !strings.Contains(got.Data.Content, "모르는 명령") {
		t.Fatalf("unknown command = %+v", got)
	}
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
