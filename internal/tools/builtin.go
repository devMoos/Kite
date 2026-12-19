package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/memory"
	"github.com/devmoos/kite/internal/policy"
)

var skipDirs = map[string]bool{
	".git": true, "node_modules": true, ".venv": true, "venv": true, "__pycache__": true, "dist": true,
	"build": true, "target": true, ".next": true, ".cache": true, "vendor": true, ".idea": true, ".vscode": true,
}

// ---------- read_file ----------

type readFile struct{}

func (readFile) Name() string { return "read_file" }
func (readFile) Def() llm.ToolDef {
	return def("read_file", "Read a text file from the workspace. Returns numbered lines. Use offset/limit for large files.", `{
 "type":"object","properties":{
  "path":{"type":"string","description":"File path, relative to the workspace root"},
  "offset":{"type":"integer","description":"First line to read (1-based)"},
  "limit":{"type":"integer","description":"Maximum lines to read (default 400)"}},
 "required":["path"]}`)
}

type readArgs struct {
	Path   string `json:"path"`
	Offset int    `json:"offset"`
	Limit  int    `json:"limit"`
}

func (readFile) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a readArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	abs, _, err := env.WS.Resolve(a.Path)
	if err != nil {
		return policy.Action{}, err
	}
	return policy.Action{Tool: "read_file", Kind: policy.KindRead, Paths: []string{abs}, Summary: "read " + env.WS.Rel(abs)}, nil
}

func (readFile) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a readArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	abs, _, err := env.WS.Resolve(a.Path)
	if err != nil {
		return "", err
	}
	f, err := os.Open(abs)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if st.IsDir() {
		return "", fmt.Errorf("%s is a directory; use list_files", a.Path)
	}
	head := make([]byte, 8000)
	n, _ := io.ReadFull(f, head)
	if bytes.IndexByte(head[:n], 0) >= 0 {
		return fmt.Sprintf("%s is a binary file (%d bytes)", a.Path, st.Size()), nil
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	if a.Offset < 1 {
		a.Offset = 1
	}
	if a.Limit <= 0 {
		a.Limit = 400
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var sb strings.Builder
	line, shown := 0, 0
	for sc.Scan() {
		line++
		if line < a.Offset {
			continue
		}
		if shown >= a.Limit {
			continue
		}
		fmt.Fprintf(&sb, "%5d\t%s\n", line, sc.Text())
		shown++
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	if line == 0 {
		return "(empty file)", nil
	}
	if a.Offset+shown-1 < line {
		fmt.Fprintf(&sb, "… file has %d lines; showing %d-%d. Use offset to read more.\n", line, a.Offset, a.Offset+shown-1)
	}
	return env.cut(sb.String()), nil
}

// ---------- list_files ----------

type listFiles struct{}

func (listFiles) Name() string { return "list_files" }
func (listFiles) Def() llm.ToolDef {
	return def("list_files", "List files and directories in the workspace (skips .git, node_modules, build output).", `{
 "type":"object","properties":{
  "path":{"type":"string","description":"Directory relative to the workspace root (default .)"},
  "depth":{"type":"integer","description":"Max depth (default 2)"},
  "pattern":{"type":"string","description":"Optional glob on file names, e.g. *.go"}}}`)
}

type listArgs struct {
	Path    string `json:"path"`
	Depth   int    `json:"depth"`
	Pattern string `json:"pattern"`
}

func (listFiles) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a listArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	abs, _, err := env.WS.Resolve(a.Path)
	if err != nil {
		return policy.Action{}, err
	}
	return policy.Action{Tool: "list_files", Kind: policy.KindRead, Paths: []string{abs}, Summary: "list " + env.WS.Rel(abs)}, nil
}

func (listFiles) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a listArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	if a.Depth <= 0 {
		a.Depth = 2
	}
	root, _, err := env.WS.Resolve(a.Path)
	if err != nil {
		return "", err
	}
	var lines []string
	const maxEntries = 1000
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if p == root {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		depth := strings.Count(filepath.ToSlash(rel), "/") + 1
		if d.IsDir() {
			if skipDirs[d.Name()] {
				lines = append(lines, filepath.ToSlash(rel)+"/ (skipped)")
				return filepath.SkipDir
			}
			if a.Pattern == "" {
				lines = append(lines, filepath.ToSlash(rel)+"/")
			}
			if depth >= a.Depth {
				return filepath.SkipDir
			}
			return nil
		}
		if a.Pattern != "" {
			if ok, _ := filepath.Match(a.Pattern, d.Name()); !ok {
				return nil
			}
		}
		lines = append(lines, filepath.ToSlash(rel))
		if len(lines) >= maxEntries {
			return errors.New("limit")
		}
		return nil
	})
	if err != nil && err.Error() != "limit" {
		return "", err
	}
	if len(lines) == 0 {
		return "(no entries)", nil
	}
	out := strings.Join(lines, "\n")
	if len(lines) >= maxEntries {
		out += "\n… listing truncated; narrow the path or pattern"
	}
	return env.cut(out), nil
}

// ---------- search ----------

type search struct{}

func (search) Name() string { return "search" }
func (search) Def() llm.ToolDef {
	return def("search", "Search file contents in the workspace with a regular expression (RE2 syntax). Returns path:line: text.", `{
 "type":"object","properties":{
  "pattern":{"type":"string","description":"Regular expression"},
  "path":{"type":"string","description":"Directory or file to search (default .)"},
  "glob":{"type":"string","description":"Only files whose name matches this glob, e.g. *.ts"},
  "ignore_case":{"type":"boolean"},
  "max_results":{"type":"integer","description":"Default 100"}},
 "required":["pattern"]}`)
}

type searchArgs struct {
	Pattern    string `json:"pattern"`
	Path       string `json:"path"`
	Glob       string `json:"glob"`
	IgnoreCase bool   `json:"ignore_case"`
	MaxResults int    `json:"max_results"`
}

func (search) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a searchArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	abs, _, err := env.WS.Resolve(a.Path)
	if err != nil {
		return policy.Action{}, err
	}
	return policy.Action{Tool: "search", Kind: policy.KindRead, Paths: []string{abs}, Summary: fmt.Sprintf("search %q in %s", a.Pattern, env.WS.Rel(abs))}, nil
}

func (search) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a searchArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	pat := a.Pattern
	if a.IgnoreCase {
		pat = "(?i)" + pat
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return "", fmt.Errorf("bad pattern: %w", err)
	}
	if a.MaxResults <= 0 {
		a.MaxResults = 100
	}
	root, _, err := env.WS.Resolve(a.Path)
	if err != nil {
		return "", err
	}
	var hits, skipped []string
	done := errors.New("done")
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			if p != root && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		// A link can point anywhere, also out of the workspace: never follow one.
		if d.Type()&fs.ModeSymlink != 0 || !d.Type().IsRegular() {
			return nil
		}
		// The gate approved the directory, not the secrets inside it. A
		// protected file is only searched when it was named itself.
		if p != root && env.isProtected(p) {
			if len(skipped) < 20 {
				skipped = append(skipped, env.WS.Rel(p)+": skipped (protected)")
			}
			return nil
		}
		if a.Glob != "" {
			if ok, _ := filepath.Match(a.Glob, d.Name()); !ok {
				return nil
			}
		}
		info, err := d.Info()
		if err != nil || info.Size() > 2<<20 {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil || bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
			return nil
		}
		for i, line := range strings.Split(string(data), "\n") {
			if re.MatchString(line) {
				if len(line) > 300 {
					line = line[:300] + "…"
				}
				hits = append(hits, fmt.Sprintf("%s:%d: %s", env.WS.Rel(p), i+1, strings.TrimRight(line, "\r")))
				if len(hits) >= a.MaxResults {
					return done
				}
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, done) {
		return "", err
	}
	if len(hits) == 0 {
		if len(skipped) > 0 {
			return "no matches\n" + strings.Join(skipped, "\n"), nil
		}
		return "no matches", nil
	}
	hits = append(hits, skipped...)
	out := strings.Join(hits, "\n")
	if len(hits) >= a.MaxResults {
		out += "\n… more matches omitted"
	}
	return env.cut(out), nil
}

// ---------- write_file ----------

type writeFile struct{}

func (writeFile) Name() string { return "write_file" }
func (writeFile) Def() llm.ToolDef {
	return def("write_file", "Create or overwrite a file in the workspace with the given content. Prefer edit_file for small changes.", `{
 "type":"object","properties":{
  "path":{"type":"string"},
  "content":{"type":"string"}},
 "required":["path","content"]}`)
}

type writeArgs struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

func (writeFile) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a writeArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	if a.Path == "" {
		return policy.Action{}, errors.New("path is required")
	}
	abs, _, err := env.WS.Resolve(a.Path)
	if err != nil {
		return policy.Action{}, err
	}
	return policy.Action{Tool: "write_file", Kind: policy.KindWrite, Paths: []string{abs}, Summary: fmt.Sprintf("write %s (%d bytes)", env.WS.Rel(abs), len(a.Content))}, nil
}

func (writeFile) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a writeArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	abs, _, err := env.WS.Resolve(a.Path)
	if err != nil {
		return "", err
	}
	if st, err := os.Stat(abs); err == nil && st.IsDir() {
		return "", fmt.Errorf("%s is a directory", a.Path)
	}
	env.Changes.Before(abs)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return "", err
	}
	mode := os.FileMode(0o644)
	if st, err := os.Stat(abs); err == nil {
		mode = st.Mode().Perm()
	}
	if err := os.WriteFile(abs, []byte(a.Content), mode); err != nil {
		return "", err
	}
	return fmt.Sprintf("wrote %s (%d lines)", env.WS.Rel(abs), strings.Count(a.Content, "\n")+1), nil
}

// ---------- edit_file ----------

type editFile struct{}

func (editFile) Name() string { return "edit_file" }
func (editFile) Def() llm.ToolDef {
	return def("edit_file", "Replace an exact string in a file. old_string must match exactly once unless replace_all is true. Read the file first.", `{
 "type":"object","properties":{
  "path":{"type":"string"},
  "old_string":{"type":"string","description":"Exact text to replace, including indentation"},
  "new_string":{"type":"string"},
  "replace_all":{"type":"boolean"}},
 "required":["path","old_string","new_string"]}`)
}

type editArgs struct {
	Path       string `json:"path"`
	OldString  string `json:"old_string"`
	NewString  string `json:"new_string"`
	ReplaceAll bool   `json:"replace_all"`
}

func (editFile) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a editArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	abs, _, err := env.WS.Resolve(a.Path)
	if err != nil {
		return policy.Action{}, err
	}
	return policy.Action{Tool: "edit_file", Kind: policy.KindWrite, Paths: []string{abs}, Summary: "edit " + env.WS.Rel(abs)}, nil
}

func (editFile) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a editArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	if a.OldString == "" {
		return "", errors.New("old_string is empty; use write_file to create files")
	}
	if a.OldString == a.NewString {
		return "", errors.New("old_string and new_string are identical")
	}
	abs, _, err := env.WS.Resolve(a.Path)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	content := string(data)
	old := a.OldString
	count := strings.Count(content, old)
	if count == 0 && strings.Contains(content, "\r\n") {
		// tolerate LF-only old_string against CRLF files (Windows)
		old = strings.ReplaceAll(a.OldString, "\n", "\r\n")
		a.NewString = strings.ReplaceAll(a.NewString, "\n", "\r\n")
		count = strings.Count(content, old)
	}
	switch {
	case count == 0:
		return "", errors.New("old_string not found in file; re-read the file and copy the exact text")
	case count > 1 && !a.ReplaceAll:
		return "", fmt.Errorf("old_string occurs %d times; add more context or set replace_all", count)
	}
	env.Changes.Before(abs)
	if a.ReplaceAll {
		content = strings.ReplaceAll(content, old, a.NewString)
	} else {
		content = strings.Replace(content, old, a.NewString, 1)
	}
	// the file can vanish between the read above and this write
	if err := os.WriteFile(abs, []byte(content), permOf(abs)); err != nil {
		return "", err
	}
	return fmt.Sprintf("edited %s (%d replacement(s))", env.WS.Rel(abs), map[bool]int{true: count, false: 1}[a.ReplaceAll]), nil
}

// ---------- run_shell ----------

type runShell struct{}

func (runShell) Name() string { return "run_shell" }
func (runShell) Def() llm.ToolDef {
	return def("run_shell", "Run a shell command in the workspace root (bash on Linux/macOS, PowerShell on Windows). Use for builds, tests, linters and git. Non-interactive; output is truncated.", `{
 "type":"object","properties":{
  "command":{"type":"string"},
  "timeout_sec":{"type":"integer","description":"Optional timeout in seconds"}},
 "required":["command"]}`)
}

type shellArgs struct {
	Command    string `json:"command"`
	TimeoutSec int    `json:"timeout_sec"`
}

func (runShell) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a shellArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	return policy.Action{Tool: "run_shell", Kind: policy.KindExec, Command: a.Command, Summary: "$ " + a.Command}, nil
}

func (runShell) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a shellArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	// Commands may change any file: snapshot nothing here, but bump the version
	// so verification is considered stale.
	env.Changes.mu.Lock()
	env.Changes.Version++
	env.Changes.mu.Unlock()
	res, err := env.Exec.Run(ctx, a.Command, time.Duration(a.TimeoutSec)*time.Second)
	if err != nil {
		return "", err
	}
	out := strings.TrimRight(res.Output, "\n")
	if out == "" {
		out = "(no output)"
	}
	return env.cut(fmt.Sprintf("exit code %d (%.1fs)\n%s", res.ExitCode, res.Duration.Seconds(), out)), exitErr(res.ExitCode)
}

// ---------- run_command ----------

// runCommand runs one program with its arguments and no shell. Nothing in the
// arguments is expanded, redirected or chained, so what the gate reads is
// exactly what runs.
type runCommand struct{}

func (runCommand) Name() string { return "run_command" }
func (runCommand) Def() llm.ToolDef {
	return def("run_command", "Run one program with a list of arguments, without a shell: no pipes, redirects, variables or &&. Prefer it to run_shell for a single command (go test ./..., pytest -q, git status): what is checked is exactly what runs, so it asks for approval less often. Use run_shell only when you need shell syntax.", `{
 "type":"object","properties":{
  "program":{"type":"string","description":"The program to run, e.g. go, pytest, npm"},
  "args":{"type":"array","items":{"type":"string"},"description":"Arguments, one per item, written plainly (no shell quoting)"},
  "timeout_sec":{"type":"integer","description":"Optional timeout in seconds"}},
 "required":["program"]}`)
}

type commandArgs struct {
	Program    string   `json:"program"`
	Args       []string `json:"args"`
	TimeoutSec int      `json:"timeout_sec"`
}

func (c commandArgs) argv() ([]string, error) {
	if strings.TrimSpace(c.Program) == "" || strings.ContainsAny(c.Program, " \t\n") {
		return nil, errors.New("program must be one word: put the arguments in args")
	}
	return append([]string{c.Program}, c.Args...), nil
}

// displayArgv joins words for a person to read, quoting those with spaces.
func displayArgv(argv []string) string {
	parts := make([]string, len(argv))
	for i, w := range argv {
		if w == "" || strings.ContainsAny(w, " \t\n\"'") {
			w = strconv.Quote(w)
		}
		parts[i] = w
	}
	return strings.Join(parts, " ")
}

func (runCommand) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a commandArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	argv, err := a.argv()
	if err != nil {
		return policy.Action{}, err
	}
	shown := displayArgv(argv)
	return policy.Action{Tool: "run_command", Kind: policy.KindExec, Command: shown, Argv: argv, Summary: "$ " + shown}, nil
}

func (runCommand) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a commandArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	argv, err := a.argv()
	if err != nil {
		return "", err
	}
	// a command may change any file: verification done before it is stale
	env.Changes.mu.Lock()
	env.Changes.Version++
	env.Changes.mu.Unlock()
	res, err := env.Exec.RunArgv(ctx, argv, time.Duration(a.TimeoutSec)*time.Second)
	if err != nil {
		return "", err
	}
	out := strings.TrimRight(res.Output, "\n")
	if out == "" {
		out = "(no output)"
	}
	return env.cut(fmt.Sprintf("exit code %d (%.1fs)\n%s", res.ExitCode, res.Duration.Seconds(), out)), exitErr(res.ExitCode)
}

// ExitError marks a command that ran but failed; its output is still useful.
type ExitError struct{ Code int }

func (e *ExitError) Error() string { return fmt.Sprintf("command exited with code %d", e.Code) }

func exitErr(code int) error {
	if code == 0 {
		return nil
	}
	return &ExitError{Code: code}
}

// ---------- git ----------

type gitTool struct {
	name    string
	args    []string
	desc    string
	hasPath bool
}

func (g gitTool) Name() string { return g.name }
func (g gitTool) Def() llm.ToolDef {
	schema := `{"type":"object","properties":{}}`
	if g.hasPath {
		schema = `{"type":"object","properties":{"path":{"type":"string"},"staged":{"type":"boolean"}}}`
	}
	return def(g.name, g.desc, schema)
}

type gitArgs struct {
	Path   string `json:"path"`
	Staged bool   `json:"staged"`
}

func (g gitTool) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a gitArgs
	_ = parse(raw, &a)
	if g.hasPath && a.Path != "" {
		// the path is what gets printed, so it is what the gate must judge
		return readAction(env, g.name, a.Path, "git "+strings.Join(g.args, " ")+" "+a.Path)
	}
	return policy.Action{Tool: g.name, Kind: policy.KindRead, Paths: []string{env.WS.Root}, Summary: "git " + strings.Join(g.args, " ")}, nil
}

func (g gitTool) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a gitArgs
	_ = parse(raw, &a)
	args := append([]string(nil), g.args...)
	if a.Staged {
		args = append(args, "--cached")
	}
	keep := ""
	if a.Path != "" {
		abs, inside, err := env.WS.Resolve(a.Path)
		if err != nil || !inside {
			return "", errors.New("path must be inside the workspace")
		}
		args = append(args, "--", abs)
		keep = filepath.ToSlash(env.WS.Rel(abs))
	}
	out, code, err := runGit(ctx, env, args)
	if err != nil {
		return "", fmt.Errorf("git failed: %w", err)
	}
	if code != 0 && strings.TrimSpace(out) == "" {
		return "", fmt.Errorf("git failed with exit code %d", code)
	}
	s := strings.TrimSpace(hideProtectedDiffs(env, out, keep))
	if s == "" {
		s = "(no changes)"
	}
	return env.cut(s), nil
}

// ---------- fetch ----------

type fetchTool struct{}

func (fetchTool) Name() string { return "fetch" }
func (fetchTool) Def() llm.ToolDef {
	return def("fetch", "HTTP GET a URL and return its text (HTML is reduced to text). Subject to the network policy.", `{
 "type":"object","properties":{"url":{"type":"string"}},"required":["url"]}`)
}

type fetchArgs struct {
	URL string `json:"url"`
}

func (fetchTool) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a fetchArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	return policy.Action{Tool: "fetch", Kind: policy.KindNetwork, URL: a.URL, Summary: "GET " + a.URL}, nil
}

var (
	reScript = regexp.MustCompile(`(?is)<(script|style|noscript)[^>]*>.*?</(script|style|noscript)>`)
	reTag    = regexp.MustCompile(`(?s)<[^>]+>`)
	reSpace  = regexp.MustCompile(`[ \t]+`)
	reLines  = regexp.MustCompile(`\n\s*\n+`)
)

func (fetchTool) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a fetchArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	client := env.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return "", err
	}
	// through a proxy, the proxy connects and this machine never sees the
	// address; without one, a public name connects only to a public address
	if proxy, _ := http.ProxyFromEnvironment(req); proxy == nil && !policy.LocalTarget(req.URL.Hostname()) {
		client = publicOnly(client)
	}
	req.Header.Set("User-Agent", "kite-agent")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", err
	}
	text := string(body)
	if strings.Contains(resp.Header.Get("Content-Type"), "html") {
		text = htmlText(text)
	}
	return env.cut(fmt.Sprintf("HTTP %d\n%s", resp.StatusCode, strings.TrimSpace(text))), nil
}

// ---------- update_plan ----------

type updatePlan struct{}

func (updatePlan) Name() string { return "update_plan" }
func (updatePlan) Def() llm.ToolDef {
	return def("update_plan", "Create or update your step-by-step plan. Call it at the start of multi-step work and whenever a step's status changes.", `{
 "type":"object","properties":{
  "steps":{"type":"array","items":{"type":"object","properties":{
    "id":{"type":"string"},"title":{"type":"string"},
    "status":{"type":"string","enum":["pending","in_progress","done","skipped"]}},"required":["title","status"]}},
  "note":{"type":"string"}},
 "required":["steps"]}`)
}

func (updatePlan) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	return policy.Action{Tool: "update_plan", Kind: policy.KindMeta, Summary: "update plan"}, nil
}

func (updatePlan) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a struct {
		Steps []PlanStep `json:"steps"`
		Note  string     `json:"note"`
	}
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	inProgress := 0
	for i := range a.Steps {
		if a.Steps[i].ID == "" {
			a.Steps[i].ID = fmt.Sprint(i + 1)
		}
		switch a.Steps[i].Status {
		case "pending", "in_progress", "done", "skipped":
		default:
			a.Steps[i].Status = "pending"
		}
		if a.Steps[i].Status == "in_progress" {
			inProgress++
		}
	}
	env.Plan.Set(a.Steps, a.Note)
	msg := fmt.Sprintf("plan updated (%d steps)", len(a.Steps))
	if inProgress > 1 {
		msg += "; note: keep only one step in_progress at a time"
	}
	return msg, nil
}

// ---------- remember / recall ----------

type remember struct{}

func (remember) Name() string { return "remember" }
func (remember) Def() llm.ToolDef {
	return def("remember", "Save a durable project memory for future sessions: a fact about the codebase, a decision, a known bug, a user preference, or a reusable skill (a procedure that worked).", `{
 "type":"object","properties":{
  "kind":{"type":"string","enum":["fact","decision","bug","preference","skill"]},
  "content":{"type":"string","description":"One concise, self-contained statement"},
  "tags":{"type":"array","items":{"type":"string"}}},
 "required":["kind","content"]}`)
}

func (remember) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	return policy.Action{Tool: "remember", Kind: policy.KindMeta, Summary: "save memory"}, nil
}

func (remember) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a struct {
		Kind    string   `json:"kind"`
		Content string   `json:"content"`
		Tags    []string `json:"tags"`
	}
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	if env.Memory == nil {
		return "", errors.New("memory is not available")
	}
	if strings.TrimSpace(a.Content) == "" {
		return "", errors.New("content is empty")
	}
	// only the kinds the tool offers: a lesson written here would skip proof
	if !memory.ModelMay(a.Kind) {
		return "", fmt.Errorf("kind must be one of %s", strings.Join(memory.ModelKinds, ", "))
	}
	id, err := env.Memory.Remember(ctx, a.Kind, a.Content, a.Tags)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("remembered (#%d)", id), nil
}

type recall struct{}

func (recall) Name() string { return "recall" }
func (recall) Def() llm.ToolDef {
	return def("recall", "Search project memory (facts, decisions, known bugs, preferences, skills, past runs).", `{
 "type":"object","properties":{"query":{"type":"string"}},"required":["query"]}`)
}

func (recall) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	return policy.Action{Tool: "recall", Kind: policy.KindMeta, Summary: "search memory"}, nil
}

func (recall) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a struct {
		Query string `json:"query"`
	}
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	if env.Memory == nil {
		return "", errors.New("memory is not available")
	}
	items, err := env.Memory.Recall(ctx, a.Query, 10)
	if err != nil {
		return "", err
	}
	if len(items) == 0 {
		return "no matching memories", nil
	}
	return strings.Join(items, "\n"), nil
}

// ---------- spawn_subagents ----------

type spawnSubagents struct{}

func (spawnSubagents) Name() string { return "spawn_subagents" }
func (spawnSubagents) Def() llm.ToolDef {
	return def("spawn_subagents", "Run up to 4 independent read-only research subtasks in parallel, each in its own isolated context (e.g. 'find where auth tokens are validated'). Returns one report per task. Use for investigation that can be split; subagents cannot modify files. Start a subtask with @verifier, @reviewer or @researcher to have it done in that role.", `{
 "type":"object","properties":{"tasks":{"type":"array","items":{"type":"string"},"maxItems":4}},"required":["tasks"]}`)
}

func (spawnSubagents) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	return policy.Action{Tool: "spawn_subagents", Kind: policy.KindMeta, Summary: "spawn read-only subagents"}, nil
}

func (spawnSubagents) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a struct {
		Tasks []string `json:"tasks"`
	}
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	if env.Spawn == nil {
		return "", errors.New("subagents are not available here")
	}
	if len(a.Tasks) == 0 {
		return "", errors.New("no tasks")
	}
	if len(a.Tasks) > 4 {
		a.Tasks = a.Tasks[:4]
	}
	reports, err := env.Spawn(ctx, a.Tasks)
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	for i, r := range reports {
		fmt.Fprintf(&sb, "## Subtask %d: %s\n%s\n\n", i+1, a.Tasks[i], r)
	}
	return env.cut(sb.String()), nil
}

// ---------- verify ----------

type verifyTool struct{}

func (verifyTool) Name() string { return "verify" }
func (verifyTool) Def() llm.ToolDef {
	return def("verify", "Run the project's verification commands (tests, lint, typecheck) and report the result.", `{"type":"object","properties":{}}`)
}

func (verifyTool) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	// Each verification command is gated individually inside Verify.
	return policy.Action{Tool: "verify", Kind: policy.KindMeta, Summary: "run verification"}, nil
}

func (verifyTool) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	if env.Verify == nil {
		return "", errors.New("verification is not configured")
	}
	out, ok, err := env.Verify(ctx)
	if err != nil {
		return "", err
	}
	if !ok {
		return out, errors.New("verification failed")
	}
	return out, nil
}

// SortedNames lists tool names (for display).
func SortedNames(r *Registry) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []string
	for n := range r.tools {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// htmlText reduces HTML to readable text.
func htmlText(text string) string {
	text = reScript.ReplaceAllString(text, "")
	text = reTag.ReplaceAllString(text, " ")
	text = strings.NewReplacer("&nbsp;", " ", "&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&#39;", "'", "&#x27;", "'").Replace(text)
	text = reSpace.ReplaceAllString(text, " ")
	return reLines.ReplaceAllString(text, "\n\n")
}

// publicOnly is client, but it connects only to public addresses. The
// policy approved a name that is not local; a lookup made when connecting
// (or a redirect) that leads to this machine or its network is refused here,
// so a name cannot change its answer between the check and the fetch.
func publicOnly(client *http.Client) *http.Client {
	d := &net.Dialer{Timeout: 15 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		if ip := net.ParseIP(host); ip == nil || policy.LocalIP(ip) {
			return fmt.Errorf("%s is on this machine or its local network; the fetch was for a public address", host)
		}
		return nil
	}}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil // used only when no proxy is set
	t.DialContext = d.DialContext
	c := *client
	c.Transport = t
	return &c
}
