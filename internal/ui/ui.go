// Package ui renders agent events in the terminal and asks for approvals.
package ui

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/cost"
	"github.com/devmoos/kite/internal/tools"
	"golang.org/x/term"
)

// Colors (disabled with NO_COLOR or when not a terminal).
type palette struct{ reset, dim, bold, red, green, yellow, blue, magenta, cyan string }

var colors palette

func init() {
	if os.Getenv("NO_COLOR") == "" && term.IsTerminal(int(os.Stdout.Fd())) && enableVT() {
		colors = palette{"\x1b[0m", "\x1b[2m", "\x1b[1m", "\x1b[31m", "\x1b[32m", "\x1b[33m", "\x1b[34m", "\x1b[35m", "\x1b[36m"}
	}
}

// C exposes colors to other packages.
func C() palette { return colors }

// Renderer prints events.
type Renderer struct {
	mu        sync.Mutex
	out       io.Writer
	Verbose   bool
	JSON      bool
	inText    bool
	lastModel string
}

// NewRenderer writes to stdout.
func NewRenderer(verbose, jsonOut bool) *Renderer {
	return &Renderer{out: os.Stdout, Verbose: verbose, JSON: jsonOut}
}

func (r *Renderer) endText() {
	if r.inText {
		fmt.Fprintln(r.out)
		r.inText = false
	}
}

// Handle renders one event.
func (r *Renderer) Handle(ev agent.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.JSON {
		data, _ := json.Marshal(ev)
		fmt.Fprintln(r.out, string(data))
		return
	}
	c := colors
	d := ev.Data
	switch ev.Type {
	case "delta":
		if !r.inText {
			r.inText = true
		}
		fmt.Fprint(r.out, str(d["text"]))
	case "reasoning":
		if r.Verbose {
			fmt.Fprint(r.out, c.dim+str(d["text"])+c.reset)
			r.inText = true
		}
	case "assistant":
		r.endText()
	case "spec":
		r.endText()
		if spec, ok := d["spec"].(*agent.Spec); ok {
			fmt.Fprintf(r.out, "%s◆ intent%s %s %s(%s)%s\n", c.magenta, c.reset, spec.Goal, c.dim, str(d["class"]), c.reset)
			if r.Verbose {
				fmt.Fprint(r.out, c.dim+indent(str(d["formal"]), "  ")+c.reset)
			} else if n := len(spec.Postconditions); n > 0 {
				fmt.Fprintf(r.out, "%s  %d postcondition(s) to verify%s\n", c.dim, n, c.reset)
			}
		}
	case "schedule":
		if r.Verbose || str(d["workflow"]) == "parallel" || str(d["workflow"]) == "adjusted" {
			r.endText()
			fmt.Fprintf(r.out, "%s◆ scheduler%s %s — %s\n", c.magenta, c.reset, str(d["workflow"]), str(d["reason"]))
		}
	case "route":
		model := str(d["model"])
		if model != r.lastModel || r.Verbose {
			r.endText()
			fmt.Fprintf(r.out, "%s◇ %s%s %s(%s)%s\n", c.dim, model, c.reset, c.dim, str(d["reason"]), c.reset)
			r.lastModel = model
		}
	case "fallback":
		r.endText()
		fmt.Fprintf(r.out, "%s↻ falling back to %s: %s%s\n", c.yellow, str(d["model"]), short(str(d["reason"]), 160), c.reset)
	case "model_error":
		r.endText()
		fmt.Fprintf(r.out, "%s! %s attempt %v: %s%s\n", c.yellow, str(d["model"]), d["attempt"], short(str(d["error"]), 200), c.reset)
	case "state":
		if r.Verbose {
			r.endText()
			fmt.Fprintf(r.out, "%s  state %s → %s (%s)%s\n", c.dim, str(d["from"]), str(d["to"]), str(d["reason"]), c.reset)
		}
	case "plan":
		r.endText()
		steps, _ := d["steps"].([]tools.PlanStep)
		fmt.Fprintf(r.out, "%s☰ plan%s\n", c.cyan, c.reset)
		for _, s := range steps {
			mark := "○"
			col := ""
			switch s.Status {
			case "done":
				mark, col = "●", c.dim
			case "in_progress":
				mark, col = "◐", c.yellow
			case "skipped":
				mark, col = "–", c.dim
			}
			fmt.Fprintf(r.out, "  %s%s %s%s\n", col, mark, s.Title, c.reset)
		}
	case "tool_call":
		r.endText()
		if str(d["tool"]) == "update_plan" {
			return
		}
		fmt.Fprintf(r.out, "%s▸ %s%s %s\n", c.blue, str(d["tool"]), c.reset, short(str(d["summary"]), 200))
	case "policy":
		if str(d["decision"]) == "deny" {
			r.endText()
			fmt.Fprintf(r.out, "%s  ✗ denied: %s%s\n", c.red, str(d["reason"]), c.reset)
		} else if r.Verbose {
			fmt.Fprintf(r.out, "%s  policy %s: %s%s\n", c.dim, str(d["decision"]), str(d["reason"]), c.reset)
		}
	case "foresight":
		r.endText()
		if p, ok := d["prediction"].(agent.Prediction); ok {
			col := c.dim
			if p.Risk == "high" {
				col = c.red
			} else if p.Risk == "medium" {
				col = c.yellow
			}
			fmt.Fprintf(r.out, "%s  ⟡ world model: %s (risk %s, confidence %.2f)%s\n", col, p.Outcome, p.Risk, p.Confidence, c.reset)
		}
	case "tool_result":
		r.endText()
		if str(d["tool"]) == "update_plan" {
			return
		}
		ok, _ := d["ok"].(bool)
		out := str(d["output"])
		if ok {
			if r.Verbose {
				fmt.Fprint(r.out, c.dim+indent(short(out, 1200), "  ")+c.reset)
			}
		} else if denied, _ := d["denied"].(bool); !denied {
			fmt.Fprint(r.out, c.red+indent(short(out, 800), "  ")+c.reset)
		}
	case "file_changed":
		r.endText()
		fmt.Fprintf(r.out, "%s  ✎ %s %s+%v%s %s-%v%s\n", c.cyan, str(d["path"]), c.green, d["added"], c.reset, c.red, d["removed"], c.reset)
		if r.Verbose {
			PrintDiff(r.out, str(d["diff"]))
		}
	case "verify":
		r.endText()
		ok, _ := d["ok"].(bool)
		if ok {
			fmt.Fprintf(r.out, "%s✔ verify: %s%s\n", c.green, str(d["summary"]), c.reset)
		} else {
			fmt.Fprintf(r.out, "%s✘ verify: %s%s\n", c.red, str(d["summary"]), c.reset)
			fmt.Fprint(r.out, c.dim+indent(short(str(d["report"]), 2500), "  ")+c.reset)
		}
	case "precheck":
		r.endText()
		var p struct {
			OK     bool `json:"ok"`
			Checks []struct {
				Name string `json:"name"`
				OK   bool   `json:"ok"`
			} `json:"checks"`
		}
		decode(d, &p)
		if p.OK {
			fmt.Fprintf(r.out, "%s✔ preconditions: all %d hold%s\n", c.dim, len(p.Checks), c.reset)
		} else {
			fmt.Fprintf(r.out, "%s! preconditions failed:%s\n", c.yellow, c.reset)
			for _, ch := range p.Checks {
				if !ch.OK {
					fmt.Fprintf(r.out, "%s    %s%s\n", c.dim, ch.Name, c.reset)
				}
			}
		}
	case "trajectory":
		var t struct {
			Phase      string `json:"phase"`
			OK         bool   `json:"ok"`
			Facts      int    `json:"facts"`
			Rules      int    `json:"rules"`
			Violations []struct {
				Rule    string `json:"rule"`
				Subject string `json:"subject"`
			} `json:"violations"`
		}
		decode(d, &t)
		if t.OK && (t.Phase != "final" || !r.Verbose) {
			break
		}
		r.endText()
		if t.OK {
			fmt.Fprintf(r.out, "%s✔ invariants hold (%d rules over %d facts)%s\n", c.dim, t.Rules, t.Facts, c.reset)
			break
		}
		fmt.Fprintf(r.out, "%s✘ %d invariant violation(s)%s\n", c.red, len(t.Violations), c.reset)
		for _, v := range t.Violations {
			fmt.Fprintf(r.out, "    %s: %s\n", v.Rule, v.Subject)
		}
	case "merge":
		r.endText()
		var m struct {
			Wave   int `json:"wave"`
			Merged []struct {
				Path string `json:"path"`
			} `json:"merged"`
			Conflicts []struct {
				Path   string `json:"path"`
				Reason string `json:"reason"`
			} `json:"conflicts"`
			Refused []struct {
				Path   string `json:"path"`
				Reason string `json:"reason"`
			} `json:"refused"`
		}
		decode(d, &m)
		fmt.Fprintf(r.out, "%s⇇ merge (wave %d):%s %d merged, %d conflict(s), %d refused\n", c.magenta, m.Wave, c.reset, len(m.Merged), len(m.Conflicts), len(m.Refused))
		for _, x := range m.Conflicts {
			fmt.Fprintf(r.out, "%s    conflict %s: %s%s\n", c.yellow, x.Path, x.Reason, c.reset)
		}
		for _, x := range m.Refused {
			fmt.Fprintf(r.out, "%s    refused %s: %s%s\n", c.red, x.Path, x.Reason, c.reset)
		}
	case "deferred":
		r.endText()
		fmt.Fprintf(r.out, "%s⏲ waiting for off-peak prices until %s (%s)%s\n", c.yellow, str(d["until"]), str(d["model"]), c.reset)
	case "subagent":
		r.endText()
		if str(d["event"]) == "start" {
			role := str(d["role"])
			if role == "" {
				role = "subagent"
			}
			fmt.Fprintf(r.out, "%s⇉ %s%s %s\n", c.magenta, role, c.reset, short(str(d["task"]), 120))
		} else if r.Verbose {
			fmt.Fprintf(r.out, "%s  ⇉ %s: %s%s\n", c.dim, str(d["event"]), short(str(d["task"]), 60), c.reset)
		}
	case "compact":
		r.endText()
		fmt.Fprintf(r.out, "%s⇣ context compacted: %v → %v tokens%s\n", c.dim, d["tokens_before"], d["tokens_after"], c.reset)
	case "memory":
		r.endText()
		if l, ok := d["learned"].([]string); ok {
			fmt.Fprintf(r.out, "%s✦ learned:%s %s\n", c.magenta, c.reset, strings.Join(l, " · "))
		}
	case "warning":
		r.endText()
		fmt.Fprintf(r.out, "%s! %s%s\n", c.yellow, str(d["message"]), c.reset)
	case "usage":
		if r.Verbose {
			r.endText()
			fmt.Fprintf(r.out, "%s  %v in (%v cached) · %v out · %s%s\n", c.dim, d["prompt_tokens"], d["cached_tokens"], d["completion_tokens"], cost.Format(f64(d["cost_usd"])), c.reset)
		}
	}
}

// Finish prints the final summary of a run.
func (r *Renderer) Finish(res *agent.Result) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.endText()
	if r.JSON || res == nil {
		return
	}
	c := colors
	state := string(res.State)
	col := c.green
	switch res.State {
	case agent.StateFailed:
		col = c.red
	case agent.StateCancelled:
		col = c.yellow
	case agent.StateUnverified:
		col = c.yellow
		state = "not verified"
		if len(res.Changes) == 0 {
			state = "not verified (nothing to check)"
		}
	}
	fmt.Fprintf(r.out, "\n%s%s%s%s · %d steps", c.bold, col, state, c.reset, res.Steps)
	if res.Repairs > 0 {
		fmt.Fprintf(r.out, " · %d repair(s)", res.Repairs)
	}
	if res.Verified {
		fmt.Fprintf(r.out, " · %sverified%s", c.green, c.reset)
	}
	fmt.Fprintf(r.out, " · %s · session %s\n", cost.Format(res.CostUSD), res.SessionID)
	if len(res.Changes) > 0 {
		fmt.Fprintf(r.out, "%schanged files:%s\n", c.dim, c.reset)
		for _, ch := range res.Changes {
			tag := ""
			if ch.Created {
				tag = " (new)"
			} else if ch.Deleted {
				tag = " (deleted)"
			}
			fmt.Fprintf(r.out, "  %s%s  %s+%d%s %s-%d%s\n", ch.Path, tag, c.green, ch.Added, c.reset, c.red, ch.Removed, c.reset)
		}
		fmt.Fprintf(r.out, "%sfull diff: kite diff %s%s\n", c.dim, res.SessionID, c.reset)
	}
	if res.Error != "" && res.State != agent.StateCancelled {
		fmt.Fprintf(r.out, "%s%s%s\n", c.red, res.Error, c.reset)
	}
}

// PrintDiff prints a colored unified diff.
func PrintDiff(w io.Writer, d string) {
	c := colors
	for _, line := range strings.Split(strings.TrimRight(d, "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---"):
			fmt.Fprintln(w, c.bold+line+c.reset)
		case strings.HasPrefix(line, "+"):
			fmt.Fprintln(w, c.green+line+c.reset)
		case strings.HasPrefix(line, "-"):
			fmt.Fprintln(w, c.red+line+c.reset)
		case strings.HasPrefix(line, "@@"):
			fmt.Fprintln(w, c.cyan+line+c.reset)
		default:
			fmt.Fprintln(w, line)
		}
	}
}

// TerminalApprover asks on the terminal. AutoApprove answers "allow" to everything.
type TerminalApprover struct {
	mu          sync.Mutex
	In          *bufio.Reader
	Renderer    *Renderer
	AutoApprove bool
}

// Approve implements agent.Approver.
func (t *TerminalApprover) Approve(ctx context.Context, req agent.ApprovalRequest) (agent.Approval, error) {
	if t.AutoApprove {
		if req.Question != "" {
			return agent.ApproveDeny, nil // nobody to ask: the agent decides itself
		}
		return agent.ApproveOnce, nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.Renderer != nil {
		t.Renderer.mu.Lock()
		t.Renderer.endText()
		t.Renderer.mu.Unlock()
	}
	c := colors
	if req.Question != "" {
		return t.ask(ctx, req)
	}
	fmt.Fprintf(os.Stderr, "\n%s%s⚠ approval needed%s %s\n", c.bold, c.yellow, c.reset, req.Action.Summary)
	fmt.Fprintf(os.Stderr, "  %sreason: %s%s\n", c.dim, req.Reason, c.reset)
	if p := req.Prediction; p != nil && p.Outcome != "" {
		fmt.Fprintf(os.Stderr, "  %sworld model: %s (risk %s, confidence %.2f)%s\n", c.dim, p.Outcome, p.Risk, p.Confidence, c.reset)
		if p.Alternative != "" {
			fmt.Fprintf(os.Stderr, "  %ssafer alternative: %s%s\n", c.dim, p.Alternative, c.reset)
		}
	}
	type answer struct {
		a   agent.Approval
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		for {
			fmt.Fprint(os.Stderr, "  allow? [y]es / [a]lways this session / [n]o: ")
			line, err := t.In.ReadString('\n')
			if err != nil {
				ch <- answer{agent.ApproveDeny, err}
				return
			}
			switch strings.ToLower(strings.TrimSpace(line)) {
			case "y", "yes":
				ch <- answer{a: agent.ApproveOnce}
				return
			case "a", "always":
				ch <- answer{a: agent.ApproveAlways}
				return
			case "n", "no", "":
				ch <- answer{a: agent.ApproveDeny}
				return
			}
		}
	}()
	select {
	case ans := <-ch:
		return ans.a, ans.err
	case <-ctx.Done():
		return agent.ApproveDeny, ctx.Err()
	}
}

// ask prints a question from the agent and reads the answer: a number picks
// an option, anything else is taken as the answer itself.
func (t *TerminalApprover) ask(ctx context.Context, req agent.ApprovalRequest) (agent.Approval, error) {
	c := colors
	fmt.Fprintf(os.Stderr, "\n%s%s? %s%s\n", c.bold, c.yellow, req.Question, c.reset)
	for i, o := range req.Options {
		fmt.Fprintf(os.Stderr, "  %d. %s\n", i+1, o)
	}
	type answer struct {
		a   agent.Approval
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		fmt.Fprint(os.Stderr, "  answer (empty to skip): ")
		line, err := t.In.ReadString('\n')
		line = strings.TrimSpace(line)
		if err != nil && line == "" {
			ch <- answer{agent.ApproveDeny, err}
			return
		}
		if n, convErr := strconv.Atoi(line); convErr == nil && n >= 1 && n <= len(req.Options) {
			line = req.Options[n-1]
		}
		if line == "" {
			ch <- answer{a: agent.ApproveDeny}
			return
		}
		ch <- answer{a: agent.Answer(line)}
	}()
	select {
	case ans := <-ch:
		return ans.a, ans.err
	case <-ctx.Done():
		return agent.ApproveDeny, ctx.Err()
	}
}

func str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return ""
	case fmt.Stringer:
		return x.String()
	default:
		return fmt.Sprint(x)
	}
}

func f64(v any) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	return 0
}

func short(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func indent(s, pre string) string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return ""
	}
	return pre + strings.ReplaceAll(s, "\n", "\n"+pre) + "\n"
}

// Exported color accessors.
func (p palette) Reset() string  { return p.reset }
func (p palette) Dim() string    { return p.dim }
func (p palette) Bold() string   { return p.bold }
func (p palette) Red() string    { return p.red }
func (p palette) Green() string  { return p.green }
func (p palette) Yellow() string { return p.yellow }
func (p palette) Cyan() string   { return p.cyan }

// decode converts event data (typed in a live run, generic when replayed
// from the store) into a struct.
func decode(d map[string]any, v any) {
	b, err := json.Marshal(d)
	if err == nil {
		_ = json.Unmarshal(b, v)
	}
}
