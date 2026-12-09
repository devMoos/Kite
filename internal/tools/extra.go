package tools

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/policy"
	"github.com/devmoos/kite/internal/sandbox"
)

// Extra returns the second set of built-in tools: project overview, git
// history and commits, background processes, web search, rendered pages,
// SQLite, checkpoints and exact arithmetic.
func Extra() []Tool {
	return []Tool{repoMap{}, findSymbol{}, gitRead{name: "git_log"}, gitRead{name: "git_show"}, gitRead{name: "git_blame"},
		gitCommit{}, gitBranch{}, startProcess{}, processOutput{}, stopProcess{}, webSearch{}, renderPage{}, sqliteQuery{},
		checkpointTool{}, restoreCheckpoint{}, calcTool{}}
}

var sourceExt = map[string]bool{".go": true, ".py": true, ".js": true, ".jsx": true, ".ts": true, ".tsx": true, ".mjs": true, ".rs": true,
	".java": true, ".kt": true, ".rb": true, ".php": true, ".c": true, ".h": true, ".cc": true, ".cpp": true, ".hpp": true, ".cs": true,
	".swift": true, ".scala": true, ".lua": true, ".sh": true, ".ex": true, ".exs": true, ".dart": true, ".vue": true, ".svelte": true}

// walkSource calls fn for every source file under root (dependency and build
// folders skipped), with its slash-separated path relative to the workspace.
func walkSource(ctx context.Context, env *Env, root string, fn func(abs, rel string, data []byte)) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			if p != root && (skipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !sourceExt[strings.ToLower(filepath.Ext(p))] {
			return nil
		}
		// never follow a link, never read a protected file found on the way
		if !d.Type().IsRegular() || env.isProtected(p) {
			return nil
		}
		if info, err := d.Info(); err != nil || info.Size() > 1<<20 {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil || bytes.IndexByte(data[:min(len(data), 2000)], 0) >= 0 {
			return nil
		}
		fn(p, filepath.ToSlash(env.WS.Rel(p)), data)
		return nil
	})
}

// ---------- repo_map ----------

type repoMap struct{}

func (repoMap) Name() string { return "repo_map" }
func (repoMap) Def() llm.ToolDef {
	return def("repo_map", "A compact map of the project: every source file with its size and its main functions and types. Use it first in an unfamiliar codebase instead of listing and reading files one by one.", `{
 "type":"object","properties":{"path":{"type":"string","description":"Subdirectory to map (default: the whole workspace)"},"symbols":{"type":"integer","description":"Symbols shown per file (default 8)"}}}`)
}

type repoMapArgs struct {
	Path    string `json:"path"`
	Symbols int    `json:"symbols"`
}

func (repoMap) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a repoMapArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	if a.Path == "" {
		a.Path = "."
	}
	return readAction(env, "repo_map", a.Path, "map "+a.Path)
}

var symbolName = regexp.MustCompile(`(?:def|class|function|func|fn|struct|enum|trait|impl|interface|type|module|namespace)\s+(\([^)]*\)\s*)?([A-Za-z_$][\w$]*)`)

func (repoMap) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a repoMapArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	if a.Path == "" {
		a.Path = "."
	}
	if a.Symbols <= 0 || a.Symbols > 40 {
		a.Symbols = 8
	}
	root, _, err := env.WS.Resolve(a.Path)
	if err != nil {
		return "", err
	}
	type file struct {
		rel   string
		lines int
		syms  []string
	}
	var files []file
	err = walkSource(ctx, env, root, func(abs, rel string, data []byte) {
		f := file{rel: rel, lines: bytes.Count(data, []byte("\n")) + 1}
		for _, l := range declLines(abs, data) {
			if m := symbolName.FindStringSubmatch(l); m != nil {
				f.syms = append(f.syms, m[2])
			}
		}
		files = append(files, f)
	})
	if err != nil {
		return "", err
	}
	if len(files) == 0 {
		return "no source files under " + a.Path, nil
	}
	sort.Slice(files, func(i, j int) bool { return files[i].rel < files[j].rel })
	var sb strings.Builder
	total := 0
	dir := "\x00"
	for _, f := range files {
		total += f.lines
		if d := filepath.ToSlash(filepath.Dir(f.rel)); d != dir {
			dir = d
			fmt.Fprintf(&sb, "%s/\n", d)
		}
		fmt.Fprintf(&sb, "  %s (%d lines)", filepath.Base(f.rel), f.lines)
		if n := len(f.syms); n > 0 {
			shown := f.syms
			more := ""
			if n > a.Symbols {
				shown, more = f.syms[:a.Symbols], fmt.Sprintf(" +%d", n-a.Symbols)
			}
			sb.WriteString(": " + strings.Join(shown, ", ") + more)
		}
		sb.WriteString("\n")
	}
	head := fmt.Sprintf("%d source files, %d lines\n", len(files), total)
	return env.cut(head + sb.String()), nil
}

// ---------- find_symbol ----------

type findSymbol struct{}

func (findSymbol) Name() string { return "find_symbol" }
func (findSymbol) Def() llm.ToolDef {
	return def("find_symbol", "Find where a function, type or class is defined and where it is used. Faster and more precise than a plain text search when you know the name.", `{
 "type":"object","properties":{"name":{"type":"string","description":"Exact identifier"},"limit":{"type":"integer","description":"Maximum references listed (default 40)"}},"required":["name"]}`)
}

type findSymbolArgs struct {
	Name  string `json:"name"`
	Limit int    `json:"limit"`
}

var identRE = regexp.MustCompile(`^[A-Za-z_$][\w$]*$`)

func (findSymbol) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a findSymbolArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	if !identRE.MatchString(a.Name) {
		return policy.Action{}, errors.New("name must be one identifier, e.g. parseConfig")
	}
	return policy.Action{Tool: "find_symbol", Kind: policy.KindRead, Paths: []string{env.WS.Root}, Summary: "symbol " + a.Name}, nil
}

func (findSymbol) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a findSymbolArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	if a.Limit <= 0 || a.Limit > 500 {
		a.Limit = 40
	}
	word := regexp.MustCompile(`(^|[^\w$])` + regexp.QuoteMeta(a.Name) + `($|[^\w$])`)
	defRE := regexp.MustCompile(`(?:def|class|function|func|fn|struct|enum|trait|interface|type|module|namespace|const|let|var)\s+(\([^)]*\)\s*)?` + regexp.QuoteMeta(a.Name) + `($|[^\w$])`)
	var defs, refs []string
	nrefs := 0
	err := walkSource(ctx, env, env.WS.Root, func(abs, rel string, data []byte) {
		if !bytes.Contains(data, []byte(a.Name)) {
			return
		}
		for i, l := range strings.Split(string(data), "\n") {
			if !word.MatchString(l) {
				continue
			}
			line := fmt.Sprintf("%s:%d: %s", rel, i+1, truncate(strings.TrimSpace(l), 160))
			if defRE.MatchString(l) {
				defs = append(defs, line)
			} else {
				nrefs++
				if len(refs) < a.Limit {
					refs = append(refs, line)
				}
			}
		}
	})
	if err != nil {
		return "", err
	}
	if len(defs) == 0 && nrefs == 0 {
		return "no symbol named " + a.Name + " in the project's source files", nil
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Definitions (%d):\n", len(defs))
	for _, d := range defs {
		sb.WriteString("  " + d + "\n")
	}
	fmt.Fprintf(&sb, "References (%d):\n", nrefs)
	for _, r := range refs {
		sb.WriteString("  " + r + "\n")
	}
	if nrefs > len(refs) {
		fmt.Fprintf(&sb, "  … %d more (raise limit)\n", nrefs-len(refs))
	}
	return env.cut(sb.String()), nil
}

// ---------- git ----------

func git(ctx context.Context, env *Env, args ...string) (string, error) {
	out, code, err := runGit(ctx, env, append([]string{"-c", "core.quotepath=off", "--no-pager"}, args...))
	s := strings.TrimSpace(out)
	if err != nil || code != 0 {
		if s == "" && err != nil {
			s = err.Error()
		}
		return s, fmt.Errorf("git %s failed", args[0])
	}
	return s, nil
}

// runGit runs git through the session's executor, so it gets the same OS
// isolation, scrubbed environment and output limits as any other command. No
// shell is involved: the arguments reach git as they are.
func runGit(ctx context.Context, env *Env, args []string) (out string, exit int, err error) {
	gitEnv := []string{"GIT_TERMINAL_PROMPT=0", "GIT_EDITOR=true"}
	if env.Exec == nil {
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cctx, "git", args...)
		cmd.Dir = env.WS.Root
		cmd.Env = append(sandbox.ScrubEnv(os.Environ()), gitEnv...)
		b, runErr := cmd.CombinedOutput()
		if ee := (*exec.ExitError)(nil); errors.As(runErr, &ee) {
			return string(b), ee.ExitCode(), nil
		}
		return string(b), 0, runErr
	}
	res, err := env.Exec.RunArgv(ctx, append([]string{"git"}, args...), 30*time.Second, gitEnv...)
	if err != nil {
		return "", 0, err
	}
	return res.Output, res.ExitCode, nil
}

var gitRev = regexp.MustCompile(`^[A-Za-z0-9_./@^~\-]{1,120}$`)

func checkRev(rev string) error {
	if strings.HasPrefix(rev, "-") || !gitRev.MatchString(rev) {
		return errors.New("rev must be a commit, branch or tag name")
	}
	return nil
}

type gitRead struct{ name string }

func (g gitRead) Name() string { return g.name }
func (g gitRead) Def() llm.ToolDef {
	switch g.name {
	case "git_log":
		return def("git_log", "Recent commits (hash, date, author, subject), optionally for one path.", `{
 "type":"object","properties":{"path":{"type":"string"},"limit":{"type":"integer","description":"default 20"}}}`)
	case "git_show":
		return def("git_show", "One commit: message and diff, optionally limited to a path. With only a path and a rev it prints that file at that commit.", `{
 "type":"object","properties":{"rev":{"type":"string","description":"default HEAD"},"path":{"type":"string"},"file_only":{"type":"boolean","description":"Print the file's content at rev instead of the diff"}}}`)
	}
	return def("git_blame", "Who last changed each line of a file, and in which commit.", `{
 "type":"object","properties":{"path":{"type":"string"},"start":{"type":"integer"},"end":{"type":"integer"}},"required":["path"]}`)
}

type gitReadArgs struct {
	Path     string `json:"path"`
	Rev      string `json:"rev"`
	Limit    int    `json:"limit"`
	Start    int    `json:"start"`
	End      int    `json:"end"`
	FileOnly bool   `json:"file_only"`
}

func (g gitRead) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a gitReadArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	p := a.Path
	if p == "" {
		if g.name == "git_blame" {
			return policy.Action{}, errors.New("path is required")
		}
		p = "."
	}
	return readAction(env, g.name, p, strings.Replace(g.name, "_", " ", 1)+" "+strings.TrimSpace(a.Rev+" "+a.Path))
}

func (g gitRead) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a gitReadArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	rel := ""
	if a.Path != "" {
		abs, inside, err := env.WS.Resolve(a.Path)
		if err != nil || !inside {
			return "", errors.New("path must be inside the workspace")
		}
		rel = filepath.ToSlash(env.WS.Rel(abs))
	}
	if a.Rev == "" {
		a.Rev = "HEAD"
	}
	if err := checkRev(a.Rev); err != nil {
		return "", err
	}
	var args []string
	switch g.name {
	case "git_log":
		if a.Limit <= 0 || a.Limit > 200 {
			a.Limit = 20
		}
		args = []string{"log", "-n", strconv.Itoa(a.Limit), "--date=short", "--pretty=format:%h %ad %an  %s"}
		if rel != "" {
			args = append(args, "--", rel)
		}
	case "git_show":
		switch {
		case a.FileOnly && rel != "":
			args = []string{"show", a.Rev + ":" + rel}
		case rel != "":
			args = []string{"show", "--stat", "--patch", a.Rev, "--", rel}
		default:
			args = []string{"show", "--stat", "--patch", a.Rev}
		}
	default:
		args = []string{"blame", "--date=short", "-s"}
		if a.Start > 0 {
			end := a.End
			if end < a.Start {
				end = a.Start + 60
			}
			args = append(args, "-L", fmt.Sprintf("%d,%d", a.Start, end))
		}
		args = append(args, "--", rel)
	}
	out, err := git(ctx, env, args...)
	if g.name == "git_show" {
		out = hideProtectedDiffs(env, out, rel)
	}
	if out == "" && err == nil {
		out = "(nothing)"
	}
	return env.cut(out), err
}

type gitCommit struct{}

func (gitCommit) Name() string { return "git_commit" }
func (gitCommit) Def() llm.ToolDef {
	return def("git_commit", "Commit the listed files with a message. Only those files are committed; nothing is pushed. Use it when the user asked for a commit.", `{
 "type":"object","properties":{"message":{"type":"string"},"paths":{"type":"array","items":{"type":"string"},"description":"Files to commit"}},"required":["message","paths"]}`)
}

type gitCommitArgs struct {
	Message string   `json:"message"`
	Paths   []string `json:"paths"`
}

func (a *gitCommitArgs) rels(env *Env) ([]string, error) {
	if strings.TrimSpace(a.Message) == "" {
		return nil, errors.New("message is required")
	}
	if len(a.Paths) == 0 || len(a.Paths) > 200 {
		return nil, errors.New("list the files to commit in paths (1 to 200)")
	}
	var out []string
	for _, p := range a.Paths {
		abs, inside, err := env.WS.Resolve(p)
		if err != nil || !inside {
			return nil, fmt.Errorf("%s is outside the workspace", p)
		}
		out = append(out, filepath.ToSlash(env.WS.Rel(abs)))
	}
	return out, nil
}

func (gitCommit) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a gitCommitArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	rels, err := a.rels(env)
	if err != nil {
		return policy.Action{}, err
	}
	cmd := "git commit -m " + strconv.Quote(truncate(strings.SplitN(a.Message, "\n", 2)[0], 80)) + " -- " + strings.Join(rels, " ")
	return policy.Action{Tool: "git_commit", Kind: policy.KindExec, Command: cmd, Summary: "$ " + cmd}, nil
}

func (gitCommit) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a gitCommitArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	rels, err := a.rels(env)
	if err != nil {
		return "", err
	}
	if out, err := git(ctx, env, append([]string{"add", "--"}, rels...)...); err != nil {
		return out, err
	}
	out, err := git(ctx, env, append([]string{"commit", "-m", a.Message, "--only", "--"}, rels...)...)
	return env.cut(out), err
}

type gitBranch struct{}

func (gitBranch) Name() string { return "git_branch" }
func (gitBranch) Def() llm.ToolDef {
	return def("git_branch", "Create a branch and switch to it, or switch to an existing one. Without a name it lists the branches.", `{
 "type":"object","properties":{"name":{"type":"string"},"create":{"type":"boolean","description":"Create the branch (default true when it does not exist)"}}}`)
}

type gitBranchArgs struct {
	Name   string `json:"name"`
	Create *bool  `json:"create"`
}

func (gitBranch) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a gitBranchArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	if a.Name == "" {
		return policy.Action{Tool: "git_branch", Kind: policy.KindRead, Paths: []string{env.WS.Root}, Summary: "git branch"}, nil
	}
	if err := checkRev(a.Name); err != nil {
		return policy.Action{}, err
	}
	cmd := "git switch " + a.Name
	return policy.Action{Tool: "git_branch", Kind: policy.KindExec, Command: cmd, Summary: "$ " + cmd}, nil
}

func (gitBranch) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a gitBranchArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	if a.Name == "" {
		return git(ctx, env, "branch", "--list", "-vv")
	}
	if err := checkRev(a.Name); err != nil {
		return "", err
	}
	_, missing := git(ctx, env, "rev-parse", "--verify", "--quiet", "refs/heads/"+a.Name)
	create := missing != nil
	if a.Create != nil {
		create = *a.Create
	}
	if create {
		return git(ctx, env, "switch", "-c", a.Name)
	}
	return git(ctx, env, "switch", a.Name)
}

// ---------- background processes ----------

// Procs keeps the background processes of one session.
type Procs struct {
	mu   sync.Mutex
	next int
	m    map[string]*sandbox.Process
}

// NewProcs returns an empty process table.
func NewProcs() *Procs { return &Procs{m: map[string]*sandbox.Process{}} }

const maxProcs = 4

// ProcInfo describes a background process for the UI.
type ProcInfo struct {
	ID      string `json:"id"`
	Command string `json:"command"`
	Running bool   `json:"running"`
	Exit    int    `json:"exit"`
	Seconds int    `json:"seconds"`
}

// List returns the session's background processes.
func (p *Procs) List() []ProcInfo {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	out := []ProcInfo{}
	for id, pr := range p.m {
		ended, code := pr.Exited()
		out = append(out, ProcInfo{ID: id, Command: pr.Command, Running: !ended, Exit: code, Seconds: int(time.Since(pr.Started).Seconds())})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Stop ends one process; it reports whether the id was known.
func (p *Procs) Stop(id string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	pr := p.m[id]
	p.mu.Unlock()
	if pr == nil {
		return false
	}
	pr.Stop()
	return true
}

// StopAll ends every process (when the session closes).
func (p *Procs) StopAll() {
	if p == nil {
		return
	}
	p.mu.Lock()
	all := make([]*sandbox.Process, 0, len(p.m))
	for _, pr := range p.m {
		all = append(all, pr)
	}
	p.mu.Unlock()
	for _, pr := range all {
		pr.Stop()
	}
}

func (p *Procs) get(id string) *sandbox.Process {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.m[id]
}

type startProcess struct{}

func (startProcess) Name() string { return "start_process" }
func (startProcess) Def() llm.ToolDef {
	return def("start_process", "Start a long-running command in the background (a dev server, a file watcher) and return at once with a process id. Read it with process_output, end it with stop_process. For commands that finish, use run_shell.", `{
 "type":"object","properties":{"command":{"type":"string"},"wait_sec":{"type":"integer","description":"Seconds to wait for first output before returning (default 2, max 30)"}},"required":["command"]}`)
}

type startArgs struct {
	Command string `json:"command"`
	WaitSec int    `json:"wait_sec"`
}

func (startProcess) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a startArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	if strings.TrimSpace(a.Command) == "" {
		return policy.Action{}, errors.New("command is required")
	}
	return policy.Action{Tool: "start_process", Kind: policy.KindExec, Command: a.Command, Summary: "$ " + a.Command + " &"}, nil
}

func (startProcess) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a startArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	if env.Procs == nil || env.Exec == nil {
		return "", errors.New("background processes are not available in this run; use run_shell")
	}
	env.Procs.mu.Lock()
	running := 0
	for _, pr := range env.Procs.m {
		if ended, _ := pr.Exited(); !ended {
			running++
		}
	}
	env.Procs.mu.Unlock()
	if running >= maxProcs {
		return "", fmt.Errorf("%d background processes are already running; stop one first", running)
	}
	pr, err := env.Exec.Start(a.Command)
	if err != nil {
		return "", err
	}
	env.Changes.mu.Lock()
	env.Changes.Version++
	env.Changes.mu.Unlock()
	env.Procs.mu.Lock()
	env.Procs.next++
	id := fmt.Sprintf("p%d", env.Procs.next)
	env.Procs.m[id] = pr
	env.Procs.mu.Unlock()
	if a.WaitSec <= 0 {
		a.WaitSec = 2
	}
	if a.WaitSec > 30 {
		a.WaitSec = 30
	}
	select {
	case <-pr.Done():
	case <-time.After(time.Duration(a.WaitSec) * time.Second):
	case <-ctx.Done():
	}
	return procReport(env, id, pr), nil
}

func procReport(env *Env, id string, pr *sandbox.Process) string {
	state := "running"
	if ended, code := pr.Exited(); ended {
		state = fmt.Sprintf("exited with code %d", code)
	}
	out := strings.TrimRight(pr.Output(), "\n")
	if out == "" {
		out = "(no output yet)"
	}
	text := fmt.Sprintf("process %s: %s after %ds\n%s", id, state, int(time.Since(pr.Started).Seconds()), out)
	return env.cut(text)
}

type procArgs struct {
	ID      string `json:"id"`
	WaitSec int    `json:"wait_sec"`
}

type processOutput struct{}

func (processOutput) Name() string { return "process_output" }
func (processOutput) Def() llm.ToolDef {
	return def("process_output", "The state and output of a background process started with start_process. wait_sec waits that long for it to exit first.", `{
 "type":"object","properties":{"id":{"type":"string"},"wait_sec":{"type":"integer"}},"required":["id"]}`)
}
func (processOutput) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a procArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	return policy.Action{Tool: "process_output", Kind: policy.KindMeta, Summary: "output of " + a.ID}, nil
}
func (processOutput) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a procArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	if env.Procs == nil {
		return "", errors.New("no background processes in this run")
	}
	pr := env.Procs.get(a.ID)
	if pr == nil {
		return "", fmt.Errorf("no process %s", a.ID)
	}
	if a.WaitSec > 0 {
		select {
		case <-pr.Done():
		case <-time.After(time.Duration(min(a.WaitSec, 120)) * time.Second):
		case <-ctx.Done():
		}
	}
	return procReport(env, a.ID, pr), nil
}

type stopProcess struct{}

func (stopProcess) Name() string { return "stop_process" }
func (stopProcess) Def() llm.ToolDef {
	return def("stop_process", "Stop a background process started with start_process and return its last output.", `{
 "type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`)
}
func (stopProcess) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a procArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	return policy.Action{Tool: "stop_process", Kind: policy.KindMeta, Summary: "stop " + a.ID}, nil
}
func (stopProcess) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a procArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	if env.Procs == nil {
		return "", errors.New("no background processes in this run")
	}
	pr := env.Procs.get(a.ID)
	if pr == nil {
		return "", fmt.Errorf("no process %s", a.ID)
	}
	pr.Stop()
	return procReport(env, a.ID, pr), nil
}

// ---------- web_search ----------

// SearchConfig selects the search backend. Without a key, web_search uses
// DuckDuckGo's HTML page.
type SearchConfig struct {
	Provider string // "brave", "tavily" or "" (DuckDuckGo)
	Key      string
	// BaseURL overrides the backend's address (tests).
	BaseURL string
}

func (c *SearchConfig) endpoint() string {
	if c != nil && c.BaseURL != "" {
		return c.BaseURL
	}
	switch {
	case c != nil && c.Provider == "brave":
		return "https://api.search.brave.com/res/v1/web/search"
	case c != nil && c.Provider == "tavily":
		return "https://api.tavily.com/search"
	}
	return "https://html.duckduckgo.com/html/"
}

type webSearch struct{}

func (webSearch) Name() string { return "web_search" }
func (webSearch) Def() llm.ToolDef {
	return def("web_search", "Search the web and get titles, URLs and snippets. Follow up with fetch or render_page to read a result. Subject to the network policy.", `{
 "type":"object","properties":{"query":{"type":"string"},"limit":{"type":"integer","description":"default 8, max 20"}},"required":["query"]}`)
}

type webSearchArgs struct {
	Query string `json:"query"`
	Limit int    `json:"limit"`
}

func (webSearch) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a webSearchArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	if strings.TrimSpace(a.Query) == "" {
		return policy.Action{}, errors.New("query is required")
	}
	return policy.Action{Tool: "web_search", Kind: policy.KindNetwork, URL: env.Search.endpoint(), Summary: "search: " + truncate(a.Query, 120)}, nil
}

type searchHit struct{ Title, URL, Snippet string }

var (
	ddgLink    = regexp.MustCompile(`(?s)<a[^>]*class="[^"]*result__a[^"]*"[^>]*href="([^"]+)"[^>]*>(.*?)</a>`)
	ddgSnippet = regexp.MustCompile(`(?s)class="[^"]*result__snippet[^"]*"[^>]*>(.*?)</(?:a|td|div)>`)
)

func clean(s string) string { return strings.Join(strings.Fields(htmlText(s)), " ") }

func parseDDG(page string) []searchHit {
	links := ddgLink.FindAllStringSubmatchIndex(page, -1)
	var out []searchHit
	for i, m := range links {
		href := strings.ReplaceAll(page[m[2]:m[3]], "&amp;", "&")
		if u, err := url.Parse(href); err == nil && strings.Contains(u.Path, "/l/") && u.Query().Get("uddg") != "" {
			href = u.Query().Get("uddg")
		}
		if strings.HasPrefix(href, "//") {
			href = "https:" + href
		}
		h := searchHit{Title: clean(page[m[4]:m[5]]), URL: href}
		end := len(page)
		if i+1 < len(links) {
			end = links[i+1][0]
		}
		if sm := ddgSnippet.FindStringSubmatch(page[m[1]:end]); sm != nil {
			h.Snippet = clean(sm[1])
		}
		out = append(out, h)
	}
	return out
}

func (webSearch) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a webSearchArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	if a.Limit <= 0 || a.Limit > 20 {
		a.Limit = 8
	}
	cfg := env.Search
	if cfg == nil {
		cfg = &SearchConfig{}
	}
	var req *http.Request
	var err error
	switch cfg.Provider {
	case "brave":
		req, err = http.NewRequestWithContext(ctx, "GET", cfg.endpoint()+"?count="+strconv.Itoa(a.Limit)+"&q="+url.QueryEscape(a.Query), nil)
		if err == nil {
			req.Header.Set("X-Subscription-Token", cfg.Key)
			req.Header.Set("Accept", "application/json")
		}
	case "tavily":
		body, _ := json.Marshal(map[string]any{"query": a.Query, "max_results": a.Limit})
		req, err = http.NewRequestWithContext(ctx, "POST", cfg.endpoint(), bytes.NewReader(body))
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+cfg.Key)
			req.Header.Set("Content-Type", "application/json")
		}
	default:
		req, err = http.NewRequestWithContext(ctx, "POST", cfg.endpoint(), strings.NewReader("q="+url.QueryEscape(a.Query)))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; kite-agent)")
		}
	}
	if err != nil {
		return "", err
	}
	client := env.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("the search service answered %d: %s", resp.StatusCode, truncate(strings.TrimSpace(string(data)), 200))
	}
	var hits []searchHit
	switch cfg.Provider {
	case "brave":
		var r struct {
			Web struct {
				Results []struct{ Title, URL, Description string }
			}
		}
		if err := json.Unmarshal(data, &r); err != nil {
			return "", fmt.Errorf("unreadable search response: %w", err)
		}
		for _, x := range r.Web.Results {
			hits = append(hits, searchHit{clean(x.Title), x.URL, clean(x.Description)})
		}
	case "tavily":
		var r struct {
			Results []struct{ Title, URL, Content string }
		}
		if err := json.Unmarshal(data, &r); err != nil {
			return "", fmt.Errorf("unreadable search response: %w", err)
		}
		for _, x := range r.Results {
			hits = append(hits, searchHit{clean(x.Title), x.URL, truncate(clean(x.Content), 300)})
		}
	default:
		hits = parseDDG(string(data))
	}
	if len(hits) == 0 {
		return "no results for " + a.Query, nil
	}
	if len(hits) > a.Limit {
		hits = hits[:a.Limit]
	}
	var sb strings.Builder
	for i, h := range hits {
		fmt.Fprintf(&sb, "%d. %s\n   %s\n", i+1, h.Title, h.URL)
		if h.Snippet != "" {
			sb.WriteString("   " + h.Snippet + "\n")
		}
	}
	return env.cut(sb.String()), nil
}

// ---------- render_page ----------

type renderPage struct{}

func (renderPage) Name() string { return "render_page" }
func (renderPage) Def() llm.ToolDef {
	return def("render_page", "Open a URL in a headless browser on this machine, let its JavaScript run, and return the page's text. Use it when fetch returns an empty shell (single-page apps) or to check a local dev server. Needs Chrome or Chromium installed.", `{
 "type":"object","properties":{"url":{"type":"string"},"wait_ms":{"type":"integer","description":"Time the page gets to finish loading (default 3000, max 15000)"},"html":{"type":"boolean","description":"Return the rendered HTML instead of text"}},"required":["url"]}`)
}

type renderArgs struct {
	URL    string `json:"url"`
	WaitMs int    `json:"wait_ms"`
	HTML   bool   `json:"html"`
}

func (a *renderArgs) check() error {
	u, err := url.Parse(a.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("url must be http or https")
	}
	return nil
}

func (renderPage) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a renderArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	if err := a.check(); err != nil {
		return policy.Action{}, err
	}
	return policy.Action{Tool: "render_page", Kind: policy.KindNetwork, URL: a.URL, Summary: "render " + a.URL}, nil
}

// FindChrome locates a Chrome or Chromium binary ("" when there is none).
// ErrBrowserSandbox is what render_page reports when Chrome cannot start its
// own sandbox, as on Linux systems that restrict unprivileged user namespaces.
const ErrBrowserSandbox = "the browser cannot start its sandbox on this system (unprivileged user namespaces are restricted, as on Ubuntu 23.10 and later). Allow them for Chrome with an AppArmor profile, or use fetch for pages that do not need JavaScript"

func FindChrome() string {
	if p := os.Getenv("KITE_CHROME"); p != "" {
		return p
	}
	for _, n := range []string{"chromium", "chromium-browser", "google-chrome", "google-chrome-stable", "chrome", "msedge", "microsoft-edge"} {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	candidates := []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"/Applications/Chromium.app/Contents/MacOS/Chromium",
		"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
		`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func (renderPage) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a renderArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	if err := a.check(); err != nil {
		return "", err
	}
	chrome := FindChrome()
	if chrome == "" {
		return "", errors.New("no Chrome or Chromium found on this machine (set KITE_CHROME to its path); use fetch for pages that do not need JavaScript")
	}
	if a.WaitMs <= 0 {
		a.WaitMs = 3000
	}
	if a.WaitMs > 15000 {
		a.WaitMs = 15000
	}
	// Chrome now and then hangs instead of printing the page (in start-up or
	// in its virtual-time pump, on a busy machine). Such an attempt is cut off
	// at wait_ms + renderGrace and tried once more with a fresh profile.
	out, stderr, hung, err := renderAttempt(ctx, chrome, a.URL, a.WaitMs)
	if hung {
		out, stderr, hung, err = renderAttempt(ctx, chrome, a.URL, a.WaitMs)
	}
	if hung {
		msg := fmt.Sprintf("the browser did not finish rendering %s within %ds, twice (Chrome hung; this happens on busy machines and on some systems without a desktop session). Try again, or use fetch for pages that do not need JavaScript", a.URL, int((time.Duration(a.WaitMs)*time.Millisecond+renderGrace)/time.Second))
		if last := lastLines(stderr, 1); last != "" {
			msg += "; the browser's last message: " + last
		}
		return "", errors.New(msg)
	}
	if err != nil && out == "" {
		if strings.Contains(stderr, "No usable sandbox") {
			// Kite does not switch Chrome's sandbox off to get past this.
			return "", errors.New(ErrBrowserSandbox)
		}
		return "", fmt.Errorf("the browser failed: %v: %s", err, truncate(lastLines(stderr, 6), 600))
	}
	text := out
	if !a.HTML {
		text = strings.TrimSpace(htmlText(text))
	}
	if strings.TrimSpace(text) == "" {
		return "(the page rendered no text)", nil
	}
	return env.cut(text), nil
}

// renderGrace is how long Chrome may take beyond wait_ms before an attempt
// counts as hung.
var renderGrace = 15 * time.Second

// renderAttempt runs Chrome once with a fresh profile and returns what it
// printed. hung reports that it was stopped for running past its time (and not
// because ctx ended).
func renderAttempt(ctx context.Context, chrome, pageURL string, waitMs int) (out, stderr string, hung bool, err error) {
	profile, err := os.MkdirTemp("", "kite-chrome-")
	if err != nil {
		return "", "", false, err
	}
	defer os.RemoveAll(profile)
	args := []string{"--headless=new", "--disable-gpu", "--no-first-run", "--no-default-browser-check", "--disable-extensions",
		// no keyring, sync, update or other background services: on Linux they
		// make blocking D-Bus calls, which can stall Chrome for half a minute
		"--password-store=basic", "--use-mock-keychain", "--disable-background-networking", "--disable-component-update",
		"--disable-sync", "--disable-default-apps", "--disable-breakpad", "--metrics-recording-only", "--mute-audio",
		"--disable-features=MediaRouter,DialMediaRouteProvider,OptimizationHints,Translate",
		// the page's timers run on a virtual clock: wait_ms of them pass
		// without waiting, and the DOM is printed after them
		"--user-data-dir=" + profile, "--virtual-time-budget=" + strconv.Itoa(waitMs), "--dump-dom"}
	if runtime.GOOS == "linux" && os.Geteuid() == 0 {
		args = append(args, "--no-sandbox") // Chrome refuses to start its sandbox as root
	}
	actx, cancel := context.WithTimeout(ctx, time.Duration(waitMs)*time.Millisecond+renderGrace)
	defer cancel()
	cmd := exec.CommandContext(actx, chrome, append(args, pageURL)...)
	cmd.Env = sandbox.ScrubEnv(os.Environ())
	if runtime.GOOS == "linux" {
		// fail D-Bus connections at once instead of waiting on a bus
		cmd.Env = append(withoutEnv(cmd.Env, "DBUS_SESSION_BUS_ADDRESS"), "DBUS_SESSION_BUS_ADDRESS=disabled:")
	}
	browserProcessTree(cmd)
	cmd.WaitDelay = 2 * time.Second // children still holding the pipes do not keep Wait waiting
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err = cmd.Run()
	reapBrowserTree(cmd)
	hung = err != nil && outBuf.Len() == 0 && errors.Is(actx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	return outBuf.String(), errBuf.String(), hung, err
}

func withoutEnv(env []string, name string) []string {
	out := env[:0:0]
	for _, kv := range env {
		if !strings.HasPrefix(kv, name+"=") {
			out = append(out, kv)
		}
	}
	return out
}

// browserNoise marks stderr lines Chrome prints on any headless Linux machine
// (no D-Bus, no fonts config); they hide the line that says what went wrong.
var browserNoise = []string{"dbus/", "bus.cc", "object_proxy.cc", "Fontconfig", "DevTools listening", "WARNING:"}

// lastLines returns the last n lines of Chrome's stderr that are not noise.
func lastLines(stderr string, n int) string {
	var keep []string
	for _, l := range strings.Split(stderr, "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		noise := false
		for _, m := range browserNoise {
			if strings.Contains(l, m) {
				noise = true
				break
			}
		}
		if !noise {
			keep = append(keep, l)
		}
	}
	if len(keep) > n {
		keep = keep[len(keep)-n:]
	}
	return strings.Join(keep, "\n")
}

// ---------- sqlite_query ----------

type sqliteQuery struct{}

func (sqliteQuery) Name() string { return "sqlite_query" }
func (sqliteQuery) Def() llm.ToolDef {
	return def("sqlite_query", "Run a read-only SQL query on a SQLite database file in the workspace. Without sql it lists the tables and their columns.", `{
 "type":"object","properties":{"path":{"type":"string"},"sql":{"type":"string","description":"A SELECT, WITH, EXPLAIN or PRAGMA statement"},"limit":{"type":"integer","description":"Maximum rows (default 50)"}},"required":["path"]}`)
}

type sqliteArgs struct {
	Path  string `json:"path"`
	SQL   string `json:"sql"`
	Limit int    `json:"limit"`
}

func (sqliteQuery) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a sqliteArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	return readAction(env, "sqlite_query", a.Path, "sqlite "+a.Path+" "+truncate(strings.Join(strings.Fields(a.SQL), " "), 100))
}

var readSQL = regexp.MustCompile(`(?i)^\s*(select|with|explain|pragma)\b`)

func (sqliteQuery) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a sqliteArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	abs, _, err := env.WS.Resolve(a.Path)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(abs); err != nil {
		return "", err
	}
	if a.Limit <= 0 || a.Limit > 1000 {
		a.Limit = 50
	}
	if strings.TrimSpace(a.SQL) == "" {
		a.SQL = "SELECT m.name AS \"table\", group_concat(p.name || ' ' || p.type, ', ') AS columns FROM sqlite_master m, pragma_table_info(m.name) p WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%' GROUP BY m.name ORDER BY m.name"
	}
	if !readSQL.MatchString(a.SQL) {
		return "", errors.New("only SELECT, WITH, EXPLAIN and PRAGMA statements run here; the database is opened read-only")
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(abs)+"?mode=ro&_pragma=query_only(1)")
	if err != nil {
		return "", err
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	rows, err := db.QueryContext(ctx, a.SQL)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	sb.WriteString(strings.Join(cols, " | ") + "\n")
	n := 0
	more := false
	for rows.Next() {
		if n >= a.Limit {
			more = true
			break
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return "", err
		}
		cells := make([]string, len(cols))
		for i, v := range vals {
			switch x := v.(type) {
			case nil:
				cells[i] = "NULL"
			case []byte:
				cells[i] = truncate(string(x), 200)
			default:
				cells[i] = truncate(fmt.Sprint(x), 200)
			}
			cells[i] = strings.ReplaceAll(cells[i], "\n", "\\n")
		}
		sb.WriteString(strings.Join(cells, " | ") + "\n")
		n++
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if n == 0 {
		sb.WriteString("(no rows)\n")
	}
	if more {
		fmt.Fprintf(&sb, "… more rows (limit %d)\n", a.Limit)
	}
	return env.cut(sb.String()), nil
}

// ---------- checkpoints ----------

// Checkpoint remembers the current content of every file changed so far.
func (c *ChangeTracker) Checkpoint(name string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	snap := map[string]*string{}
	for _, abs := range c.order {
		if data, err := os.ReadFile(abs); err == nil {
			s := string(data)
			snap[abs] = &s
		} else {
			snap[abs] = nil
		}
	}
	if c.points == nil {
		c.points = map[string]map[string]*string{}
	}
	c.points[name] = snap
	return len(snap)
}

// CheckpointPaths lists the files Restore(name) would write (ok is false for
// an unknown name).
func (c *ChangeTracker) CheckpointPaths(name string) (paths []string, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.points[name]; !ok {
		return nil, false
	}
	return append([]string(nil), c.order...), true
}

// Restore puts every tracked file back to how it was at the checkpoint. Files
// first changed after the checkpoint go back to their original state.
func (c *ChangeTracker) Restore(name string) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	snap, ok := c.points[name]
	if !ok {
		return 0, fmt.Errorf("no checkpoint named %q", name)
	}
	n := 0
	for _, abs := range c.order {
		want, at := snap[abs]
		if !at {
			want = c.orig[abs]
		}
		cur, err := os.ReadFile(abs)
		if want == nil {
			if err == nil {
				if err := os.Remove(abs); err != nil {
					return n, err
				}
				n++
			}
			continue
		}
		if err == nil && string(cur) == *want {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return n, err
		}
		if err := os.WriteFile(abs, []byte(*want), 0o644); err != nil {
			return n, err
		}
		n++
	}
	c.Version++
	return n, nil
}

type cpArgs struct {
	Name string `json:"name"`
}

func (a *cpArgs) norm() {
	if a.Name = strings.TrimSpace(a.Name); a.Name == "" {
		a.Name = "default"
	}
}

type checkpointTool struct{}

func (checkpointTool) Name() string { return "checkpoint" }
func (checkpointTool) Def() llm.ToolDef {
	return def("checkpoint", "Remember the current state of the files you have changed, under a name. Do it before a risky refactor so restore_checkpoint can take you back.", `{
 "type":"object","properties":{"name":{"type":"string"}}}`)
}
func (checkpointTool) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a cpArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	a.norm()
	return policy.Action{Tool: "checkpoint", Kind: policy.KindMeta, Summary: "checkpoint " + a.Name}, nil
}
func (checkpointTool) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a cpArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	a.norm()
	n := env.Changes.Checkpoint(a.Name)
	return fmt.Sprintf("checkpoint %q saved (%d changed files)", a.Name, n), nil
}

type restoreCheckpoint struct{}

func (restoreCheckpoint) Name() string { return "restore_checkpoint" }
func (restoreCheckpoint) Def() llm.ToolDef {
	return def("restore_checkpoint", "Put the files back to how they were at a checkpoint. Changes made after it are dropped.", `{
 "type":"object","properties":{"name":{"type":"string"}}}`)
}
func (restoreCheckpoint) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a cpArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	a.norm()
	paths, ok := env.Changes.CheckpointPaths(a.Name)
	if !ok {
		return policy.Action{}, fmt.Errorf("no checkpoint named %q", a.Name)
	}
	return policy.Action{Tool: "restore_checkpoint", Kind: policy.KindWrite, Paths: paths, Summary: "restore checkpoint " + a.Name}, nil
}
func (restoreCheckpoint) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a cpArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	a.norm()
	n, err := env.Changes.Restore(a.Name)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("restored checkpoint %q (%d files rewritten)", a.Name, n), nil
}

// ---------- calc ----------

type calcTool struct{}

func (calcTool) Name() string { return "calc" }
func (calcTool) Def() llm.ToolDef {
	return def("calc", "Evaluate an arithmetic expression exactly. Use it instead of doing arithmetic in your head. Supports + - * / %, parentheses, and sqrt, abs, min, max, pow, round, floor, ceil, log, ln, exp, pi, e.", `{
 "type":"object","properties":{"expression":{"type":"string"}},"required":["expression"]}`)
}

type calcArgs struct {
	Expression string `json:"expression"`
}

func (calcTool) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a calcArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	return policy.Action{Tool: "calc", Kind: policy.KindMeta, Summary: "calc " + truncate(a.Expression, 100)}, nil
}

func (calcTool) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a calcArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	return Calc(a.Expression)
}

// Calc evaluates an arithmetic expression. The four operations on decimal
// numbers are exact (rational arithmetic); functions use float64.
func Calc(expr string) (string, error) {
	if len(expr) > 2000 {
		return "", errors.New("expression too long")
	}
	src := strings.NewReplacer("×", "*", "÷", "/", "−", "-", ",", ",").Replace(expr)
	e, err := parser.ParseExpr(src)
	if err != nil {
		return "", fmt.Errorf("cannot parse %q: use numbers, + - * / %% and parentheses", expr)
	}
	r, err := evalRat(e, 0)
	if err != nil {
		return "", err
	}
	if r.IsInt() {
		return r.Num().String(), nil
	}
	s := r.FloatString(12)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if exact := new(big.Rat); func() bool { _, ok := exact.SetString(s); return ok }() && exact.Cmp(r) != 0 {
		s += "… (" + r.String() + ")"
	}
	return s, nil
}

func ratFloat(f float64) (*big.Rat, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, errors.New("the result is not a finite number")
	}
	// round-trip through the shortest decimal so 0.1 stays 1/10
	r, ok := new(big.Rat).SetString(strconv.FormatFloat(f, 'g', -1, 64))
	if !ok {
		return nil, errors.New("the result is not a finite number")
	}
	return r, nil
}

func evalRat(e ast.Expr, depth int) (*big.Rat, error) {
	if depth > 200 {
		return nil, errors.New("expression nested too deeply")
	}
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind != token.INT && x.Kind != token.FLOAT {
			return nil, fmt.Errorf("%s is not a number", x.Value)
		}
		r, ok := new(big.Rat).SetString(strings.ReplaceAll(x.Value, "_", ""))
		if !ok {
			return nil, fmt.Errorf("%s is not a number", x.Value)
		}
		return r, nil
	case *ast.ParenExpr:
		return evalRat(x.X, depth+1)
	case *ast.UnaryExpr:
		v, err := evalRat(x.X, depth+1)
		if err != nil {
			return nil, err
		}
		switch x.Op {
		case token.SUB:
			return v.Neg(v), nil
		case token.ADD:
			return v, nil
		}
		return nil, fmt.Errorf("operator %s is not supported", x.Op)
	case *ast.BinaryExpr:
		a, err := evalRat(x.X, depth+1)
		if err != nil {
			return nil, err
		}
		b, err := evalRat(x.Y, depth+1)
		if err != nil {
			return nil, err
		}
		switch x.Op {
		case token.ADD:
			return a.Add(a, b), nil
		case token.SUB:
			return a.Sub(a, b), nil
		case token.MUL:
			return a.Mul(a, b), nil
		case token.QUO:
			if b.Sign() == 0 {
				return nil, errors.New("division by zero")
			}
			return a.Quo(a, b), nil
		case token.REM:
			if b.Sign() == 0 {
				return nil, errors.New("division by zero")
			}
			if a.IsInt() && b.IsInt() {
				return new(big.Rat).SetInt(new(big.Int).Rem(a.Num(), b.Num())), nil
			}
			af, _ := a.Float64()
			bf, _ := b.Float64()
			return ratFloat(math.Mod(af, bf))
		}
		return nil, fmt.Errorf("operator %s is not supported (use pow(a, b) for powers)", x.Op)
	case *ast.Ident:
		switch strings.ToLower(x.Name) {
		case "pi":
			return ratFloat(math.Pi)
		case "e":
			return ratFloat(math.E)
		}
		return nil, fmt.Errorf("unknown name %s", x.Name)
	case *ast.CallExpr:
		fn, ok := x.Fun.(*ast.Ident)
		if !ok {
			return nil, errors.New("unsupported call")
		}
		var args []*big.Rat
		for _, arg := range x.Args {
			v, err := evalRat(arg, depth+1)
			if err != nil {
				return nil, err
			}
			args = append(args, v)
		}
		f := func(i int) float64 { v, _ := args[i].Float64(); return v }
		need := func(n int) error {
			if len(args) != n {
				return fmt.Errorf("%s takes %d argument(s)", fn.Name, n)
			}
			return nil
		}
		switch name := strings.ToLower(fn.Name); name {
		case "min", "max":
			if len(args) == 0 {
				return nil, fmt.Errorf("%s needs arguments", name)
			}
			best := args[0]
			for _, v := range args[1:] {
				if (name == "min" && v.Cmp(best) < 0) || (name == "max" && v.Cmp(best) > 0) {
					best = v
				}
			}
			return best, nil
		case "abs":
			if err := need(1); err != nil {
				return nil, err
			}
			return args[0].Abs(args[0]), nil
		case "pow":
			if err := need(2); err != nil {
				return nil, err
			}
			if args[1].IsInt() && args[1].Num().IsInt64() {
				n := args[1].Num().Int64()
				if n >= -4096 && n <= 4096 {
					neg := n < 0
					if neg {
						n = -n
						if args[0].Sign() == 0 {
							return nil, errors.New("division by zero")
						}
					}
					num := new(big.Int).Exp(args[0].Num(), big.NewInt(n), nil)
					den := new(big.Int).Exp(args[0].Denom(), big.NewInt(n), nil)
					if num.BitLen() > 1<<16 {
						return nil, errors.New("the result is too large")
					}
					r := new(big.Rat).SetFrac(num, den)
					if neg {
						r.Inv(r)
					}
					return r, nil
				}
			}
			return ratFloat(math.Pow(f(0), f(1)))
		case "sqrt", "floor", "ceil", "round", "ln", "log", "exp":
			if name == "round" && len(args) == 2 {
				m := math.Pow(10, f(1))
				return ratFloat(math.Round(f(0)*m) / m)
			}
			if err := need(1); err != nil {
				return nil, err
			}
			fns := map[string]func(float64) float64{"sqrt": math.Sqrt, "floor": math.Floor, "ceil": math.Ceil, "round": math.Round, "ln": math.Log, "log": math.Log10, "exp": math.Exp}
			return ratFloat(fns[name](f(0)))
		}
		return nil, fmt.Errorf("unknown function %s", fn.Name)
	}
	return nil, errors.New("unsupported expression")
}
