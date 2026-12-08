package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
}

// execToolCalls runs one assistant turn's tool calls. Read-only and meta calls
// run in parallel; anything that writes, executes or talks to the outside world
// runs sequentially in the order the model asked for.
func (a *Agent) execToolCalls(ctx context.Context, calls []llm.ToolCall) {
	outcomes := make([]callOutcome, len(calls))
	parallel := len(calls) > 1
	kinds := make([]policy.Kind, len(calls))
	for i, c := range calls {
		t, ok := a.reg.Get(c.Function.Name)
		if !ok {
			parallel = false
			continue
		}
		act, err := t.Action(a.env, json.RawMessage(c.Function.Arguments))
		if err != nil {
			continue
		}
		kinds[i] = act.Kind
		if act.Kind != policy.KindRead && act.Kind != policy.KindMeta {
			parallel = false
		}
	}
	if parallel {
		var wg sync.WaitGroup
		for i, c := range calls {
			wg.Add(1)
			go func(i int, c llm.ToolCall) {
				defer wg.Done()
				outcomes[i] = a.execOne(ctx, c)
			}(i, c)
		}
		wg.Wait()
	} else {
		for i, c := range calls {
			if ctx.Err() != nil {
				outcomes[i] = callOutcome{content: "cancelled", failed: true}
				continue
			}
			outcomes[i] = a.execOne(ctx, c)
		}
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
	a.emit("tool_call", map[string]any{"id": call.ID, "tool": name, "kind": act.Kind, "summary": act.Summary, "args": a.redact.Redact(truncateStr(string(args), 2000))})

	verdict := a.engine.Evaluate(act)
	decidedBy := "policy"

	// World model: predict the outcome of risky actions before running them.
	var pred *Prediction
	if a.shouldForesee(act, verdict) {
		pred = a.foresee(ctx, act)
		if pred != nil && pred.Blocks() && verdict.Decision != policy.Deny {
			if verdict.Decision == policy.Allow {
				verdict = policy.Verdict{Decision: policy.Ask, Reason: "world model predicts a harmful outcome: " + pred.Outcome}
			}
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

	auditID, _ := a.deps.Store.Audit(context.Background(), store.AuditRecord{
		SessionID: a.sess.ID, Tool: name, Kind: string(act.Kind), Summary: act.Summary,
		Decision: string(verdict.Decision), Reason: verdict.Reason, DecidedBy: decidedBy,
	})
	a.emit("policy", map[string]any{"id": call.ID, "tool": name, "decision": verdict.Decision, "reason": verdict.Reason, "by": decidedBy})

	if verdict.Decision != policy.Allow {
		msg := fmt.Sprintf("DENIED by Kite policy: %s. Do not retry the same action; choose another approach or explain to the user what is needed.", verdict.Reason)
		if pred != nil && pred.Alternative != "" {
			msg += " Suggested safer alternative: " + pred.Alternative
		}
		_ = a.deps.Store.SetAuditOutcome(context.Background(), auditID, "not executed")
		a.emit("tool_result", map[string]any{"id": call.ID, "tool": name, "ok": false, "denied": true, "output": msg})
		return callOutcome{content: msg, failed: true, denied: true}
	}

	versionBefore := a.env.Changes.Version
	out, runErr := t.Run(ctx, a.env, args)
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
		a.toolErrors = append(a.toolErrors, fmt.Sprintf("%s: %s", name, truncateStr(runErr.Error(), 200)))
	}
	if content == "" {
		content = "(no output)"
	}
	outcome := "ok"
	if !ok {
		outcome = "error: " + truncateStr(errString(runErr), 200)
	}
	_ = a.deps.Store.SetAuditOutcome(context.Background(), auditID, outcome)
	a.emit("tool_result", map[string]any{"id": call.ID, "tool": name, "ok": ok, "output": truncateStr(content, 4000)})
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
	return callOutcome{content: content, failed: !ok}
}

func truncateStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
