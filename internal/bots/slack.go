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
	"strconv"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/ws"
)

// SlackAPI is the Web API's address; tests point it elsewhere.
const SlackAPI = "https://slack.com/api"

// Slack is a bot on Slack, in Socket Mode: Kite opens the connection, so it
// needs no public address. Socket Mode takes two tokens: the app-level
// token (xapp-...) opens the connection, the bot token (xoxb-...) posts.
type Slack struct {
	bot, app string
	// API is the Web API's address (default SlackAPI).
	API  string
	hc   *http.Client
	self string // the bot's own user id
}

// NewSlack returns a Slack channel.
func NewSlack(botToken, appToken string) *Slack {
	return &Slack{bot: botToken, app: appToken, API: SlackAPI, hc: &http.Client{Timeout: 30 * time.Second}}
}

// Name implements Channel.
func (s *Slack) Name() string { return "slack" }

// Prefix is what a command starts with: Slack keeps "/" for its own
// commands.
func (s *Slack) Prefix() string { return "!" }

// slackErr is an answer with ok: false.
type slackErr struct{ method, code string }

func (e *slackErr) Error() string { return "slack " + e.method + ": " + e.code }

func (s *Slack) call(ctx context.Context, token, method string, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.API+"/"+method, bytes.NewReader(b))
		if err != nil {
			return fmt.Errorf("slack %s: bad request", method)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		resp, err := s.hc.Do(req)
		if err != nil {
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err
			}
			return fmt.Errorf("slack %s: %v", method, err)
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests && attempt == 0 {
			wait, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
			if wait <= 0 || wait > 10 {
				wait = 10
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(wait) * time.Second):
			}
			continue
		}
		var r struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return fmt.Errorf("slack %s: HTTP %d", method, resp.StatusCode)
		}
		if !r.OK {
			return &slackErr{method, r.Error}
		}
		if out != nil {
			return json.Unmarshal(raw, out)
		}
		return nil
	}
}

// Me checks the bot token and returns the bot's name.
func (s *Slack) Me(ctx context.Context) (string, error) {
	var me struct {
		User   string `json:"user"`
		UserID string `json:"user_id"`
	}
	if err := s.call(ctx, s.bot, "auth.test", map[string]any{}, &me); err != nil {
		return "", err
	}
	s.self = me.UserID
	return me.User, nil
}

// Socket checks that the app-level token can open a Socket Mode connection.
func (s *Slack) Socket(ctx context.Context) error {
	err := s.call(ctx, s.app, "apps.connections.open", map[string]any{}, nil)
	var se *slackErr
	if errors.As(err, &se) {
		return fmt.Errorf("slack refused the app-level token (%s): it starts with xapp- and needs the scope connections:write, with Socket Mode switched on", se.code)
	}
	return err
}

// Run implements Channel. Messages sent while Kite was not connected are
// not delivered later.
func (s *Slack) Run(ctx context.Context, handle func(context.Context, Message)) error {
	if _, err := s.Me(ctx); err != nil {
		var se *slackErr
		if errors.As(err, &se) {
			return fmt.Errorf("slack refused the bot token (%s)", se.code)
		}
		log.Printf("bot slack: %v", err) // the network: the loop below tries again
	}
	failures := 0
	for ctx.Err() == nil {
		start := time.Now()
		err := s.session(ctx, handle)
		if ctx.Err() != nil {
			break
		}
		var se *slackErr
		if errors.As(err, &se) && se.method == "apps.connections.open" {
			return s.Socket(ctx) // the same refusal, in words
		}
		if time.Since(start) > time.Minute {
			failures = 0
		}
		failures++
		if err != nil && !errors.Is(err, errReconnect) {
			log.Printf("bot slack: %v", err)
		}
		if !retry(ctx, failures) {
			break
		}
	}
	return ctx.Err()
}

func (s *Slack) session(ctx context.Context, handle func(context.Context, Message)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var open struct {
		URL string `json:"url"`
	}
	if err := s.call(ctx, s.app, "apps.connections.open", map[string]any{}, &open); err != nil {
		return err
	}
	conn, err := ws.Dial(ctx, open.URL, nil)
	if err != nil {
		return err
	}
	defer conn.Close(1000)
	go func() { <-ctx.Done(); conn.Close(0) }()
	// our own pings keep a quiet connection provably alive
	conn.IdleTimeout = 90 * time.Second
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if conn.Ping() != nil {
					cancel()
					return
				}
			}
		}
	}()

	work, wait := queue(ctx, handle)
	defer wait()
	for {
		raw, err := conn.Read()
		if err != nil {
			return err
		}
		var env struct {
			Type       string          `json:"type"`
			EnvelopeID string          `json:"envelope_id"`
			Payload    json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(raw, &env) != nil {
			continue
		}
		if env.EnvelopeID != "" { // Slack sends it again unless told within 3 seconds
			ack, _ := json.Marshal(map[string]string{"envelope_id": env.EnvelopeID})
			if err := conn.WriteText(ack); err != nil {
				return err
			}
		}
		if env.Type == "disconnect" {
			return errReconnect
		}
		if m, ok := s.event(env.Type, env.Payload); ok {
			select {
			case work <- m:
			default:
				log.Printf("bot slack: too many messages waiting, one dropped")
			}
		}
	}
}

// event turns a Socket Mode envelope into a Message.
func (s *Slack) event(kind string, raw json.RawMessage) (Message, bool) {
	switch kind {
	case "events_api":
		var p struct {
			Event struct {
				Type    string `json:"type"`
				Subtype string `json:"subtype"`
				BotID   string `json:"bot_id"`
				User    string `json:"user"`
				Text    string `json:"text"`
				Channel string `json:"channel"`
				// "im" for a direct message
				ChannelType string `json:"channel_type"`
				// who wrote the message a thread reply belongs to
				ParentUser string `json:"parent_user_id"`
			} `json:"event"`
		}
		e := &p.Event
		if json.Unmarshal(raw, &p) != nil || e.Type != "message" || e.Subtype != "" || e.BotID != "" || e.User == "" || e.User == s.self {
			return Message{}, false
		}
		text := strings.TrimSpace(e.Text)
		mentioned := false
		if s.self != "" && strings.HasPrefix(text, "<@"+s.self+">") { // "@Kite !run ..." is the same as "!run ..."
			mentioned = true
			text = strings.TrimSpace(strings.TrimPrefix(text, "<@"+s.self+">"))
		}
		if text == "" {
			return Message{}, false
		}
		return Message{ChatID: e.Channel, UserID: e.User, Text: slackPlain(text),
			Direct: e.ChannelType == "im", Mentioned: mentioned, ReplyToBot: s.self != "" && e.ParentUser == s.self}, true
	case "interactive":
		var p struct {
			Type string `json:"type"`
			User struct {
				ID       string `json:"id"`
				Username string `json:"username"`
			} `json:"user"`
			Channel struct {
				ID string `json:"id"`
			} `json:"channel"`
			Message struct {
				TS string `json:"ts"`
			} `json:"message"`
			Actions []struct {
				Value string `json:"value"`
			} `json:"actions"`
		}
		if json.Unmarshal(raw, &p) != nil || p.Type != "block_actions" || len(p.Actions) == 0 || p.User.ID == "" || p.Channel.ID == "" {
			return Message{}, false
		}
		return Message{ChatID: p.Channel.ID, UserID: p.User.ID, UserName: p.User.Username, Data: p.Actions[0].Value,
			CallbackID: p.Channel.ID + "|" + p.User.ID, MessageID: p.Message.TS}, true
	}
	return Message{}, false
}

// slackPlain undoes the escaping Slack applies to message text.
func slackPlain(s string) string {
	return strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&").Replace(s)
}

// slackEscape escapes the three characters Slack reads as markup in a
// message's text. Without it "<!channel>" from the agent pings everyone and
// "<https://x|y>" shows a link under a false name; "parse":"none" alone does
// not stop either. plain_text blocks are literal and are not escaped.
func slackEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// Send implements Channel. The text is sent as plain text: nothing in it is
// read as formatting, a mention or a link.
func (s *Slack) Send(ctx context.Context, chatID, text string, buttons [][]Button) (string, error) {
	body := map[string]any{"channel": chatID, "text": slackEscape(text), "mrkdwn": false, "parse": "none", "unfurl_links": false, "unfurl_media": false}
	if len(buttons) > 0 {
		blocks := []map[string]any{{"type": "section", "text": map[string]any{"type": "plain_text", "text": prefix2(text, 2900), "emoji": false}}}
		for _, row := range buttons {
			var els []map[string]any
			for _, b := range row {
				els = append(els, map[string]any{"type": "button", "action_id": b.Data, "value": b.Data,
					"text": map[string]any{"type": "plain_text", "text": oneLine(b.Text, 70), "emoji": false}})
			}
			blocks = append(blocks, map[string]any{"type": "actions", "elements": els})
		}
		body["blocks"] = blocks
	}
	var m struct {
		TS string `json:"ts"`
	}
	if err := s.call(ctx, s.bot, "chat.postMessage", body, &m); err != nil {
		return "", err
	}
	return m.TS, nil
}

// Edit implements Channel.
func (s *Slack) Edit(ctx context.Context, chatID, messageID, text string) error {
	return s.call(ctx, s.bot, "chat.update", map[string]any{"channel": chatID, "ts": messageID, "text": slackEscape(text), "blocks": []any{}, "parse": "none"}, nil)
}

// Ack implements Channel. Slack shows nothing for a settled press, so only
// a refusal is said, to the person who pressed and nobody else.
func (s *Slack) Ack(ctx context.Context, callbackID, text string) error {
	channel, user, ok := strings.Cut(callbackID, "|")
	if !ok || text == "" || text == "OK" {
		return nil
	}
	return s.call(ctx, s.bot, "chat.postEphemeral", map[string]any{"channel": channel, "user": user, "text": slackEscape(text), "parse": "none"}, nil)
}
