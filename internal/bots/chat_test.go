package bots

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/server"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/ws"
)

// testServer is a Kite server whose model asks a question, writes out.txt
// and stops.
func testServer(t *testing.T) (*server.Server, *store.Store) {
	t.Helper()
	llmSrv := askingLLM()
	t.Cleanup(llmSrv.Close)
	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{"fake": {BaseURL: llmSrv.URL, Local: true}}
	cfg.Models = map[string]config.Model{"fake": {Provider: "fake", ID: "f", ContextWindow: 10000, Price: config.Price{Input: 1, Output: 1}}}
	cfg.Tiers = map[string][]string{"fast": {"fake"}, "standard": {"fake"}, "strong": {"fake"}, "long": {"fake"}}
	off := false
	cfg.Updates.Check = &off
	cfg.Server.WorkspaceRoots = []string{os.TempDir()}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return server.New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()}), st
}

// fakeChat is the part of Discord and of Slack a bot talks to: one
// websocket the test pushes events down, and a record of every REST call.
type fakeChat struct {
	t      *testing.T
	mu     sync.Mutex
	conn   *ws.Conn
	conns  int
	calls  []map[string]any // each with "path" and "method"
	got    []map[string]any // what the bot sent over the websocket
	nextID int
	onOpen func(c *ws.Conn)
	refuse int // websocket close code to answer the first connection with
}

func (f *fakeChat) record(r *http.Request) map[string]any {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body == nil {
		body = map[string]any{}
	}
	body["path"], body["method"], body["auth"] = r.URL.Path, r.Method, r.Header.Get("Authorization")
	f.mu.Lock()
	f.calls = append(f.calls, body)
	f.nextID++
	f.mu.Unlock()
	return body
}

func (f *fakeChat) socket(w http.ResponseWriter, r *http.Request) {
	c, err := ws.Accept(w, r)
	if err != nil {
		return
	}
	f.mu.Lock()
	f.conns++
	first := f.conns == 1
	f.mu.Unlock()
	if first && f.refuse != 0 {
		c.Close(f.refuse)
		return
	}
	f.onOpen(c)
	f.mu.Lock()
	f.conn = c
	f.mu.Unlock()
	for {
		raw, err := c.Read()
		if err != nil {
			return
		}
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		f.mu.Lock()
		f.got = append(f.got, m)
		f.mu.Unlock()
		if op, _ := m["op"].(float64); op == 1 { // a Discord heartbeat
			_ = c.WriteText([]byte(`{"op":11}`))
		}
	}
}

func (f *fakeChat) push(v any) {
	f.t.Helper()
	b, _ := json.Marshal(v)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		f.mu.Lock()
		c := f.conn
		f.mu.Unlock()
		if c != nil {
			if err := c.WriteText(b); err != nil {
				f.t.Fatal(err)
			}
			return
		}
		if time.Now().After(deadline) {
			f.t.Fatal("the bot never connected")
		}
	}
}

func (f *fakeChat) waitCall(what string, ok func(map[string]any) bool) map[string]any {
	f.t.Helper()
	return f.wait(what, &f.calls, ok)
}

func (f *fakeChat) wait(what string, list *[]map[string]any, ok func(map[string]any) bool) map[string]any {
	f.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		for _, m := range *list {
			if ok(m) {
				f.mu.Unlock()
				return m
			}
		}
		f.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	b, _ := json.MarshalIndent(*list, "", " ")
	f.t.Fatalf("never saw: %s\nseen: %s", what, b)
	return nil
}

func says(field, s string) func(map[string]any) bool {
	return func(m map[string]any) bool { v, _ := m[field].(string); return strings.Contains(v, s) }
}

func runBot(t *testing.T, ch Channel, dir string) (*store.Store, func()) {
	t.Helper()
	srv, st := testServer(t)
	bot, err := New(ch, config.Bot{Allowed: []string{"U42"}, Workspaces: map[string]string{"proj": dir}, Permission: "workspace-write"}, srv, st)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- bot.Run(ctx) }()
	return st, func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("the bot did not stop")
		}
	}
}

func TestDiscordBot(t *testing.T) {
	f := &fakeChat{t: t, refuse: 1001}
	f.onOpen = func(c *ws.Conn) {
		_ = c.WriteText([]byte(`{"op":10,"d":{"heartbeat_interval":100}}`))
		raw, err := c.Read()
		if err != nil {
			return
		}
		var id struct {
			Op int `json:"op"`
			D  struct {
				Token   string `json:"token"`
				Intents int    `json:"intents"`
			} `json:"d"`
		}
		_ = json.Unmarshal(raw, &id)
		if id.Op != 2 || id.D.Token != "TOKEN" || id.D.Intents != 1<<9|1<<12|1<<15 {
			t.Errorf("identify: %s", raw)
		}
		_ = c.WriteText([]byte(`{"op":0,"t":"READY","s":1,"d":{"user":{"id":"BOT","username":"kite"}}}`))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/gw", f.socket)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body := f.record(r)
		if body["auth"] != "Bot TOKEN" {
			http.Error(w, `{"message":"401: Unauthorized"}`, http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		id := f.nextID
		f.mu.Unlock()
		if strings.Contains(r.URL.Path, "/callback") {
			w.WriteHeader(204)
			return
		}
		fmt.Fprintf(w, `{"id":"m%d","username":"kite"}`, id)
	})
	api := httptest.NewServer(mux)
	defer api.Close()
	ch := NewDiscord("TOKEN")
	ch.API, ch.Gateway = api.URL, "ws"+strings.TrimPrefix(api.URL, "http")+"/gw"
	if name, err := ch.Me(context.Background()); err != nil || name != "kite" {
		t.Fatalf("me: %q %v", name, err)
	}
	dir := t.TempDir()
	st, stop := runBot(t, ch, dir)
	defer stop()

	msg := func(user, channel, text string, bot bool) {
		f.push(map[string]any{"op": 0, "t": "MESSAGE_CREATE", "s": 2, "d": map[string]any{"id": "x", "channel_id": channel, "content": text,
			"author": map[string]any{"id": user, "username": "u" + user, "bot": bot}}})
	}
	// the first connection was closed on the bot; it came back, and it beats
	f.wait("a heartbeat", &f.got, func(m map[string]any) bool { return m["op"] == float64(1) })
	msg("U7", "C7", "!run proj delete everything", false)
	f.waitCall("refusal", func(m map[string]any) bool {
		return m["path"] == "/channels/C7/messages" && says("content", "Your user ID is U7")(m)
	})
	msg("U42", "C1", "!run proj from a bot", true) // other bots are not listened to
	msg("U42", "C1", "!help", false)
	h := f.waitCall("help", says("content", "!run <project> <task>"))
	if strings.Contains(h["content"].(string), "/run") {
		t.Fatalf("help names commands the Telegram way: %s", h["content"])
	}
	if am, _ := h["allowed_mentions"].(map[string]any); am == nil || len(am["parse"].([]any)) != 0 {
		t.Fatalf("a message could ping people: %v", h["allowed_mentions"])
	}
	msg("U42", "C1", "<@BOT> !run proj write out.txt", false)
	f.waitCall("started", says("content", "Started in proj"))
	q := f.waitCall("the question", says("content", "Kite asks: Which word?"))
	rows, _ := q["components"].([]any)
	if len(rows) != 3 {
		t.Fatalf("buttons: %v", q["components"])
	}
	first := rows[0].(map[string]any)["components"].([]any)[0].(map[string]any)
	if first["label"] != "new" {
		t.Fatalf("first button: %v", first)
	}
	press := func(user string) {
		f.push(map[string]any{"op": 0, "t": "INTERACTION_CREATE", "s": 3, "d": map[string]any{"id": "I" + user, "token": "itok", "type": 3, "channel_id": "C1",
			"data": map[string]any{"custom_id": first["custom_id"]}, "member": map[string]any{"user": map[string]any{"id": user, "username": "u" + user}},
			"message": map[string]any{"id": "m9"}}})
	}
	press("U7")
	no := f.waitCall("a stranger's press refused", func(m map[string]any) bool { return m["path"] == "/interactions/IU7/itok/callback" })
	if no["type"] != float64(4) || no["data"].(map[string]any)["flags"] != float64(64) {
		t.Fatalf("refusal: %v", no)
	}
	press("U42")
	if ok := f.waitCall("the press settled", func(m map[string]any) bool { return m["path"] == "/interactions/IU42/itok/callback" }); ok["type"] != float64(6) {
		t.Fatalf("ack: %v", ok)
	}
	f.waitCall("the question marked answered", func(m map[string]any) bool {
		return m["method"] == "PATCH" && says("content", `Answered "new"`)(m)
	})
	f.waitCall("the finished run", says("content", "Wrote out.txt."))
	if b, _ := os.ReadFile(filepath.Join(dir, "out.txt")); string(b) != "new\n" {
		t.Fatalf("out.txt: %q", b)
	}
	list, _ := st.ListSessions(context.Background(), 10, "")
	if len(list) != 1 || list[0].Permission != "workspace-write" {
		t.Fatalf("sessions: %+v", list)
	}

	// a long text goes out in parts, none over Discord's limit
	long := strings.Repeat("line of text\n", 400)
	if _, err := ch.Send(context.Background(), "CL", long, [][]Button{{{Text: "A", Data: "a"}}}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	var joined string
	parts, withButtons := 0, 0
	for _, c := range f.calls {
		if c["path"] == "/channels/CL/messages" {
			s := c["content"].(string)
			if len(s) > 2000 {
				t.Errorf("a part of %d bytes", len(s))
			}
			joined += s
			parts++
			if c["components"] != nil {
				withButtons++
			}
		}
	}
	f.mu.Unlock()
	if joined != long || parts < 3 || withButtons != 1 {
		t.Fatalf("long text: %d parts, %d with buttons, whole=%v", parts, withButtons, joined == long)
	}
}

func TestDiscordRefusedForGood(t *testing.T) {
	f := &fakeChat{t: t, refuse: 4014}
	mux := http.NewServeMux()
	mux.HandleFunc("/gw", f.socket)
	api := httptest.NewServer(mux)
	defer api.Close()
	ch := NewDiscord("TOKEN")
	ch.API, ch.Gateway = api.URL, "ws"+strings.TrimPrefix(api.URL, "http")+"/gw"
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	err := ch.Run(ctx, func(context.Context, Message) {})
	if err == nil || !strings.Contains(err.Error(), "Message Content Intent") {
		t.Fatalf("refused intents: %v", err)
	}
	f.mu.Lock()
	conns := f.conns
	f.mu.Unlock()
	if conns != 1 {
		t.Fatalf("the bot tried again %d times", conns-1)
	}
}

func TestSlackBot(t *testing.T) {
	f := &fakeChat{t: t, onOpen: func(c *ws.Conn) { _ = c.WriteText([]byte(`{"type":"hello"}`)) }}
	mux := http.NewServeMux()
	mux.HandleFunc("/socket", f.socket)
	var api *httptest.Server
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body := f.record(r)
		f.mu.Lock()
		id := f.nextID
		f.mu.Unlock()
		want := "Bearer xoxb-BOT"
		if r.URL.Path == "/apps.connections.open" {
			want = "Bearer xapp-APP"
		}
		switch {
		case body["auth"] != want:
			fmt.Fprint(w, `{"ok":false,"error":"invalid_auth"}`)
		case r.URL.Path == "/apps.connections.open":
			fmt.Fprintf(w, `{"ok":true,"url":"ws%s/socket"}`, strings.TrimPrefix(api.URL, "http"))
		case r.URL.Path == "/auth.test":
			fmt.Fprint(w, `{"ok":true,"user":"kite","user_id":"UBOT"}`)
		default:
			fmt.Fprintf(w, `{"ok":true,"ts":"17.%d"}`, id)
		}
	})
	api = httptest.NewServer(mux)
	defer api.Close()

	// the wrong kind of token ends the bot with words, not a retry loop
	bad := NewSlack("xoxb-BOT", "xapp-WRONG")
	bad.API = api.URL
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	err := bad.Run(ctx, func(context.Context, Message) {})
	cancel()
	if err == nil || !strings.Contains(err.Error(), "app-level token") {
		t.Fatalf("a bad app token: %v", err)
	}

	ch := NewSlack("xoxb-BOT", "xapp-APP")
	ch.API = api.URL
	dir := t.TempDir()
	st, stop := runBot(t, ch, dir)
	defer stop()

	n := 0
	event := func(ev map[string]any) {
		n++
		ev["type"] = "message"
		if _, ok := ev["channel_type"]; !ok {
			ev["channel_type"] = "im" // a direct message, unless the test says otherwise
		}
		f.push(map[string]any{"type": "events_api", "envelope_id": fmt.Sprintf("e%d", n), "payload": map[string]any{"event": ev}})
	}
	event(map[string]any{"user": "U7", "channel": "C7", "text": "!run proj delete everything"})
	f.waitCall("refusal", func(m map[string]any) bool { return m["channel"] == "C7" && says("text", "Your user ID is U7")(m) })
	f.wait("the envelope acknowledged", &f.got, func(m map[string]any) bool { return m["envelope_id"] == "e1" })
	event(map[string]any{"user": "U42", "channel": "C1", "text": "!run proj from a bot", "bot_id": "B1"})
	event(map[string]any{"user": "U42", "channel": "C1", "text": "!run proj edited", "subtype": "message_changed"})
	event(map[string]any{"user": "U42", "channel": "C1", "text": "!run nowhere a &lt;b&gt; task"})
	f.waitCall("unknown project", says("text", `No project "nowhere"`))
	event(map[string]any{"user": "U42", "channel": "C1", "text": "<@UBOT> !run proj write out.txt"})
	f.waitCall("started", says("text", "Started in proj"))
	q := f.waitCall("the question", says("text", "Kite asks: Which word?"))
	if q["mrkdwn"] != false || q["parse"] != "none" {
		t.Fatalf("the text could be read as formatting: %v", q)
	}
	blocks, _ := q["blocks"].([]any)
	if len(blocks) != 4 { // the text and three rows of buttons
		t.Fatalf("blocks: %v", q["blocks"])
	}
	first := blocks[1].(map[string]any)["elements"].([]any)[0].(map[string]any)
	if first["text"].(map[string]any)["text"] != "new" {
		t.Fatalf("first button: %v", first)
	}
	press := func(user string) {
		n++
		f.push(map[string]any{"type": "interactive", "envelope_id": fmt.Sprintf("e%d", n), "payload": map[string]any{"type": "block_actions",
			"user": map[string]any{"id": user, "username": "u"}, "channel": map[string]any{"id": "C1"}, "message": map[string]any{"ts": q["ts"]},
			"actions": []any{map[string]any{"action_id": first["action_id"], "value": first["value"]}}}})
	}
	press("U7")
	f.waitCall("a stranger's press refused", func(m map[string]any) bool {
		return m["path"] == "/chat.postEphemeral" && m["user"] == "U7" && says("text", "Not allowed")(m)
	})
	press("U42")
	f.waitCall("the question marked answered", func(m map[string]any) bool {
		return m["path"] == "/chat.update" && says("text", `Answered "new"`)(m)
	})
	f.waitCall("the finished run", says("text", "Wrote out.txt."))
	if b, _ := os.ReadFile(filepath.Join(dir, "out.txt")); string(b) != "new\n" {
		t.Fatalf("out.txt: %q", b)
	}
	list, _ := st.ListSessions(context.Background(), 10, "")
	if len(list) != 1 {
		t.Fatalf("expected one run, got %d", len(list))
	}

	// Slack asks for a new connection; the bot opens one and goes on
	f.push(map[string]any{"type": "disconnect", "reason": "refresh_requested"})
	f.mu.Lock()
	f.conn = nil
	f.mu.Unlock()
	event(map[string]any{"user": "U42", "channel": "C1", "text": "!projects"})
	f.waitCall("an answer on the new connection", says("text", "Projects: proj"))
	f.mu.Lock()
	conns := f.conns
	f.mu.Unlock()
	if conns != 2 {
		t.Fatalf("connections: %d", conns)
	}
}

func TestCheck(t *testing.T) {
	ctx := context.Background()
	lines, ok := Check(ctx, config.Bots{}, nil, false, "")
	if !ok || len(lines) != 1 || !strings.Contains(lines[0], "no bots are configured") {
		t.Fatalf("nothing configured: %v %v", lines, ok)
	}
	if lines, ok := Check(ctx, config.Bots{}, nil, true, "slack"); ok || !strings.Contains(lines[0], "no bots.slack section") {
		t.Fatalf("a bot that is not configured: %v %v", lines, ok)
	}
	// without the vault no bot can have its token, and each says so
	cfg := config.Bots{Telegram: &config.Bot{Allowed: []string{"1"}, Workspaces: map[string]string{"p": "/p"}}, Discord: &config.Bot{}}
	lines, ok = Check(ctx, cfg, nil, false, "")
	if ok || len(lines) != 2 || !strings.HasPrefix(lines[0], "telegram: off: the vault is locked") || !strings.HasPrefix(lines[1], "discord: off: ") {
		t.Fatalf("locked vault: %v %v", lines, ok)
	}
	if lines, _ := Check(ctx, cfg, nil, false, "discord"); len(lines) != 1 || !strings.HasPrefix(lines[0], "discord: ") {
		t.Fatalf("one platform: %v", lines)
	}

	// the parts of a test against the services
	f := &fakeChat{t: t}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.record(r)
		if r.URL.Path == "/apps.connections.open" && r.Header.Get("Authorization") != "Bearer xapp-APP" {
			fmt.Fprint(w, `{"ok":false,"error":"not_allowed_token_type"}`)
			return
		}
		fmt.Fprint(w, `{"ok":true,"user":"kite","user_id":"UBOT","url":"wss://example.invalid"}`)
	}))
	defer api.Close()
	good, bad := NewSlack("xoxb-BOT", "xapp-APP"), NewSlack("xoxb-BOT", "xoxb-BOT")
	good.API, bad.API = api.URL, api.URL
	if err := good.Socket(ctx); err != nil {
		t.Fatal(err)
	}
	if err := bad.Socket(ctx); err == nil || !strings.Contains(err.Error(), "not_allowed_token_type") || !strings.Contains(err.Error(), "xapp-") {
		t.Fatalf("a bot token in place of the app token: %v", err)
	}
}
