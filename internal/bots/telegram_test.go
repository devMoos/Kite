package bots

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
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
)

var _ Backend = (*server.Server)(nil)

// askingLLM asks the user a question, then writes out.txt, then stops.
func askingLLM() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Tools    []any `json:"tools"`
			Messages []struct {
				Role string `json:"role"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		results := 0
		for _, m := range req.Messages {
			if m.Role == "tool" {
				results++
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		call := func(name string, args map[string]any) {
			a, _ := json.Marshal(args)
			delta, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"finish_reason": "tool_calls", "delta": map[string]any{
				"tool_calls": []any{map[string]any{"index": 0, "id": fmt.Sprintf("c%d", results), "type": "function", "function": map[string]any{"name": name, "arguments": string(a)}}}}}}})
			fmt.Fprintf(w, "data: %s\n\n", delta)
		}
		switch {
		case len(req.Tools) == 0:
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"title"},"finish_reason":"stop"}]}`+"\n\n")
		case results == 0:
			call("ask_user", map[string]any{"question": "Which word?", "options": []string{"new", "old"}})
		case results == 1:
			call("write_file", map[string]any{"path": "out.txt", "content": "new\n"})
		default:
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"Wrote out.txt."},"finish_reason":"stop"}]}`+"\n\n")
		}
		fmt.Fprint(w, `data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5}}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
}

// fakeTelegram is enough of the Bot API: updates are queued with push, and
// everything the bot calls is recorded.
type fakeTelegram struct {
	mu      sync.Mutex
	updates []map[string]any
	nextID  int64
	sent    []map[string]any // sendMessage and editMessageText bodies, with "method"
	acks    []string
	msgID   int64
	polls   int // getUpdates calls
}

func (f *fakeTelegram) push(u map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	u["update_id"] = f.nextID
	f.updates = append(f.updates, u)
}

func (f *fakeTelegram) text(from int64, chat int64, text string) {
	f.push(map[string]any{"message": map[string]any{"message_id": 1, "from": map[string]any{"id": from, "username": "u"}, "chat": map[string]any{"id": chat, "type": "private"}, "text": text}})
}

func (f *fakeTelegram) press(from, chat int64, data string) {
	f.push(map[string]any{"callback_query": map[string]any{"id": "cb1", "from": map[string]any{"id": from, "username": "u"}, "data": data,
		"message": map[string]any{"message_id": 9, "chat": map[string]any{"id": chat}}}})
}

func (f *fakeTelegram) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, "/botTOKEN/") {
		http.Error(w, `{"ok":false,"description":"Unauthorized"}`, http.StatusUnauthorized)
		return
	}
	method := strings.TrimPrefix(r.URL.Path, "/botTOKEN/")
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	reply := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": v}) }
	switch method {
	case "getUpdates":
		f.mu.Lock()
		f.polls++
		f.mu.Unlock()
		offset, _ := body["offset"].(float64)
		deadline := time.Now().Add(300 * time.Millisecond)
		for {
			f.mu.Lock()
			var out []map[string]any
			for _, u := range f.updates {
				if id := u["update_id"].(int64); offset == -1 || float64(id) >= offset {
					out = append(out, u)
				}
			}
			if offset == -1 && len(out) > 1 {
				out = out[len(out)-1:]
			}
			f.mu.Unlock()
			if len(out) > 0 || offset == -1 || time.Now().After(deadline) {
				reply(out)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	case "sendMessage", "editMessageText":
		f.mu.Lock()
		body["method"] = method
		f.sent = append(f.sent, body)
		f.msgID++
		id := f.msgID
		f.mu.Unlock()
		reply(map[string]any{"message_id": id, "chat": map[string]any{"id": 1}})
	case "answerCallbackQuery":
		f.mu.Lock()
		f.acks = append(f.acks, fmt.Sprint(body["text"]))
		f.mu.Unlock()
		reply(true)
	default:
		reply(map[string]any{})
	}
}

// waitFor waits until a sent message satisfies ok and returns it.
func (f *fakeTelegram) waitFor(t *testing.T, what string, ok func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		for _, m := range f.sent {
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
	b, _ := json.MarshalIndent(f.sent, "", " ")
	t.Fatalf("no message: %s\nsent: %s", what, b)
	return nil
}

func contains(s string) func(map[string]any) bool {
	return func(m map[string]any) bool { v, _ := m["text"].(string); return strings.Contains(v, s) }
}

func TestTelegramBot(t *testing.T) {
	llmSrv := askingLLM()
	defer llmSrv.Close()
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
	defer st.Close()
	srv := server.New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()})
	ws := t.TempDir()

	// what a bot may not be
	ch := NewTelegram("TOKEN")
	if _, err := New(ch, config.Bot{Workspaces: map[string]string{"p": ws}}, srv, st); err == nil {
		t.Fatal("a bot without an allow list was accepted")
	}
	if _, err := New(ch, config.Bot{Allowed: []string{"42"}}, srv, st); err == nil {
		t.Fatal("a bot without projects was accepted")
	}
	if _, err := New(ch, config.Bot{Allowed: []string{"42"}, Workspaces: map[string]string{"p": ws}, Permission: "full"}, srv, st); err == nil {
		t.Fatal("a bot with full permission was accepted")
	}

	tg := &fakeTelegram{}
	// a message from before the bot started is skipped
	tg.text(42, 100, "/run proj stale task")
	api := httptest.NewServer(tg)
	defer api.Close()
	ch.API, ch.PollSeconds = api.URL, 1
	bot, err := New(ch, config.Bot{Allowed: []string{"42"}, Workspaces: map[string]string{"proj": ws}, Permission: "workspace-write"}, srv, st)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- bot.Run(ctx) }()
	// messages sent before the bot skipped the backlog would be skipped too
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		tg.mu.Lock()
		polls := tg.polls
		tg.mu.Unlock()
		if polls >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the bot never polled")
		}
	}

	// a stranger is turned away with their ID
	tg.text(7, 700, "/run proj delete everything")
	tg.waitFor(t, "refusal", func(m map[string]any) bool {
		return fmt.Sprint(m["chat_id"]) == "700" && strings.Contains(m["text"].(string), "Your user ID is 7")
	})
	tg.text(42, 100, "/run nowhere do it")
	tg.waitFor(t, "unknown project", contains(`No project "nowhere"`))

	tg.text(42, 100, "/run proj write out.txt")
	tg.waitFor(t, "started", contains("Started in proj"))
	q := tg.waitFor(t, "the question with buttons", contains("Kite asks: Which word?"))
	kb, _ := q["reply_markup"].(map[string]any)["inline_keyboard"].([]any)
	if len(kb) != 3 {
		t.Fatalf("buttons: %v", q["reply_markup"])
	}
	first := kb[0].([]any)[0].(map[string]any)
	if first["text"] != "new" {
		t.Fatalf("first option: %v", first)
	}
	// someone else's press does nothing
	tg.press(7, 100, first["callback_data"].(string))
	tg.press(42, 100, first["callback_data"].(string))
	tg.waitFor(t, "the question marked answered", func(m map[string]any) bool {
		return m["method"] == "editMessageText" && strings.Contains(m["text"].(string), `Answered "new"`)
	})
	tg.waitFor(t, "the finished run", contains("Wrote out.txt."))
	if b, _ := os.ReadFile(filepath.Join(ws, "out.txt")); string(b) != "new\n" {
		t.Fatalf("out.txt: %q", b)
	}
	tg.mu.Lock()
	acks := strings.Join(tg.acks, ",")
	stale := false
	for _, m := range tg.sent {
		if strings.Contains(fmt.Sprint(m["text"]), "stale") {
			stale = true
		}
	}
	tg.mu.Unlock()
	if !strings.Contains(acks, "Not allowed") || !strings.Contains(acks, "OK") {
		t.Fatalf("acks: %s", acks)
	}
	list, _ := st.ListSessions(ctx, 10, "")
	if len(list) != 1 || stale {
		t.Fatalf("expected one run (the stale /run skipped): %d sessions", len(list))
	}
	if list[0].Permission != "workspace-write" || filepath.Base(list[0].Workspace) != filepath.Base(ws) {
		t.Fatalf("session: %+v", list[0])
	}

	tg.text(42, 100, "/status")
	tg.waitFor(t, "status", contains(list[0].ID+": "))
	tg.text(42, 100, "/projects")
	tg.waitFor(t, "projects", contains("Projects: proj"))

	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the bot did not stop")
	}
}
