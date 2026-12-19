// Package tools implements the agent's built-in tools. Each tool describes the
// action it is about to take so the policy gate can judge it before it runs.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/devmoos/kite/internal/diff"
	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/policy"
	"github.com/devmoos/kite/internal/sandbox"
)

// Memory is what tools need from the memory system.
type Memory interface {
	Remember(ctx context.Context, kind, content string, tags []string) (int64, error)
	Recall(ctx context.Context, query string, limit int) ([]string, error)
}

// Env is the runtime context shared by tools during a session.
type Env struct {
	WS        *sandbox.Workspace
	Exec      *sandbox.Executor
	Changes   *ChangeTracker
	Plan      *Plan
	Memory    Memory
	HTTP      *http.Client
	MaxOutput int
	// Spawn runs independent read-only subagents in parallel and returns their reports.
	Spawn func(ctx context.Context, tasks []string) ([]string, error)
	// Ask puts a question to the user and waits for the answer (nil when nobody can answer).
	Ask func(ctx context.Context, question string, options []string) (string, error)
	// Procs holds background processes started by start_process.
	Procs *Procs
	// Search configures web_search (nil: keyless DuckDuckGo).
	Search *SearchConfig
	// Verify runs the project's verification commands.
	Verify func(ctx context.Context) (string, bool, error)
	// Protected reports whether a path holds secrets (the policy's protected
	// paths). Tools that walk the tree or print diffs must not return the
	// content of such a file: the gate only saw the directory they started in.
	Protected func(abs string) bool
	// Redact hides known secret values in text (nil: nothing to hide).
	Redact func(s string) string
	// Automations stores schedules and webhooks the run proposes (nil: none).
	Automations Automations
}

// cut shortens tool output to MaxOutput. Secrets are hidden first, on the
// whole text: once a value is cut in half it cannot be recognised any more.
func (e *Env) cut(s string) string {
	if e.Redact != nil {
		s = e.Redact(s)
	}
	return truncate(s, e.MaxOutput)
}

// isProtected is Protected, safe to call when it is not set.
func (e *Env) isProtected(abs string) bool { return e.Protected != nil && e.Protected(abs) }

// hideProtectedDiffs removes the sections of a git patch that belong to
// protected files, leaving one line that says so. keep is a workspace-relative
// path the caller asked for by name (the gate has already decided on it).
func hideProtectedDiffs(env *Env, out, keep string) string {
	if env.Protected == nil || !strings.Contains(out, "diff --git ") {
		return out
	}
	var sb strings.Builder
	hide := false
	for _, line := range strings.SplitAfter(out, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			hide = false
			for _, f := range strings.Fields(strings.TrimSpace(strings.TrimPrefix(line, "diff --git "))) {
				f = strings.Trim(f, "\"")
				if strings.HasPrefix(f, "a/") || strings.HasPrefix(f, "b/") {
					f = f[2:]
				}
				if f != keep && env.isProtected(filepath.Join(env.WS.Root, filepath.FromSlash(f))) {
					hide = true
					sb.WriteString("diff for " + f + " hidden (protected path)\n")
					break
				}
			}
			if hide {
				continue
			}
		}
		if !hide {
			sb.WriteString(line)
		}
	}
	return sb.String()
}

// Tool is a callable capability.
type Tool interface {
	Name() string
	Def() llm.ToolDef
	// Action describes what the call will do, for the policy gate.
	Action(env *Env, args json.RawMessage) (policy.Action, error)
	// Run executes the call and returns text for the model.
	Run(ctx context.Context, env *Env, args json.RawMessage) (string, error)
}

// Registry holds the tools available in a session.
type Registry struct {
	mu    sync.RWMutex
	tools map[string]Tool
}

// NewRegistry returns a registry with the given tools.
func NewRegistry(ts ...Tool) *Registry {
	r := &Registry{tools: map[string]Tool{}}
	for _, t := range ts {
		if err := r.Add(t); err != nil {
			panic(err) // two built-in tools with one name is a bug
		}
	}
	return r
}

// Add registers a tool. A name that is taken is an error, not a silent
// swap: an app's tool must not replace a built-in one, or another app's,
// that the policy and the model already know by that name.
func (r *Registry) Add(t Tool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, taken := r.tools[t.Name()]; taken {
		return fmt.Errorf("a tool named %s is already there; %T was not added", t.Name(), t)
	}
	r.tools[t.Name()] = t
	return nil
}

// Get finds a tool.
func (r *Registry) Get(name string) (Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.tools[name]
	return t, ok
}

// Defs returns tool definitions sorted by name (stable order helps prompt caching).
func (r *Registry) Defs() []llm.ToolDef {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.tools))
	for n := range r.tools {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]llm.ToolDef, 0, len(names))
	for _, n := range names {
		out = append(out, r.tools[n].Def())
	}
	return out
}

// Filter returns a registry with only the tools for which keep returns true.
func (r *Registry) Filter(keep func(Tool) bool) *Registry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := &Registry{tools: map[string]Tool{}}
	for n, t := range r.tools {
		if keep(t) {
			out.tools[n] = t
		}
	}
	return out
}

// Builtins returns all built-in tools.
func Builtins() []Tool {
	base := []Tool{
		readFile{}, listFiles{}, search{}, writeFile{}, editFile{}, runShell{}, runCommand{},
		gitTool{name: "git_status", args: []string{"status", "--short", "--branch"}, desc: "Show git status of the workspace."},
		gitTool{name: "git_diff", args: []string{"--no-pager", "diff", "--no-color"}, desc: "Show unstaged git changes in the workspace (optionally for one path).", hasPath: true},
		fetchTool{}, updatePlan{}, remember{}, recall{}, spawnSubagents{}, verifyTool{},
	}
	return append(append(base, More()...), Extra()...)
}

func def(name, desc, schema string) llm.ToolDef {
	return llm.ToolDef{Type: "function", Function: llm.FunctionDef{Name: name, Description: desc, Parameters: json.RawMessage(schema)}}
}

func parse(args json.RawMessage, v any) error {
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage("{}")
	}
	if err := json.Unmarshal(args, v); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

// truncate limits text to max bytes, keeping head and tail.
func truncate(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	half := max / 2
	return s[:half] + fmt.Sprintf("\n… [%d bytes omitted] …\n", len(s)-max) + s[len(s)-half:]
}

// ChangeTracker remembers original file contents so Kite can show a diff and undo.
type ChangeTracker struct {
	mu    sync.Mutex
	orig  map[string]*string // nil = file did not exist
	order []string
	// points are named checkpoints: file content at that moment (see extra.go).
	points map[string]map[string]*string
	ws     *sandbox.Workspace
	// spooled: guarded files copied aside, and the state they were copied in.
	spooled map[string]string
	// Version increases on every write (used to know whether verification is stale).
	Version int
}

// NewChangeTracker creates a tracker.
func NewChangeTracker(ws *sandbox.Workspace) *ChangeTracker {
	return &ChangeTracker{orig: map[string]*string{}, ws: ws}
}

// Before records the original content of abs before its first modification.
func (c *ChangeTracker) Before(abs string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Version++
	if _, seen := c.orig[abs]; seen {
		return
	}
	if data, err := os.ReadFile(abs); err == nil {
		s := string(data)
		c.orig[abs] = &s
	} else {
		c.orig[abs] = nil
	}
	c.order = append(c.order, abs)
}

// FileChange summarises one changed file.
type FileChange struct {
	Path    string `json:"path"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
	Created bool   `json:"created,omitempty"`
	Deleted bool   `json:"deleted,omitempty"`
	Diff    string `json:"diff"`
}

// Changes returns per-file diffs of everything modified so far.
func (c *ChangeTracker) Changes() []FileChange {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []FileChange
	for _, abs := range c.order {
		before := ""
		if c.orig[abs] != nil {
			before = *c.orig[abs]
		}
		afterBytes, err := os.ReadFile(abs)
		after := string(afterBytes)
		deleted := err != nil
		if deleted {
			after = ""
		}
		if before == after && !(c.orig[abs] == nil && !deleted) {
			continue
		}
		rel := c.ws.Rel(abs)
		a, r := diff.Stat(before, after)
		out = append(out, FileChange{Path: rel, Added: a, Removed: r, Created: c.orig[abs] == nil, Deleted: deleted && c.orig[abs] != nil, Diff: diff.Unified(rel, before, after)})
	}
	return out
}

// Diff returns one unified diff for all changes.
func (c *ChangeTracker) Diff() string {
	var sb strings.Builder
	for _, ch := range c.Changes() {
		sb.WriteString(ch.Diff)
	}
	return sb.String()
}

// Undo restores every tracked file to its original state.
func (c *ChangeTracker) Undo() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, abs := range c.order {
		if c.orig[abs] == nil {
			if err := os.Remove(abs); err != nil && !os.IsNotExist(err) {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(abs, []byte(*c.orig[abs]), 0o644); err != nil {
			return err
		}
	}
	c.orig = map[string]*string{}
	c.order = nil
	c.Version++
	return nil
}

// Plan is the agent's current plan (shared with the orchestrator / state machine).
type Plan struct {
	mu    sync.Mutex
	Steps []PlanStep `json:"steps"`
	Note  string     `json:"note,omitempty"`
}

// PlanStep is one plan item.
type PlanStep struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"` // pending, in_progress, done, skipped
}

// Set replaces the plan.
func (p *Plan) Set(steps []PlanStep, note string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Steps, p.Note = steps, note
}

// Snapshot returns a copy.
func (p *Plan) Snapshot() ([]PlanStep, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]PlanStep(nil), p.Steps...), p.Note
}

// Open returns steps that are not done or skipped.
func (p *Plan) Open() []PlanStep {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []PlanStep
	for _, s := range p.Steps {
		if s.Status != "done" && s.Status != "skipped" {
			out = append(out, s)
		}
	}
	return out
}

// permOf is the permission bits of an existing file, or 0644 when it cannot
// be read (it was removed meanwhile, or never existed).
func permOf(abs string) os.FileMode {
	if st, err := os.Stat(abs); err == nil {
		return st.Mode().Perm()
	}
	return 0o644
}
