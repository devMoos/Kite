// Package harness answers one question about a project: which of the layers
// that make an agent reliable are in place here, and what is the next step
// for those that are not.
//
// A model alone is not an agent. Around it sit the task, a role, the
// project's rules, skills, tools, the handling of a long context, memory,
// durable state, subagents, verification, sensors, the handling of failures,
// evals, observability and governance. Kite ships most of them; a few need
// something from the project (its rules, its checks, its evals). Check reads
// what is there and reports each layer.
package harness

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/devmoos/kite/internal/agents"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/skills"
)

// The states of a layer.
const (
	Ready   = "ready"   // in place and working for this project
	Partial = "partial" // works, and the project can make it stronger
	Missing = "missing" // needs something from the project
)

// Layer is one layer of the harness and how it stands in a project.
type Layer struct {
	ID string `json:"id"`
	// Name is the layer for people.
	Name string `json:"name"`
	// Purpose says what the layer is for.
	Purpose string `json:"purpose"`
	Status  string `json:"status"`
	// Found says what is in place.
	Found string `json:"found"`
	// Next is the step that would make the layer stronger; empty when
	// there is nothing to do.
	Next string `json:"next,omitempty"`
}

// Input is what Check cannot read from the workspace itself.
type Input struct {
	Workspace string
	KiteDir   string
	Config    *config.Config
	// Connections and Apps are the names of the connected services and of
	// the installed MCP apps.
	Connections []string
	Apps        []string
	// Memories is how many memories Kite holds for the project, or -1 when
	// that is not known.
	Memories int
	// Tasks is how many tasks ran in the project, or -1 when not known.
	Tasks int
}

// Report is the layers of a project and a count of each state.
type Report struct {
	Workspace string  `json:"workspace"`
	Layers    []Layer `json:"layers"`
	Ready     int     `json:"ready"`
	Partial   int     `json:"partial"`
	Missing   int     `json:"missing"`
}

// RuleFiles are the files a project writes its rules in, in the order Kite
// reads them.
var RuleFiles = []string{"KITE.md", "AGENTS.md", "CLAUDE.md", filepath.Join(".kite", "memory.md")}

// EvalDirs are where eval suites of a project live.
var EvalDirs = []string{filepath.Join(".kite", "evals"), "evals"}

// EvalSuites returns the suite files of a project, relative to it.
func EvalSuites(workspace string) []string {
	var out []string
	for _, dir := range EvalDirs {
		for _, pat := range []string{"*.yaml", "*.yml"} {
			out = append(out, config.WorkspaceGlob(workspace, dir, pat)...)
		}
	}
	sort.Strings(out)
	return out
}

// exists looks a name up inside the workspace, never outside it.
func exists(workspace, name string) bool { return config.WorkspaceHas(workspace, name) }

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// Check reports the layers of the harness for a project.
func Check(in Input) Report {
	ws := in.Workspace
	cfg := in.Config
	if cfg == nil {
		cfg = config.Default()
	}
	project, _ := config.LoadProject(ws)
	if project == nil {
		project = &config.Project{}
	}
	var layers []Layer
	add := func(id, name, purpose, status, found, next string) {
		if status == Ready {
			next = ""
		}
		layers = append(layers, Layer{ID: id, Name: name, Purpose: purpose, Status: status, Found: found, Next: next})
	}

	// Every layer is ready only when something here was looked at and
	// found: a layer that is always there says so as partial until the
	// project uses it.
	if exists(ws, filepath.Join(".kite", "TASK.md")) {
		add("prompt", "Prompt", "The task and its context, for one run.", Ready,
			"The task text; @file adds a file, /command sets how the run goes. .kite/TASK.md gives a task its shape: goal, constraints, acceptance.", "")
	} else {
		add("prompt", "Prompt", "The task and its context, for one run.", Partial,
			"The task text; @file adds a file, /command sets how the run goes. The project has no template for a task.",
			"Run `kite harness init` for .kite/TASK.md, or write tasks with the superagent form in the dashboard: goal, constraints, acceptance.")
	}

	builtin := agents.List()
	_, hasSuper := agents.Get("superagent")
	chosen, hasChosen := agents.Get(project.Agent)
	switch {
	case len(builtin) == 0 || !hasSuper:
		add("role", "Role", "A narrow identity: how to work, what not to do, when to stop and ask.", Missing,
			"The built-in agents did not load.", "Reinstall Kite: its agents are part of the binary.")
	case project.Agent != "" && hasChosen:
		add("role", "Role", "A narrow identity: how to work, what not to do, when to stop and ask.", Ready,
			fmt.Sprintf("Every task in this project runs as @%s (`agent:` in .kite/project.yaml); a task that starts with another @name runs as that agent. %d agents are built in.", chosen.Name, len(builtin)), "")
	case project.Agent != "":
		add("role", "Role", "A narrow identity: how to work, what not to do, when to stop and ask.", Partial,
			fmt.Sprintf("`agent: %s` in .kite/project.yaml names no built-in agent, so tasks run under Kite's general prompt.", project.Agent),
			"Set `agent:` to one of the names `kite agents` lists, for example superagent.")
	default:
		add("role", "Role", "A narrow identity: how to work, what not to do, when to stop and ask.", Partial,
			fmt.Sprintf("%d built-in agents. A role applies only to a task that starts with @name; any other task runs under Kite's general prompt.", len(builtin)),
			"Set `agent: superagent` in .kite/project.yaml so every task in this project runs in that role, or start a task with @superagent.")
	}

	// rules of the project
	var rules []string
	for _, f := range RuleFiles {
		if exists(ws, f) {
			rules = append(rules, filepath.ToSlash(f))
		}
	}
	if project.Instructions != "" {
		rules = append(rules, ".kite/project.yaml (instructions)")
	}
	if len(rules) > 0 {
		add("rules", "Project rules", "What the model cannot find out from the code: commands, conventions, what to leave alone.", Ready,
			"Read before every task: "+strings.Join(rules, ", ")+".", "")
	} else {
		add("rules", "Project rules", "What the model cannot find out from the code: commands, conventions, what to leave alone.", Missing,
			"No KITE.md, AGENTS.md or CLAUDE.md in the project.",
			"Run `kite harness init`, or write KITE.md with the commands for tests, type checks and lint and the rules of the project.")
	}

	// skills
	own := 0
	list := skills.Load(ws, in.KiteDir)
	for _, s := range list {
		if s.Source != skills.SourceBuiltin {
			own++
		}
	}
	if own > 0 {
		add("skills", "Skills", "A repeatable procedure, written once: a release, a review, a migration.", Ready,
			fmt.Sprintf("%s of your own, %d built in.", plural(own, "skill", "skills"), len(list)-own), "")
	} else {
		add("skills", "Skills", "A repeatable procedure, written once: a release, a review, a migration.", Partial,
			fmt.Sprintf("%s built in, none of your own.", plural(len(list), "skill", "skills")),
			"When you write the same instructions a second time, save them as a skill in .kite/skills/<name>/SKILL.md.")
	}

	// tools
	toolsFound := "File, search, command, git and web tools are built in."
	if n := len(in.Connections); n > 0 {
		toolsFound += " " + plural(n, "connected service", "connected services") + ": " + strings.Join(in.Connections, ", ") + "."
	}
	if n := len(in.Apps); n > 0 {
		toolsFound += " " + plural(n, "MCP app", "MCP apps") + ": " + strings.Join(in.Apps, ", ") + "."
	}
	if len(in.Connections)+len(in.Apps) > 0 {
		add("tools", "Tools and MCP", "How the agent acts in other systems.", Ready, toolsFound, "")
	} else {
		add("tools", "Tools and MCP", "How the agent acts in other systems.", Partial, toolsFound+" No service or MCP app is connected.",
			"Connect what the work touches under Integrations (GitHub, a tracker, a database), or Composio for many apps at once.")
	}

	if cfg.Agent.CompactAtFrac > 0 && cfg.Agent.CompactAtFrac < 1 {
		add("context", "Context engineering", "Keeps a long run from degrading: large output is set aside, old steps are compacted.", Ready,
			fmt.Sprintf("The history is compacted at %d%% of the model's window; long tool output goes to a file the agent can read back.", int(cfg.Agent.CompactAtFrac*100+0.5)), "")
	} else {
		add("context", "Context engineering", "Keeps a long run from degrading: large output is set aside, old steps are compacted.", Partial,
			"Long tool output goes to a file the agent can read back, but the history is not compacted before the window is full.",
			"Set `agent.compact_at_frac` between 0 and 1 (0.7 by default) in the configuration.")
	}

	// memory
	switch {
	case in.Memories > 0:
		add("memory", "Memory", "Facts that last between tasks: decisions, lessons, how this project behaves.", Ready,
			plural(in.Memories, "memory", "memories")+" for this project.", "")
	case in.Memories == 0:
		add("memory", "Memory", "Facts that last between tasks: decisions, lessons, how this project behaves.", Partial,
			"Nothing remembered for this project yet. Kite writes lessons as tasks finish.",
			"Teach it one with `kite feedback \"<lesson>\"`. Facts belong in memory, procedures in skills.")
	default:
		add("memory", "Memory", "Facts that last between tasks: decisions, lessons, how this project behaves.", Ready,
			"Kite writes lessons as tasks finish and recalls them for the next task.", "")
	}

	// durable state
	switch hasProgress := exists(ws, filepath.Join(".kite", "progress.md")); {
	case exists(ws, ".git") && hasProgress:
		add("state", "Durable state", "Work that survives a break: commits, and a task that can be picked up again.", Ready,
			"A git repository, and .kite/progress.md, where Kite keeps what is done, what failed and the next step of the task in hand: a new session continues from there.", "")
	case exists(ws, ".git"):
		add("state", "Durable state", "Work that survives a break: commits, and a task that can be picked up again.", Partial,
			"A git repository. Every task keeps its events and can be resumed and reverted, but the project has no progress file: a new session starts without the state of the last one.",
			"Run `kite harness init` for .kite/progress.md; Kite then keeps the state of the task in hand there.")
	default:
		add("state", "Durable state", "Work that survives a break: commits, and a task that can be picked up again.", Partial,
			"Tasks keep their events and can be resumed and reverted, but the project is not a git repository.",
			"Run `git init`, so work over hours or days is kept in commits.")
	}

	// subagents: the roles a subtask can be given are there and read-only
	var roles []string
	for _, name := range []string{"researcher", "reviewer", "verifier"} {
		if a, ok := agents.Get(name); ok && a.Permission == "read-only" {
			roles = append(roles, "@"+name)
		}
	}
	if len(roles) == 3 {
		add("subagents", "Subagents", "Noisy work (research, much reading) done in a context of its own.", Ready,
			"Read-only subagents with their own context run in parallel; a subtask that starts with "+strings.Join(roles, ", ")+" is done in that role.", "")
	} else {
		add("subagents", "Subagents", "Noisy work (research, much reading) done in a context of its own.", Partial,
			"Read-only subagents run in parallel, but the roles for them did not all load.", "Reinstall Kite: its agents are part of the binary.")
	}

	// multi-agent: a check that does not depend on the author needs checks
	// Kite can run itself and hand to the verifier
	hasChecks := len(project.Verify) > 0 || len(config.DetectVerify(ws)) > 0
	if hasChecks && len(roles) == 3 {
		add("multi", "Multi-agent", "Specialised agents that hand work over, and a check that does not depend on the author.", Ready,
			"A @verifier subagent is given what the project's checks printed when Kite ran them, and cannot change a file; the result of a task is verified by Kite, not by the agent that wrote it.", "")
	} else {
		add("multi", "Multi-agent", "Specialised agents that hand work over, and a check that does not depend on the author.", Partial,
			"Agents hand work over, but the project has no check Kite can run: a verifier would have only the author's word.",
			"Write the commands under `verify:` in .kite/project.yaml (`kite harness init` writes what it detects).")
	}

	// verification
	verify := project.Verify
	detected := false
	if len(verify) == 0 {
		verify = config.DetectVerify(ws)
		detected = len(verify) > 0
	}
	switch {
	case len(verify) > 0 && !detected:
		add("verify", "Verification", "A deterministic check that says when the work is done.", Ready,
			"Runs before a task may finish: "+strings.Join(verify, "; ")+".", "")
	case detected:
		add("verify", "Verification", "A deterministic check that says when the work is done.", Partial,
			"Found from the project's files: "+strings.Join(verify, "; ")+".",
			"Write the commands down under `verify:` in .kite/project.yaml, so they do not depend on detection.")
	default:
		add("verify", "Verification", "A deterministic check that says when the work is done.", Missing,
			"No check was found: a task here can finish without proof.",
			"Add the test command under `verify:` in .kite/project.yaml.")
	}

	// sensors
	tc := config.DetectToolchain(ws)
	hasTC := tc != nil
	var sensors []string
	if len(verify) > 0 {
		sensors = append(sensors, "tests")
	}
	if hasTC && tc.Check != "" {
		sensors = append(sensors, "check ("+tc.Check+")")
	}
	if n := len(project.Hooks.AfterWrite); n > 0 {
		sensors = append(sensors, plural(n, "hook after a write", "hooks after a write"))
	}
	if n := len(project.Hooks.BeforeDone); n > 0 {
		sensors = append(sensors, plural(n, "hook before done", "hooks before done"))
	}
	hooks := len(project.Hooks.AfterWrite) + len(project.Hooks.BeforeDone)
	switch {
	case len(sensors) == 0:
		add("sensors", "Sensors", "Tests, type checks, linters and review that look at the work after the agent.", Missing,
			"Nothing looks at the work after the agent.",
			"Add a formatter or linter under `hooks.after_write` and the checks under `hooks.before_done` in .kite/project.yaml.")
	case hooks == 0:
		add("sensors", "Sensors", "Tests, type checks, linters and review that look at the work after the agent.", Partial,
			"In place: "+strings.Join(sensors, ", ")+". No hooks.",
			"Add a formatter or linter under `hooks.after_write` in .kite/project.yaml; @reviewer and @security review a change.")
	default:
		add("sensors", "Sensors", "Tests, type checks, linters and review that look at the work after the agent.", Ready,
			"In place: "+strings.Join(sensors, ", ")+".", "")
	}

	if cfg.Agent.MaxSteps > 0 && cfg.Agent.MaxRepairs > 0 {
		add("failures", "Failure handling", "Stops a mistake from running on: retries with a limit, rollback, guards.", Ready,
			fmt.Sprintf("At most %d steps and %d repairs after a failed verification; a call that keeps failing the same way is stopped, a denied call is not judged twice, and a command that breaks a guard is reverted.", cfg.Agent.MaxSteps, cfg.Agent.MaxRepairs), "")
	} else {
		add("failures", "Failure handling", "Stops a mistake from running on: retries with a limit, rollback, guards.", Partial,
			fmt.Sprintf("The limits are %d steps and %d repairs: one of them is switched off.", cfg.Agent.MaxSteps, cfg.Agent.MaxRepairs),
			"Set `agent.max_steps` and `agent.max_repairs` above zero in the configuration.")
	}

	// evals
	if suites := EvalSuites(ws); len(suites) > 0 {
		add("evals", "Evals", "Whether the agent is reliable on your work, measured, not assumed.", Ready,
			plural(len(suites), "suite", "suites")+": "+strings.Join(suites, ", ")+". Run one with `kite eval <suite>`.", "")
	} else {
		next := "Write a suite in .kite/evals/, with tasks and the checks that grade them."
		if in.Tasks != 0 {
			next = "Save a task that went wrong as a test with `kite eval add <session>`, then run `kite eval .kite/evals/regressions.yaml`."
		}
		add("evals", "Evals", "Whether the agent is reliable on your work, measured, not assumed.", Missing,
			"No eval suite in .kite/evals or evals.", next)
	}

	// observability
	if cfg.Telemetry.TracesTo != "" {
		add("observe", "Observability", "What happened in a run, kept: the base of every improvement.", Ready,
			"Every run keeps its events and audit records, and traces go to your collector.", "")
	} else {
		add("observe", "Observability", "What happened in a run, kept: the base of every improvement.", Partial,
			"Every run keeps its events, its cost and an audit record of every action. Traces are not sent anywhere.",
			"Set `telemetry.traces_to` to your OpenTelemetry collector to see runs next to the rest of your systems.")
	}

	// governance
	gov := "Default permission " + cfg.Policy.Permission
	unlimited := cfg.Budget.PerTaskUSD <= 0 && cfg.Budget.DailyUSD <= 0
	if cfg.Budget.PerTaskUSD > 0 {
		gov += fmt.Sprintf(", $%.2f a task", cfg.Budget.PerTaskUSD)
	}
	if cfg.Budget.DailyUSD > 0 {
		gov += fmt.Sprintf(", $%.2f a day", cfg.Budget.DailyUSD)
	}
	gov += ". Risky actions wait for approval; every decision is in the audit log."
	switch {
	case cfg.Policy.Permission == "full":
		add("governance", "Governance", "Permissions, budgets and the points where a person decides.", Partial, gov,
			"The default permission is full: nothing inside the workspace waits for you. Use workspace-write unless a task needs more.")
	case unlimited:
		add("governance", "Governance", "Permissions, budgets and the points where a person decides.", Partial, gov+" No budget is set.",
			"Set `budget.per_task_usd` and `budget.daily_usd` in the configuration.")
	default:
		add("governance", "Governance", "Permissions, budgets and the points where a person decides.", Ready, gov, "")
	}

	// the harness as a whole is ready when no layer under it is missing
	gaps := 0
	for _, l := range layers {
		if l.Status == Missing {
			gaps++
		}
	}
	if gaps == 0 {
		add("harness", "Harness", "The program that runs the agent and holds the layers above together.", Ready,
			"Kite: one binary, with a CLI, a dashboard, an HTTP API and an MCP server. No layer of this project is missing.", "")
	} else {
		add("harness", "Harness", "The program that runs the agent and holds the layers above together.", Partial,
			"Kite runs the agent, but "+plural(gaps, "layer", "layers")+" of this project "+map[bool]string{true: "is", false: "are"}[gaps == 1]+" missing.",
			"Run `kite harness init`, then look at the layers marked missing above.")
	}

	rep := Report{Workspace: ws, Layers: layers}
	for _, l := range layers {
		switch l.Status {
		case Ready:
			rep.Ready++
		case Partial:
			rep.Partial++
		default:
			rep.Missing++
		}
	}
	return rep
}
