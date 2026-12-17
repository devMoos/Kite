package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/policy"
	"github.com/devmoos/kite/internal/store"
)

// VerifyReport is the verifier's result.
type VerifyReport struct {
	OK      bool
	Checked int
	// Unreviewed is set when the diff review was due and could not run.
	Unreviewed bool
	Summary    string
	Text       string
}

// verify runs the verifier layer:
//  0. runtime trajectory: every invariant (Kite's and the spec's) holds over the run so far
//  1. machine-checkable postconditions from the spec (file predicates)
//  2. verification commands (tests, lint, typecheck) through the policy gate
//  3. diff review against the acceptance criteria and manual postconditions
func (a *Agent) verify(ctx context.Context) VerifyReport {
	var lines []string
	failed := 0
	checked := 0
	unreviewed := false
	ranCmd := map[string]bool{}
	type checkResult struct {
		Name string `json:"name"`
		OK   bool   `json:"ok"`
	}
	var results []checkResult
	record := func(name string, ok bool) { results = append(results, checkResult{name, ok}) }

	if a.traj.Load() != nil {
		tr := a.traj.Load().Check()
		// Invariants gate the result but do not count as a test: a run is
		// "verified" only when at least one real check ran.
		if !tr.OK {
			failed++
		}
		record("trajectory_invariants", tr.OK)
		lines = append(lines, formatCheck(tr.OK, fmt.Sprintf("trajectory(%d rules)", tr.Rules), tr.Text()))
		a.emit("trajectory", map[string]any{"phase": "verify", "ok": tr.OK, "facts": tr.Facts, "rules": tr.Rules,
			"invariants": tr.Invariants, "violations": tr.Violations})
	}

	var conds []Condition
	if a.spec != nil {
		conds = a.spec.Postconditions
	}
	var manual []string
	for _, c := range conds {
		kind, arg, _ := strings.Cut(c.Check, ":")
		switch kind {
		case "manual":
			manual = append(manual, c.Description)
		case "command":
			ranCmd[arg] = true
			ok, out := a.runVerifyCommand(ctx, arg)
			checked++
			if !ok {
				failed++
			}
			record(c.Predicate(), ok)
			lines = append(lines, formatCheck(ok, c.Predicate(), out))
		default:
			ok, detail, err := checkCondition(a.ws, c)
			checked++
			if err != nil {
				ok, detail = false, err.Error()
			}
			if !ok {
				failed++
			}
			record(c.Predicate(), ok)
			lines = append(lines, formatCheck(ok, c.Predicate(), detail))
		}
	}
	for _, cmd := range a.verifyCommands() {
		if ranCmd[cmd] {
			continue
		}
		ok, out := a.runVerifyCommand(ctx, cmd)
		checked++
		if !ok {
			failed++
		}
		record(fmt.Sprintf("command(%q)", cmd), ok)
		lines = append(lines, formatCheck(ok, fmt.Sprintf("command(%q)", cmd), out))
	}

	changes := a.env.Changes.Changes()
	if a.cfg.Agent.AutoVerify && len(changes) > 0 && a.spec != nil && (len(a.spec.Acceptance) > 0 || len(manual) > 0) {
		ok, review, err := a.reviewDiff(ctx, append(append([]string(nil), a.spec.Acceptance...), manual...))
		if err != nil {
			// A review that did not run says nothing about the change. It is
			// not a failure to repair, and not a pass either.
			unreviewed = true
			record("diff_review(acceptance_criteria)", false)
			lines = append(lines, "[NOT RUN] diff_review(acceptance_criteria)\n"+indent(truncateStr(err.Error(), 3000)))
		} else {
			checked++
			if !ok {
				failed++
			}
			record("diff_review(acceptance_criteria)", ok)
			lines = append(lines, formatCheck(ok, "diff_review(acceptance_criteria)", review))
		}
	}

	a.verifiedVersion = a.env.Changes.Version
	a.verifyFailed = failed > 0
	a.verifiedReal = failed == 0 && checked > 0 && !unreviewed
	rep := VerifyReport{OK: failed == 0, Checked: checked, Unreviewed: unreviewed}
	switch {
	case failed == 0 && unreviewed:
		rep.Summary = fmt.Sprintf("not verified: the diff review could not run (%d other checks passed)", checked)
	case failed == 0 && checked == 0:
		rep.Summary = "invariants hold; no tests or checks configured"
	case failed == 0:
		rep.Summary = fmt.Sprintf("all %d checks passed; invariants hold", checked)
	default:
		total := checked
		if a.traj.Load() != nil {
			total++ // the invariant check
		}
		rep.Summary = fmt.Sprintf("%d of %d checks failed", failed, total)
	}
	rep.Text = "Verification: " + rep.Summary + "\n" + strings.Join(lines, "\n")
	a.lastVerify = rep.Text
	a.emit("verify", map[string]any{"ok": rep.OK && !unreviewed, "checked": checked, "failed": failed, "unreviewed": unreviewed, "summary": rep.Summary, "report": truncateStr(rep.Text, 8000), "checks": results})
	// the progress file keeps what was verified and what was not
	if failed > 0 {
		var bad []string
		for _, r := range results {
			if !r.OK {
				bad = append(bad, r.Name)
			}
		}
		var touched []string
		for _, c := range changes {
			touched = append(touched, filepath.ToSlash(c.Path))
		}
		a.noteFailedAttempt(fmt.Sprintf("verification failed: %s (with changes in %s)", strings.Join(bad, ", "), strings.Join(touched, ", ")))
		a.keepProgress("verification failed")
	} else if checked > 0 {
		a.keepProgress("verified")
	}
	return rep
}

// checkPreconditions evaluates the spec's preconditions before any edit and
// returns a note for the model (empty when there is nothing to report).
// failedPre lists the preconditions that do not hold; the caller decides
// whether the run may go on (see preconditionsBlock).
func (a *Agent) checkPreconditions(ctx context.Context) (note string, failedPre []string) {
	if a.spec == nil || len(a.spec.Preconditions) == 0 {
		return "", nil
	}
	var lines []string
	failed := 0
	type checkResult struct {
		Name string `json:"name"`
		OK   bool   `json:"ok"`
	}
	var results []checkResult
	for _, c := range a.spec.Preconditions {
		kind, arg, _ := strings.Cut(c.Check, ":")
		var ok bool
		var detail string
		switch kind {
		case "manual":
			continue
		case "command":
			ok, detail = a.runVerifyCommand(ctx, arg)
		default:
			var err error
			ok, detail, err = checkCondition(a.ws, c)
			if err != nil {
				ok, detail = false, err.Error()
			}
		}
		if !ok {
			failed++
			failedPre = append(failedPre, c.Predicate())
		}
		results = append(results, checkResult{c.Predicate(), ok})
		lines = append(lines, formatCheck(ok, c.Predicate(), detail))
	}
	if len(results) == 0 {
		return "", nil
	}
	a.emit("precheck", map[string]any{"ok": failed == 0, "checks": results})
	if failed == 0 {
		return "## Preconditions (checked by Kite before you start)\nAll hold.\n" + strings.Join(lines, "\n"), nil
	}
	return "## Preconditions (checked by Kite before you start)\n" + fmt.Sprintf("%d FAILED. The premise of the task may be wrong: confirm it before editing, and if it cannot hold, explain that to the user instead of guessing.\n", failed) + strings.Join(lines, "\n"), failedPre
}

// preconditionsBlock decides what a failed precondition means for the run.
// Where someone can answer, they are asked before the first edit. With
// nobody there, a critical task stops; any other goes on with the failure
// stated to the model, since a precondition is the model's own reading of
// the task and can be wrong.
func (a *Agent) preconditionsBlock(ctx context.Context, failedPre []string) (stop bool, why string) {
	if len(failedPre) == 0 {
		return false, ""
	}
	why = "a precondition of the task does not hold: " + strings.Join(failedPre, "; ")
	if a.deps.Approver != nil && !a.opts.Subagent {
		const stopOpt, goOpt = "Stop", "Continue anyway"
		ans, err := a.askUser(ctx, "Before changing anything, Kite checked what the task assumes, and this does not hold: "+strings.Join(failedPre, "; ")+". Continue anyway?", []string{stopOpt, goOpt})
		if err != nil || ans != goOpt {
			return true, why + " (stopped before any change)"
		}
		return false, ""
	}
	if a.spec != nil && a.spec.Critical {
		return true, why + " (critical task, nobody to ask: stopped before any change)"
	}
	return false, ""
}

func formatCheck(ok bool, what, detail string) string {
	mark := "PASS"
	if !ok {
		mark = "FAIL"
	}
	detail = strings.TrimSpace(detail)
	if detail == "" {
		return fmt.Sprintf("[%s] %s", mark, what)
	}
	return fmt.Sprintf("[%s] %s\n%s", mark, what, indent(truncateStr(detail, 3000)))
}

func indent(s string) string {
	return "    " + strings.ReplaceAll(s, "\n", "\n    ")
}

// runVerifyCommand executes a verification command. It takes the same path as
// a command the model asks for: tool_call, the full gate (policy, the run's
// invariants, the world model, approval, audit), then tool_result. So a
// verify command from an untrusted project file cannot do what the run's
// invariants forbid, and the offline check sees it like any other command.
func (a *Agent) runVerifyCommand(ctx context.Context, cmd string) (bool, string) {
	ran, exit, out := a.gatedCommand(ctx, store.NewID("vfy"), "verify", cmd, "$ "+cmd+"  (verification)", a.env.Exec.Timeout)
	switch {
	case !ran:
		return false, out
	case exit == 0:
		// passing output is noise; keep only the tail
		if len(out) > 600 {
			out = "…" + out[len(out)-600:]
		}
		return true, out
	}
	return false, fmt.Sprintf("exit code %d\n%s", exit, out)
}

// gatedCommand runs a command Kite itself wants to run (a verification, a
// hook) through the gate, recorded as a call of the named pseudo-tool. When
// it did not run, out says why.
func (a *Agent) gatedCommand(ctx context.Context, id, tool, cmd, summary string, timeout time.Duration) (ran bool, exit int, out string) {
	act := policy.Action{Tool: tool, Kind: policy.KindExec, Command: cmd, Summary: a.redact.Redact(summary)}
	facts := a.actionFacts(act)
	a.emit("tool_call", map[string]any{"id": id, "tool": tool, "kind": act.Kind, "summary": act.Summary,
		"paths": facts.paths, "outside_paths": facts.outside, "protected_paths": facts.protected, "command": a.redact.Redact(cmd), "url": ""})
	verdict, _, auditID := a.gate(ctx, id, tool, act, facts)
	if verdict.Decision != policy.Allow {
		a.auditOutcome(auditID, "not executed")
		msg := "not run: " + verdict.Reason
		a.emit("tool_result", map[string]any{"id": id, "tool": tool, "ok": false, "denied": true, "output": msg})
		return false, 0, msg
	}
	a.armExecutor(act.Paths)
	tree := a.snapshotTree()
	res, err := a.env.Exec.Run(ctx, cmd, timeout)
	reverted := a.adoptCommandChanges(id, tree)
	if res != nil {
		res.Output += reverted
	}
	if err != nil {
		a.auditOutcome(auditID, "error: "+truncateStr(err.Error(), 200))
		a.emit("tool_result", map[string]any{"id": id, "tool": tool, "ok": false, "output": "ERROR: " + err.Error()})
		return false, 0, err.Error()
	}
	a.auditOutcome(auditID, fmt.Sprintf("exit %d", res.ExitCode))
	out = a.redact.Redact(res.Output)
	a.emit("tool_result", map[string]any{"id": id, "tool": tool, "ok": res.ExitCode == 0, "exit": res.ExitCode, "output": truncateStr(out, 4000)})
	return true, res.ExitCode, out
}

// auditOutcome records how an audited action ended. A failure to write it is
// reported, never ignored: the audit log is what a later review relies on.
func (a *Agent) auditOutcome(id int64, outcome string) {
	if err := a.deps.Store.SetAuditOutcome(context.Background(), id, outcome); err != nil {
		a.emit("warning", map[string]any{"message": "could not record the outcome in the audit log: " + err.Error()})
	}
}

const reviewPrompt = `You review a code change against acceptance criteria. Be strict but fair; judge only what the diff shows.
Respond with ONE JSON object: {"pass": boolean, "issues": [string]} — issues must be concrete and actionable.`

// reviewDiff asks a model whether the change meets the criteria. An error
// means there was no review: the call failed or its answer could not be read.
func (a *Agent) reviewDiff(ctx context.Context, criteria []string) (bool, string, error) {
	d := a.env.Changes.Diff()
	if len(d) > 40000 {
		d = d[:40000] + "\n… (diff truncated)"
	}
	user := "Acceptance criteria:\n- " + strings.Join(criteria, "\n- ") + "\n\nDiff:\n" + d
	out, err := a.auxCall(ctx, "review", []llm.Message{{Role: "system", Content: reviewPrompt}, {Role: "user", Content: user}}, 600)
	if err != nil {
		return false, "", fmt.Errorf("the review call failed: %w", err)
	}
	var r struct {
		Pass   bool     `json:"pass"`
		Issues []string `json:"issues"`
	}
	if err := decodeJSONObject(out, &r); err != nil {
		return false, "", fmt.Errorf("the reviewer's answer could not be read: %w", err)
	}
	if r.Pass {
		return true, "reviewer: acceptance criteria met", nil
	}
	return false, "reviewer issues:\n- " + strings.Join(r.Issues, "\n- "), nil
}

const reflectPrompt = `You are the reflection step of a coding agent that learns across runs.
Given a finished run, extract at most 3 short, general, reusable lessons for future runs IN THIS PROJECT
(e.g. "Run make generate before go test in this repo", "Tests need the TZ=UTC env var").
Only include lessons supported by the evidence. If nothing is worth learning, return an empty list.
Respond with ONE JSON object: {"summary": string (one sentence), "lessons": [string]}`

// learn records the episode and, when the run struggled, reflects to extract lessons (procedural memory).
func (a *Agent) learn(ctx context.Context, task string, res *Result) {
	// Only a verified result teaches the memory that its lessons worked.
	success := res.State == StateDone && res.Verified
	files := make([]string, 0, len(res.Changes))
	for _, c := range res.Changes {
		files = append(files, c.Path)
	}
	summary := fmt.Sprintf("%s → %s (%d steps, %d repairs, %s, files: %s)", titleFrom(task), res.State, res.Steps, res.Repairs,
		fmt.Sprintf("$%.4f", res.CostUSD), strings.Join(files, ", "))
	var lessons []string
	struggled := a.fsm.Repairs > 0 || len(a.toolErrors) > 0 || a.denials > 0 || !success
	if struggled && res.State != StateCancelled {
		ev := map[string]any{"task": task, "final_state": res.State, "repairs": a.fsm.Repairs, "tool_errors": a.toolErrors,
			"policy_denials": a.denials, "last_verification": truncateStr(a.lastVerify, 3000), "files_changed": files, "error": res.Error}
		data, _ := json.Marshal(ev)
		out, err := a.auxCall(ctx, "reflect", []llm.Message{{Role: "system", Content: reflectPrompt}, {Role: "user", Content: string(data)}}, 400)
		if err == nil {
			var r struct {
				Summary string   `json:"summary"`
				Lessons []string `json:"lessons"`
			}
			if decodeJSONObject(out, &r) == nil {
				if r.Summary != "" {
					summary = r.Summary + " — " + summary
				}
				if len(r.Lessons) > 3 {
					r.Lessons = r.Lessons[:3]
				}
				lessons = r.Lessons
			}
		}
	}
	if success || res.State == StateFailed {
		// a run that was cancelled or ended unverified says nothing either way
		a.proofOutcome(ctx, success)
	}
	if err := a.mem.RecordEpisode(ctx, summary, success, lessons, a.usedMemories); err != nil {
		a.emit("warning", map[string]any{"message": "memory: " + err.Error()})
		return
	}
	if len(lessons) > 0 {
		a.emit("memory", map[string]any{"learned": lessons})
	}
}

// warnIf reports a failed write to the store as a warning event. Such an
// error must not stop the run, and must not pass unseen either.
func (a *Agent) warnIf(err error, what string) {
	if err != nil {
		a.emit("warning", map[string]any{"message": "could not " + what + ": " + err.Error()})
	}
}
