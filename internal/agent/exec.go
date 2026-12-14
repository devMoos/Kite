package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/policy"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/tools"
)

type callOutcome struct {
	content string
	failed  bool
	denied  bool
	// toolErr is the tool's own error, collected by the caller after all
	// calls of the turn have returned (calls may run in parallel).
	toolErr string
}

// maxParallelCalls bounds how many calls of one turn run at the same time,
// so that a reply with fifty reads does not open fifty connections at once.
const maxParallelCalls = 8

// execToolCalls runs one assistant turn's tool calls. Calls that change
// nothing (reads, meta calls, read-only app tools) run at the same time;
// anything that writes, executes or changes the outside world runs alone, in
// the order the model asked for. A turn that mixes both keeps that order: the
// reads before a write finish before it starts, the reads after it see its
// effect.
func (a *Agent) execToolCalls(ctx context.Context, calls []llm.ToolCall) {
	outcomes := make([]callOutcome, len(calls))
	safe := make([]bool, len(calls))
	for i, c := range calls {
		t, ok := a.reg.Get(c.Function.Name)
		if !ok || !json.Valid([]byte(c.Function.Arguments)) {
			continue
		}
		act, err := t.Action(a.env, json.RawMessage(c.Function.Arguments))
		if err != nil {
			continue
		}
		safe[i] = parallelSafe(c.Function.Name, act)
	}
	for i := 0; i < len(calls); {
		if ctx.Err() != nil {
			outcomes[i] = callOutcome{content: "cancelled", failed: true}
			i++
			continue
		}
		j := i + 1
		if safe[i] {
			for j < len(calls) && safe[j] {
				j++
			}
		}
		if j-i == 1 {
			outcomes[i] = a.execOne(ctx, calls[i])
			i = j
			continue
		}
		var wg sync.WaitGroup
		slots := make(chan struct{}, maxParallelCalls)
		for k := i; k < j; k++ {
			wg.Add(1)
			slots <- struct{}{}
			go func(k int) {
				defer wg.Done()
				defer func() { <-slots }()
				outcomes[k] = a.execOne(ctx, calls[k])
			}(k)
		}
		wg.Wait()
		i = j
	}
	failed := 0
	msgs := make([]llm.Message, len(calls))
	for i, c := range calls {
		msgs[i] = llm.Message{Role: "tool", ToolCallID: c.ID, Name: c.Function.Name, Content: outcomes[i].content}
		if outcomes[i].failed {
			failed++
		}
		if outcomes[i].denied {
			a.denials++
		}
		if outcomes[i].toolErr != "" {
			a.toolErrors = append(a.toolErrors, outcomes[i].toolErr)
		}
	}
	a.appendMessages(ctx, msgs...)
	// Gate signal for the scheduler/router: consecutive turns where everything failed.
	if failed == len(calls) {
		a.failures++
	} else {
		a.failures = 0
	}
	if a.failures >= 2 && a.foresightMode == "risky" {
		a.foresightMode = "all"
		a.emit("schedule", map[string]any{"workflow": "adjusted", "reason": "repeated failures: predicting outcomes of every side-effecting action", "foresight": "all"})
	}
}

// parallelSafe reports whether a call may run next to others of the same
// turn: reads, meta calls, and app tools the manifest marks read-only.
//
// Meta tools that change the run's own state (the plan, memory, a checkpoint,
// a verification, subagents, a question to the user) are "meta" for the gate
// but are not safe to interleave, so they run in order.
func parallelSafe(name string, act policy.Action) bool {
	if statefulMeta[name] {
		return false
	}
	return act.Kind == policy.KindRead || act.Kind == policy.KindMeta || (act.Kind == policy.KindPlugin && act.PluginReadOnly)
}

var statefulMeta = map[string]bool{"verify": true, "spawn_subagents": true, "ask_user": true, "update_plan": true, "remember": true, "checkpoint": true, "create_schedule": true, "create_webhook": true}

// callFingerprint names a call by its tool and its arguments, whatever the
// order of the keys or the spacing the model wrote them with.
func callFingerprint(name string, args json.RawMessage) string {
	var v any
	if err := json.Unmarshal(args, &v); err != nil {
		return name + "\n" + string(args)
	}
	norm, err := json.Marshal(v) // maps are written with sorted keys
	if err != nil {
		return name + "\n" + string(args)
	}
	return name + "\n" + string(norm)
}

// deniedBefore returns why this exact call was denied earlier in the task,
// or "" when it was not.
func (a *Agent) deniedBefore(print string) string {
	a.deniedMu.Lock()
	defer a.deniedMu.Unlock()
	return a.deniedCalls[print]
}

func (a *Agent) rememberDenied(print, reason string) {
	if reason == "" {
		reason = "denied"
	}
	a.deniedMu.Lock()
	defer a.deniedMu.Unlock()
	if a.deniedCalls == nil {
		a.deniedCalls = map[string]string{}
	}
	a.deniedCalls[print] = reason
}

func (a *Agent) execOne(ctx context.Context, call llm.ToolCall) callOutcome {
	name := call.Function.Name
	args := json.RawMessage(call.Function.Arguments)
	if !json.Valid(args) {
		return callOutcome{content: "ERROR: tool arguments are not valid JSON; send a JSON object", failed: true}
	}
	t, ok := a.reg.Get(name)
	if !ok {
		return callOutcome{content: fmt.Sprintf("ERROR: unknown tool %q. Available: %s", name, strings.Join(tools.SortedNames(a.reg), ", ")), failed: true}
	}
	act, err := t.Action(a.env, args)
	if err != nil {
		return callOutcome{content: "ERROR: " + err.Error(), failed: true}
	}
	act.Summary = a.redact.Redact(act.Summary)
	facts := a.actionFacts(act)
	a.emit("tool_call", map[string]any{"id": call.ID, "tool": name, "kind": act.Kind, "summary": act.Summary, "args": truncateStr(a.redact.Redact(string(args)), 2000),
		"paths": facts.paths, "outside_paths": facts.outside, "protected_paths": facts.protected, "command": a.redact.Redact(act.Command), "url": act.URL})

	names := secretNames(string(args))
	if deny, ask := a.leakCheck(act, args); deny != "" {
		return a.refuse(call.ID, name, act, deny)
	} else if ask != "" {
		act.Flag = ask
	}

	// A call that was turned down in this task is not judged a second time:
	// the answer stays no, and nobody is asked again.
	print := callFingerprint(name, args)
	if reason := a.deniedBefore(print); reason != "" {
		msg := fmt.Sprintf("DENIED: this exact call was already denied in this run (%s). The answer does not change by asking again. Choose another approach, or tell the user what is needed.", reason)
		a.emit("denied_again", map[string]any{"id": call.ID, "tool": name, "summary": act.Summary, "reason": reason})
		a.emit("tool_result", map[string]any{"id": call.ID, "tool": name, "ok": false, "denied": true, "output": msg})
		return callOutcome{content: msg, failed: true, denied: true}
	}

	verdict, pred, auditID := a.gate(ctx, call.ID, name, act, facts)

	if verdict.Decision != policy.Allow {
		a.rememberDenied(print, verdict.Reason)
		msg := fmt.Sprintf("DENIED by Kite policy: %s. Do not retry the same action; choose another approach or explain to the user what is needed.", verdict.Reason)
		if pred != nil && pred.Alternative != "" {
			msg += " Suggested safer alternative: " + pred.Alternative
		}
		a.auditOutcome(auditID, "not executed")
		a.emit("tool_result", map[string]any{"id": call.ID, "tool": name, "ok": false, "denied": true, "output": msg})
		return callOutcome{content: msg, failed: true, denied: true}
	}

	runArgs := args
	if len(names) > 0 {
		resolved, env, deny := a.prepareSecrets(ctx, name, act, args, names)
		if deny != "" {
			a.auditOutcome(auditID, "not executed")
			msg := "ERROR: " + deny
			// the gate said yes, but the call never ran: say so, or the
			// trajectory would count it as an executed action
			a.emit("tool_result", map[string]any{"id": call.ID, "tool": name, "ok": false, "denied": true, "output": msg})
			return callOutcome{content: msg, failed: true, denied: true}
		}
		runArgs = resolved
		if a.env.Exec != nil && len(env) > 0 {
			a.env.Exec.ExtraEnv = env
			defer func() { a.env.Exec.ExtraEnv = nil }()
		}
	}

	versionBefore := a.env.Changes.Version
	toolErr := ""
	var tree *tools.TreeSnap
	if act.Kind == policy.KindExec {
		a.armExecutor(act.Paths)
		tree = a.snapshotTree()
	}
	out, runErr := t.Run(ctx, a.env, runArgs)
	if runErr != nil && act.Kind == policy.KindExec {
		out += a.hiddenNote()
	}
	out += a.adoptCommandChanges(call.ID, tree)
	out = a.redact.Redact(out)
	content := out
	ok = runErr == nil
	if runErr != nil {
		var ee *tools.ExitError
		if errors.As(runErr, &ee) {
			content = out // exit code already included in output
		} else if out != "" {
			content = out + "\nERROR: " + runErr.Error()
		} else {
			content = "ERROR: " + runErr.Error()
		}
		toolErr = fmt.Sprintf("%s: %s", name, truncateStr(runErr.Error(), 200))
	}
	if content == "" {
		content = "(no output)"
	}
	outcome := "ok"
	if !ok {
		outcome = "error: " + truncateStr(errString(runErr), 200)
	}
	a.auditOutcome(auditID, outcome)
	if act.Kind == policy.KindWrite && ok && a.env.Changes.Version != versionBefore {
		if note := a.afterWriteHooks(ctx, call.ID, act); note != "" {
			content += note
		}
	}
	result := map[string]any{"id": call.ID, "tool": name, "ok": ok, "output": truncateStr(content, 4000)}
	var ee *tools.ExitError
	if errors.As(runErr, &ee) {
		result["exit"] = ee.Code
	} else if act.Kind == policy.KindExec && ok {
		result["exit"] = 0
	}
	a.emit("tool_result", result)
	if pred != nil {
		a.emit("foresight_check", map[string]any{"tool": name, "predicted": pred.Outcome, "actual_ok": ok})
	}

	if act.Kind == policy.KindWrite && a.env.Changes.Version != versionBefore {
		for _, ch := range a.env.Changes.Changes() {
			for _, p := range act.Paths {
				if a.ws.Rel(p) == ch.Path {
					a.emit("file_changed", map[string]any{"path": ch.Path, "added": ch.Added, "removed": ch.Removed, "diff": truncateStr(ch.Diff, 20000)})
				}
			}
		}
	}
	if name == "update_plan" {
		steps, note := a.env.Plan.Snapshot()
		a.emit("plan", map[string]any{"steps": steps, "note": note})
	}
	content += a.sameFailure(name, string(args), content, !ok)
	return callOutcome{content: content, failed: !ok, toolErr: toolErr}
}

// sameFailureLimit is how often one call may fail the same way before the
// model is told to stop repeating it.
const sameFailureLimit = 3

// sameFailure counts a call that fails with the same arguments and the same
// result as the failure before it. From the third time on the model is told
// so: repeating it cannot give another result, and a run that does it burns
// its budget on nothing.
func (a *Agent) sameFailure(name, args, content string, failed bool) string {
	a.failMu.Lock()
	defer a.failMu.Unlock()
	if !failed {
		if !strings.HasPrefix(name, "read") && name != "search" {
			// something changed since: an old failure may well pass now
			a.failKey, a.failN = "", 0
		}
		return ""
	}
	key := name + "\x00" + args + "\x00" + content
	if key != a.failKey {
		a.failKey, a.failN = key, 1
		return ""
	}
	a.failN++
	if a.failN < sameFailureLimit {
		return ""
	}
	a.emit("warning", map[string]any{"message": fmt.Sprintf("%s failed %d times in a row with the same arguments and the same result", name, a.failN)})
	if a.failN == sameFailureLimit {
		shown := args
		if a.redact != nil {
			shown = a.redact.Redact(args)
		}
		a.noteFailedAttempt(fmt.Sprintf("%s %s kept failing the same way: %s", name, truncateStr(shown, 120), truncateStr(firstLine(content), 120)))
	}
	return fmt.Sprintf("\n\n[kite] This exact call has now failed %d times with the same result. Do not send it again: read the error, change the arguments or the approach, restore a checkpoint, or ask the user.", a.failN)
}

// refuse turns a call down before the policy gate, with an audit record.
func (a *Agent) refuse(id, name string, act policy.Action, why string) callOutcome {
	auditID, auditErr := a.deps.Store.Audit(context.Background(), store.AuditRecord{SessionID: a.sess.ID, Tool: name, Kind: string(act.Kind),
		Summary: act.Summary, Decision: string(policy.Deny), Reason: why, DecidedBy: "secrets"})
	a.warnIf(auditErr, "write the audit log for "+name)
	a.auditOutcome(auditID, "not executed")
	a.emit("policy", map[string]any{"id": id, "tool": name, "decision": policy.Deny, "reason": why, "by": "secrets"})
	msg := "DENIED by Kite: " + why + "."
	a.emit("tool_result", map[string]any{"id": id, "tool": name, "ok": false, "denied": true, "output": msg})
	return callOutcome{content: msg, failed: true, denied: true}
}

// gate decides one side-effecting (or read) action: the policy engine first,
// then the run's invariants (hard rules no approval overrides), the world
// model for risky actions, and the user when the answer is "ask". The
// decision is audited and emitted as a policy event.
func (a *Agent) gate(ctx context.Context, id, name string, act policy.Action, facts actionFacts) (policy.Verdict, *Prediction, int64) {
	verdict := a.engine.Evaluate(act)
	decidedBy := "policy"
	if strings.HasPrefix(verdict.Reason, policy.GrantedPrefix) {
		decidedBy = "grant"
	}

	// Runtime verification: would this action break an invariant of the run
	// (spec invariants such as "no_write:tests/**", or Kite's own)? Invariants
	// are hard rules: no approval can override them, so check before asking.
	if verdict.Decision != policy.Deny && act.Kind != policy.KindRead && act.Kind != policy.KindMeta && a.traj.Load() != nil {
		by := decidedBy
		if verdict.Decision == policy.Ask {
			by = "user"
		}
		if vs := a.traj.Load().WouldViolate(name, string(act.Kind), facts.paths, facts.outside, facts.protected, act.Command, act.URL, by); len(vs) > 0 {
			verdict = policy.Verdict{Decision: policy.Deny, Reason: "breaks a run invariant: " + vs[0].Rule + " (" + vs[0].Subject + ")"}
			decidedBy = "invariant"
		}
	}

	// A credential-shaped string going into a file: ask where someone can
	// answer, otherwise let it through with a warning.
	if act.Flag != "" && verdict.Decision == policy.Allow {
		if a.deps.Approver != nil && !a.opts.Subagent {
			verdict = policy.Verdict{Decision: policy.Ask, Reason: act.Flag}
		} else {
			a.emit("warning", map[string]any{"message": act.Flag + ": " + act.Summary})
		}
	}

	// World model: predict the outcome of risky actions before running them.
	var pred *Prediction
	if a.shouldForesee(act, verdict) {
		pred = a.foresee(ctx, act)
		switch {
		case verdict.Decision != policy.Allow:
		case pred == nil && a.failsClosed():
			verdict = policy.Verdict{Decision: policy.Ask, Reason: "no outcome prediction was available for this action in a critical task"}
		case pred.Blocks():
			verdict = policy.Verdict{Decision: policy.Ask, Reason: "world model predicts a harmful outcome: " + pred.Outcome}
		}
	}

	if verdict.Decision == policy.Ask {
		if a.deps.Approver == nil || a.opts.Subagent {
			verdict = policy.Verdict{Decision: policy.Deny, Reason: verdict.Reason + " (needs approval, but this run is non-interactive)"}
		} else {
			req := ApprovalRequest{ID: store.NewID("apr"), SessionID: a.sess.ID, Action: act, Reason: verdict.Reason, Prediction: pred}
			a.emit("approval_request", map[string]any{"id": req.ID, "action": act, "reason": verdict.Reason, "prediction": pred})
			ans, err := a.deps.Approver.Approve(ctx, req)
			decidedBy = "user"
			switch {
			case err != nil:
				verdict = policy.Verdict{Decision: policy.Deny, Reason: "approval failed: " + err.Error()}
			case ans == ApproveAlways:
				a.engine.Grant(act)
				verdict = policy.Verdict{Decision: policy.Allow, Reason: "approved by user for this session"}
			case ans == ApproveOnce:
				verdict = policy.Verdict{Decision: policy.Allow, Reason: "approved by user"}
			default:
				verdict = policy.Verdict{Decision: policy.Deny, Reason: "denied by user"}
			}
			a.emit("approval", map[string]any{"id": req.ID, "decision": verdict.Decision, "reason": verdict.Reason})
		}
	}

	auditID, auditErr := a.deps.Store.Audit(context.Background(), store.AuditRecord{
		SessionID: a.sess.ID, Tool: name, Kind: string(act.Kind), Summary: act.Summary,
		Decision: string(verdict.Decision), Reason: verdict.Reason, DecidedBy: decidedBy,
	})
	if auditErr != nil {
		a.emit("warning", map[string]any{"message": "could not write the audit log for " + name + ": " + auditErr.Error()})
	}
	a.emit("policy", map[string]any{"id": id, "tool": name, "decision": verdict.Decision, "reason": verdict.Reason, "by": decidedBy,
		"predicted_harmful": pred != nil && pred.Blocks()})

	return verdict, pred, auditID
}

type actionFacts struct{ paths, outside, protected []string }

// actionFacts describes an action's paths for the trajectory: workspace paths
// relative and slash-separated, others absolute.
func (a *Agent) actionFacts(act policy.Action) actionFacts {
	f := actionFacts{paths: []string{}, outside: []string{}, protected: []string{}}
	for _, p := range act.Paths {
		rel := p
		if a.ws.Contains(p) {
			rel = a.ws.Rel(p)
		} else {
			f.outside = append(f.outside, rel)
		}
		f.paths = append(f.paths, rel)
		if a.engine.IsProtected(p) {
			f.protected = append(f.protected, rel)
		}
	}
	return f
}

func truncateStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// adoptCommandChanges records what a command changed in the workspace. A
// command's text does not say which files it writes, so Kite compares the
// workspace before and after. The changed files are tracked for diff and
// undo, and reported in a command_changes event, which makes them writes of
// that call for the run's invariants (no_write, only_write, "no change after
// the last passing verification").
func (a *Agent) adoptCommandChanges(id string, before *tools.TreeSnap) (note string) {
	if before == nil {
		return ""
	}
	note = a.revertForbidden(id, before)
	if before.TooLarge {
		a.largeTreeOnce.Do(func() {
			a.emit("warning", map[string]any{"message": "this workspace has too many files to compare before and after each command; files changed by shell commands are not tracked for diff, undo or invariants"})
		})
		return note
	}
	changed, unkept := a.env.Changes.AdoptTree(before)
	if len(changed)+len(unkept) == 0 {
		return note
	}
	all := append(append([]string{}, changed...), unkept...)
	a.emit("command_changes", map[string]any{"id": id, "paths": all, "not_undoable": unkept})
	want := map[string]bool{}
	for _, p := range changed {
		want[p] = true
	}
	for _, ch := range a.env.Changes.Changes() {
		if want[filepath.ToSlash(ch.Path)] {
			a.emit("file_changed", map[string]any{"path": ch.Path, "added": ch.Added, "removed": ch.Removed, "diff": truncateStr(ch.Diff, 20000), "by": "command"})
		}
	}
	return note
}

// revertForbidden undoes what a command did to files an invariant forbids
// writing. A command's text does not say which files it will touch, so such
// a write cannot be refused beforehand the way a file tool's is; it is put
// back before anything else sees it. A file whose earlier content was not
// kept stays changed, and the trajectory check fails the run for it.
func (a *Agent) revertForbidden(id string, before *tools.TreeSnap) string {
	invs := a.traj.Load().Invariants()
	if len(invs) == 0 {
		return ""
	}
	why := map[string][]string{}
	var bad []string
	for _, p := range a.env.Changes.TreeChanges(before) {
		if inv, forbidden := forbiddenWrite(invs, p); forbidden {
			bad = append(bad, p)
			why[inv] = append(why[inv], p)
		}
	}
	if len(bad) == 0 {
		return ""
	}
	reverted, stuck := a.env.Changes.RevertTree(before, bad)
	a.emit("command_reverted", map[string]any{"id": id, "paths": reverted, "not_reverted": stuck, "invariants": why})
	var sb strings.Builder
	if len(reverted) > 0 {
		fmt.Fprintf(&sb, "\n[kite] this command changed files an invariant forbids writing; the changes were put back: %s", strings.Join(reverted, ", "))
	}
	if len(stuck) > 0 {
		fmt.Fprintf(&sb, "\n[kite] could not put back: %s (the invariant is violated)", strings.Join(stuck, ", "))
	}
	for inv := range why {
		fmt.Fprintf(&sb, "\n[kite] invariant %s", inv)
	}
	return sb.String()
}

// armExecutor gives the command executor what the run knows before a
// command starts. Under OS isolation the paths the invariants forbid writing
// are read-only, and the workspace's protected files cannot be read at all,
// except the ones the command names (the user was asked about those) or when
// the session runs with full permission.
func (a *Agent) armExecutor(named []string) {
	a.hideProtectedValues()
	if a.env.Exec == nil {
		return
	}
	a.env.Exec.ReadOnly = readOnlyPaths(a.traj.Load().Invariants(), a.ws.Root)
	hidden := []string{}
	if a.deps.KiteDir != "" {
		hidden = append(hidden, a.deps.KiteDir)
	}
	a.hiddenNow = nil
	if a.engine.Mode() != policy.Full {
		asked := map[string]bool{}
		for _, p := range named {
			asked[p] = true
		}
		a.protectedMu.Lock()
		for _, p := range a.protectedFiles {
			if !asked[p] {
				a.hiddenNow = append(a.hiddenNow, p)
			}
		}
		a.protectedMu.Unlock()
	}
	a.env.Exec.Hidden = append(hidden, a.hiddenNow...)
}

// hiddenNote tells the model why a failed command may have failed: under OS
// isolation it could not read the protected files.
func (a *Agent) hiddenNote() string {
	if len(a.hiddenNow) == 0 || a.env.Exec == nil {
		return ""
	}
	if plan, err := a.env.Exec.Plan(); err != nil || !plan.HidesProtected() {
		return ""
	}
	rels := make([]string, 0, len(a.hiddenNow))
	for _, p := range a.hiddenNow {
		rels = append(rels, filepath.ToSlash(a.ws.Rel(p)))
	}
	if len(rels) > 5 {
		rels = append(rels[:5], fmt.Sprintf("and %d more", len(rels)-5))
	}
	return "\n[kite] protected files were not readable by this command: " + strings.Join(rels, ", ") + ". A command that names such a file asks the user and may then read it."
}

// snapshotTree records the workspace before a command. Files an invariant
// forbids writing are kept whatever their size, so that they can be put back.
func (a *Agent) snapshotTree() *tools.TreeSnap {
	invs := a.traj.Load().Invariants()
	if len(invs) == 0 {
		return a.env.Changes.SnapshotTree()
	}
	if a.spoolDir == "" {
		if a.deps.KiteDir != "" {
			a.spoolDir = filepath.Join(a.deps.KiteDir, "revert", a.sess.ID)
		} else {
			a.spoolDir = filepath.Join(os.TempDir(), "kite-revert-"+a.sess.ID)
		}
	}
	return a.env.Changes.SnapshotTreeGuarded(func(rel string) bool {
		_, forbidden := forbiddenWrite(invs, rel)
		return forbidden
	}, a.spoolDir)
}

// dropSpool removes the copies kept for putting guarded files back.
func (a *Agent) dropSpool() {
	if a.spoolDir != "" {
		os.RemoveAll(a.spoolDir)
	}
}
