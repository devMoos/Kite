package bots

import (
	"context"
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

// recorder is a Channel that keeps what the bot sent.
type recorder struct {
	mu   sync.Mutex
	sent []string
}

func (r *recorder) Name() string                                              { return "discord" }
func (r *recorder) Prefix() string                                            { return "!" }
func (r *recorder) Run(context.Context, func(context.Context, Message)) error { return nil }
func (r *recorder) Edit(context.Context, string, string, string) error        { return nil }
func (r *recorder) Ack(context.Context, string, string) error                 { return nil }
func (r *recorder) Send(_ context.Context, chat, text string, _ [][]Button) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, chat+": "+text)
	return "m1", nil
}
func (r *recorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.sent
	r.sent = nil
	return out
}

// idleBackend has no tasks; a continuation would be reported as started.
type idleBackend struct {
	continued []string
	pending   []agent.ApprovalRequest
}

func (b *idleBackend) StartTask(context.Context, server.TaskRequest) (store.Session, error) {
	return store.Session{}, nil
}
func (b *idleBackend) Continue(_ context.Context, id, msg string) (bool, error) {
	b.continued = append(b.continued, msg)
	return true, nil
}
func (b *idleBackend) Busy(string) bool                                             { return false }
func (b *idleBackend) Pending(string) []agent.ApprovalRequest                       { return b.pending }
func (b *idleBackend) Answer(context.Context, string, string, string, string) error { return nil }
func (b *idleBackend) Cancel(string) bool                                           { return false }
func (b *idleBackend) SubscribeNotifications() (<-chan agent.Event, func()) {
	return make(chan agent.Event), func() {}
}

// In a channel the bot answers only commands, mentions and replies to it,
// never tells a stranger anything there, and continues a task only from a
// private conversation or a reply to its own message.
func TestBotKeepsOutOfChannelTalk(t *testing.T) {
	ch, be := &recorder{}, &idleBackend{}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	b, err := New(ch, config.Bot{Allowed: []string{"U42"}, Workspaces: map[string]string{"proj": t.TempDir()}}, be, st)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	b.last["C1"], b.last["D1"] = "ses_1", "ses_1"

	b.handle(ctx, Message{ChatID: "C1", UserID: "U42", Text: "lunch anyone?"})
	b.handle(ctx, Message{ChatID: "C1", UserID: "U7", Text: "!run proj rm -rf"})
	b.handle(ctx, Message{ChatID: "C1", UserID: "U7", Text: "hey bot", Mentioned: true})
	if got := ch.take(); len(got) != 0 {
		t.Fatalf("the bot spoke in the channel: %q", got)
	}
	b.handle(ctx, Message{ChatID: "C1", UserID: "U42", Text: "go on with it", Mentioned: true})
	if len(be.continued) != 0 {
		t.Fatal("a mention in passing continued a task")
	}
	if got := ch.take(); len(got) != 1 || !strings.Contains(got[0], "!run") {
		t.Fatalf("a mention without a command gets the help: %q", got)
	}
	b.handle(ctx, Message{ChatID: "C1", UserID: "U42", Text: "yes, do it", ReplyToBot: true})
	b.handle(ctx, Message{ChatID: "D1", UserID: "U42", Text: "and the tests", Direct: true})
	if len(be.continued) != 2 {
		t.Fatalf("a reply to the bot and a direct message should continue: %q", be.continued)
	}
	time.Sleep(50 * time.Millisecond) // the watchers of the continued tasks
	ch.take()
	b.handle(ctx, Message{ChatID: "D7", UserID: "U7", Text: "hello", Direct: true})
	if got := ch.take(); len(got) != 1 || !strings.Contains(got[0], "U7") {
		t.Fatalf("a stranger in a direct message is told their ID: %q", got)
	}
}

// channels, guilds and dm_only limit where the bot listens; an approval
// names a secret by number, not by name.
func TestBotListensOnlyWhereItIsAllowed(t *testing.T) {
	ch, be := &recorder{}, &idleBackend{}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Bot{Allowed: []string{"U42"}, Workspaces: map[string]string{"proj": t.TempDir()}, Channels: []string{"C1"}, Guilds: []string{"G1"}}
	b, err := New(ch, cfg, be, st)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	b.handle(ctx, Message{ChatID: "C2", UserID: "U42", Text: "!projects"})
	b.handle(ctx, Message{ChatID: "C1", GuildID: "G2", UserID: "U42", Text: "!projects"})
	if got := ch.take(); len(got) != 0 {
		t.Fatalf("the bot answered outside its channels: %q", got)
	}
	b.handle(ctx, Message{ChatID: "C1", GuildID: "G1", UserID: "U42", Text: "!projects"})
	b.handle(ctx, Message{ChatID: "D1", UserID: "U42", Text: "!projects", Direct: true})
	if got := ch.take(); len(got) != 2 {
		t.Fatalf("the bot did not answer in its channel and a direct message: %q", got)
	}
	cfg.DMOnly = true
	dm, _ := New(ch, cfg, be, st)
	dm.handle(ctx, Message{ChatID: "C1", GuildID: "G1", UserID: "U42", Text: "!projects"})
	if got := ch.take(); len(got) != 0 {
		t.Fatalf("a dm_only bot answered in a channel: %q", got)
	}
	be.pending = []agent.ApprovalRequest{{ID: "apr_1", SessionID: "ses_1", Secret: "STRIPE_LIVE_KEY", Target: "shell:curl"}}
	b.showPending(ctx, "D1", "ses_1", "")
	got := strings.Join(ch.take(), "\n")
	if strings.Contains(got, "STRIPE") || !strings.Contains(got, "secret #1") {
		t.Fatalf("an approval in a chat: %q", got)
	}
}
