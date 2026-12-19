// Package bots lets people start and follow Kite tasks from a chat:
// Telegram, Discord and Slack through the same core. A bot takes orders only from
// the user IDs its config allows, runs tasks only in the workspaces its
// config names, never with more than workspace-write, and goes through the
// same server checks, approvals and audit log as the HTTP API.
package bots

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/server"
	"github.com/devmoos/kite/internal/store"
)

// Backend is what a bot drives: *server.Server.
type Backend interface {
	StartTask(ctx context.Context, req server.TaskRequest) (store.Session, error)
	Continue(ctx context.Context, sessionID, message string) (bool, error)
	Busy(sessionID string) bool
	Pending(sessionID string) []agent.ApprovalRequest
	Answer(ctx context.Context, sessionID, approvalID, decision, text string) error
	Cancel(sessionID string) bool
	SubscribeNotifications() (<-chan agent.Event, func())
}

// Message is something a person did in a chat: a text, or a press on a
// button (Data set, with CallbackID to acknowledge it).
type Message struct {
	ChatID     string
	UserID     string
	UserName   string
	Text       string
	Data       string
	CallbackID string
	MessageID  string // the message the pressed button belongs to
	// Direct is a private conversation with the bot; otherwise the message
	// was written in a channel or group others read.
	Direct bool
	// Mentioned is a message that names the bot (@Kite ...).
	Mentioned bool
	// ReplyToBot is a reply to one of the bot's own messages.
	ReplyToBot bool
	// GuildID is the Discord server a channel message came from.
	GuildID string
}

// Button is an inline button; Data comes back in a Message when pressed.
type Button struct {
	Text string
	Data string
}

// Channel is one chat platform.
type Channel interface {
	// Name is the platform: telegram, discord, slack.
	Name() string
	// Run receives messages and hands each to handle until ctx ends.
	Run(ctx context.Context, handle func(context.Context, Message)) error
	// Send posts text with optional rows of buttons and returns the
	// message's id.
	Send(ctx context.Context, chatID, text string, buttons [][]Button) (string, error)
	// Edit replaces a message's text and removes its buttons.
	Edit(ctx context.Context, chatID, messageID, text string) error
	// Ack answers a button press (a short note shown to the person).
	Ack(ctx context.Context, callbackID, text string) error
}

// maxText is the longest message a bot sends (Telegram allows 4096).
const maxText = 3500

// Bot connects a channel to the server.
type Bot struct {
	ch    Channel
	cfg   config.Bot
	be    Backend
	st    *store.Store
	perm  string
	pre   string // what a command starts with in this chat
	allow map[string]bool

	mu    sync.Mutex
	owner map[string]string // session -> chat that started it
	last  map[string]string // chat -> its latest session
	// secretNos number the secrets named in approvals
	secretNos map[string]int
	shown     map[string]bool      // approval ids already posted
	buttons   map[string]buttonRef // token -> what a button answers
	waiting   map[string]buttonRef // chat -> the question its next text answers
}

type buttonRef struct {
	session, approval, chat, message string
	options                          []string
	question                         bool
}

// New checks a bot's configuration and returns the bot.
func New(ch Channel, cfg config.Bot, be Backend, st *store.Store) (*Bot, error) {
	b := &Bot{ch: ch, cfg: cfg, be: be, st: st, allow: map[string]bool{},
		owner: map[string]string{}, last: map[string]string{}, shown: map[string]bool{}, buttons: map[string]buttonRef{}, waiting: map[string]buttonRef{}}
	b.pre = "/"
	if p, ok := ch.(interface{ Prefix() string }); ok && p.Prefix() != "" {
		b.pre = p.Prefix()
	}
	for _, id := range cfg.Allowed {
		if id = strings.TrimSpace(id); id != "" {
			b.allow[id] = true
		}
	}
	if len(b.allow) == 0 {
		return nil, fmt.Errorf("bots.%s.allowed is empty: list the user IDs the bot may take orders from", ch.Name())
	}
	if len(cfg.Workspaces) == 0 {
		return nil, fmt.Errorf("bots.%s.workspaces is empty: name at least one project, e.g. web: /home/you/web", ch.Name())
	}
	b.perm = cfg.Permission
	if b.perm == "" {
		b.perm = "read-only"
	}
	if r := config.PermissionRank(b.perm); r < 0 || r > config.PermissionRank("workspace-write") {
		return nil, fmt.Errorf("bots.%s.permission must be read-only or workspace-write", ch.Name())
	}
	return b, nil
}

// Run serves the chat until ctx ends.
func (b *Bot) Run(ctx context.Context) error {
	events, stop := b.be.SubscribeNotifications()
	defer stop()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case ev := <-events:
				b.notify(ctx, ev)
			}
		}
	}()
	return b.ch.Run(ctx, b.handle)
}

const help = `Kite runs tasks in your projects.

/run <project> <task>  start a task
/projects              the projects you can name
/status                your latest task
/stop                  stop your latest task
/sessions              recent tasks

When a task needs your approval, it asks here with buttons. When it asks a question, reply with your answer. A plain message after a task has finished continues it.`

// placeAllowed reports whether the bot listens where a message came from:
// direct messages always; a channel unless dm_only is set, and only one on
// the channels and guilds lists when they are set.
func (b *Bot) placeAllowed(m Message) bool {
	if m.Direct {
		return true
	}
	if b.cfg.DMOnly {
		return false
	}
	if len(b.cfg.Channels) > 0 && !slices.Contains(b.cfg.Channels, m.ChatID) {
		return false
	}
	return len(b.cfg.Guilds) == 0 || m.GuildID == "" || slices.Contains(b.cfg.Guilds, m.GuildID)
}

func (b *Bot) handle(ctx context.Context, m Message) {
	if !b.placeAllowed(m) {
		return
	}
	text := strings.TrimSpace(m.Text)
	command := strings.HasPrefix(text, "/") || b.pre != "/" && strings.HasPrefix(text, b.pre)
	// In a channel, the bot answers only what is meant for it: a command, a
	// mention, or a reply to its own message. Everything else people say
	// there is theirs.
	if !m.Direct && m.CallbackID == "" && !command && !m.Mentioned && !m.ReplyToBot {
		return
	}
	if !b.allow[m.UserID] {
		if m.CallbackID != "" {
			_ = b.ch.Ack(ctx, m.CallbackID, "Not allowed")
			return
		}
		if m.Direct {
			b.say(ctx, m.ChatID, fmt.Sprintf("This bot takes orders only from people in its allow list. Your user ID is %s; the owner can add it to bots.%s.allowed.", m.UserID, b.ch.Name()))
		}
		// in a channel, a stranger gets no answer: nobody else there
		// needs to see who may use the bot, or anyone's user ID
		return
	}
	if m.CallbackID != "" {
		b.press(ctx, m)
		return
	}
	if text == "" {
		return
	}
	if b.pre != "/" && strings.HasPrefix(text, b.pre) {
		text = "/" + strings.TrimPrefix(text, b.pre)
	}
	if strings.HasPrefix(text, "/") {
		b.command(ctx, m, text)
		return
	}
	// what continues a task or answers its question comes from a private
	// conversation or as a reply to the bot, not from a mention in passing
	if !m.Direct && !m.ReplyToBot {
		b.tell(ctx, m.ChatID, help)
		return
	}
	b.mu.Lock()
	q, asked := b.waiting[m.ChatID]
	last := b.last[m.ChatID]
	b.mu.Unlock()
	switch {
	case asked:
		if err := b.be.Answer(ctx, q.session, q.approval, "", text); err != nil {
			b.say(ctx, m.ChatID, "Could not answer: "+err.Error())
			return
		}
		b.forget(q)
		b.say(ctx, m.ChatID, "Answered. The task goes on.")
	case last != "" && !b.be.Busy(last):
		started, err := b.be.Continue(ctx, last, fromChat(b.ch.Name(), m, text))
		if err != nil || !started {
			b.tell(ctx, m.ChatID, "Could not continue the last task; start a new one with /run.")
			return
		}
		b.say(ctx, m.ChatID, "Continuing the last task.")
		go b.watch(ctx, m.ChatID, last)
	case last != "":
		b.tell(ctx, m.ChatID, "The last task is still working. /stop stops it.")
	default:
		b.tell(ctx, m.ChatID, help)
	}
}

// fromChat marks a task as sent from a chat by an allowed person.
func fromChat(platform string, m Message, text string) string {
	who := m.UserID
	if m.UserName != "" {
		who = m.UserName + " (" + m.UserID + ")"
	}
	return text + "\n\n(Sent from " + platform + " by " + who + ".)"
}

func (b *Bot) command(ctx context.Context, m Message, text string) {
	name, rest, _ := strings.Cut(text, " ")
	name, _, _ = strings.Cut(strings.ToLower(name), "@") // /run@KiteBot in groups
	rest = strings.TrimSpace(rest)
	switch name {
	case "/start", "/help":
		b.tell(ctx, m.ChatID, help)
	case "/projects", "/workspaces":
		b.say(ctx, m.ChatID, "Projects: "+strings.Join(b.projects(), ", "))
	case "/run":
		project, task, _ := strings.Cut(rest, " ")
		task = strings.TrimSpace(task)
		ws, ok := b.cfg.Workspaces[project]
		if project == "" || task == "" {
			b.tell(ctx, m.ChatID, "Usage: /run <project> <task>. Projects: "+strings.Join(b.projects(), ", "))
			return
		}
		if !ok {
			b.say(ctx, m.ChatID, fmt.Sprintf("No project %q. Projects: %s", project, strings.Join(b.projects(), ", ")))
			return
		}
		budget := b.cfg.BudgetUSD
		if budget == 0 {
			budget = 1
		}
		sess, err := b.be.StartTask(ctx, server.TaskRequest{Workspace: ws, Task: fromChat(b.ch.Name(), m, task), Permission: b.perm, BudgetUSD: budget})
		if err != nil {
			b.say(ctx, m.ChatID, "Could not start: "+err.Error())
			return
		}
		b.mu.Lock()
		b.owner[sess.ID], b.last[m.ChatID] = m.ChatID, sess.ID
		b.mu.Unlock()
		b.say(ctx, m.ChatID, fmt.Sprintf("Started in %s (%s, up to $%.2f). Session %s.", project, b.perm, budget, sess.ID))
		go b.watch(ctx, m.ChatID, sess.ID)
	case "/status":
		id := rest
		if id == "" {
			b.mu.Lock()
			id = b.last[m.ChatID]
			b.mu.Unlock()
		}
		if id == "" {
			b.tell(ctx, m.ChatID, "No task from this chat yet. /sessions lists recent ones.")
			return
		}
		b.say(ctx, m.ChatID, b.status(ctx, id))
	case "/stop":
		b.mu.Lock()
		id := b.last[m.ChatID]
		b.mu.Unlock()
		if id == "" || !b.be.Cancel(id) {
			b.say(ctx, m.ChatID, "Nothing from this chat is running.")
			return
		}
		b.say(ctx, m.ChatID, "Stopping "+id+".")
	case "/sessions":
		list, err := b.st.ListSessions(ctx, 8, "")
		if err != nil || len(list) == 0 {
			b.say(ctx, m.ChatID, "No sessions yet.")
			return
		}
		var sb strings.Builder
		for _, s := range list {
			fmt.Fprintf(&sb, "%s  %s  $%.2f\n  %s\n", s.Status, s.ID, s.CostUSD, oneLine(s.Title, 80))
		}
		b.say(ctx, m.ChatID, sb.String())
	default:
		b.tell(ctx, m.ChatID, "Unknown command. "+help)
	}
}

func (b *Bot) projects() []string {
	out := make([]string, 0, len(b.cfg.Workspaces))
	for k := range b.cfg.Workspaces {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var commandWord = regexp.MustCompile(`(^|\s)/(run|projects|status|stop|sessions|help)\b`)

// tell says one of the bot's own texts, naming commands the way this chat
// writes them.
func (b *Bot) tell(ctx context.Context, chat, text string) {
	if b.pre != "/" {
		text = commandWord.ReplaceAllString(text, "${1}"+b.pre+"${2}")
	}
	b.say(ctx, chat, text)
}

func (b *Bot) say(ctx context.Context, chat, text string) {
	if _, err := b.ch.Send(ctx, chat, cut(text), nil); err != nil {
		log.Printf("bot %s: send: %v", b.ch.Name(), err)
	}
}

// secretNumber stands for a secret's name in a chat: "secret #n", the same
// number for the same name while the bot runs.
func (b *Bot) secretNumber(name string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.secretNos == nil {
		b.secretNos = map[string]int{}
	}
	n, ok := b.secretNos[name]
	if !ok {
		n = len(b.secretNos) + 1
		b.secretNos[name] = n
	}
	return "#" + strconv.Itoa(n)
}

// notify turns a server notification into a chat message for the chat that
// started the run, or for notify_chat.
func (b *Bot) notify(ctx context.Context, ev agent.Event) {
	str := func(k string) string { v, _ := ev.Data[k].(string); return v }
	session, kind := str("session_id"), str("kind")
	b.mu.Lock()
	_, mine := b.owner[session]
	b.mu.Unlock()
	chat := b.cfg.NotifyChat
	if mine || chat == "" || ev.Type != "notification" {
		return // the bot's own runs are followed by watch
	}
	if len(b.cfg.Channels) > 0 && !slices.Contains(b.cfg.Channels, chat) {
		return // notify_chat is outside the channels the bot may post in
	}
	switch kind {
	case "approval":
		if session != "" {
			b.showPending(ctx, chat, session, str("title"))
		}
	case "done", "unverified", "failed":
		mark := map[string]string{"done": "Done", "unverified": "Finished, not verified", "failed": "Failed"}[kind]
		text := mark + ": " + str("title")
		if s, err := b.st.GetSession(ctx, session); err == nil {
			text += fmt.Sprintf(" ($%.4f)", s.CostUSD)
		}
		if kind == "failed" {
			text += "\n" + str("body")
		}
		if msg := lastMessage(ctx, b.st, session); msg != "" {
			text += "\n\n" + msg
		}
		b.say(ctx, chat, text)
	case "violation", "deferred", "update":
		b.say(ctx, chat, str("title")+": "+str("body"))
	}
}

// watch follows a run this chat started: it posts each approval and question
// as it comes and reports the run when its turn ends. Polling, not the
// notification stream, so nothing is missed when a run asks before the chat
// is linked to it.
func (b *Bot) watch(ctx context.Context, chat, session string) {
	for {
		b.showPending(ctx, chat, session, "")
		if !b.be.Busy(session) {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(300 * time.Millisecond):
		}
	}
	s, err := b.st.GetSession(ctx, session)
	if err != nil {
		return
	}
	label := map[string]string{store.StatusDone: "Done", store.StatusUnverified: "Finished, not verified", store.StatusFailed: "Failed",
		store.StatusCancelled: "Stopped"}[s.Status]
	if label == "" {
		label = "Ended (" + s.Status + ")"
	}
	text := fmt.Sprintf("%s: %s ($%.4f)", label, oneLine(s.Title, 120), s.CostUSD)
	if msg := lastMessage(ctx, b.st, session); msg != "" {
		text += "\n\n" + msg
	}
	b.say(ctx, chat, text)
}

// showPending posts the approvals and questions a session waits on that
// were not posted yet.
func (b *Bot) showPending(ctx context.Context, chat, session, title string) {
	for _, p := range b.be.Pending(session) {
		b.mu.Lock()
		seen := b.shown[p.ID]
		b.shown[p.ID] = true
		b.mu.Unlock()
		if seen {
			continue
		}
		ref := buttonRef{session: session, approval: p.ID, chat: chat, options: p.Options, question: p.Question != ""}
		tok := b.token(ref)
		head := ""
		if title != "" {
			head = title + "\n"
		}
		var text string
		var rows [][]Button
		if ref.question {
			text = head + "Kite asks: " + p.Question + "\n\nReply with your answer" + map[bool]string{true: ", or pick one:", false: "."}[len(p.Options) > 0]
			for i, o := range p.Options {
				if i == 4 {
					break
				}
				rows = append(rows, []Button{{Text: o, Data: tok + ":" + strconv.Itoa(i)}})
			}
			rows = append(rows, []Button{{Text: "Skip", Data: tok + ":deny"}})
		} else {
			what := p.Action.Summary
			if p.Secret != "" {
				// a chat is read by more than the person who answers: the
				// secret's name stays out of it (and out of its history)
				what = "use secret " + b.secretNumber(p.Secret) + " for " + p.Target
			}
			text = head + "Approval needed: " + what
			if p.Reason != "" {
				text += "\n" + p.Reason
			}
			rows = [][]Button{{{Text: "Allow", Data: tok + ":allow"}, {Text: "Always", Data: tok + ":always"}, {Text: "Deny", Data: tok + ":deny"}}}
		}
		id, err := b.ch.Send(ctx, chat, cut(text), rows)
		if err != nil {
			log.Printf("bot %s: send approval: %v", b.ch.Name(), err)
			continue
		}
		b.mu.Lock()
		ref.message = id
		b.buttons[tok] = ref
		if ref.question {
			b.waiting[chat] = ref
		}
		b.mu.Unlock()
	}
}

func (b *Bot) token(ref buttonRef) string {
	buf := make([]byte, 6)
	_, _ = rand.Read(buf)
	t := hex.EncodeToString(buf)
	b.mu.Lock()
	b.buttons[t] = ref
	b.mu.Unlock()
	return t
}

func (b *Bot) forget(ref buttonRef) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for t, r := range b.buttons {
		if r.approval == ref.approval {
			delete(b.buttons, t)
		}
	}
	if w, ok := b.waiting[ref.chat]; ok && w.approval == ref.approval {
		delete(b.waiting, ref.chat)
	}
}

// press handles a button.
func (b *Bot) press(ctx context.Context, m Message) {
	tok, choice, _ := strings.Cut(m.Data, ":")
	b.mu.Lock()
	ref, ok := b.buttons[tok]
	b.mu.Unlock()
	if !ok || ref.chat != m.ChatID {
		_ = b.ch.Ack(ctx, m.CallbackID, "This request is no longer waiting")
		return
	}
	decision, text, label := choice, "", choice
	if i, err := strconv.Atoi(choice); err == nil && ref.question && i >= 0 && i < len(ref.options) {
		decision, text, label = "", ref.options[i], ref.options[i]
	}
	if decision != "" && decision != "allow" && decision != "always" && decision != "deny" {
		_ = b.ch.Ack(ctx, m.CallbackID, "Unknown choice")
		return
	}
	if err := b.be.Answer(ctx, ref.session, ref.approval, decision, text); err != nil {
		_ = b.ch.Ack(ctx, m.CallbackID, "Too late: "+err.Error())
		b.forget(ref)
		return
	}
	b.forget(ref)
	_ = b.ch.Ack(ctx, m.CallbackID, "OK")
	who := m.UserName
	if who == "" {
		who = m.UserID
	}
	if ref.message != "" {
		_ = b.ch.Edit(ctx, m.ChatID, ref.message, fmt.Sprintf("Answered %q by %s.", label, who))
	}
}

func (b *Bot) status(ctx context.Context, id string) string {
	s, err := b.st.GetSession(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "No session " + id
		}
		return err.Error()
	}
	state := s.Status
	if b.be.Busy(id) {
		state = "running"
	}
	text := fmt.Sprintf("%s: %s, $%.4f\n%s", s.ID, state, s.CostUSD, oneLine(s.Title, 120))
	if n := len(b.be.Pending(id)); n > 0 {
		text += fmt.Sprintf("\nWaiting for %d answer(s) here.", n)
	}
	if msg := lastMessage(ctx, b.st, id); msg != "" {
		text += "\n\n" + msg
	}
	return text
}

// lastMessage is the latest thing the agent said in a session.
func lastMessage(ctx context.Context, st *store.Store, id string) string {
	var last string
	var after int64
	for {
		evs, err := st.ListEvents(ctx, id, after, 1000)
		if err != nil {
			return last
		}
		for _, e := range evs {
			after = e.Seq
			if e.Type != "assistant" {
				continue
			}
			var d struct {
				Content string `json:"content"`
			}
			if json.Unmarshal(e.Data, &d) == nil && strings.TrimSpace(d.Content) != "" {
				last = strings.TrimSpace(d.Content)
			}
		}
		if len(evs) < 1000 {
			return last
		}
	}
}

func cut(s string) string {
	if len(s) <= maxText {
		return s
	}
	return prefix(s, maxText) + "\n[cut]"
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return prefix(s, n) + "…"
	}
	return s
}

// prefix is at most n bytes of s, not splitting a character.
func prefix(s string, n int) string {
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// retry waits before a channel reconnects, longer after each failure.
func retry(ctx context.Context, failures int) bool {
	d := time.Duration(failures) * 2 * time.Second
	if d > time.Minute {
		d = time.Minute
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}
