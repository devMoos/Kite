package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/devmoos/kite/internal/logic"
	"github.com/devmoos/kite/internal/policy"
	"github.com/devmoos/kite/internal/store"
)

// Runtime trajectory verification.
//
// Every event of a run becomes ground facts (which tool was called, with which
// paths and commands, what the policy gate decided, whether it ran, which
// state transitions the controller took, when verification passed). The
// invariants are Datalog rules over those facts: some are fixed by Kite (the
// gate decided every call, no write left the workspace, the controller only
// took legal transitions, ...), others come from the compiled task spec
// (e.g. "no_write:tests/**"). A violation is any derived violation(Name, X).
//
// The same facts and rules are checked three times:
//   - before each side-effecting action: would running it derive a new
//     violation? If so the action is refused, whatever the policy said;
//   - in the verifier: a run with violations does not reach done;
//   - after the run, and at any later time from the stored event log
//     (kite check <session>, GET /api/sessions/{id}/trajectory).

// systemRules are the invariants every run must keep.
const systemRules = `
decided(Id) :- decision(Id, _, _).
approved(Id) :- decision(Id, "allow", "user").
approved(Id) :- decision(Id, "allow", "grant").
wrote(Id, P) :- call(Id, _, "write"), executed(Id), path(Id, P).
wrote(Id, P) :- call(Id, _, "exec"), executed(Id), command_path(Id, P).
ran(Id, C) :- call(Id, _, "exec"), executed(Id), command(Id, C).
fetched(Id, U) :- call(Id, _, "network"), executed(Id), url(Id, U).
fetched(Id, C) :- ran(Id, C), net_command(Id).

violation("gate: a tool ran without a policy decision", Id) :- executed(Id), not decided(Id).
violation("gate: a tool ran although the policy did not allow it", Id) :- executed(Id), decision(Id, D, _), neq(D, "allow").
violation("sandbox: write outside the workspace", P) :- wrote(_, P), outside(P), not mode("full").
violation("secrets: protected path used without approval", P) :- executed(Id), path(Id, P), protected(P), not approved(Id), not mode("full").
violation("world model: action predicted harmful ran without approval", Id) :- predicted_harmful(Id), executed(Id), not approved(Id).
violation("controller: illegal state transition", F) :- transition(F, T), not legal(F, T).

written_at(S) :- wrote(Id, _), at(Id, S).
verified_after(S) :- written_at(S), verify_ok(V), lt(S, V).
violation("verifier: finished done with changes made after the last passing verification", S) :- finished("done"), verify_planned, written_at(S), not verified_after(S).
passed_after(F) :- verify_failed(F), verify_ok(V), lt(F, V).
violation("verifier: finished done after a verification that failed and never passed", F) :- finished("done"), verify_failed(F), not passed_after(F).
checked_something :- verify_real(_).
violation("verifier: finished done without a verification that checked anything", "done") :- finished("done"), strict, not checked_something.
`

var systemRuleSet = logic.MustParse(systemRules)

// Invariant forms the intent compiler (or a caller) may add to a spec.
var invariantRE = regexp.MustCompile(`^(no_write|only_write|no_command):(.+)$|^no_network$`)

// ValidInvariant reports whether s is an invariant the trajectory checker understands.
func ValidInvariant(s string) bool { return len(s) <= 200 && invariantRE.MatchString(s) }

// invariantRules turns spec invariants into Datalog rules. Unknown forms are skipped.
func invariantRules(invs []string) ([]logic.Rule, []string) {
	var src strings.Builder
	var kept, onlyWrite []string
	for _, inv := range invs {
		inv = strings.TrimSpace(inv)
		m := invariantRE.FindStringSubmatch(inv)
		if m == nil {
			continue
		}
		name := strconv.Quote("invariant " + inv)
		arg := strconv.Quote(strings.TrimSpace(m[2]))
		switch {
		case inv == "no_network":
			fmt.Fprintf(&src, "violation(%s, U) :- fetched(_, U).\n", name)
		case m[1] == "no_write":
			fmt.Fprintf(&src, "violation(%s, P) :- wrote(_, P), glob(P, %s).\n", name, arg)
		case m[1] == "only_write":
			// several only_write invariants mean "only these": their union
			onlyWrite = append(onlyWrite, strings.TrimSpace(m[2]))
			fmt.Fprintf(&src, "write_allowed(P) :- wrote(_, P), glob(P, %s).\n", arg)
		case m[1] == "no_command":
			fmt.Fprintf(&src, "violation(%s, C) :- ran(Id, C), command_word(Id, %s).\n", name, strconv.Quote(strings.Join(strings.Fields(m[2]), " ")))
		}
		kept = append(kept, inv)
	}
	if len(onlyWrite) > 0 {
		fmt.Fprintf(&src, "violation(%s, P) :- wrote(_, P), not write_allowed(P).\n", strconv.Quote("invariant only_write:"+strings.Join(onlyWrite, " | ")))
	}
	rules, err := logic.Parse(src.String())
	if err != nil {
		return nil, nil
	}
	return rules, kept
}

// Violation is one broken invariant.
type Violation struct {
	Rule    string `json:"rule"`
	Subject string `json:"subject"`
}

// TrajectoryReport is the result of checking a run's trajectory.
type TrajectoryReport struct {
	OK         bool        `json:"ok"`
	Facts      int         `json:"facts"`
	Rules      int         `json:"rules"`
	Invariants []string    `json:"invariants"`
	Violations []Violation `json:"violations"`
	Program    string      `json:"program"`
}

// Trajectory records facts from a run's events and checks invariants.
type Trajectory struct {
	mu      sync.Mutex
	db      *logic.DB
	rules   []logic.Rule
	invs    []string
	n       int
	callIDs map[string]string // model tool-call id → fact id of the latest call with it
}

// NewTrajectory starts an empty trajectory with the system rules plus the given invariants.
func NewTrajectory(invariants []string) *Trajectory {
	t := &Trajectory{db: logic.NewDB(), callIDs: map[string]string{}}
	for from, tos := range Transitions {
		for _, to := range tos {
			t.db.Add("legal", string(from), string(to))
		}
	}
	t.db.Add("legal", "", string(StateCompile)) // a run enters the machine at compile
	t.addInvariantsLocked(invariants)
	return t
}

// Invariants returns the invariants in force.
func (t *Trajectory) Invariants() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.invs...)
}

// forbiddenWrite names the invariant that forbids writing path, if one does.
func forbiddenWrite(invs []string, path string) (string, bool) {
	var only []string
	allowed := false
	for _, inv := range invs {
		m := invariantRE.FindStringSubmatch(strings.TrimSpace(inv))
		if m == nil {
			continue
		}
		glob := strings.TrimSpace(m[2])
		switch m[1] {
		case "no_write":
			if logic.Glob(glob, path) {
				return "no_write:" + glob, true
			}
		case "only_write":
			only = append(only, glob)
			allowed = allowed || logic.Glob(glob, path)
		}
	}
	if len(only) > 0 && !allowed {
		return "only_write:" + strings.Join(only, " | "), true
	}
	return "", false
}

// readOnlyPaths are the existing files and directories that no_write
// invariants name outright (no wildcard left after a trailing /** or /*).
// Under OS isolation they are mounted read-only for commands.
func readOnlyPaths(invs []string, root string) []string {
	var out []string
	for _, inv := range invs {
		m := invariantRE.FindStringSubmatch(strings.TrimSpace(inv))
		if m == nil || m[1] != "no_write" {
			continue
		}
		p := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(m[2]), "/**"), "/*")
		if p == "" || strings.ContainsAny(p, "*?[") || strings.Contains(p, "..") {
			continue
		}
		out = append(out, filepath.Join(root, filepath.FromSlash(p)))
	}
	return out
}

// SetInvariants adds invariants to the ones already in force (system rules always apply).
func (t *Trajectory) SetInvariants(invs []string) {
	t.mu.Lock()
	t.addInvariantsLocked(invs)
	t.mu.Unlock()
}

func (t *Trajectory) addInvariantsLocked(invs []string) {
	seen := map[string]bool{}
	var all []string
	for _, v := range append(append([]string(nil), t.invs...), invs...) {
		v = strings.TrimSpace(v)
		if v != "" && !seen[v] {
			seen[v] = true
			all = append(all, v)
		}
	}
	extra, kept := invariantRules(all)
	t.rules = append(append([]logic.Rule(nil), systemRuleSet...), extra...)
	t.invs = kept
}

// Observe turns one event into facts. It is safe for concurrent use.
func (t *Trajectory) Observe(typ string, data map[string]any) {
	if ephemeral[typ] || typ == "trajectory" || typ == "subagent" {
		return
	}
	d := normalize(data)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.n++
	seq := strconv.Itoa(t.n)
	db := t.db
	switch typ {
	case "session":
		db.Add("mode", str(d["permission"]))
		if _, ok := d["fsm"]; ok {
			db.Add("strict") // done must come from a verification that checked something
		} else {
			// a run recorded before that rule: replay it with the edges it had
			for _, e := range legacyTransitions {
				db.Add("legal", string(e[0]), string(e[1]))
			}
		}
		// guardrails given with the run, so the stored log alone reproduces them
		var invs []string
		for _, v := range list(d["invariants"]) {
			invs = append(invs, str(v))
		}
		if len(invs) > 0 {
			t.addInvariantsLocked(invs)
		}
	case "spec":
		if sp, ok := d["spec"].(map[string]any); ok {
			var invs []string
			for _, v := range list(sp["invariants"]) {
				invs = append(invs, str(v))
			}
			if len(invs) > 0 {
				t.addInvariantsLocked(invs)
			}
		}
	case "schedule":
		if b, _ := d["verify"].(bool); b {
			db.Add("verify_planned")
		}
	case "state":
		db.Add("transition", str(d["from"]), str(d["to"]))
	case "tool_call":
		id := "a" + seq
		t.callIDs[str(d["id"])] = id
		db.Add("call", id, str(d["tool"]), str(d["kind"]))
		db.Add("at", id, seq)
		for _, p := range list(d["paths"]) {
			db.Add("path", id, str(p))
		}
		for _, p := range list(d["outside_paths"]) {
			db.Add("outside", str(p))
		}
		for _, p := range list(d["protected_paths"]) {
			db.Add("protected", str(p))
		}
		if c := str(d["command"]); c != "" {
			addCommand(db, id, c)
		}
		if u := str(d["url"]); u != "" {
			db.Add("url", id, u)
		}
	case "policy":
		if id, ok := t.callIDs[str(d["id"])]; ok {
			db.Add("decision", id, str(d["decision"]), str(d["by"]))
			if b, _ := d["predicted_harmful"].(bool); b {
				db.Add("predicted_harmful", id)
			}
		}
	case "command_changes":
		// files a command changed, found by comparing the workspace
		if id, ok := t.callIDs[str(d["id"])]; ok {
			for _, p := range list(d["paths"]) {
				db.Add("command_path", id, str(p))
			}
		}
	case "tool_result":
		if id, ok := t.callIDs[str(d["id"])]; ok {
			if denied, _ := d["denied"].(bool); !denied {
				db.Add("executed", id)
			}
			if okv, _ := d["ok"].(bool); okv {
				db.Add("ok", id)
			}
			if e, ok := d["exit"]; ok {
				db.Add("exit", id, str(e))
			}
		}
	case "verify":
		if okv, _ := d["ok"].(bool); okv {
			db.Add("verify_ok", seq)
			if n, _ := d["checked"].(float64); n > 0 {
				db.Add("verify_real", seq)
			}
		} else {
			db.Add("verify_failed", seq)
		}
		for _, c := range list(d["checks"]) {
			if m, ok := c.(map[string]any); ok {
				res := "fail"
				if b, _ := m["ok"].(bool); b {
					res = "pass"
				}
				db.Add("check", str(m["name"]), res)
			}
		}
	case "done":
		db.Add("finished", str(d["state"]))
		if c := str(d["claimed"]); c != "" && c != str(d["state"]) {
			db.Add("finished", c) // the state the run reached before the final check overruled it
		}
	}
}

// fsmVersion marks runs recorded since done requires a real verification.
const fsmVersion = 2

// CheckFinished evaluates the invariants as if the run had just finished in
// the given state, without recording that it did.
func (t *Trajectory) CheckFinished(state string) TrajectoryReport {
	t.mu.Lock()
	db := t.db.Clone()
	rules, invs := t.rules, t.invs
	t.mu.Unlock()
	db.Add("finished", state)
	return check(db, rules, invs)
}

// Check evaluates every invariant over the facts recorded so far.
func (t *Trajectory) Check() TrajectoryReport {
	t.mu.Lock()
	db := t.db.Clone()
	rules := t.rules
	invs := t.invs
	t.mu.Unlock()
	return check(db, rules, invs)
}

// WouldViolate reports the invariants that running the described call would
// break, given everything that happened so far. It does not record anything.
func (t *Trajectory) WouldViolate(tool, kind string, paths, outside, protected []string, command, url, by string) []Violation {
	t.mu.Lock()
	db := t.db.Clone()
	rules := t.rules
	next := t.n + 1
	t.mu.Unlock()
	before := violationSet(db, rules)
	id := "hypothetical"
	db.Add("call", id, tool, kind)
	db.Add("at", id, strconv.Itoa(next))
	for _, p := range paths {
		db.Add("path", id, p)
	}
	for _, p := range outside {
		db.Add("outside", p)
	}
	for _, p := range protected {
		db.Add("protected", p)
	}
	if command != "" {
		addCommand(db, id, command)
	}
	if url != "" {
		db.Add("url", id, url)
	}
	db.Add("decision", id, "allow", by)
	db.Add("executed", id)
	var out []Violation
	for _, v := range violationList(db, rules) {
		if !before[v.Rule+"\x00"+v.Subject] {
			if v.Subject == id {
				v.Subject = "this action"
			}
			out = append(out, v)
		}
	}
	return out
}

func check(db *logic.DB, rules []logic.Rule, invs []string) TrajectoryReport {
	rep := TrajectoryReport{Rules: len(rules), Invariants: invs}
	vs := violationList(db, rules)
	rep.Facts = db.Count()
	rep.Violations = vs
	rep.OK = len(vs) == 0
	var sb strings.Builder
	for _, r := range rules {
		sb.WriteString(r.String() + "\n")
	}
	rep.Program = sb.String()
	if rep.Invariants == nil {
		rep.Invariants = []string{}
	}
	if rep.Violations == nil {
		rep.Violations = []Violation{}
	}
	return rep
}

func violationList(db *logic.DB, rules []logic.Rule) []Violation {
	if err := db.Eval(rules); err != nil {
		return []Violation{{Rule: "rules: " + err.Error()}}
	}
	var out []Violation
	for _, v := range db.Query("violation") {
		out = append(out, Violation{Rule: logic.Value(v[0]), Subject: logic.Value(v[1])})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Rule+out[i].Subject < out[j].Rule+out[j].Subject })
	return out
}

func violationSet(db *logic.DB, rules []logic.Rule) map[string]bool {
	m := map[string]bool{}
	for _, v := range violationList(db, rules) {
		m[v.Rule+"\x00"+v.Subject] = true
	}
	return m
}

// Text renders the report for the verifier and the model.
func (r TrajectoryReport) Text() string {
	if r.OK {
		return fmt.Sprintf("%d invariants hold over %d facts", r.Rules, r.Facts)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "%d invariant violation(s):", len(r.Violations))
	for _, v := range r.Violations {
		fmt.Fprintf(&sb, "\n- %s: %s", v.Rule, v.Subject)
	}
	return sb.String()
}

// CheckSession rebuilds a finished (or running) session's trajectory from the
// event log and checks it.
func CheckSession(ctx context.Context, st *store.Store, sessionID string) (TrajectoryReport, error) {
	t := NewTrajectory(nil)
	var after int64
	for {
		evs, err := st.ListEvents(ctx, sessionID, after, 1000)
		if err != nil {
			return TrajectoryReport{}, err
		}
		for _, e := range evs {
			var d map[string]any
			_ = json.Unmarshal(e.Data, &d)
			t.Observe(e.Type, d)
			after = e.Seq
		}
		if len(evs) < 1000 {
			break
		}
	}
	return t.Check(), nil
}

func normalize(data map[string]any) map[string]any {
	b, err := json.Marshal(data)
	if err != nil {
		return map[string]any{}
	}
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}

func str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	}
	return fmt.Sprint(v)
}

func list(v any) []any {
	l, _ := v.([]any)
	return l
}

// addCommand records a shell command, the commands in it as whole words,
// and whether it reaches the network.
func addCommand(db *logic.DB, id, c string) {
	db.Add("command", id, c)
	words, network := commandWords(c)
	for _, w := range words {
		db.Add("command_word", id, w)
	}
	if network {
		db.Add("net_command", id)
	}
}

// commandRunners run the command that follows them; the word after them
// (and their flags) is the one that runs.
var commandRunners = map[string]bool{"sudo": true, "doas": true, "env": true, "nohup": true, "time": true, "nice": true, "exec": true, "command": true, "xargs": true}

// networkCommands reach the network whatever their arguments; the map's
// value lists the subcommands that do when only some do.
var networkCommands = map[string][]string{
	"curl": nil, "wget": nil, "nc": nil, "ncat": nil, "netcat": nil, "ssh": nil, "scp": nil, "sftp": nil, "rsync": nil, "telnet": nil, "ftp": nil,
	"git": {"clone", "fetch", "push", "pull", "ls-remote"},
	"pip": {"install", "download"}, "pip3": {"install", "download"},
	"npm": {"install", "i", "ci", "add", "publish"}, "yarn": {"install", "add"}, "pnpm": {"install", "i", "add"},
}

// commandWords lists the commands a shell line runs, as whole words: each
// program's name ("rm" for /bin/rm or sudo rm) and the name with its
// subcommand ("git push"). network is true when one of them reaches the
// network. A substring match would find "rm" in "format".
func commandWords(line string) (words []string, network bool) {
	for _, seg := range policy.ParseShell(line).Segments {
		w := seg.Words
		for len(w) > 0 && commandRunners[policy.CommandName(w[0])] {
			w = w[1:]
			for len(w) > 0 && (strings.HasPrefix(w[0], "-") || strings.Contains(w[0], "=")) {
				w = w[1:]
			}
		}
		if len(w) == 0 {
			continue
		}
		name := policy.CommandName(w[0])
		words = append(words, name)
		sub := ""
		for _, arg := range w[1:] {
			if !strings.HasPrefix(arg, "-") {
				sub = arg
				break
			}
		}
		if sub != "" {
			words = append(words, name+" "+sub)
		}
		if subs, ok := networkCommands[name]; ok && (subs == nil || slices.Contains(subs, sub)) {
			network = true
		}
	}
	return words, network
}
