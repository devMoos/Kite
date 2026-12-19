package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/router"
	"github.com/devmoos/kite/internal/sandbox"
)

// Spec is the compiled, machine-checkable form of the user's intent.
type Spec struct {
	Goal           string      `json:"goal"`
	Kind           string      `json:"kind"`
	Deliverables   []string    `json:"deliverables,omitempty"`
	Preconditions  []Condition `json:"preconditions,omitempty"`
	Postconditions []Condition `json:"postconditions,omitempty"`
	Constraints    []string    `json:"constraints,omitempty"`
	RiskyActions   []string    `json:"risky_actions,omitempty"`
	Acceptance     []string    `json:"acceptance_criteria,omitempty"`
	// Subtasks are independent read-only investigations that can run in parallel.
	Subtasks []string `json:"parallel_subtasks,omitempty"`
	// Edits are independent changes with disjoint file scopes that writer
	// subagents can make in parallel, each in an isolated copy of the workspace.
	Edits []EditTask `json:"parallel_edits,omitempty"`
	// Invariants must hold over the whole run; Kite checks them before every
	// action and in the verifier (see trajectory.go).
	Invariants []string `json:"invariants,omitempty"`
	Critical   bool     `json:"critical,omitempty"`
	// Compiled is false when the spec was derived heuristically (no model call).
	Compiled bool `json:"compiled"`
}

// EditTask is one parallel edit: what to change and which files it may touch.
type EditTask struct {
	Task  string   `json:"task"`
	Files []string `json:"files"`           // globs relative to the workspace
	After []int    `json:"after,omitempty"` // indexes of edits that must finish first
}

// Condition is a predicate over the workspace. Machine-checkable forms:
//
//	command:<shell command>          exit code 0 (runs through the policy gate)
//	file_exists:<path>
//	file_absent:<path>
//	file_contains:<path>::<text>
//	file_not_contains:<path>::<text>
//	manual:<description>             checked by diff review, not by the machine
type Condition struct {
	Description string `json:"description"`
	Check       string `json:"check"`
}

// Predicate renders the condition in a first-order style, e.g. file_contains("a.go", "x").
func (c Condition) Predicate() string {
	kind, arg, ok := strings.Cut(c.Check, ":")
	if !ok {
		return "manual(" + quote(c.Description) + ")"
	}
	switch kind {
	case "file_contains", "file_not_contains":
		p, t, _ := strings.Cut(arg, "::")
		return fmt.Sprintf("%s(%s, %s)", kind, quote(p), quote(t))
	default:
		return fmt.Sprintf("%s(%s)", kind, quote(arg))
	}
}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }

// Formal renders the spec as predicates (pre ⇒ post) for display and logs.
func (s *Spec) Formal() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "goal(%s).\n", quote(s.Goal))
	for _, c := range s.Preconditions {
		fmt.Fprintf(&sb, "pre :- %s.\n", c.Predicate())
	}
	for _, c := range s.Postconditions {
		fmt.Fprintf(&sb, "post :- %s.\n", c.Predicate())
	}
	for _, c := range s.Constraints {
		fmt.Fprintf(&sb, "constraint(%s).\n", quote(c))
	}
	for _, r := range s.RiskyActions {
		fmt.Fprintf(&sb, "risky(%s).\n", quote(r))
	}
	for _, a := range s.Acceptance {
		fmt.Fprintf(&sb, "accept(%s).\n", quote(a))
	}
	if rules, kept := invariantRules(s.Invariants); len(kept) > 0 {
		for _, r := range rules {
			sb.WriteString(r.String() + "\n")
		}
	}
	return sb.String()
}

// Markdown renders the spec for the model.
func (s *Spec) Markdown() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "## Task specification (compiled by Kite)\nGoal: %s\nKind: %s\n", s.Goal, s.Kind)
	list := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(&sb, "%s:\n", title)
		for _, it := range items {
			fmt.Fprintf(&sb, "- %s\n", it)
		}
	}
	list("Deliverables", s.Deliverables)
	var pre, post []string
	for _, c := range s.Preconditions {
		pre = append(pre, fmt.Sprintf("%s  [%s]", c.Description, c.Check))
	}
	for _, c := range s.Postconditions {
		post = append(post, fmt.Sprintf("%s  [%s]", c.Description, c.Check))
	}
	list("Preconditions", pre)
	list("Postconditions (Kite verifies these when you finish)", post)
	list("Constraints", s.Constraints)
	list("Risky actions (expect approval or refusal)", s.RiskyActions)
	list("Invariants (Kite refuses any action that would break one)", s.Invariants)
	list("Acceptance criteria", s.Acceptance)
	return sb.String()
}

const compilerPrompt = `You are the intent compiler of a coding agent. Convert the user's request into a precise task specification.
Respond with ONE JSON object and nothing else, using exactly these keys:
{"goal": string,
 "deliverables": [string],
 "preconditions": [{"description": string, "check": string}],
 "postconditions": [{"description": string, "check": string}],
 "constraints": [string],
 "risky_actions": [string],
 "acceptance_criteria": [string],
 "parallel_subtasks": [string],
 "parallel_edits": [{"task": string, "files": [string], "after": [int]}],
 "invariants": [string],
 "critical": boolean}
Rules for "check": use one of "command:<shell command that exits 0 on success>", "file_exists:<path>", "file_absent:<path>",
"file_contains:<path>::<text>", "file_not_contains:<path>::<text>", or "manual:<what a reviewer should confirm>".
Only use commands that obviously exist in this project. Paths are relative to the workspace.
"parallel_subtasks": at most 4 independent READ-ONLY investigations worth running in parallel before editing (empty for small tasks).
"parallel_edits": only when the change splits into 2-4 independent edits whose file sets do not overlap; "files" are globs
(e.g. "src/api/**"), "after" lists the 0-based indexes of edits that must finish first. Empty for small or tightly coupled changes.
"invariants": rules that must hold for the whole run, only when the user states or clearly implies them. Forms:
"no_write:<glob>", "only_write:<glob>", "no_command:<command>", "no_network". Example: "do not touch the tests" → "no_write:tests/**".
"risky_actions": actions in this task that could destroy data, touch secrets, use the network or affect production.
Keep every list short (max 6 items).`

// compileSpec turns the task into a Spec with a cheap model call; falls back to heuristics.
func (a *Agent) compileSpec(ctx context.Context, task string, class router.Class) *Spec {
	base := heuristicSpec(task, class, a.verifyCommands())
	if class.Kind == router.KindChat || a.opts.NoCompile {
		return base
	}
	var files []string
	if entries, err := os.ReadDir(a.ws.Root); err == nil {
		for _, e := range entries {
			if len(files) >= 40 {
				break
			}
			n := e.Name()
			if e.IsDir() {
				n += "/"
			}
			files = append(files, n)
		}
	}
	user := fmt.Sprintf("Workspace top-level entries: %s\nKnown verification commands: %s\n\nUser request:\n%s",
		strings.Join(files, ", "), strings.Join(a.verifyCommands(), "; "), task)
	resp, err := a.auxCall(ctx, "compile", []llm.Message{{Role: "system", Content: compilerPrompt}, {Role: "user", Content: user}}, 1200)
	if err != nil {
		a.emit("warning", map[string]any{"message": "intent compiler unavailable, using heuristic spec: " + err.Error()})
		return base
	}
	var spec Spec
	if err := decodeJSONObject(resp, &spec); err != nil || strings.TrimSpace(spec.Goal) == "" {
		// One more try with the mistake named. A spec built from keywords
		// has no real postconditions, so it is the last resort, not the first.
		retry, rerr := a.auxCall(ctx, "compile", []llm.Message{{Role: "system", Content: compilerPrompt}, {Role: "user", Content: user},
			{Role: "assistant", Content: truncateStr(resp, 2000)},
			{Role: "user", Content: "That was not a valid JSON object with a non-empty \"goal\". Answer again with the JSON object only: no prose, no code fence."}}, 1200)
		spec = Spec{}
		if rerr != nil || decodeJSONObject(retry, &spec) != nil || strings.TrimSpace(spec.Goal) == "" {
			a.emit("warning", map[string]any{"message": "the intent compiler did not return a usable spec, twice; continuing with a spec built from the task text, which has no postconditions of its own"})
			return base
		}
	}
	spec.Kind = string(class.Kind)
	spec.Critical = spec.Critical || class.Critical
	spec.Compiled = true
	spec.Postconditions = sanitizeConditions(spec.Postconditions, a.ws)
	spec.Preconditions = sanitizeConditions(spec.Preconditions, a.ws)
	// project verification always belongs to the postconditions
	have := map[string]bool{}
	for _, c := range spec.Postconditions {
		have[c.Check] = true
	}
	for _, c := range base.Postconditions {
		if !have[c.Check] {
			spec.Postconditions = append(spec.Postconditions, c)
		}
	}
	// and so do the criteria the person wrote down
	stated := map[string]bool{}
	for _, c := range spec.Acceptance {
		stated[c] = true
	}
	for _, c := range base.Acceptance {
		if !stated[c] {
			spec.Acceptance = append(spec.Acceptance, c)
		}
	}
	if len(spec.Subtasks) > 4 {
		spec.Subtasks = spec.Subtasks[:4]
	}
	spec.Invariants = sanitizeInvariants(append(spec.Invariants, base.Invariants...))
	spec.Edits = sanitizeEdits(spec.Edits)
	return &spec
}

func heuristicSpec(task string, class router.Class, verify []string) *Spec {
	goal := strings.TrimSpace(task)
	if len(goal) > 300 {
		goal = goal[:300] + "…"
	}
	s := &Spec{Goal: goal, Kind: string(class.Kind), Critical: class.Critical, Invariants: sanitizeInvariants(statedInvariants(task))}
	for _, v := range verify {
		s.Postconditions = append(s.Postconditions, Condition{Description: "project verification passes: " + v, Check: "command:" + v})
	}
	// what the person wrote under ACCEPTANCE holds whatever the compiler makes of it
	conds, criteria := statedAcceptance(task)
	s.Postconditions = append(s.Postconditions, conds...)
	s.Acceptance = criteria
	return s
}

var (
	acceptanceRE = regexp.MustCompile(`(?im)^[ 	]*(?:#+[ 	]*)?acceptance(?:[ 	]+criteria)?[ 	]*:[ 	]*(.*)$`)
	sectionRE    = regexp.MustCompile(`^[A-Z][A-Z /]{2,}:`)
	bulletRE     = regexp.MustCompile(`^(?:[-*•]|\d+[.)])[ 	]+`)
)

// statedAcceptance reads the acceptance criteria a person wrote into the
// task (a section that starts with "ACCEPTANCE:"). A criterion that starts
// with a command in backticks, or is written as one of the checks
// (command:, file_exists: and so on), becomes a check Kite runs itself
// before the task may end as done; the others are criteria for the review.
// Nothing is guessed: plain words stay plain words.
func statedAcceptance(task string) (conds []Condition, criteria []string) {
	loc := acceptanceRE.FindStringSubmatchIndex(task)
	if loc == nil {
		return nil, nil
	}
	items := []string{}
	if first := strings.TrimSpace(task[loc[2]:loc[3]]); first != "" {
		items = append(items, first)
	}
	for _, line := range strings.Split(task[loc[1]:], "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			if len(items) > 0 {
				break
			}
			continue
		}
		if sectionRE.MatchString(line) || strings.HasPrefix(line, "#") {
			break
		}
		items = append(items, line)
	}
	for _, item := range items {
		item = strings.TrimSpace(bulletRE.ReplaceAllString(item, ""))
		if item == "" || len(conds)+len(criteria) >= 12 {
			continue
		}
		check := ""
		if strings.HasPrefix(item, "`") {
			if end := strings.Index(item[1:], "`"); end > 0 {
				check = "command:" + strings.TrimSpace(item[1:1+end])
			}
		} else if kind, arg, ok := strings.Cut(item, ":"); ok && strings.TrimSpace(arg) != "" {
			switch kind {
			case "command":
				check = kind + ":" + strings.TrimSpace(arg)
			case "file_exists", "file_absent", "file_contains", "file_not_contains":
				// a path of the workspace only
				p, _, _ := strings.Cut(strings.TrimSpace(arg), "::")
				if p = filepath.ToSlash(strings.TrimSpace(p)); !filepath.IsAbs(p) && !strings.HasPrefix(p, "/") && p != ".." && !strings.HasPrefix(p, "../") && !strings.Contains(p, "/../") {
					check = kind + ":" + strings.TrimSpace(arg)
				}
			}
		}
		if check != "" && check != "command:" {
			conds = append(conds, Condition{Description: "acceptance: " + item, Check: check})
		} else {
			criteria = append(criteria, item)
		}
	}
	return conds, criteria
}

// statedInvariants picks up constraints the user wrote in plain words, so they
// hold even when the intent compiler is unavailable.
var dontTouchRE = regexp.MustCompile(`(?i)\b(?:do not|don't|dont|never)\s+(?:touch|modify|change|edit)\s+(?:the\s+)?([\w./*-]+)`)

func statedInvariants(task string) []string {
	var out []string
	for _, m := range dontTouchRE.FindAllStringSubmatch(task, -1) {
		p := strings.Trim(m[1], "./")
		if p == "" || p == "anything" || p == "it" || p == "them" || p == "files" {
			continue
		}
		if !strings.ContainsAny(p, "*.") {
			p += "/**" // a directory name like "tests"
		}
		out = append(out, "no_write:"+p)
	}
	if regexp.MustCompile(`(?i)\b(?:no|without|offline|don't use the|do not use the)\s+(?:network|internet)\b`).MatchString(task) {
		out = append(out, "no_network")
	}
	return out
}

func sanitizeInvariants(in []string) []string {
	_, kept := invariantRules(in)
	seen := map[string]bool{}
	var out []string
	for _, v := range kept {
		if !seen[v] && len(out) < 8 {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func sanitizeEdits(in []EditTask) []EditTask {
	var out []EditTask
	for _, e := range in {
		e.Task = strings.TrimSpace(e.Task)
		if e.Task == "" || len(e.Files) == 0 {
			continue
		}
		out = append(out, e)
		if len(out) == 4 {
			break
		}
	}
	for i := range out {
		var deps []int
		for _, d := range out[i].After {
			if d >= 0 && d < len(out) && d != i {
				deps = append(deps, d)
			}
		}
		out[i].After = deps
	}
	if len(out) < 2 {
		return nil
	}
	return out
}

func sanitizeConditions(in []Condition, ws *sandbox.Workspace) []Condition {
	var out []Condition
	for _, c := range in {
		c.Check = strings.TrimSpace(c.Check)
		kind, arg, ok := strings.Cut(c.Check, ":")
		if !ok {
			c.Check = "manual:" + c.Description
			out = append(out, c)
			continue
		}
		switch kind {
		case "command", "manual":
		case "file_exists", "file_absent", "file_contains", "file_not_contains":
			p, _, _ := strings.Cut(arg, "::")
			if _, inside, err := ws.Resolve(p); err != nil || !inside {
				continue // never check paths outside the workspace
			}
		default:
			c.Check = "manual:" + c.Description
		}
		out = append(out, c)
		if len(out) >= 8 {
			break
		}
	}
	return out
}

// checkCondition evaluates a non-command condition. ok=false with err=nil means "not satisfied".
func checkCondition(ws *sandbox.Workspace, c Condition) (ok bool, detail string, err error) {
	kind, arg, _ := strings.Cut(c.Check, ":")
	path, text, _ := strings.Cut(arg, "::")
	abs, inside, rerr := ws.Resolve(path)
	if kind != "manual" && kind != "command" && (rerr != nil || !inside) {
		return false, "", errors.New("path outside workspace")
	}
	switch kind {
	case "file_exists":
		_, err := os.Stat(abs)
		return err == nil, filepath.ToSlash(path), nil
	case "file_absent":
		_, err := os.Stat(abs)
		return os.IsNotExist(err), filepath.ToSlash(path), nil
	case "file_contains", "file_not_contains":
		data, err := os.ReadFile(abs)
		if err != nil {
			return kind == "file_not_contains", "cannot read " + path, nil
		}
		has := strings.Contains(string(data), text)
		if kind == "file_contains" {
			return has, path, nil
		}
		return !has, path, nil
	}
	return false, "", fmt.Errorf("unsupported check %q", kind)
}

// decodeJSONObject extracts the first JSON object from model text (tolerates code fences and prose).
func decodeJSONObject(text string, v any) error {
	start := strings.Index(text, "{")
	if start < 0 {
		return errors.New("no JSON object")
	}
	depth, inStr, esc := 0, false, false
	for i := start; i < len(text); i++ {
		ch := text[i]
		if inStr {
			switch {
			case esc:
				esc = false
			case ch == '\\':
				esc = true
			case ch == '"':
				inStr = false
			}
			continue
		}
		switch ch {
		case '"':
			inStr = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return json.Unmarshal([]byte(text[start:i+1]), v)
			}
		}
	}
	return errors.New("unterminated JSON object")
}
