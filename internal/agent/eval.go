package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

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
	// Files are written into the copy (path → content), after Workspace.
	Files map[string]string `yaml:"files,omitempty" json:"files,omitempty"`
	// Checks grade the result: file_exists:, file_absent:, file_contains:p::text,
	// file_not_contains:p::text, command:<shell command that must exit 0>.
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
	Name           string      `json:"name"`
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
	SessionID      string      `json:"session_id,omitempty"`
	Workspace      string      `json:"workspace,omitempty"` // only when kept
	Error          string      `json:"error,omitempty"`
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
}

// EvalOptions configure a suite run.
type EvalOptions struct {
	Options         // agent options applied to every task (mode, pin, budget...)
	Parallel int    // tasks run at once (default 1)
	Keep     bool   // keep the workspace copies
	Only     string // run only tasks whose name contains this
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
	rep := &EvalReport{Suite: suite.Name, Mode: opts.Mode, Model: opts.Pin, Started: time.Now().UTC(), Results: make([]EvalResult, len(tasks))}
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
	sort.Float64s(times)
	rep.MedianSeconds = times[len(times)/2]
	return rep, ctx.Err()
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
		if _, err := copyTree(src, dir); err != nil {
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
	d.Sink = nil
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
		if kind == "command" {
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
