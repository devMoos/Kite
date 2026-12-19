package bots

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/devmoos/kite/internal/ws"
)

// Discord's addresses; tests point the fields elsewhere.
const (
	DiscordAPI     = "https://discord.com/api/v10"
	DiscordGateway = "wss://gateway.discord.gg/?v=10&encoding=json"
)

// Discord is a bot on Discord. It holds a Gateway connection open, so Kite
// needs no public address; messages and buttons go out over the REST API.
type Discord struct {
	token string
	// API and Gateway are Discord's addresses (default DiscordAPI, DiscordGateway).
	API, Gateway string
	hc           *http.Client
	self         atomic.Value // the bot's own user id, once known
}

// NewDiscord returns a Discord channel for a bot token from the Developer
// Portal.
func NewDiscord(token string) *Discord {
	return &Discord{token: token, API: DiscordAPI, Gateway: DiscordGateway, hc: &http.Client{Timeout: 30 * time.Second}}
}

// Name implements Channel.
func (d *Discord) Name() string { return "discord" }

// Prefix is what a command starts with: Discord keeps "/" for its own
// commands.
func (d *Discord) Prefix() string { return "!" }

// call sends a REST request. A rate limit is waited out once.
func (d *Discord) call(ctx context.Context, method, path string, body, out any) error {
	what := "discord " + method + " " + strings.SplitN(strings.TrimPrefix(path, "/"), "/", 2)[0]
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(b)
		}
		req, err := http.NewRequestWithContext(ctx, method, d.API+path, rd)
		if err != nil {
			return fmt.Errorf("%s: bad request", what)
		}
		req.Header.Set("Authorization", "Bot "+d.token)
		req.Header.Set("User-Agent", "DiscordBot (https://github.com/devmoos/kite, 1)")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := d.hc.Do(req)
		if err != nil {
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err
			}
			return fmt.Errorf("%s: %v", what, err)
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests && attempt == 0 {
			var r struct {
				RetryAfter float64 `json:"retry_after"`
			}
			_ = json.Unmarshal(raw, &r)
			wait := time.Duration(r.RetryAfter * float64(time.Second))
			if wait <= 0 || wait > 10*time.Second {
				wait = 10 * time.Second
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
			continue
		}
		if resp.StatusCode >= 300 {
			var r struct {
				Message string `json:"message"`
			}
			_ = json.Unmarshal(raw, &r)
			if r.Message == "" {
				r.Message = fmt.Sprintf("HTTP %d", resp.StatusCode)
			}
			return fmt.Errorf("%s: %s", what, r.Message)
		}
		if out != nil && len(raw) > 0 {
			return json.Unmarshal(raw, out)
		}
		return nil
	}
}

// Me checks the token and returns the bot's name.
func (d *Discord) Me(ctx context.Context) (string, error) {
	var me struct {
		Username string `json:"username"`
	}
	err := d.call(ctx, http.MethodGet, "/users/@me", nil, &me)
	return me.Username, err
}

type dcUser struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Bot      bool   `json:"bot"`
}

// Messages in servers, direct messages, and the text of messages (a
// privileged intent: it is switched on in the Developer Portal).
const dcIntents = 1<<9 | 1<<12 | 1<<15

// errFatal marks a failure that trying again cannot fix.
type errFatal struct{ error }

// Run implements Channel. Messages sent while Kite was not connected are
// never delivered, so an old command cannot start by surprise.
func (d *Discord) Run(ctx context.Context, handle func(context.Context, Message)) error {
	failures := 0
	for ctx.Err() == nil {
		start := time.Now()
		err := d.session(ctx, handle)
		if ctx.Err() != nil {
			break
		}
		var fatal errFatal
		if errors.As(err, &fatal) {
			return fatal.error
		}
		if time.Since(start) > time.Minute {
			failures = 0
		}
		failures++
		if err != nil && !errors.Is(err, errReconnect) {
			log.Printf("bot discord: %v", err)
		}
		if !retry(ctx, failures) {
			break
		}
	}
	return ctx.Err()
}

var errReconnect = errors.New("the service asked for a new connection")

// queue runs handle for each message in order, off the reading goroutine,
// so a slow answer never holds up the connection's upkeep.
func queue(ctx context.Context, handle func(context.Context, Message)) (chan<- Message, func()) {
	ch := make(chan Message, 64)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for m := range ch {
			if ctx.Err() == nil {
				handle(ctx, m)
			}
		}
	}()
	return ch, func() { close(ch); wg.Wait() }
}

func (d *Discord) session(ctx context.Context, handle func(context.Context, Message)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	conn, err := ws.Dial(ctx, d.Gateway, nil)
	if err != nil {
		return err
	}
	defer conn.Close(1000)
	go func() { <-ctx.Done(); conn.Close(0) }()
	conn.IdleTimeout = time.Minute

	type frame struct {
		Op int             `json:"op"`
		T  string          `json:"t"`
		S  *int64          `json:"s"`
		D  json.RawMessage `json:"d"`
	}
	send := func(op int, v any) error {
		b, err := json.Marshal(map[string]any{"op": op, "d": v})
		if err != nil {
			return err
		}
		return conn.WriteText(b)
	}
	next := func() (frame, error) {
		var f frame
		raw, err := conn.Read()
		if err != nil {
			var ce *ws.CloseError
			if errors.As(err, &ce) {
				switch ce.Code {
				case 4004:
					return f, errFatal{errors.New("discord refused the bot token")}
				case 4013, 4014:
					return f, errFatal{errors.New("discord refused the bot's intents: switch on Message Content Intent on the Bot page of the Developer Portal")}
				case 4010, 4011, 4012:
					return f, errFatal{fmt.Errorf("discord closed the connection for good (%d)", ce.Code)}
				}
			}
			return f, err
		}
		return f, json.Unmarshal(raw, &f)
	}

	hello, err := next()
	if err != nil {
		return err
	}
	var h struct {
		Interval int `json:"heartbeat_interval"`
	}
	if hello.Op != 10 || json.Unmarshal(hello.D, &h) != nil || h.Interval <= 0 {
		return errors.New("discord did not say hello")
	}
	interval := time.Duration(h.Interval) * time.Millisecond
	conn.IdleTimeout = 2*interval + 10*time.Second
	if err := send(2, map[string]any{"token": d.token, "intents": dcIntents,
		"properties": map[string]string{"os": runtime.GOOS, "browser": "kite", "device": "kite"}}); err != nil {
		return err
	}
	var seq atomic.Int64
	var acked atomic.Bool
	acked.Store(true)
	beat := func() error {
		var s any
		if v := seq.Load(); v > 0 {
			s = v
		}
		return send(1, s)
	}
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				// no answer to the last beat: the connection is dead
				if !acked.Swap(false) || beat() != nil {
					cancel()
					return
				}
			}
		}
	}()

	work, wait := queue(ctx, handle)
	defer wait()
	for {
		f, err := next()
		if err != nil {
			return err
		}
		if f.S != nil {
			seq.Store(*f.S)
		}
		switch f.Op {
		case 1:
			if err := beat(); err != nil {
				return err
			}
		case 7, 9:
			return errReconnect
		case 11:
			acked.Store(true)
		case 0:
			if m, ok := d.event(f.T, f.D); ok {
				select {
				case work <- m:
				default:
					log.Printf("bot discord: too many messages waiting, one dropped")
				}
			}
		}
	}
}

// event turns a Gateway event into a Message.
func (d *Discord) event(kind string, raw json.RawMessage) (Message, bool) {
	switch kind {
	case "READY":
		var r struct {
			User dcUser `json:"user"`
		}
		if json.Unmarshal(raw, &r) == nil && r.User.ID != "" {
			d.self.Store(r.User.ID)
		}
	case "MESSAGE_CREATE":
		var m struct {
			ChannelID string `json:"channel_id"`
			GuildID   string `json:"guild_id"`
			Content   string `json:"content"`
			Author    dcUser `json:"author"`
			Replied   *struct {
				Author dcUser `json:"author"`
			} `json:"referenced_message"`
		}
		if json.Unmarshal(raw, &m) != nil || m.Author.ID == "" || m.Author.Bot {
			return Message{}, false
		}
		text := strings.TrimSpace(m.Content)
		self, _ := d.self.Load().(string)
		mentioned := false
		// "@Kite !run ..." is the same as "!run ..."
		if self != "" {
			for _, p := range []string{"<@" + self + ">", "<@!" + self + ">"} {
				if strings.HasPrefix(text, p) {
					mentioned = true
					text = strings.TrimSpace(strings.TrimPrefix(text, p))
				}
			}
		}
		if text == "" {
			return Message{}, false
		}
		return Message{ChatID: m.ChannelID, UserID: m.Author.ID, UserName: m.Author.Username, Text: text,
			Direct: m.GuildID == "", GuildID: m.GuildID, Mentioned: mentioned, ReplyToBot: self != "" && m.Replied != nil && m.Replied.Author.ID == self}, true
	case "INTERACTION_CREATE":
		var in struct {
			ID        string `json:"id"`
			Token     string `json:"token"`
			Type      int    `json:"type"`
			ChannelID string `json:"channel_id"`
			Data      struct {
				CustomID string `json:"custom_id"`
			} `json:"data"`
			Member *struct {
				User dcUser `json:"user"`
			} `json:"member"`
			User    *dcUser `json:"user"`
			Message struct {
				ID string `json:"id"`
			} `json:"message"`
		}
		if json.Unmarshal(raw, &in) != nil || in.Type != 3 {
			return Message{}, false
		}
		u := in.User
		if in.Member != nil {
			u = &in.Member.User
		}
		if u == nil || u.ID == "" {
			return Message{}, false
		}
		return Message{ChatID: in.ChannelID, UserID: u.ID, UserName: u.Username, Data: in.Data.CustomID,
			CallbackID: in.ID + "/" + in.Token, MessageID: in.Message.ID}, true
	}
	return Message{}, false
}

// dcMax is the longest message Discord takes (2000), with room to spare.
const dcMax = 1900

// pieces cuts text into parts of at most n bytes, at a line break when
// there is one, never inside a character.
func pieces(s string, n int) []string {
	var out []string
	for len(s) > n {
		at := len(prefix(s, n))
		if i := strings.LastIndexByte(s[:at], '\n'); i > n/2 {
			at = i + 1
		}
		out = append(out, s[:at])
		s = s[at:]
	}
	return append(out, s)
}

// Send implements Channel. A long text goes out as several messages; the
// buttons are on the last, whose id is returned. Nothing in the text can
// ping anyone.
func (d *Discord) Send(ctx context.Context, chatID, text string, buttons [][]Button) (string, error) {
	parts := pieces(text, dcMax)
	var id string
	for i, p := range parts {
		body := map[string]any{"content": p, "allowed_mentions": map[string]any{"parse": []string{}}}
		if i == len(parts)-1 && len(buttons) > 0 {
			var rows []map[string]any
			for _, row := range buttons {
				var bs []map[string]any
				for _, b := range row {
					bs = append(bs, map[string]any{"type": 2, "style": 2, "label": oneLine(b.Text, 76), "custom_id": b.Data})
				}
				rows = append(rows, map[string]any{"type": 1, "components": bs})
			}
			body["components"] = rows
		}
		var m struct {
			ID string `json:"id"`
		}
		if err := d.call(ctx, http.MethodPost, "/channels/"+url.PathEscape(chatID)+"/messages", body, &m); err != nil {
			return "", err
		}
		id = m.ID
	}
	return id, nil
}

// Edit implements Channel.
func (d *Discord) Edit(ctx context.Context, chatID, messageID, text string) error {
	return d.call(ctx, http.MethodPatch, "/channels/"+url.PathEscape(chatID)+"/messages/"+url.PathEscape(messageID),
		map[string]any{"content": prefix2(text, dcMax), "components": []any{}, "allowed_mentions": map[string]any{"parse": []string{}}}, nil)
}

// Ack implements Channel: "OK" just settles the press, anything else is
// shown to the person who pressed, and only to them.
func (d *Discord) Ack(ctx context.Context, callbackID, text string) error {
	id, token, ok := strings.Cut(callbackID, "/")
	if !ok {
		return errors.New("discord: bad interaction")
	}
	body := map[string]any{"type": 6}
	if text != "" && text != "OK" {
		body = map[string]any{"type": 4, "data": map[string]any{"content": prefix2(text, dcMax), "flags": 64}}
	}
	return d.call(ctx, http.MethodPost, "/interactions/"+url.PathEscape(id)+"/"+url.PathEscape(token)+"/callback", body, nil)
}

// prefix2 is s cut to at most n bytes.
func prefix2(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return prefix(s, n)
}
