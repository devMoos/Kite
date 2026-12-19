package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/devmoos/kite/internal/policy"
	"github.com/devmoos/kite/internal/sandbox"
)

// The eval loop: a suite of tasks, each with a starting workspace and checks
// the agent never sees. Every task runs in a fresh copy of its workspace; the
// grader then evaluates the checks itself (file predicates and commands), so
// a pass does not depend on the agent's own claim of success. The report
// gives the numbers that matter: pass rate, cost per solved task, time.

// EvalSuite is a list of tasks read from a YAML file.
type EvalSuite struct {
	Name  string     `yaml:"name" json:"name"`
	Tasks []EvalTask `yaml:"tasks" json:"tasks"`
	dir   string
}

// EvalTask is one task of a suite.
type EvalTask struct {
	Name string `yaml:"name" json:"name"`
	Task string `yaml:"task" json:"task"`
	// Workspace is a directory (relative to the suite file) copied for the run.
	Workspace string `yaml:"workspace,omitempty" json:"workspace,omitempty"`
	// BaseCommit, with Workspace, is the commit of that repository the task
	// starts from: the project as it was when the task went wrong, not as
	// it is after the fix. The copy is then a clone checked out there.
	BaseCommit string `yaml:"base_commit,omitempty" json:"base_commit,omitempty"`
	// Files are written into the copy (path → content), after Workspace.
	Files map[string]string `yaml:"files,omitempty" json:"files,omitempty"`
	// Checks grade the result: file_exists:, file_absent:, file_contains:p::text,
	// file_not_contains:p::text, command:<shell command that must exit 0>.
	// They can also grade how the run went: state:<state>[,<state>],
	// max_steps:N, max_cost:USD, max_repairs:N, max_denials:N,
	// max_denied_again:N, max_tool_errors:N, max_repeats:N.
	Checks     []string `yaml:"checks" json:"checks"`
	Permission string   `yaml:"permission,omitempty" json:"permission,omitempty"`
	Mode       string   `yaml:"mode,omitempty" json:"mode,omitempty"`
}

// LoadEvalSuite reads and validates a suite file.
func LoadEvalSuite(path string) (*EvalSuite, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s EvalSuite
	if err := yaml.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	s.dir = filepath.Dir(abs)
	if s.Name == "" {
		s.Name = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	if len(s.Tasks) == 0 {
		return nil, fmt.Errorf("%s: no tasks", path)
	}
	seen := map[string]bool{}
	for i := range s.Tasks {
		t := &s.Tasks[i]
		if t.Name == "" {
			t.Name = fmt.Sprintf("task-%d", i+1)
		}
		if seen[t.Name] {
			return nil, fmt.Errorf("%s: duplicate task name %q", path, t.Name)
		}
		seen[t.Name] = true
		if strings.TrimSpace(t.Task) == "" {
			return nil, fmt.Errorf("%s: task %q has no task text", path, t.Name)
		}
		if len(t.Checks) == 0 {
			return nil, fmt.Errorf("%s: task %q has no checks, so it cannot be graded", path, t.Name)
		}
		for _, c := range t.Checks {
			kind, _, ok := strings.Cut(c, ":")
			switch {
			case !ok:
				return nil, fmt.Errorf("%s: task %q: check %q is not kind:argument", path, t.Name, c)
			case processCheck[kind]:
				if err := validProcessCheck(kind, strings.TrimPrefix(c, kind+":")); err != nil {
					return nil, fmt.Errorf("%s: task %q: check %q: %w", path, t.Name, c, err)
				}
			case kind != "command" && kind != "file_exists" && kind != "file_absent" && kind != "file_contains" && kind != "file_not_contains":
				return nil, fmt.Errorf("%s: task %q: unknown check kind %q", path, t.Name, kind)
			}
		}
	}
	return &s, nil
}

// EvalCheck is one graded check.
type EvalCheck struct {
	Check  string `json:"check"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// EvalResult is the outcome of one task.
type EvalResult struct {
	Name string `json:"name"`
	// Run is which run of the task this is, when every task runs more than once.
	Run            int         `json:"run,omitempty"`
	Passed         bool        `json:"passed"`
	State          State       `json:"state"`
	Verified       bool        `json:"verified"`
	InvariantsHold bool        `json:"invariants_hold"`
	Checks         []EvalCheck `json:"checks"`
	CostUSD        float64     `json:"cost_usd"`
	Seconds        float64     `json:"seconds"`
	Steps          int         `json:"steps"`
	Repairs        int         `json:"repairs"`
	FilesChanged   int         `json:"files_changed"`
	// How the run went, counted from its events: actions the policy
	// denied, denials of an action that had been denied before, tool calls
	// that failed, and calls repeated right after themselves (the same tool
	// with the same arguments).
	Denials     int    `json:"denials"`
	DeniedAgain int    `json:"denied_again"`
	ToolErrors  int    `json:"tool_errors"`
	Repeats     int    `json:"repeats"`
	SessionID   string `json:"session_id,omitempty"`
	Workspace   string `json:"workspace,omitempty"` // only when kept
	Error       string `json:"error,omitempty"`
}

// EvalReport is the outcome of a suite.
type EvalReport struct {
	Suite   string       `json:"suite"`
	Mode    string       `json:"mode"`
	Model   string       `json:"model,omitempty"`
	Started time.Time    `json:"started"`
	Results []EvalResult `json:"results"`
	Tasks   int          `json:"tasks"`
	Passed  int          `json:"passed"`
	// PassRate is passed/tasks.
	PassRate float64 `json:"pass_rate"`
	CostUSD  float64 `json:"cost_usd"`
	// CostPerSolved is the whole suite's cost divided by the tasks solved (0 when none).
	CostPerSolved float64 `json:"cost_per_solved_usd"`
	Seconds       float64 `json:"seconds"`
	MedianSeconds float64 `json:"median_task_seconds"`
	// FalseDone counts tasks the agent reported done and verified that the grader failed.
	FalseDone int `json:"false_done"`
	// The process over the whole suite: the median of steps a task took,
	// and the sums of what went wrong on the way.
	MedianSteps int `json:"median_steps"`
	// Runs and Reliability are set when every task ran more than once:
	// Tasks then counts runs, and Reliability gives the passes of each task.
	Runs        int               `json:"runs,omitempty"`
	Reliability []EvalReliability `json:"reliability,omitempty"`
	Denials     int               `json:"denials"`
	DeniedAgain int               `json:"denied_again"`
	ToolErrors  int               `json:"tool_errors"`
	Repeats     int               `json:"repeats"`
}

// EvalReliability is how often one task passed over several runs.
type EvalReliability struct {
	Name   string `json:"name"`
	Passed int    `json:"passed"`
	Runs   int    `json:"runs"`
}

// processCheck are the check kinds that grade how a run went, not what it left.
var processCheck = map[string]bool{"state": true, "max_steps": true, "max_cost": true, "max_repairs": true, "max_denials": true, "max_denied_again": true, "max_tool_errors": true, "max_repeats": true}

func validProcessCheck(kind, arg string) error {
	if kind == "state" {
		for _, s := range strings.Split(arg, ",") {
			switch State(strings.TrimSpace(s)) {
			case StateDone, StateUnverified, StateFailed, StateCancelled:
			default:
				return fmt.Errorf("unknown state %q (done, unverified, failed, cancelled)", s)
			}
		}
		return nil
	}
	if n, err := strconv.ParseFloat(strings.TrimSpace(arg), 64); err != nil || n < 0 {
		return errors.New("needs a number that is not negative")
	}
	return nil
}

// gradeProcess checks one process check against a finished run.
func gradeProcess(kind, arg string, r *EvalResult) (bool, string) {
	if kind == "state" {
		for _, s := range strings.Split(arg, ",") {
			if State(strings.TrimSpace(s)) == r.State {
				return true, ""
			}
		}
		return false, "the run ended as " + string(r.State)
	}
	limit, _ := strconv.ParseFloat(strings.TrimSpace(arg), 64)
	var got float64
	switch kind {
	case "max_steps":
		got = float64(r.Steps)
	case "max_cost":
		got = r.CostUSD
	case "max_repairs":
		got = float64(r.Repairs)
	case "max_denials":
		got = float64(r.Denials)
	case "max_denied_again":
		got = float64(r.DeniedAgain)
	case "max_tool_errors":
		got = float64(r.ToolErrors)
	case "max_repeats":
		got = float64(r.Repeats)
	}
	if got > limit {
		return false, fmt.Sprintf("%s was %v", strings.TrimPrefix(kind, "max_"), got)
	}
	return true, ""
}

// processCounter counts from the events of a run what went wrong on the way.
type processCounter struct {
	mu                                       sync.Mutex
	denials, deniedAgain, toolErrors, repeat int
	lastCall                                 string // tool and normalised arguments of the previous call
}

// callKey is a tool call's name and arguments with the JSON normalised
// (order of keys, spaces), so that the same call counts as the same however
// the model wrote it.
func callKey(tool string, args any) string {
	raw := fmt.Sprint(args)
	var v any
	if json.Unmarshal([]byte(raw), &v) == nil {
		if b, err := json.Marshal(v); err == nil {
			raw = string(b)
		}
	}
	return tool + "\x00" + raw
}

func (p *processCounter) observe(ev Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch ev.Type {
	case "policy":
		if fmt.Sprint(ev.Data["decision"]) != string(policy.Deny) {
			return
		}
		p.denials++
	case "denied_again":
		// the very same call (tool and arguments) sent again after a denial
		p.deniedAgain++
	case "tool_result":
		if ok, _ := ev.Data["ok"].(bool); !ok {
			p.toolErrors++
		}
	case "tool_call":
		// the same tool with the same arguments right after itself; read
		// from the call, not from the wording of a warning
		key := callKey(fmt.Sprint(ev.Data["tool"]), ev.Data["args"])
		if key == p.lastCall {
			p.repeat++
		}
		p.lastCall = key
	}
}

// EvalOptions configure a suite run.
type EvalOptions struct {
	Options         // agent options applied to every task (mode, pin, budget...)
	Parallel int    // tasks run at once (default 1)
	Keep     bool   // keep the workspace copies
	Only     string // run only tasks whose name contains this
	// Runs is how often every task is run (default 1). One pass says a task
	// can be done; the share of passes over several runs says how reliably.
	Runs     int
	Progress func(EvalResult)
}

// RunEval runs a suite and grades it.
func RunEval(ctx context.Context, deps Deps, suite *EvalSuite, opts EvalOptions) (*EvalReport, error) {
	var tasks []EvalTask
	for _, t := range suite.Tasks {
		if opts.Only == "" || strings.Contains(t.Name, opts.Only) {
			tasks = append(tasks, t)
		}
	}
	if len(tasks) == 0 {
		return nil, fmt.Errorf("no task matches %q", opts.Only)
	}
	runs := opts.Runs
	if runs < 1 {
		runs = 1
	}
	if runs > 1 {
		once := tasks
		tasks = make([]EvalTask, 0, len(once)*runs)
		for _, t := range once {
			for n := 0; n < runs; n++ {
				tasks = append(tasks, t)
			}
		}
	}
	rep := &EvalReport{Suite: suite.Name, Mode: opts.Mode, Model: opts.Pin, Started: time.Now().UTC(), Results: make([]EvalResult, len(tasks))}
	if runs > 1 {
		rep.Runs = runs
	}
	par := opts.Parallel
	if par < 1 {
		par = 1
	}
	sem := make(chan struct{}, par)
	var wg sync.WaitGroup
	var mu sync.Mutex
	start := time.Now()
	for i, t := range tasks {
		wg.Add(1)
		go func(i int, t EvalTask) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			r := runEvalTask(ctx, deps, suite.dir, t, opts)
			if runs > 1 {
				r.Run = i%runs + 1
			}
			rep.Results[i] = r
			if opts.Progress != nil {
				mu.Lock()
				opts.Progress(r)
				mu.Unlock()
			}
		}(i, t)
	}
	wg.Wait()
	rep.Seconds = time.Since(start).Seconds()
	var times []float64
	for _, r := range rep.Results {
		rep.Tasks++
		rep.CostUSD += r.CostUSD
		times = append(times, r.Seconds)
		if r.Passed {
			rep.Passed++
		} else if r.State == StateDone && r.Verified {
			rep.FalseDone++
		}
	}
	rep.PassRate = float64(rep.Passed) / float64(rep.Tasks)
	if rep.Passed > 0 {
		rep.CostPerSolved = rep.CostUSD / float64(rep.Passed)
	}
	if runs > 1 {
		// results of one task are next to each other, in the order of the suite
		for i := 0; i < len(rep.Results); i += runs {
			rel := EvalReliability{Name: rep.Results[i].Name, Runs: runs}
			for _, r := range rep.Results[i : i+runs] {
				if r.Passed {
					rel.Passed++
				}
			}
			rep.Reliability = append(rep.Reliability, rel)
		}
	}
	steps := make([]int, 0, len(rep.Results))
	for _, r := range rep.Results {
		steps = append(steps, r.Steps)
		rep.Denials += r.Denials
		rep.DeniedAgain += r.DeniedAgain
		rep.ToolErrors += r.ToolErrors
		rep.Repeats += r.Repeats
	}
	sort.Ints(steps)
	if len(steps) > 0 {
		rep.MedianSteps = steps[len(steps)/2]
	}
	sort.Float64s(times)
	rep.MedianSeconds = times[len(times)/2]
	return rep, ctx.Err()
}

var commitRE = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// cloneAt makes dir a clone of the repository at src, checked out at one
// commit. Nothing is left behind in the repository it was cloned from.
func cloneAt(ctx context.Context, src, dir, commit string) error {
	if !commitRE.MatchString(commit) {
		return fmt.Errorf("%q is not a commit id", commit)
	}
	for _, args := range [][]string{
		{"clone", "--quiet", "--no-hardlinks", "--no-checkout", src, dir},
		{"-C", dir, "-c", "advice.detachedHead=false", "checkout", "--quiet", "--detach", commit},
	} {
		cmd := exec.CommandContext(ctx, "git", args...)
		sandbox.NoWindow(cmd)
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func runEvalTask(ctx context.Context, deps Deps, suiteDir string, t EvalTask, opts EvalOptions) EvalResult {
	r := EvalResult{Name: t.Name, State: StateFailed}
	start := time.Now()
	fail := func(err error) EvalResult {
		r.Error = err.Error()
		r.Seconds = time.Since(start).Seconds()
		return r
	}
	dir, err := os.MkdirTemp("", "kite-eval-")
	if err != nil {
		return fail(err)
	}
	if opts.Keep {
		r.Workspace = dir
	} else {
		defer os.RemoveAll(dir)
	}
	if t.Workspace != "" {
		src := t.Workspace
		if !filepath.IsAbs(src) {
			src = filepath.Join(suiteDir, src)
		}
		if t.BaseCommit != "" {
			if err := cloneAt(ctx, src, dir, t.BaseCommit); err != nil {
				return fail(fmt.Errorf("workspace at %s: %w", t.BaseCommit, err))
			}
		} else if _, err := copyTree(src, dir); err != nil {
			return fail(fmt.Errorf("copy workspace: %w", err))
		}
	}
	for p, content := range t.Files {
		abs := filepath.Join(dir, filepath.FromSlash(p))
		if rel, err := filepath.Rel(dir, abs); err != nil || strings.HasPrefix(rel, "..") {
			return fail(fmt.Errorf("file %q is outside the task workspace", p))
		}
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return fail(err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			return fail(err)
		}
	}
	o := opts.Options
	if t.Mode != "" {
		o.Mode = t.Mode
	}
	perm := t.Permission
	if perm == "" {
		perm = "workspace-write"
	}
	d := deps
	d.Approver = nil // evals are non-interactive: "ask" is a deny
	// nobody watches an eval; its events are only counted
	var proc processCounter
	d.Sink = proc.observe
	a, err := New(ctx, d, dir, perm, o)
	if err != nil {
		return fail(err)
	}
	defer a.Close()
	res, runErr := a.Run(ctx, t.Task)
	if res != nil {
		r.State, r.Verified, r.CostUSD, r.Steps, r.Repairs = res.State, res.Verified, res.CostUSD, res.Steps, res.Repairs
		r.FilesChanged, r.SessionID = len(res.Changes), res.SessionID
		r.InvariantsHold = res.Trajectory != nil && res.Trajectory.OK
	}
	proc.mu.Lock()
	r.Denials, r.DeniedAgain, r.ToolErrors, r.Repeats = proc.denials, proc.deniedAgain, proc.toolErrors, proc.repeat
	proc.mu.Unlock()
	if runErr != nil {
		r.Error = runErr.Error()
	}

	// Grade independently of the agent.
	ws := a.ws
	exec := &sandbox.Executor{Workspace: ws, Timeout: 5 * time.Minute, MaxOutput: 64 << 10}
	r.Passed = true
	for _, c := range t.Checks {
		ec := EvalCheck{Check: c}
		kind, arg, _ := strings.Cut(c, ":")
		if processCheck[kind] {
			ec.OK, ec.Detail = gradeProcess(kind, arg, &r)
		} else if kind == "command" {
			out, err := exec.Run(ctx, arg, 5*time.Minute)
			switch {
			case err != nil:
				ec.Detail = err.Error()
			case out.ExitCode != 0:
				ec.Detail = fmt.Sprintf("exit %d: %s", out.ExitCode, truncateStr(strings.TrimSpace(out.Output), 400))
			default:
				ec.OK = true
			}
		} else {
			ok, detail, err := checkCondition(ws, Condition{Check: c})
			ec.OK, ec.Detail = ok && err == nil, detail
			if err != nil {
				ec.Detail = err.Error()
			}
		}
		if !ec.OK {
			r.Passed = false
		}
		r.Checks = append(r.Checks, ec)
	}
	r.Seconds = time.Since(start).Seconds()
	return r
}
