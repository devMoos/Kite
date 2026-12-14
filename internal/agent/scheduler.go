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
		// A reviewer of this task's own change is given the change by Kite,
		// not the caller's account of it.
		if role.Name == "reviewer" {
			if own := a.changeForReview(); own != "" {
				rest = own
			}
		}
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
	// the checks of this task: what its acceptance criteria say to run
	var conds []Condition
	var criteria []string
	if a.spec != nil {
		conds = a.spec.Postconditions
		criteria = append(criteria, a.spec.Acceptance...)
	}
	ran := map[string]bool{}
	for _, cmd := range cmds {
		ran[cmd] = true
	}
	var fileChecks []Condition
	for _, c := range conds {
		kind, arg, _ := strings.Cut(c.Check, ":")
		switch kind {
		case "command":
			if !ran[arg] {
				ran[arg] = true
				cmds = append(cmds, arg)
			}
		case "manual":
			criteria = append(criteria, c.Description)
		default:
			fileChecks = append(fileChecks, c)
		}
	}
	var sb strings.Builder
	if len(cmds) == 0 && len(fileChecks) == 0 {
		sb.WriteString("\n\n## Checks\n\nThe project has no verify command and the task names no check, so Kite ran none for you. Say so: without a check that can fail, no criterion that needs one is a PASS.")
	} else {
		a.checksMu.Lock()
		defer a.checksMu.Unlock()
		sb.WriteString("\n\n## Checks Kite ran for you just now\n\nThese are the project's own checks and the checks of this task's acceptance criteria, run on the workspace as it is at this moment. They are not the author's evidence.\n")
		for _, cmd := range cmds {
			ok, out := a.runVerifyCommand(ctx, cmd)
			mark := "PASS"
			if !ok {
				mark = "FAIL"
			}
			fmt.Fprintf(&sb, "\n### %s: `%s`\n```\n%s\n```\n", mark, cmd, truncateStr(strings.TrimSpace(out), 1500))
		}
		for _, c := range fileChecks {
			ok, detail, err := checkCondition(a.ws, c)
			if err != nil {
				ok, detail = false, err.Error()
			}
			mark := "PASS"
			if !ok {
				mark = "FAIL"
			}
			fmt.Fprintf(&sb, "\n### %s: `%s`\n%s\n", mark, c.Check, detail)
		}
	}
	if len(criteria) > 0 {
		sb.WriteString("\n\n## Criteria no check covers\n\nKite could run nothing for these. Judge each from the code itself, with the file and line; where you cannot, it is UNKNOWN, not a PASS.\n")
		for _, c := range criteria {
			fmt.Fprintf(&sb, "- %s\n", c)
		}
	}
	return sb.String()
}

// changeForReview is what a reviewer is given: the change itself and what
// it was meant to achieve, collected by Kite. The words of the agent that
// made the change are left out, so the review does not start from the
// author's account of it. It is "" when this task has changed nothing.
func (a *Agent) changeForReview() string {
	changes := a.env.Changes.Changes()
	if len(changes) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("Review the change below. Kite collected it from the workspace; you were given neither the author's reasoning nor their summary, and you do not need them: judge what the diff does.\n")
	if a.spec != nil {
		if g := strings.TrimSpace(a.spec.Goal); g != "" {
			fmt.Fprintf(&sb, "\n### What the task asks for\n\n%s\n", truncateStr(g, 1200))
		}
		var want []string
		want = append(want, a.spec.Acceptance...)
		for _, c := range a.spec.Postconditions {
			want = append(want, c.Predicate())
		}
		if len(want) > 0 {
			sb.WriteString("\n### Acceptance criteria\n\n")
			for _, w := range want {
				fmt.Fprintf(&sb, "- %s\n", w)
			}
		}
		if len(a.spec.Constraints)+len(a.spec.Invariants) > 0 {
			sb.WriteString("\n### Constraints\n\n")
			for _, c := range append(append([]string(nil), a.spec.Constraints...), a.spec.Invariants...) {
				fmt.Fprintf(&sb, "- %s\n", c)
			}
		}
	}
	fmt.Fprintf(&sb, "\n### The change (%d file(s))\n", len(changes))
	left := 14000
	for i, c := range changes {
		if left <= 0 {
			fmt.Fprintf(&sb, "\n… %d more file(s) changed; read them in the workspace.\n", len(changes)-i)
			break
		}
		d := truncateStr(c.Diff, left)
		left -= len(d)
		fmt.Fprintf(&sb, "\n```diff\n%s\n```\n", strings.TrimSpace(d))
	}
	sb.WriteString("\nThe files are in the workspace as they are after the change: read around the diff before you judge it.")
	return sb.String()
}
