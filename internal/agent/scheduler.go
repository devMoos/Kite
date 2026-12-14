package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/devmoos/kite/internal/agents"
	"github.com/devmoos/kite/internal/policy"
	"github.com/devmoos/kite/internal/router"
	"github.com/devmoos/kite/internal/store"
)

// Workflows chosen by the scheduler.
const (
	WorkflowDirect   = "direct"   // single agent, no verification (questions, research)
	WorkflowSingle   = "single"   // single agent with verification
	WorkflowParallel = "parallel" // parallel read-only subagents first, then single agent with verification
	// WorkflowParallelEdit: writer subagents make independent edits in isolated
	// workspace copies (in dependency waves), Kite merges them through the
	// policy gate, then the lead agent reconciles and verifies.
	WorkflowParallelEdit = "parallel_edit"
)

// SchedulePlan is the scheduler's decision for a run.
type SchedulePlan struct {
	Workflow  string
	Verify    bool
	Foresight string
	Reason    string
}

// schedule picks the cheapest workflow that fits the task. It is re-evaluated
// during the run through gate signals (consecutive failures escalate the model
// tier in the router and switch foresight to every side-effecting action).
func (a *Agent) schedule(class router.Class, spec *Spec) SchedulePlan {
	p := SchedulePlan{Workflow: WorkflowSingle, Verify: a.cfg.Agent.AutoVerify, Foresight: a.foresightMode}
	switch {
	case class.Kind == router.KindChat:
		p.Workflow, p.Verify, p.Reason = WorkflowDirect, false, "short question: one agent, no verification"
	case len(spec.Edits) >= 2 && !a.opts.Subagent && a.opts.Mode != "cheap" && a.sess.Permission != policy.ReadOnly:
		p.Workflow, p.Reason = WorkflowParallelEdit, fmt.Sprintf("%d independent edits run in parallel in isolated copies, merged through the policy gate (critical path: %d wave(s))", len(spec.Edits), len(editWaves(spec.Edits)))
	case len(spec.Subtasks) >= 2 && !a.opts.Subagent && a.opts.Mode != "cheap":
		p.Workflow, p.Reason = WorkflowParallel, fmt.Sprintf("%d independent investigations run in parallel first", len(spec.Subtasks))
	case class.Kind == router.KindResearch:
		p.Workflow, p.Reason = WorkflowSingle, "research: one agent, verify only if files change"
	default:
		p.Reason = "single agent with verification"
	}
	if spec.Critical && p.Foresight != "off" {
		p.Foresight = "risky"
		p.Reason += "; critical task: predicting outcomes of commands and plugin calls"
	}
	if a.opts.NoVerify {
		p.Verify = false
	}
	return p
}

// spawn runs read-only subagents in parallel, each with an isolated context,
// and returns their final reports (merged into the parent context by the caller).
func (a *Agent) spawn(ctx context.Context, tasks []string) ([]string, error) {
	if a.opts.Subagent {
		return nil, fmt.Errorf("subagents cannot spawn subagents")
	}
	if len(tasks) > 4 {
		tasks = tasks[:4]
	}
	reports := make([]string, len(tasks))
	var wg sync.WaitGroup
	for i, task := range tasks {
		wg.Add(1)
		go func(i int, task string) {
			defer wg.Done()
			reports[i] = a.runSubagent(ctx, task)
		}(i, task)
	}
	wg.Wait()
	return reports, nil
}

func (a *Agent) runSubagent(ctx context.Context, task string) string {
	child := &store.Session{ParentID: a.sess.ID, Workspace: a.ws.Root, Mode: a.opts.Mode, Permission: "read-only", Title: "subagent: " + titleFrom(task)}
	if err := a.deps.Store.CreateSession(ctx, child); err != nil {
		return "subagent failed: " + err.Error()
	}
	mode := "fast"
	switch a.opts.Mode {
	case "local", "max":
		mode = a.opts.Mode
	}
	deps := a.deps
	deps.Approver = nil
	deps.Sink = a.subagentSink(child.ID, task, "research")
	sub, err := build(ctx, deps, child, a.ws, Options{Mode: mode, Subagent: true, NoCompile: true, NoVerify: true, NoPlugins: true, MaxSteps: 15, Foresight: "off"}, a)
	if err != nil {
		return "subagent failed: " + err.Error()
	}
	sub.engine = a.engine.ReadOnlyCopy()
	a.emit("subagent", map[string]any{"subagent": child.ID, "task": task, "role": "research", "event": "start"})
	prompt := "You are a read-only research subagent. Investigate and report facts with file paths and line numbers. Do not propose to edit files yourself; you cannot. Keep the report under 400 words.\n\nTask: " + task
	// a subtask addressed to a built-in agent (@verifier, @reviewer,
	// @researcher...) is done in that role; it stays read-only
	if role, rest := agents.Mention(task); role != nil && rest != "" {
		prompt = role.Brief() + "\n\nYou run as a read-only subagent with a context of your own: you cannot edit files, and what you return is all the caller sees. Keep the report under 400 words.\n\n## The request\n\n" + rest
		a.emit("agent", map[string]any{"name": role.Name, "title": role.Title, "description": role.Description, "apps": role.Apps, "subagent": child.ID})
		if role.Name == "verifier" {
			prompt += a.freshChecks(ctx)
		}
	}
	res, err := sub.Run(ctx, prompt)
	if err != nil && (res == nil || res.Final == "") {
		a.emit("subagent", map[string]any{"subagent": child.ID, "task": task, "role": "research", "event": "result", "ok": false, "result": err.Error()})
		return "subagent failed: " + err.Error()
	}
	out := strings.TrimSpace(res.Final)
	if out == "" {
		out = "(no findings)"
	}
	preview := out
	if len(preview) > 4000 {
		preview = preview[:4000] + "…"
	}
	a.emit("subagent", map[string]any{"subagent": child.ID, "task": task, "role": "research", "event": "result", "ok": true, "result": preview, "cost_usd": res.CostUSD, "steps": res.Steps})
	return out
}

// subagentSink surfaces a subagent's tool calls and completion on the parent
// stream, tagged with the subagent's id, task and role.
func (a *Agent) subagentSink(childID, task, role string) func(Event) {
	sink := a.deps.Sink
	parentID := a.sess.ID
	return func(ev Event) {
		if sink == nil {
			return
		}
		if ev.Type == "tool_call" || ev.Type == "done" {
			sink(Event{SessionID: parentID, Type: "subagent", Time: ev.Time, Data: map[string]any{"subagent": childID, "task": task, "role": role, "event": ev.Type, "data": ev.Data}})
		}
	}
}

// freshChecks runs the project's checks for a verifier subagent and returns
// their results as text. A subagent cannot run commands, and a verifier that
// only reads would have to take the author's word. So the harness runs the
// checks itself, just now and through the policy gate like any command, and
// the verifier judges from what they really printed.
func (a *Agent) freshChecks(ctx context.Context) string {
	cmds := a.verifyCommands()
	if len(cmds) == 0 {
		return "\n\n## Checks\n\nThe project has no verify command, so Kite ran none for you. Say so: without a check that can fail, no criterion that needs one is a PASS."
	}
	a.checksMu.Lock()
	defer a.checksMu.Unlock()
	var sb strings.Builder
	sb.WriteString("\n\n## Checks Kite ran for you just now\n\nThese are the project's own checks, run on the workspace as it is at this moment. They are not the author's evidence.\n")
	for _, cmd := range cmds {
		ok, out := a.runVerifyCommand(ctx, cmd)
		mark := "PASS"
		if !ok {
			mark = "FAIL"
		}
		fmt.Fprintf(&sb, "\n### %s: `%s`\n```\n%s\n```\n", mark, cmd, truncateStr(strings.TrimSpace(out), 1500))
	}
	return sb.String()
}
