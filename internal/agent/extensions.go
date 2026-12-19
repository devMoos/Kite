package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/connect"
	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/policy"
	"github.com/devmoos/kite/internal/proof"
	"github.com/devmoos/kite/internal/skills"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/tools"
)

// ---------- deferred app tools ----------
//
// Every tool schema sent to the model costs context on every step. Built-in
// tools are always sent. App (MCP) tools are sent too while there are few of
// them; past a threshold only the ones the model asked for with find_tools
// are, so connecting many apps does not make every request larger.

const pluginPrefix = "mcp__"

// appTool reports whether name belongs to a plugin or a connected service,
// as opposed to Kite's own tools.
func appTool(name string) bool {
	return strings.HasPrefix(name, pluginPrefix) || strings.HasPrefix(name, connect.ToolPrefix)
}

func (a *Agent) deferLimit() int {
	if n := a.cfg.Plugins.DeferAbove; n > 0 {
		return n
	}
	return 25
}

// toolDefs returns the schemas for the next model call.
func (a *Agent) toolDefs() []llm.ToolDef {
	all := a.reg.Defs()
	apps := 0
	for _, d := range all {
		if appTool(d.Function.Name) {
			apps++
		}
	}
	deferred := apps > a.deferLimit()
	a.toolMu.Lock()
	defer a.toolMu.Unlock()
	out := make([]llm.ToolDef, 0, len(all))
	for _, d := range all {
		name := d.Function.Name
		switch {
		case name == "find_tools" && !deferred:
		case deferred && appTool(name) && !a.activeTools[name]:
		default:
			out = append(out, d)
		}
	}
	return out
}

type findTools struct{ a *Agent }

func (findTools) Name() string { return "find_tools" }
func (findTools) Def() llm.ToolDef {
	return llm.ToolDef{Type: "function", Function: llm.FunctionDef{Name: "find_tools",
		Description: "Many connected apps offer tools that are not listed here to save space. Describe what you need (e.g. \"create github issue\", \"query postgres\") and the matching app tools become available from your next step. Name everything the task needs in one query (\"github list issues create comment slack post message\") instead of searching once per tool.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"limit":{"type":"integer","description":"default 8, max 20"}},"required":["query"]}`)}}
}

type findArgs struct {
	Query string `json:"query"`
	Limit int    `json:"limit"`
}

func (findTools) Action(env *tools.Env, raw json.RawMessage) (policy.Action, error) {
	var a findArgs
	if err := json.Unmarshal(raw, &a); err != nil || strings.TrimSpace(a.Query) == "" {
		return policy.Action{}, errors.New("query is required")
	}
	return policy.Action{Tool: "find_tools", Kind: policy.KindMeta, Summary: "find tools: " + truncateStr(a.Query, 100)}, nil
}

func (f findTools) Run(ctx context.Context, env *tools.Env, raw json.RawMessage) (string, error) {
	var args findArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", err
	}
	if args.Limit <= 0 {
		args.Limit = 8
	}
	if args.Limit > 20 {
		args.Limit = 20
	}
	words := strings.Fields(strings.ToLower(strings.NewReplacer("_", " ", "-", " ", ",", " ").Replace(args.Query)))
	type hit struct {
		name, desc string
		score      int
	}
	var hits []hit
	for _, d := range f.a.reg.Defs() {
		if !appTool(d.Function.Name) {
			continue
		}
		name := strings.ToLower(strings.ReplaceAll(d.Function.Name, "_", " "))
		desc := strings.ToLower(d.Function.Description)
		score := 0
		for _, w := range words {
			if len(w) < 2 {
				continue
			}
			if strings.Contains(name, w) {
				score += 3
			}
			if strings.Contains(desc, w) {
				score++
			}
		}
		if score > 0 {
			hits = append(hits, hit{d.Function.Name, d.Function.Description, score})
		}
	}
	if len(hits) == 0 {
		return "no app tool matches " + args.Query + ". Try other words, or the name of the app.", nil
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	if len(hits) > args.Limit {
		hits = hits[:args.Limit]
	}
	var sb strings.Builder
	names := make([]string, 0, len(hits))
	f.a.toolMu.Lock()
	if f.a.activeTools == nil {
		f.a.activeTools = map[string]bool{}
	}
	for _, h := range hits {
		f.a.activeTools[h.name] = true
		names = append(names, h.name)
		fmt.Fprintf(&sb, "- %s: %s\n", h.name, truncateStr(strings.Join(strings.Fields(h.desc), " "), 200))
	}
	f.a.toolMu.Unlock()
	f.a.emit("tools_found", map[string]any{"query": args.Query, "tools": names})
	return "These tools are available from your next step:\n" + sb.String(), nil
}

// ---------- skills ----------

func (a *Agent) skillList() []skills.Skill {
	if a.opts.Subagent {
		return nil
	}
	return a.provenSkills(skills.Load(a.ws.Root, a.deps.KiteDir))
}

// provenSkills leaves out, when proof is on, the skills that were put
// forward for proof and are not admitted as they stand now. A skill nobody
// put forward stays: proof is asked of a skill, not assumed. When the
// proofs cannot be read, or the run's check of them failed, only the
// built-in skills are offered: they ship with Kite and are never put
// forward, and any other may be one that was set aside.
func (a *Agent) provenSkills(list []skills.Skill) []skills.Skill {
	if !a.deps.Config.Proof.Enabled || len(list) == 0 {
		return list
	}
	all, err := a.deps.Store.ListProofs(context.Background(), a.ws.Root)
	if err != nil || a.proofsFailed {
		return builtinSkills(list)
	}
	standing := map[string]store.Proof{}
	for _, p := range all {
		if p.Kind == store.ProofSkill {
			standing[p.Ref] = p
		}
	}
	if len(standing) == 0 {
		return list
	}
	out := make([]skills.Skill, 0, len(list))
	for _, s := range list {
		p, put := standing[s.Name]
		if put {
			body, err := skills.Body(s)
			if err != nil || !proof.Served(p.State) || p.ContentHash != proof.Hash([]byte(body)) {
				continue
			}
		}
		out = append(out, s)
	}
	return out
}

// builtinSkills are the skills of list that ship with Kite.
func builtinSkills(list []skills.Skill) []skills.Skill {
	var out []skills.Skill
	for _, s := range list {
		if s.Source == skills.SourceBuiltin {
			out = append(out, s)
		}
	}
	return out
}

type useSkill struct{ a *Agent }

func (useSkill) Name() string { return "use_skill" }
func (useSkill) Def() llm.ToolDef {
	return llm.ToolDef{Type: "function", Function: llm.FunctionDef{Name: "use_skill",
		Description: "Load the full instructions of a skill listed in the system prompt. Do it before starting a task the skill covers, then follow it.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`)}}
}

func (useSkill) Action(env *tools.Env, raw json.RawMessage) (policy.Action, error) {
	var a struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &a); err != nil || a.Name == "" {
		return policy.Action{}, errors.New("name is required")
	}
	return policy.Action{Tool: "use_skill", Kind: policy.KindMeta, Summary: "skill " + a.Name}, nil
}

func (u useSkill) Run(ctx context.Context, env *tools.Env, raw json.RawMessage) (string, error) {
	var args struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", err
	}
	list := u.a.provenSkills(skills.Load(u.a.ws.Root, u.a.deps.KiteDir))
	var names []string
	for _, s := range list {
		names = append(names, s.Name)
		if s.Name != args.Name {
			continue
		}
		body, err := skills.Body(s)
		if err != nil {
			return "", err
		}
		if body == "" {
			return "", fmt.Errorf("skill %s is empty", s.Name)
		}
		u.a.emit("skill", map[string]any{"name": s.Name, "source": s.Source, "description": s.Description})
		return fmt.Sprintf("Skill %s (%s). Follow these instructions:\n\n%s", s.Name, s.Source, body), nil
	}
	if len(names) == 0 {
		return "", errors.New("there are no skills in this project")
	}
	return "", fmt.Errorf("no skill named %q. Skills: %s", args.Name, strings.Join(names, ", "))
}

// ---------- hooks ----------

func shellQuote(s string) string {
	if runtime.GOOS == "windows" {
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// afterWriteHooks runs the project's after_write commands for the files a
// tool call changed. Each command passes the policy gate like any other. The
// returned text is appended to the tool result when a hook failed or was not
// allowed, so the model can react.
func (a *Agent) afterWriteHooks(ctx context.Context, callID string, act policy.Action) string {
	hooks := a.project.Hooks.AfterWrite
	if len(hooks) == 0 || a.env.Exec == nil {
		return ""
	}
	var rels []string
	for _, p := range act.Paths {
		if !a.ws.Contains(p) {
			continue
		}
		if info, err := os.Stat(p); err != nil || info.IsDir() {
			continue
		}
		rels = append(rels, a.ws.Rel(p))
		if len(rels) == 20 {
			break
		}
	}
	if len(rels) == 0 {
		return ""
	}
	var notes strings.Builder
	n := 0
	for _, h := range hooks {
		var cmds []string
		if strings.Contains(h, "{path}") {
			for _, r := range rels {
				cmds = append(cmds, strings.ReplaceAll(h, "{path}", shellQuote(r)))
			}
		} else {
			cmds = []string{h}
		}
		for _, cmd := range cmds {
			n++
			id := fmt.Sprintf("%s-hook%d", callID, n)
			timeout := 60 * time.Second
			if a.env.Exec.Timeout > 0 && a.env.Exec.Timeout < timeout {
				timeout = a.env.Exec.Timeout
			}
			// same path as a command from the model: call, gate, result
			ran, exit, out := a.gatedCommand(ctx, id, "hook", cmd, "$ "+cmd+"  (after_write hook)", timeout)
			if !ran {
				out = strings.TrimPrefix(out, "not run: ")
				a.emit("hook", map[string]any{"when": "after_write", "command": cmd, "ok": false, "skipped": true, "reason": out})
				fmt.Fprintf(&notes, "\n[after_write hook not run: %s — %s]", cmd, out)
				continue
			}
			out = strings.TrimSpace(out)
			okRun := exit == 0
			if !okRun {
				fmt.Fprintf(&notes, "\n[after_write hook failed (exit %d): %s]\n%s", exit, cmd, truncateStr(out, 2000))
			}
			a.emit("hook", map[string]any{"when": "after_write", "command": cmd, "ok": okRun, "exit": exit, "output": truncateStr(out, 2000)})
		}
	}
	return notes.String()
}
