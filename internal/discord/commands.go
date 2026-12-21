package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// maxContent is the longest message Discord takes, in characters.
	maxContent = 2000
	// commandTimeout bounds one command's run and its answer; Discord keeps a deferred reply open for
	// 15 minutes.
	commandTimeout = 2 * time.Minute
	maxInteraction = 64 << 10

	// The interaction and response types of Discord's interactions API.
	interactionPing    = 1
	interactionCommand = 2
	responsePong       = 1
	responseMessage    = 4
	responseDeferred   = 5
	// flagEphemeral shows a reply to the one who asked only.
	flagEphemeral = 64
	optionString  = 3
)

// tokenRe is what an interaction token looks like; anything else never reaches a URL path.
var tokenRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,500}$`)

// ValidUserID reports whether id is a Discord user ID (STOCKS_DISCORD_OWNER_ID).
func ValidUserID(id string) bool { return snowflakeRe.MatchString(id) }

// Command is one slash command: its name and description as Discord lists them, at most one optional
// string option, and what it does. Run gets the option's value ("" when not given) and returns the
// reply, which only the owner sees.
type Command struct {
	Name        string
	Description string
	Option      *Option
	Run         func(ctx context.Context, option string) string
}

// Option is a command's optional string option.
type Option struct {
	Name        string
	Description string
	MaxLength   int
}

// Commands answers the interactions Discord posts to the endpoint (after auth.Server.Discord checked
// their signature): a ping with a pong, and a slash command of the owner by deferring an ephemeral
// reply, running the command in the background and then editing the reply through the interaction's
// webhook. A command from anyone else, or any command while the owner is unset, is refused at once.
type Commands struct {
	client *Client
	owner  string
	byName map[string]Command
	base   context.Context // the server's: a command still running at shutdown is cancelled
	wg     sync.WaitGroup
}

// NewCommands answers cmds for the owner (a Discord user ID; "" refuses every command), replying
// through client, the trading channel's.
func NewCommands(base context.Context, client *Client, owner string, cmds []Command) *Commands {
	byName := make(map[string]Command, len(cmds))
	for _, c := range cmds {
		byName[c.Name] = c
	}
	return &Commands{client: client, owner: owner, byName: byName, base: base}
}

type interaction struct {
	Type          int    `json:"type"`
	ApplicationID string `json:"application_id"`
	Token         string `json:"token"`
	Data          struct {
		Name    string `json:"name"`
		Options []struct {
			Name  string          `json:"name"`
			Value json.RawMessage `json:"value"`
		} `json:"options"`
	} `json:"data"`
	Member *struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	} `json:"member"`
	User *struct {
		ID string `json:"id"`
	} `json:"user"`
}

// userID is who invoked the interaction: the member in a server, the user in a direct message.
func (in interaction) userID() string {
	switch {
	case in.Member != nil:
		return in.Member.User.ID
	case in.User != nil:
		return in.User.ID
	}
	return ""
}

type message struct {
	Content         string `json:"content,omitempty"`
	Flags           int    `json:"flags,omitempty"`
	AllowedMentions struct {
		Parse []string `json:"parse"`
	} `json:"allowed_mentions"`
}

func newMessage(content string, flags int) message {
	m := message{Content: clip(content), Flags: flags}
	m.AllowedMentions.Parse = []string{}
	return m
}

type response struct {
	Type int      `json:"type"`
	Data *message `json:"data,omitempty"`
}

// clip cuts s to Discord's message length.
func clip(s string) string {
	if utf8.RuneCountInString(s) <= maxContent {
		return s
	}
	r := []rune(s)
	return string(r[:maxContent-1]) + "…"
}

// ServeHTTP answers one signed interaction.
func (c *Commands) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var in interaction
	if err := json.NewDecoder(io.LimitReader(r.Body, maxInteraction)).Decode(&in); err != nil {
		http.Error(w, "bad interaction", http.StatusBadRequest)
		return
	}
	switch in.Type {
	case interactionPing:
		writeResponse(w, response{Type: responsePong})
		return
	case interactionCommand:
	default:
		http.Error(w, "unsupported interaction", http.StatusBadRequest)
		return
	}
	reply := func(text string) {
		m := newMessage(text, flagEphemeral)
		writeResponse(w, response{Type: responseMessage, Data: &m})
	}
	if c.owner == "" || in.userID() != c.owner {
		log.Print("discord: a command from someone other than STOCKS_DISCORD_OWNER_ID was refused")
		reply("이 명령은 서비스 소유자만 쓸 수 있습니다.")
		return
	}
	cmd, ok := c.byName[in.Data.Name]
	if !ok {
		reply("모르는 명령입니다.")
		return
	}
	if !snowflakeRe.MatchString(in.ApplicationID) || !tokenRe.MatchString(in.Token) {
		http.Error(w, "bad interaction", http.StatusBadRequest)
		return
	}
	option := ""
	if cmd.Option != nil {
		for _, o := range in.Data.Options {
			if o.Name == cmd.Option.Name {
				_ = json.Unmarshal(o.Value, &option)
			}
		}
	}
	deferred := newMessage("", flagEphemeral)
	writeResponse(w, response{Type: responseDeferred, Data: &deferred})
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		ctx, cancel := context.WithTimeout(c.base, commandTimeout)
		defer cancel()
		text := cmd.Run(ctx, strings.TrimSpace(option))
		if err := c.client.editReply(ctx, in.ApplicationID, in.Token, text); err != nil {
			log.Printf("discord: the reply to /%s: %v", cmd.Name, err)
		}
	}()
}

func writeResponse(w http.ResponseWriter, resp response) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// editReply sets the content of the deferred reply of an interaction (PATCH
// /webhooks/{application}/{token}/messages/@original). The webhook needs no bot token.
func (c *Client) editReply(ctx context.Context, application, token, content string) error {
	body, err := json.Marshal(newMessage(content, 0))
	if err != nil {
		return err
	}
	_, err = c.call(ctx, http.MethodPatch, "/webhooks/"+application+"/"+token+"/messages/@original", body, false)
	return err
}

// commandJSON is a command as Discord's bulk overwrite takes it: a slash command usable in servers.
type commandJSON struct {
	Name        string       `json:"name"`
	Type        int          `json:"type"`
	Description string       `json:"description"`
	Options     []optionJSON `json:"options,omitempty"`
	Contexts    []int        `json:"contexts"`
}

type optionJSON struct {
	Type        int    `json:"type"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Required    bool   `json:"required"`
	MaxLength   int    `json:"max_length,omitempty"`
}

// RegisterCommands makes cmds the bot's slash commands in the server of its channel, replacing any
// it had there (PUT /applications/{id}/guilds/{guild}/commands): the same list again changes nothing.
// The application is the bot's own (GET /applications/@me), the server the channel's (GET
// /channels/{id}).
func (c *Client) RegisterCommands(ctx context.Context, cmds []Command) error {
	var app, channel struct {
		ID      string `json:"id"`
		GuildID string `json:"guild_id"`
	}
	data, err := c.call(ctx, http.MethodGet, "/applications/@me", nil, true)
	if err != nil {
		return fmt.Errorf("read the application: %w", err)
	}
	if err := json.Unmarshal(data, &app); err != nil || !snowflakeRe.MatchString(app.ID) {
		return errors.New("read the application: no application ID")
	}
	if data, err = c.call(ctx, http.MethodGet, "/channels/"+c.channel, nil, true); err != nil {
		return fmt.Errorf("read the channel: %w", err)
	}
	if err := json.Unmarshal(data, &channel); err != nil || !snowflakeRe.MatchString(channel.GuildID) {
		return errors.New("read the channel: not a server channel")
	}
	list := make([]commandJSON, 0, len(cmds))
	for _, cmd := range cmds {
		j := commandJSON{Name: cmd.Name, Type: 1, Description: cmd.Description, Contexts: []int{0}}
		if o := cmd.Option; o != nil {
			j.Options = []optionJSON{{Type: optionString, Name: o.Name, Description: o.Description, MaxLength: o.MaxLength}}
		}
		list = append(list, j)
	}
	body, err := json.Marshal(list)
	if err != nil {
		return err
	}
	if _, err := c.call(ctx, http.MethodPut, "/applications/"+app.ID+"/guilds/"+channel.GuildID+"/commands", body, true); err != nil {
		return fmt.Errorf("register the commands: %w", err)
	}
	return nil
}
