package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/policy"
)

// More returns the second set of built-in tools: finding and reading in bulk,
// structured edits, moving and deleting, test and lint runners that find the
// project's own command, a general HTTP client, and a question to the user.
func More() []Tool {
	return []Tool{globTool{}, readMany{}, outlineTool{}, jsonQuery{}, multiEdit{}, applyPatch{}, movePath{}, deletePath{},
		projectCmd{name: "run_tests"}, projectCmd{name: "diagnostics"}, httpRequest{}, askUser{}}
}

func readAction(env *Env, tool, p, summary string) (policy.Action, error) {
	abs, _, err := env.WS.Resolve(p)
	if err != nil {
		return policy.Action{}, err
	}
	return policy.Action{Tool: tool, Kind: policy.KindRead, Paths: []string{abs}, Summary: summary}, nil
}

// ---------- glob ----------

type globTool struct{}

func (globTool) Name() string { return "glob" }
func (globTool) Def() llm.ToolDef {
	return def("glob", "Find files by a glob pattern relative to the workspace. ** matches any number of directories (src/**/*.go). Returns paths, newest first.", `{
 "type":"object","properties":{"pattern":{"type":"string"},"limit":{"type":"integer","description":"default 200"}},"required":["pattern"]}`)
}

type globArgs struct {
	Pattern string `json:"pattern"`
	Limit   int    `json:"limit"`
}

func (globTool) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a globArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	if a.Pattern == "" {
		return policy.Action{}, errors.New("pattern is required")
	}
	return readAction(env, "glob", ".", "glob "+a.Pattern)
}

// MatchGlob reports whether a slash-separated relative path matches a pattern
// in which ** stands for any number of path segments.
func MatchGlob(pattern, name string) bool {
	return matchSegs(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

func matchSegs(pat, segs []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			if len(pat) == 1 {
				return true
			}
			for i := 0; i <= len(segs); i++ {
				if matchSegs(pat[1:], segs[i:]) {
					return true
				}
			}
			return false
		}
		if len(segs) == 0 {
			return false
		}
		if ok, _ := path.Match(pat[0], segs[0]); !ok {
			return false
		}
		pat, segs = pat[1:], segs[1:]
	}
	return len(segs) == 0
}

func (globTool) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a globArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	if a.Limit <= 0 || a.Limit > 2000 {
		a.Limit = 200
	}
	pattern := strings.TrimPrefix(filepath.ToSlash(a.Pattern), "./")
	if !strings.Contains(pattern, "/") {
		pattern = "**/" + pattern // a bare *.go means anywhere, as people expect
	}
	type hit struct {
		rel string
		mod time.Time
	}
	var hits []hit
	root := env.WS.Root
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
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
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if MatchGlob(pattern, rel) {
			h := hit{rel: rel}
			if info, err := d.Info(); err == nil {
				h.mod = info.ModTime()
			}
			hits = append(hits, h)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(hits) == 0 {
		return "no files match " + a.Pattern, nil
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].mod.After(hits[j].mod) })
	total := len(hits)
	if len(hits) > a.Limit {
		hits = hits[:a.Limit]
	}
	var sb strings.Builder
	for _, h := range hits {
		sb.WriteString(h.rel + "\n")
	}
	if total > len(hits) {
		fmt.Fprintf(&sb, "… %d more (raise limit or narrow the pattern)\n", total-len(hits))
	}
	return sb.String(), nil
}

// ---------- read_many ----------

type readMany struct{}

func (readMany) Name() string { return "read_many" }
func (readMany) Def() llm.ToolDef {
	return def("read_many", "Read several files in one call (up to 12). Each is returned whole when small, otherwise its first lines.", `{
 "type":"object","properties":{"paths":{"type":"array","items":{"type":"string"}}},"required":["paths"]}`)
}

type readManyArgs struct {
	Paths []string `json:"paths"`
}

func (readMany) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a readManyArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	if len(a.Paths) == 0 || len(a.Paths) > 12 {
		return policy.Action{}, errors.New("give 1 to 12 paths")
	}
	act := policy.Action{Tool: "read_many", Kind: policy.KindRead, Summary: fmt.Sprintf("read %d files", len(a.Paths))}
	for _, p := range a.Paths {
		abs, _, err := env.WS.Resolve(p)
		if err != nil {
			return policy.Action{}, err
		}
		act.Paths = append(act.Paths, abs)
	}
	return act, nil
}

func (readMany) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a readManyArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	per := env.MaxOutput / len(a.Paths)
	if per < 1500 {
		per = 1500
	}
	var sb strings.Builder
	for _, p := range a.Paths {
		abs, _, err := env.WS.Resolve(p)
		if err != nil {
			fmt.Fprintf(&sb, "=== %s ===\nERROR: %v\n\n", p, err)
			continue
		}
		data, err := os.ReadFile(abs)
		switch {
		case err != nil:
			fmt.Fprintf(&sb, "=== %s ===\nERROR: %v\n\n", p, err)
		case bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0:
			fmt.Fprintf(&sb, "=== %s ===\n(binary file, %d bytes)\n\n", env.WS.Rel(abs), len(data))
		default:
			fmt.Fprintf(&sb, "=== %s ===\n%s\n\n", env.WS.Rel(abs), truncate(string(data), per))
		}
	}
	return sb.String(), nil
}

// ---------- outline ----------

type outlineTool struct{}

func (outlineTool) Name() string { return "outline" }
func (outlineTool) Def() llm.ToolDef {
	return def("outline", "List the functions, types and classes declared in a source file with their line numbers, without reading the bodies.", `{
 "type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)
}

type pathArg struct {
	Path string `json:"path"`
}

func (outlineTool) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a pathArg
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	if a.Path == "" {
		return policy.Action{}, errors.New("path is required")
	}
	return readAction(env, "outline", a.Path, "outline "+a.Path)
}

var declRE = regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?(?:pub(?:\([a-z]+\))?\s+)?(?:public\s+|private\s+|protected\s+|static\s+|abstract\s+|final\s+)*(?:async\s+)?(?:def|class|function|func|fn|struct|enum|trait|impl|interface|type|module|namespace)\s+[A-Za-z_$]`)

func (outlineTool) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a pathArg
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	abs, _, err := env.WS.Resolve(a.Path)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	lines := declLines(abs, data)
	if len(lines) == 0 {
		return "no declarations found in " + a.Path, nil
	}
	return env.cut(strings.Join(lines, "\n")), nil
}

// declLines lists the declarations of a source file as "line  text".
func declLines(abs string, data []byte) []string {
	var lines []string
	if strings.HasSuffix(abs, ".go") {
		fset := token.NewFileSet()
		if f, err := parser.ParseFile(fset, abs, data, parser.SkipObjectResolution); err == nil {
			for _, d := range f.Decls {
				switch d := d.(type) {
				case *ast.FuncDecl:
					name := d.Name.Name
					if d.Recv != nil && len(d.Recv.List) > 0 {
						name = "(" + exprString(d.Recv.List[0].Type) + ") " + name
					}
					lines = append(lines, fmt.Sprintf("%5d  func %s", fset.Position(d.Pos()).Line, name))
				case *ast.GenDecl:
					for _, s := range d.Specs {
						if ts, ok := s.(*ast.TypeSpec); ok {
							lines = append(lines, fmt.Sprintf("%5d  type %s", fset.Position(ts.Pos()).Line, ts.Name.Name))
						}
					}
				}
			}
		}
	}
	if lines == nil {
		for i, l := range strings.Split(string(data), "\n") {
			if declRE.MatchString(l) {
				lines = append(lines, fmt.Sprintf("%5d  %s", i+1, truncate(strings.TrimSpace(l), 140)))
			}
		}
	}
	return lines
}

func exprString(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.StarExpr:
		return "*" + exprString(e.X)
	case *ast.IndexExpr:
		return exprString(e.X)
	case *ast.IndexListExpr:
		return exprString(e.X)
	}
	return "?"
}

// ---------- json_query ----------

type jsonQuery struct{}

func (jsonQuery) Name() string { return "json_query" }
func (jsonQuery) Def() llm.ToolDef {
	return def("json_query", "Read one value from a JSON or YAML file by path, e.g. scripts.test or dependencies or items[0].name. An empty query lists the top-level keys.", `{
 "type":"object","properties":{"path":{"type":"string"},"query":{"type":"string"}},"required":["path"]}`)
}

type jsonQueryArgs struct {
	Path  string `json:"path"`
	Query string `json:"query"`
}

func (jsonQuery) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a jsonQueryArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	if a.Path == "" {
		return policy.Action{}, errors.New("path is required")
	}
	return readAction(env, "json_query", a.Path, strings.TrimSpace("query "+a.Path+" "+a.Query))
}

var queryStep = regexp.MustCompile(`^([^.\[\]]+)|^\[(\d+)\]|^\.`)

func (jsonQuery) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a jsonQueryArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	abs, _, err := env.WS.Resolve(a.Path)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	var v any
	if ext := strings.ToLower(filepath.Ext(abs)); ext == ".yaml" || ext == ".yml" {
		err = yaml.Unmarshal(data, &v)
	} else {
		err = json.Unmarshal(data, &v)
	}
	if err != nil {
		return "", fmt.Errorf("cannot parse %s: %w", a.Path, err)
	}
	q := strings.TrimSpace(a.Query)
	for q != "" {
		m := queryStep.FindStringSubmatch(q)
		if m == nil {
			return "", fmt.Errorf("cannot read the query at %q", q)
		}
		q = q[len(m[0]):]
		switch {
		case m[1] != "":
			obj, ok := v.(map[string]any)
			if !ok {
				return "", fmt.Errorf("%q: not an object", m[1])
			}
			if v, ok = obj[m[1]]; !ok {
				keys := make([]string, 0, len(obj))
				for k := range obj {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				return "", fmt.Errorf("no key %q; keys here: %s", m[1], truncate(strings.Join(keys, ", "), 400))
			}
		case m[2] != "":
			arr, ok := v.([]any)
			i, _ := strconv.Atoi(m[2])
			if !ok || i >= len(arr) {
				return "", fmt.Errorf("[%s]: not an array or index out of range", m[2])
			}
			v = arr[i]
		}
	}
	if obj, ok := v.(map[string]any); ok && strings.TrimSpace(a.Query) == "" {
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return "keys: " + strings.Join(keys, ", "), nil
	}
	out, _ := json.MarshalIndent(v, "", "  ")
	return env.cut(string(out)), nil
}

// ---------- multi_edit ----------

type multiEdit struct{}

func (multiEdit) Name() string { return "multi_edit" }
func (multiEdit) Def() llm.ToolDef {
	return def("multi_edit", "Apply several exact replacements to one file in order, all or nothing. Each old_string must occur exactly once at the time it is applied (or set replace_all).", `{
 "type":"object","properties":{"path":{"type":"string"},"edits":{"type":"array","items":{"type":"object","properties":{
 "old_string":{"type":"string"},"new_string":{"type":"string"},"replace_all":{"type":"boolean"}},"required":["old_string","new_string"]}}},"required":["path","edits"]}`)
}

type multiEditArgs struct {
	Path  string `json:"path"`
	Edits []struct {
		Old        string `json:"old_string"`
		New        string `json:"new_string"`
		ReplaceAll bool   `json:"replace_all"`
	} `json:"edits"`
}

func (multiEdit) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a multiEditArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	if a.Path == "" || len(a.Edits) == 0 {
		return policy.Action{}, errors.New("path and at least one edit are required")
	}
	abs, _, err := env.WS.Resolve(a.Path)
	if err != nil {
		return policy.Action{}, err
	}
	return policy.Action{Tool: "multi_edit", Kind: policy.KindWrite, Paths: []string{abs}, Summary: fmt.Sprintf("edit %s (%d changes)", env.WS.Rel(abs), len(a.Edits))}, nil
}

func (multiEdit) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a multiEditArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	abs, _, err := env.WS.Resolve(a.Path)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	text := string(data)
	for i, e := range a.Edits {
		n := strings.Count(text, e.Old)
		switch {
		case e.Old == "":
			return "", fmt.Errorf("edit %d: old_string is empty; nothing was changed", i+1)
		case n == 0:
			return "", fmt.Errorf("edit %d: old_string not found; nothing was changed", i+1)
		case n > 1 && !e.ReplaceAll:
			return "", fmt.Errorf("edit %d: old_string occurs %d times, add context or set replace_all; nothing was changed", i+1, n)
		}
		text = strings.ReplaceAll(text, e.Old, e.New)
	}
	env.Changes.Before(abs)
	if err := os.WriteFile(abs, []byte(text), permOf(abs)); err != nil {
		return "", err
	}
	return fmt.Sprintf("applied %d edits to %s", len(a.Edits), env.WS.Rel(abs)), nil
}

// ---------- apply_patch ----------

type applyPatch struct{}

func (applyPatch) Name() string { return "apply_patch" }
func (applyPatch) Def() llm.ToolDef {
	return def("apply_patch", "Apply a unified diff that may touch several files (--- a/path, +++ b/path, @@ hunks; /dev/null creates or deletes). Hunks are located by their context lines, not line numbers. All files change or none does.", `{
 "type":"object","properties":{"patch":{"type":"string"}},"required":["patch"]}`)
}

type patchArgs struct {
	Patch string `json:"patch"`
}

type hunk struct{ old, new []string }

type filePatch struct {
	oldPath, newPath string
	hunks            []hunk
}

func patchPath(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\t'); i >= 0 {
		s = s[:i]
	}
	if s == "/dev/null" {
		return ""
	}
	if strings.HasPrefix(s, "a/") || strings.HasPrefix(s, "b/") {
		s = s[2:]
	}
	return s
}

func parsePatch(text string) ([]filePatch, error) {
	var out []filePatch
	var cur *filePatch
	var h *hunk
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		switch {
		case strings.HasPrefix(l, "--- ") && i+1 < len(lines) && strings.HasPrefix(lines[i+1], "+++ "):
			out = append(out, filePatch{oldPath: patchPath(l[4:]), newPath: patchPath(lines[i+1][4:])})
			cur, h = &out[len(out)-1], nil
			i++
		case strings.HasPrefix(l, "@@"):
			if cur == nil {
				return nil, errors.New("a hunk appears before any file header (--- / +++)")
			}
			cur.hunks = append(cur.hunks, hunk{})
			h = &cur.hunks[len(cur.hunks)-1]
		case h == nil:
			// text between files (diff --git, index ...) is ignored
		case strings.HasPrefix(l, "+"):
			h.new = append(h.new, l[1:])
		case strings.HasPrefix(l, "-"):
			h.old = append(h.old, l[1:])
		case strings.HasPrefix(l, " "):
			h.old, h.new = append(h.old, l[1:]), append(h.new, l[1:])
		case l == "" && i == len(lines)-1:
		case l == "":
			h.old, h.new = append(h.old, ""), append(h.new, "")
		case strings.HasPrefix(l, `\`): // "\ No newline at end of file"
		default:
			h = nil
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no file header found: a patch needs '--- a/path' and '+++ b/path' lines")
	}
	for _, f := range out {
		if f.oldPath == "" && f.newPath == "" {
			return nil, errors.New("a file header names no path")
		}
		if len(f.hunks) == 0 && f.newPath != "" {
			return nil, fmt.Errorf("%s: no hunks", f.newPath)
		}
	}
	return out, nil
}

func (applyPatch) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a patchArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	fps, err := parsePatch(a.Patch)
	if err != nil {
		return policy.Action{}, err
	}
	act := policy.Action{Tool: "apply_patch", Kind: policy.KindWrite}
	var names []string
	for _, f := range fps {
		for _, p := range []string{f.oldPath, f.newPath} {
			if p == "" {
				continue
			}
			abs, _, err := env.WS.Resolve(p)
			if err != nil {
				return policy.Action{}, err
			}
			if len(act.Paths) == 0 || act.Paths[len(act.Paths)-1] != abs {
				act.Paths = append(act.Paths, abs)
				names = append(names, env.WS.Rel(abs))
			}
		}
	}
	act.Summary = "patch " + truncate(strings.Join(names, ", "), 160)
	return act, nil
}

func indexLines(hay, needle []string, from int, loose bool) int {
	eq := func(a, b string) bool {
		if loose {
			return strings.TrimSpace(a) == strings.TrimSpace(b)
		}
		return a == b
	}
	for i := from; i+len(needle) <= len(hay); i++ {
		ok := true
		for j := range needle {
			if !eq(hay[i+j], needle[j]) {
				ok = false
				break
			}
		}
		if ok {
			return i
		}
	}
	return -1
}

func (applyPatch) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a patchArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	fps, err := parsePatch(a.Patch)
	if err != nil {
		return "", err
	}
	type result struct {
		abs     string
		content string
		remove  bool
	}
	var results []result
	for _, f := range fps {
		if f.newPath == "" { // delete
			abs, _, err := env.WS.Resolve(f.oldPath)
			if err != nil {
				return "", err
			}
			if _, err := os.Stat(abs); err != nil {
				return "", fmt.Errorf("%s: cannot delete, it does not exist; nothing was changed", f.oldPath)
			}
			results = append(results, result{abs: abs, remove: true})
			continue
		}
		abs, _, err := env.WS.Resolve(f.newPath)
		if err != nil {
			return "", err
		}
		var lines []string
		trailing := true
		if f.oldPath != "" {
			src, _, err := env.WS.Resolve(f.oldPath)
			if err != nil {
				return "", err
			}
			data, err := os.ReadFile(src)
			if err != nil {
				return "", fmt.Errorf("%s: %v; nothing was changed", f.oldPath, err)
			}
			text := string(data)
			trailing = strings.HasSuffix(text, "\n") || text == ""
			lines = strings.Split(strings.TrimSuffix(text, "\n"), "\n")
			if text == "" {
				lines = nil
			}
		}
		at := 0
		for n, h := range f.hunks {
			pos := indexLines(lines, h.old, at, false)
			if pos < 0 {
				pos = indexLines(lines, h.old, 0, false)
			}
			if pos < 0 {
				pos = indexLines(lines, h.old, 0, true)
			}
			if pos < 0 {
				return "", fmt.Errorf("%s: hunk %d does not match the file (its context or removed lines were not found); nothing was changed. Read the file again and rebuild the patch", f.newPath, n+1)
			}
			next := append([]string{}, lines[:pos]...)
			next = append(next, h.new...)
			lines = append(next, lines[pos+len(h.old):]...)
			at = pos + len(h.new)
		}
		content := strings.Join(lines, "\n")
		if trailing && content != "" {
			content += "\n"
		}
		results = append(results, result{abs: abs, content: content})
		if f.oldPath != "" && f.oldPath != f.newPath { // rename
			src, _, _ := env.WS.Resolve(f.oldPath)
			results = append(results, result{abs: src, remove: true})
		}
	}
	var done []string
	for _, r := range results {
		env.Changes.Before(r.abs)
		if r.remove {
			if err := os.Remove(r.abs); err != nil {
				return "", err
			}
			done = append(done, "deleted "+env.WS.Rel(r.abs))
			continue
		}
		if err := os.MkdirAll(filepath.Dir(r.abs), 0o755); err != nil {
			return "", err
		}
		mode := os.FileMode(0o644)
		if st, err := os.Stat(r.abs); err == nil {
			mode = st.Mode().Perm()
		}
		if err := os.WriteFile(r.abs, []byte(r.content), mode); err != nil {
			return "", err
		}
		done = append(done, "patched "+env.WS.Rel(r.abs))
	}
	return strings.Join(done, "\n"), nil
}

// ---------- move_path, delete_path ----------

type movePath struct{}

func (movePath) Name() string { return "move_path" }
func (movePath) Def() llm.ToolDef {
	return def("move_path", "Move or rename a file inside the workspace. The destination must not exist.", `{
 "type":"object","properties":{"from":{"type":"string"},"to":{"type":"string"}},"required":["from","to"]}`)
}

type moveArgs struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func (movePath) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a moveArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	if a.From == "" || a.To == "" {
		return policy.Action{}, errors.New("from and to are required")
	}
	from, _, err := env.WS.Resolve(a.From)
	if err != nil {
		return policy.Action{}, err
	}
	to, _, err := env.WS.Resolve(a.To)
	if err != nil {
		return policy.Action{}, err
	}
	return policy.Action{Tool: "move_path", Kind: policy.KindWrite, Paths: []string{from, to}, Summary: fmt.Sprintf("move %s → %s", env.WS.Rel(from), env.WS.Rel(to))}, nil
}

func (movePath) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a moveArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	from, _, err := env.WS.Resolve(a.From)
	if err != nil {
		return "", err
	}
	to, _, err := env.WS.Resolve(a.To)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(from)
	if err != nil {
		return "", err
	}
	if st.IsDir() {
		return "", errors.New("move_path moves files; move a directory's files one by one or use git mv through run_shell")
	}
	if _, err := os.Stat(to); err == nil {
		return "", fmt.Errorf("%s already exists", a.To)
	}
	env.Changes.Before(from)
	env.Changes.Before(to)
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(from, to); err != nil {
		return "", err
	}
	return fmt.Sprintf("moved %s to %s", env.WS.Rel(from), env.WS.Rel(to)), nil
}

type deletePath struct{}

func (deletePath) Name() string { return "delete_path" }
func (deletePath) Def() llm.ToolDef {
	return def("delete_path", "Delete a file, or a directory with at most 200 files, inside the workspace. It can be undone with the run's undo.", `{
 "type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)
}

func (deletePath) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a pathArg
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
	if abs == env.WS.Root {
		return policy.Action{}, errors.New("refusing to delete the workspace itself")
	}
	return policy.Action{Tool: "delete_path", Kind: policy.KindWrite, Paths: []string{abs}, Summary: "delete " + env.WS.Rel(abs)}, nil
}

func (deletePath) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a pathArg
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	abs, _, err := env.WS.Resolve(a.Path)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		env.Changes.Before(abs)
		if err := os.Remove(abs); err != nil {
			return "", err
		}
		return "deleted " + env.WS.Rel(abs), nil
	}
	var filesIn []string
	err = filepath.WalkDir(abs, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			filesIn = append(filesIn, p)
			if len(filesIn) > 200 {
				return errors.New("the directory holds more than 200 files; delete it in parts")
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	for _, p := range filesIn {
		env.Changes.Before(p)
	}
	if err := os.RemoveAll(abs); err != nil {
		return "", err
	}
	return fmt.Sprintf("deleted %s (%d files)", env.WS.Rel(abs), len(filesIn)), nil
}

// ---------- run_tests, diagnostics ----------

// projectCmd runs the project's own test or lint command, found from the
// files in the workspace root.
type projectCmd struct{ name string }

func (p projectCmd) Name() string { return p.name }
func (p projectCmd) Def() llm.ToolDef {
	if p.name == "run_tests" {
		return def("run_tests", "Run the project's tests with the command its files imply (go test, npm test, pytest, cargo test, mvn test, gradle test, sbt test, dotnet test, ctest, make test). Optional target narrows it (a package, file or test path). Passing runs return a short summary; failures return the output.", `{
 "type":"object","properties":{"target":{"type":"string"}}}`)
	}
	return def("diagnostics", "Run the project's static checks with the command its files imply (go vet, tsc --noEmit, cargo check, python compile check, a Maven, Gradle, sbt, .NET or CMake build without tests, bash -n for shell scripts) and return what they report.", `{
 "type":"object","properties":{"target":{"type":"string"}}}`)
}

type targetArg struct {
	Target string `json:"target"`
}

var safeTarget = regexp.MustCompile(`^[A-Za-z0-9_./:@\-\[\]=]{1,200}$`)

func exists(env *Env, name string) bool {
	_, err := os.Stat(filepath.Join(env.WS.Root, name))
	return err == nil
}

func (p projectCmd) command(env *Env, target string) (string, error) {
	if target != "" && !safeTarget.MatchString(target) {
		return "", errors.New("target may only contain letters, digits and . / _ - : @ [ ] =")
	}
	with := func(base, def string) string {
		if target != "" {
			return base + " " + target
		}
		return strings.TrimSpace(base + " " + def)
	}
	test := p.name == "run_tests"
	switch {
	case exists(env, "go.mod"):
		if test {
			return with("go test", "./..."), nil
		}
		return with("go vet", "./..."), nil
	case exists(env, "Cargo.toml"):
		if test {
			return with("cargo test", ""), nil
		}
		return "cargo check", nil
	case exists(env, "package.json"):
		if test {
			if target != "" {
				return "npm test --silent -- " + target, nil
			}
			return "npm test --silent", nil
		}
		if exists(env, "tsconfig.json") {
			return "npx --no-install tsc --noEmit", nil
		}
		return "", errors.New("no static check found for this project (no tsconfig.json); use run_shell with the project's lint command")
	case exists(env, "pyproject.toml") || exists(env, "pytest.ini") || exists(env, "setup.py") || exists(env, "requirements.txt") || exists(env, "tests"):
		if test {
			return with("python3 -m pytest -q", ""), nil
		}
		return with("python3 -m compileall -q", "."), nil
	case exists(env, "Makefile") && test:
		return "make test", nil
	}
	if tc := config.DetectToolchain(env.WS.Root); tc != nil {
		switch {
		case test && target != "" && tc.TestOne != "":
			return fmt.Sprintf(tc.TestOne, target), nil
		case test && tc.Test != "":
			return tc.Test, nil
		case !test && tc.Check != "":
			return tc.Check, nil
		}
		return "", fmt.Errorf("a %s project has no known command to be %s; use run_shell with the right command", tc.Name,
			map[bool]string{true: "tested", false: "checked"}[test])
	}
	return "", fmt.Errorf("cannot tell how this project is %s: no go.mod, Cargo.toml, package.json, pyproject.toml, pom.xml, build.gradle, build.sbt, .sln or .csproj, CMakeLists.txt or Makefile in the workspace root. Use run_shell with the right command",
		map[bool]string{true: "tested", false: "checked"}[test])
}

func (p projectCmd) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a targetArg
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	cmd, err := p.command(env, a.Target)
	if err != nil {
		return policy.Action{}, err
	}
	return policy.Action{Tool: p.name, Kind: policy.KindExec, Command: cmd, Summary: "$ " + cmd}, nil
}

func (p projectCmd) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a targetArg
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	cmd, err := p.command(env, a.Target)
	if err != nil {
		return "", err
	}
	res, err := env.Exec.Run(ctx, cmd, 10*time.Minute)
	if err != nil {
		return "", err
	}
	out := strings.TrimRight(res.Output, "\n")
	if res.ExitCode == 0 {
		lines := strings.Split(out, "\n")
		if len(lines) > 12 {
			lines = append([]string{fmt.Sprintf("… %d earlier lines", len(lines)-12)}, lines[len(lines)-12:]...)
		}
		return fmt.Sprintf("PASS: %s (%.1fs)\n%s", cmd, res.Duration.Seconds(), strings.Join(lines, "\n")), nil
	}
	return env.cut(fmt.Sprintf("FAIL: %s (exit code %d, %.1fs)\n%s", cmd, res.ExitCode, res.Duration.Seconds(), out)), exitErr(res.ExitCode)
}

// ---------- http_request ----------

type httpRequest struct{}

func (httpRequest) Name() string { return "http_request" }
func (httpRequest) Def() llm.ToolDef {
	return def("http_request", "Send an HTTP request (any method, headers, body) and return the status and body. To authenticate, write {{secret:NAME}} where the credential goes, e.g. \"Authorization\": \"Bearer {{secret:github_token}}\": Kite fills it in from the local vault after the user approves; you never see the value. Subject to the network policy.", `{
 "type":"object","properties":{"method":{"type":"string","description":"default GET"},"url":{"type":"string"},
 "headers":{"type":"object","additionalProperties":{"type":"string"}},"body":{"type":"string"},
 "json":{"description":"sent as a JSON body with Content-Type: application/json"}},"required":["url"]}`)
}

type httpArgs struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
	JSON    json.RawMessage   `json:"json"`
}

func (a *httpArgs) norm() error {
	a.Method = strings.ToUpper(strings.TrimSpace(a.Method))
	if a.Method == "" {
		a.Method = http.MethodGet
	}
	switch a.Method {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS":
	default:
		return fmt.Errorf("unsupported method %q", a.Method)
	}
	u, err := url.Parse(a.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("url must be an absolute http(s) URL")
	}
	return nil
}

func (httpRequest) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a httpArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	if err := a.norm(); err != nil {
		return policy.Action{}, err
	}
	return policy.Action{Tool: "http_request", Kind: policy.KindNetwork, URL: a.URL, Summary: a.Method + " " + a.URL}, nil
}

func (httpRequest) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a httpArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	if err := a.norm(); err != nil {
		return "", err
	}
	var body io.Reader
	if len(a.JSON) > 0 && string(a.JSON) != "null" {
		body = bytes.NewReader(a.JSON)
	} else if a.Body != "" {
		body = strings.NewReader(a.Body)
	}
	req, err := http.NewRequestWithContext(ctx, a.Method, a.URL, body)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "kite-agent")
	if len(a.JSON) > 0 && string(a.JSON) != "null" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range a.Headers {
		req.Header.Set(k, v)
	}
	base := env.HTTP
	if base == nil {
		base = &http.Client{Timeout: 60 * time.Second}
	}
	// The gate (and the approval of any secret in the headers or body) was
	// for this host. A redirect to another host is not followed: the model
	// gets the 3xx answer and can ask for the new address, which is then
	// judged on its own.
	client := *base
	origin := req.URL.Host
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if !strings.EqualFold(next.URL.Host, origin) || len(via) >= 10 {
			return http.ErrUseLastResponse
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", err
	}
	text := string(data)
	if bytes.IndexByte(data[:min(len(data), 4000)], 0) >= 0 {
		text = fmt.Sprintf("(binary body, %d bytes)", len(data))
	}
	out := fmt.Sprintf("HTTP %d %s\ncontent-type: %s\n\n%s", resp.StatusCode, http.StatusText(resp.StatusCode), resp.Header.Get("Content-Type"), strings.TrimSpace(text))
	if resp.StatusCode >= 400 {
		return env.cut(out), fmt.Errorf("the server answered %d", resp.StatusCode)
	}
	return env.cut(out), nil
}

// ---------- ask_user ----------

type askUser struct{}

func (askUser) Name() string { return "ask_user" }
func (askUser) Def() llm.ToolDef {
	return def("ask_user", "Ask the user one question when the task cannot continue without their decision (two readings of the request, a destructive choice). Give 2 to 4 short options when you can. Do not use it for things you can find out yourself.", `{
 "type":"object","properties":{"question":{"type":"string"},"options":{"type":"array","items":{"type":"string"}}},"required":["question"]}`)
}

type askArgs struct {
	Question string   `json:"question"`
	Options  []string `json:"options"`
}

func (askUser) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	var a askArgs
	if err := parse(raw, &a); err != nil {
		return policy.Action{}, err
	}
	if strings.TrimSpace(a.Question) == "" {
		return policy.Action{}, errors.New("question is required")
	}
	if len(a.Options) > 6 {
		return policy.Action{}, errors.New("at most 6 options")
	}
	return policy.Action{Tool: "ask_user", Kind: policy.KindMeta, Summary: "ask: " + truncate(a.Question, 120)}, nil
}

func (askUser) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	var a askArgs
	if err := parse(raw, &a); err != nil {
		return "", err
	}
	if env.Ask == nil {
		return "", errors.New("nobody is there to answer in this run: decide yourself, pick the safer reading and say which assumption you made")
	}
	ans, err := env.Ask(ctx, a.Question, a.Options)
	if err != nil {
		return "", err
	}
	return "The user answered: " + ans, nil
}
