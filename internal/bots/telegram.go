package bots

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// TelegramAPI is the Bot API's address; tests point it elsewhere.
const TelegramAPI = "https://api.telegram.org"

// Telegram is a bot on Telegram, using long polling: Kite needs no public
// address.
type Telegram struct {
	token string
	// API is the Bot API's address (default TelegramAPI).
	API string
	// PollSeconds is how long one getUpdates call waits for news (default 30).
	PollSeconds int
	hc          *http.Client
	self        tgUser // the bot itself, from getMe
}

// NewTelegram returns a Telegram channel for a bot token from @BotFather.
func NewTelegram(token string) *Telegram {
	return &Telegram{token: token, API: TelegramAPI, PollSeconds: 30, hc: &http.Client{Timeout: 90 * time.Second}}
}

// Name implements Channel.
func (t *Telegram) Name() string { return "telegram" }

// call posts to a Bot API method. Errors never carry the URL: it holds the
// token.
func (t *Telegram) call(ctx context.Context, method string, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.API+"/bot"+t.token+"/"+method, bytes.NewReader(b))
	if err != nil {
		return fmt.Errorf("telegram %s: bad request", method)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("telegram %s: %v", method, err)
	}
	defer resp.Body.Close()
	var r struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		Description string          `json:"description"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 8<<20)).Decode(&r); err != nil {
		return fmt.Errorf("telegram %s: HTTP %d", method, resp.StatusCode)
	}
	if !r.OK {
		return fmt.Errorf("telegram %s: %s", method, r.Description)
	}
	if out != nil {
		return json.Unmarshal(r.Result, out)
	}
	return nil
}

// Me checks the token and returns the bot's username.
func (t *Telegram) Me(ctx context.Context) (string, error) {
	var me struct {
		Username string `json:"username"`
	}
	err := t.call(ctx, "getMe", map[string]any{}, &me)
	return me.Username, err
}

type tgUser struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	First    string `json:"first_name"`
}

type tgMessage struct {
	MessageID int64   `json:"message_id"`
	From      *tgUser `json:"from"`
	Chat      struct {
		ID   int64  `json:"id"`
		Type string `json:"type"` // "private" for a direct conversation
	} `json:"chat"`
	Text    string     `json:"text"`
	ReplyTo *tgMessage `json:"reply_to_message"`
}

// message turns a Telegram message into a Message.
func (t *Telegram) message(m *tgMessage) Message {
	out := Message{ChatID: strconv.FormatInt(m.Chat.ID, 10), UserID: strconv.FormatInt(m.From.ID, 10),
		UserName: name(m.From), Text: m.Text, Direct: m.Chat.Type == "private"}
	if t.self.Username != "" && strings.Contains(strings.ToLower(m.Text), "@"+strings.ToLower(t.self.Username)) {
		out.Mentioned = true
		out.Text = strings.TrimSpace(strings.NewReplacer("@"+t.self.Username, "", "@"+strings.ToLower(t.self.Username), "").Replace(m.Text))
	}
	out.ReplyToBot = t.self.ID != 0 && m.ReplyTo != nil && m.ReplyTo.From != nil && m.ReplyTo.From.ID == t.self.ID
	return out
}

type tgUpdate struct {
	UpdateID int64      `json:"update_id"`
	Message  *tgMessage `json:"message"`
	Callback *struct {
		ID      string     `json:"id"`
		From    tgUser     `json:"from"`
		Message *tgMessage `json:"message"`
		Data    string     `json:"data"`
	} `json:"callback_query"`
}

func name(u *tgUser) string {
	if u.Username != "" {
		return "@" + u.Username
	}
	return u.First
}

// Run implements Channel. Messages sent while Kite was not running are
// skipped: an old /run should not start by surprise.
func (t *Telegram) Run(ctx context.Context, handle func(context.Context, Message)) error {
	var offset int64
	_ = t.call(ctx, "getMe", map[string]any{}, &t.self) // to know a mention of, or a reply to, the bot
	var latest []tgUpdate
	if err := t.call(ctx, "getUpdates", map[string]any{"offset": -1, "timeout": 0}, &latest); err == nil && len(latest) > 0 {
		offset = latest[len(latest)-1].UpdateID + 1
	}
	failures := 0
	for ctx.Err() == nil {
		var ups []tgUpdate
		err := t.call(ctx, "getUpdates", map[string]any{"offset": offset, "timeout": t.PollSeconds, "allowed_updates": []string{"message", "callback_query"}}, &ups)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			failures++
			log.Printf("bot telegram: %v", err)
			if !retry(ctx, failures) {
				break
			}
			continue
		}
		failures = 0
		for _, u := range ups {
			offset = u.UpdateID + 1
			switch {
			case u.Message != nil && u.Message.From != nil:
				handle(ctx, t.message(u.Message))
			case u.Callback != nil && u.Callback.Message != nil:
				handle(ctx, Message{ChatID: strconv.FormatInt(u.Callback.Message.Chat.ID, 10), UserID: strconv.FormatInt(u.Callback.From.ID, 10),
					UserName: name(&u.Callback.From), Data: u.Callback.Data, CallbackID: u.Callback.ID,
					MessageID: strconv.FormatInt(u.Callback.Message.MessageID, 10)})
			}
		}
	}
	return ctx.Err()
}

// Send implements Channel.
func (t *Telegram) Send(ctx context.Context, chatID, text string, buttons [][]Button) (string, error) {
	body := map[string]any{"chat_id": chatID, "text": text, "link_preview_options": map[string]any{"is_disabled": true}}
	if len(buttons) > 0 {
		rows := make([][]map[string]string, 0, len(buttons))
		for _, row := range buttons {
			r := make([]map[string]string, 0, len(row))
			for _, b := range row {
				r = append(r, map[string]string{"text": b.Text, "callback_data": b.Data})
			}
			rows = append(rows, r)
		}
		body["reply_markup"] = map[string]any{"inline_keyboard": rows}
	}
	var m tgMessage
	if err := t.call(ctx, "sendMessage", body, &m); err != nil {
		return "", err
	}
	return strconv.FormatInt(m.MessageID, 10), nil
}

// Edit implements Channel.
func (t *Telegram) Edit(ctx context.Context, chatID, messageID, text string) error {
	id, err := strconv.ParseInt(messageID, 10, 64)
	if err != nil {
		return err
	}
	return t.call(ctx, "editMessageText", map[string]any{"chat_id": chatID, "message_id": id, "text": text}, nil)
}

// Ack implements Channel.
func (t *Telegram) Ack(ctx context.Context, callbackID, text string) error {
	return t.call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": callbackID, "text": text}, nil)
}
