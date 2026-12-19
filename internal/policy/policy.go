// Package policy is Kite's host-side policy gate. Every tool call is described
// as an Action and evaluated here before it runs; the model is never trusted to
// "do the right thing". Decisions are allow, deny or ask (user approval).
package policy

import (
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/sandbox"
)

// Permission modes.
const (
	ReadOnly       = "read-only"
	WorkspaceWrite = "workspace-write"
	AskMode        = "ask"
	Full           = "full"
)

// Kind classifies what an action does.
type Kind string

// Action kinds.
const (
	KindRead    Kind = "read"
	KindWrite   Kind = "write"
	KindExec    Kind = "exec"
	KindNetwork Kind = "network"
	KindPlugin  Kind = "plugin"
	KindMeta    Kind = "meta" // plans, memory notes, subagents: no side effects outside Kite
)

// Action describes a tool call for the policy gate.
type Action struct {
	Tool    string   `json:"tool"`
	Kind    Kind     `json:"kind"`
	Paths   []string `json:"paths,omitempty"` // absolute paths
	Command string   `json:"command,omitempty"`
	// Argv is set when the command runs without a shell (run_command): the
	// words are exactly what the program receives. Command then holds the
	// same words joined, for display and for the run's invariants.
	Argv []string `json:"argv,omitempty"`
	URL  string   `json:"url,omitempty"`
	// Plugin fields (MCP tools).
	Plugin         string `json:"plugin,omitempty"`
	PluginTool     string `json:"plugin_tool,omitempty"`
	PluginNetwork  bool   `json:"plugin_network,omitempty"`
	PluginReadOnly bool   `json:"plugin_read_only,omitempty"`
	Summary        string `json:"summary"`
	// Flag is a concern raised before the gate (e.g. a credential-shaped
	// string in a file write); a flagged action is asked about, not just allowed.
	Flag string `json:"flag,omitempty"`
}

// Decision is the gate's answer.
type Decision string

// Decisions.
const (
	Allow Decision = "allow"
	Deny  Decision = "deny"
	Ask   Decision = "ask"
)

// Verdict is a decision with a human-readable reason.
type Verdict struct {
	Decision Decision `json:"decision"`
	Reason   string   `json:"reason"`
}

// Engine evaluates actions.
type Engine struct {
	mode string
	cfg  config.Policy
	ws   *sandbox.Workspace

	// noWrite is set while the task is addressed to an agent that works
	// read-only (a reviewer, a verifier): it names who refuses a change
	noWrite string

	// ownMachine is set when commands run in a machine made for the session
	// (container isolation): becoming root there reaches nothing of this
	// computer, so the deny rules against it do not apply.
	ownMachine bool

	mu     sync.Mutex
	grants map[string]bool
}

// ProjectFile is the file that says how a project's work is checked. A
// change to it changes what "done" means for every later task, so it is
// never made without a person.
const ProjectFile = ".kite/project.yaml"

// steeringFiles steer every later run as the project file does: skills,
// hooks, apps and the notes that go into the prompt. A change to one is
// asked about like a change to the project file. A name ending in / covers
// everything below it.
var steeringFiles = []string{ProjectFile, ".kite/skills/", ".kite/hooks.yaml", ".kite/mcp.json", ".kite/memory.md", "KITE.md"}

// steering reports whether rel (relative to the workspace) is one of
// steeringFiles. The comparison ignores case and is made on the cleaned
// path: on a file system that ignores case .kite/Project.yaml is the
// project file.
func steering(rel string) bool {
	rel = filepath.ToSlash(filepath.Clean(rel))
	for _, f := range steeringFiles {
		if dir, ok := strings.CutSuffix(f, "/"); ok {
			if strings.EqualFold(rel, dir) || (len(rel) > len(f) && strings.EqualFold(rel[:len(f)], f)) {
				return true
			}
		} else if strings.EqualFold(rel, f) {
			return true
		}
	}
	return false
}

// inKite reports whether rel lies in the workspace's .kite directory.
func inKite(rel string) bool {
	rel = filepath.ToSlash(filepath.Clean(rel))
	return strings.EqualFold(rel, ".kite") || (len(rel) > 6 && strings.EqualFold(rel[:6], ".kite/"))
}

// steeringWhy is the question asked before a steering file changes.
func steeringWhy(rel string) string {
	if strings.EqualFold(filepath.ToSlash(filepath.Clean(rel)), ProjectFile) {
		return "this changes how the project's work is checked (" + ProjectFile + ")"
	}
	return "this changes what steers every later run (" + filepath.ToSlash(rel) + ")"
}

// NoWrites narrows the engine for an agent that works read-only: no file
// is changed through a tool while it is set. who names the agent in the
// refusal; an empty who lifts the limit. It never widens anything.
func (e *Engine) NoWrites(who string) { e.noWrite = who }

// New creates an engine for a workspace and permission mode.
func New(mode string, cfg config.Policy, ws *sandbox.Workspace) (*Engine, error) {
	if config.PermissionRank(mode) < 0 {
		return nil, fmt.Errorf("unknown permission mode %q (use one of %v)", mode, config.Permissions)
	}
	return &Engine{mode: mode, cfg: cfg, ws: ws, grants: map[string]bool{}}, nil
}

// rootRules are the deny rules that keep a command from becoming root with
// a program that takes the command as its arguments. "su" is not among
// them: it takes the command as text, which the rules could not read.
var rootRules = map[string]bool{"sudo": true, "doas": true}

// rootFlagsWithValue are the flags of sudo and doas that take a value.
var rootFlagsWithValue = map[string]bool{"-u": true, "-g": true, "-h": true, "-p": true, "-C": true, "-D": true, "-R": true, "-T": true, "-U": true, "-r": true, "-t": true}

// unwrapRoot returns seg without a leading sudo or doas and its flags, so
// that every rule judges the command that would run as root exactly as it
// judges the same command without it.
func unwrapRoot(seg Segment) Segment {
	w := seg.Words
	for len(w) > 0 && rootRules[CommandName(w[0])] {
		w = w[1:]
		for len(w) > 0 && strings.HasPrefix(w[0], "-") {
			f := w[0]
			w = w[1:]
			if f == "--" {
				break
			}
			if rootFlagsWithValue[f] && len(w) > 0 {
				w = w[1:]
			}
		}
		// VAR=value before the command
		for len(w) > 0 && !strings.HasPrefix(w[0], "-") && strings.Contains(w[0], "=") && !strings.ContainsAny(w[0][:strings.Index(w[0], "=")], "/. ") {
			w = w[1:]
		}
	}
	if len(w) == len(seg.Words) {
		return seg
	}
	out := seg
	out.Words = w
	out.Raw = strings.Join(w, " ")
	return out
}

// InOwnMachine tells the engine that commands run in a machine made for
// the session. Every other rule stays as it is.
func (e *Engine) InOwnMachine(on bool) { e.ownMachine = on }

// Mode returns the permission mode.
func (e *Engine) Mode() string { return e.mode }

// NetworkEnabled reports whether outbound network is allowed without asking.
func (e *Engine) NetworkEnabled() bool { return e.cfg.Network || e.mode == Full }

// ReadOnlyCopy returns an engine with the same rules in read-only mode (for subagents).
func (e *Engine) ReadOnlyCopy() *Engine {
	return &Engine{mode: ReadOnly, cfg: e.cfg, ws: e.ws, grants: map[string]bool{}}
}

// Grant records a session-wide "always allow" for actions like a.
func (e *Engine) Grant(a Action) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, k := range e.grantKeys(a) {
		e.grants[k] = true
	}
}

// granted reports whether every part of a is covered by an earlier grant.
func (e *Engine) granted(a Action) bool {
	keys := e.grantKeys(a)
	if len(keys) == 0 {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, k := range keys {
		if !e.grants[k] {
			return false
		}
	}
	return true
}

// grantKeys says what an "always allow" answer for a covers. A grant is as
// narrow as the thing that was approved:
//
//   - a command is covered segment by segment (program plus its first word),
//     so approving "pytest" does not approve "pytest ; sh -c id";
//   - a command Kite cannot read fully (a variable, a path outside the
//     workspace or onto a protected file, a network command, substitution) is
//     covered only as exactly the same text;
//   - a write is covered per directory; a protected file or a path outside
//     the workspace only as exactly that file.
func (e *Engine) grantKeys(a Action) []string {
	switch a.Kind {
	case KindExec:
		exact := []string{"exec=" + strings.TrimSpace(a.Command)}
		info := ParseShell(a.Command)
		noShell := len(a.Argv) > 0
		if noShell {
			info = argvInfo(a.Argv, a.Command)
		}
		if info.Complex || len(info.Segments) == 0 {
			return exact
		}
		var keys []string
		for _, seg := range info.Segments {
			if len(seg.Words) == 0 {
				continue
			}
			if (!noShell && variableWord(seg) != "") || e.outsidePath(seg) != "" || e.protectedArg(seg) != "" || e.changesSteering(seg) != "" || findRuns(seg) != "" || flagRuns(seg) != "" {
				return exact
			}
			for _, rule := range e.cfg.NetworkCommands {
				if matchPrefix(seg.Words, rule) {
					return exact
				}
			}
			key := CommandName(seg.Words[0])
			if len(seg.Words) > 1 && !strings.HasPrefix(seg.Words[1], "-") {
				key += " " + seg.Words[1]
			} else if runsCode[strings.TrimSuffix(strings.ToLower(key), ".exe")] {
				// "sh -c …", "python -c …", "node -e …": the code is in the
				// arguments, so the program's name says nothing about what runs.
				// Approving one such line approves that line only.
				return exact
			}
			keys = append(keys, "exec:"+key)
		}
		if len(keys) == 0 {
			return exact
		}
		return keys
	case KindWrite:
		var keys []string
		for _, p := range a.Paths {
			// a protected file, a file that steers later runs and anything in
			// .kite are approved one at a time: "always" for a neighbour in
			// the same directory does not reach them
			if _, inside, err := e.ws.Resolve(p); err != nil || !inside || e.protected(p) || steering(e.ws.Rel(p)) || inKite(e.ws.Rel(p)) {
				keys = append(keys, "write="+p)
				continue
			}
			keys = append(keys, "write:"+filepath.ToSlash(filepath.Dir(e.ws.Rel(p))))
		}
		return keys
	case KindNetwork:
		if u, err := url.Parse(a.URL); err == nil {
			return []string{"net:" + u.Hostname()}
		}
		return []string{"net:" + a.URL}
	case KindPlugin:
		return []string{"plugin:" + a.Plugin + "/" + a.PluginTool}
	default:
		return []string{string(a.Kind) + ":" + strings.Join(a.Paths, ",")}
	}
}

// runsCode are programs that run code or another command given on their
// command line.
var runsCode = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "fish": true, "cmd": true, "powershell": true, "pwsh": true,
	"python": true, "python2": true, "python3": true, "node": true, "deno": true, "bun": true, "perl": true, "ruby": true, "php": true, "lua": true,
	"awk": true, "gawk": true, "env": true, "xargs": true, "nohup": true, "timeout": true, "time": true, "nice": true, "watch": true,
	"sudo": true, "doas": true, "su": true, "ssh": true, "docker": true, "podman": true, "kubectl": true, "osascript": true, "wsl": true,
}

// buildScripts run scripts that live in the project.
var buildScripts = []string{"make", "gmake", "cmake", "npm run", "pnpm run", "yarn run", "gradle", "./gradlew", "gradlew", "mvn", "./mvnw", "mvnw"}

var variableRE = regexp.MustCompile(`\$[A-Za-z_{]|%[A-Za-z_][A-Za-z0-9_()]*%`)

// variableWord returns the first word or redirect target of seg that holds a
// shell variable. Kite does not expand variables, so it cannot tell which
// file such a word names. Its own {{secret:NAME}} placeholder is not one.
func variableWord(seg Segment) string {
	for _, w := range append(append([]string(nil), seg.Words...), seg.Redirects...) {
		if variableRE.MatchString(w) {
			return w
		}
	}
	return ""
}

// findRuns returns the flag that makes a find command run programs, delete
// or write files. Plain find only lists.
func findRuns(seg Segment) string {
	if len(seg.Words) == 0 || CommandName(seg.Words[0]) != "find" {
		return ""
	}
	for _, w := range seg.Words[1:] {
		switch w {
		case "-exec", "-execdir", "-ok", "-okdir", "-delete", "-fprint", "-fprint0", "-fprintf", "-fls":
			return w
		}
	}
	return ""
}

// flagRuns returns why a command that otherwise only reads would run a
// program or write a file: a flag of ripgrep or git that names a program to
// start, or a file to write. Such a command is asked about like find -exec.
func flagRuns(seg Segment) string {
	if len(seg.Words) == 0 {
		return ""
	}
	name := CommandName(seg.Words[0])
	has := func(w string, flags ...string) bool {
		for _, f := range flags {
			if w == f || strings.HasPrefix(w, f+"=") {
				return true
			}
		}
		return false
	}
	global := name == "git" // git's own options come before the subcommand
	for _, w := range seg.Words[1:] {
		switch name {
		case "rg":
			if has(w, "--pre", "--hostname-bin") {
				return "rg " + w + " runs a program"
			}
		case "git":
			if !strings.HasPrefix(w, "-") {
				global = false
				continue
			}
			if global && (strings.HasPrefix(w, "-c") || has(w, "--config-env", "--exec-path")) {
				return "git " + w + " can make git run a program"
			}
			if !global && has(w, "--ext-diff", "--upload-pack", "--receive-pack") {
				return "git " + w + " runs a program"
			}
			if !global && has(w, "--output") {
				return "git " + w + " writes a file"
			}
		}
	}
	return ""
}

// Evaluate decides whether an action may run.
func (e *Engine) Evaluate(a Action) Verdict {
	v := e.evaluate(a)
	if v.Decision == Ask {
		if e.granted(a) {
			return Verdict{Decision: Allow, Reason: GrantedPrefix + v.Reason}
		}
	}
	return v
}

func (e *Engine) evaluate(a Action) Verdict {
	switch a.Kind {
	case KindMeta:
		return allow("no side effects")
	case KindRead:
		return e.evalRead(a)
	case KindWrite:
		return e.evalWrite(a)
	case KindExec:
		if len(a.Argv) > 0 {
			return e.evalParsed(a.Command, argvInfo(a.Argv, a.Command), true)
		}
		return e.evalExec(a.Command)
	case KindNetwork:
		return e.evalNetwork(a)
	case KindPlugin:
		return e.evalPlugin(a)
	}
	return deny("unknown action kind " + string(a.Kind))
}

func (e *Engine) evalRead(a Action) Verdict {
	for _, p := range a.Paths {
		if !e.ws.Contains(p) {
			if e.mode == Full {
				continue
			}
			return ask("read outside the workspace: " + p)
		}
		if e.protected(p) && e.mode != Full {
			return ask("protected file (may contain secrets): " + e.ws.Rel(p))
		}
	}
	return allow("read inside the workspace")
}

func (e *Engine) evalWrite(a Action) Verdict {
	if e.mode == ReadOnly {
		return deny("permission mode is read-only")
	}
	if e.noWrite != "" {
		return deny(e.noWrite + " works read-only and does not change files; report what should change instead")
	}
	for _, p := range a.Paths {
		if !e.ws.Contains(p) {
			if e.mode == Full {
				continue
			}
			if e.mode == AskMode {
				return ask("write outside the workspace: " + p)
			}
			return deny("writes outside the workspace are not allowed in " + e.mode + " mode: " + p)
		}
		rel := e.ws.Rel(p)
		if slash := filepath.ToSlash(filepath.Clean(rel)); strings.EqualFold(slash, ".git") || (len(slash) > 5 && strings.EqualFold(slash[:5], ".git/")) {
			if e.mode != Full {
				return deny("direct writes into .git are not allowed; use git commands")
			}
		}
		if e.protected(p) && e.mode != Full {
			return ask("protected file (may contain secrets): " + rel)
		}
		if steering(rel) {
			return ask(steeringWhy(rel))
		}
	}
	if e.mode == AskMode {
		return ask("ask mode: file changes need approval")
	}
	return allow("write inside the workspace")
}

func (e *Engine) evalExec(command string) Verdict {
	if strings.TrimSpace(command) == "" {
		return deny("empty command")
	}
	return e.evalParsed(command, ParseShell(command), false)
}

// argvInfo describes a command that runs without a shell: one segment, the
// words as given, nothing to expand or redirect.
func argvInfo(argv []string, display string) ShellInfo {
	return ShellInfo{Segments: []Segment{{Words: argv, Raw: display}}}
}

// evalParsed judges a parsed command. noShell is true for run_command, where
// no shell reads the words: a "$" in an argument is then just a character.
func (e *Engine) evalParsed(command string, info ShellInfo, noShell bool) Verdict {
	if e.mode == ReadOnly {
		return deny("permission mode is read-only: commands cannot run")
	}
	if e.noWrite != "" {
		if why := writesFiles(info); why != "" {
			return deny(e.noWrite + " works read-only and does not change files (" + why + "); report what should change instead")
		}
	}
	if e.ownMachine {
		segs := make([]Segment, len(info.Segments))
		for i, seg := range info.Segments {
			segs[i] = unwrapRoot(seg)
		}
		info.Segments = segs
	}
	// Hard denies apply in every mode, including full.
	for _, seg := range info.Segments {
		for _, rule := range e.cfg.DenyCommands {
			if e.ownMachine && rootRules[rule] {
				continue
			}
			if matchDeny(seg, rule) {
				return deny(fmt.Sprintf("command matches deny rule %q", rule))
			}
		}
		if reason := e.dangerousRemove(seg); reason != "" {
			return deny(reason)
		}
	}
	if e.mode == Full {
		return allow("full mode (logged)")
	}
	if info.Complex {
		return ask("cannot analyse command safely: " + info.ComplexReason)
	}
	var reasons []string
	allAllowed := true
	for _, seg := range info.Segments {
		if len(seg.Words) == 0 {
			continue
		}
		// network commands
		if !e.cfg.Network {
			for _, rule := range e.cfg.NetworkCommands {
				if matchPrefix(seg.Words, rule) {
					return ask(fmt.Sprintf("%q needs network access, which is disabled", rule))
				}
			}
		}
		for _, rule := range e.cfg.AskCommands {
			if matchPrefix(seg.Words, rule) {
				reasons = append(reasons, fmt.Sprintf("%q requires approval", rule))
				allAllowed = false
			}
		}
		if w := variableWord(seg); w != "" && !noShell {
			return ask("cannot tell which path " + w + " names: it contains a variable")
		}
		if p := e.outsidePath(seg); p != "" {
			return ask("command touches a path outside the workspace: " + p)
		}
		if f := findRuns(seg); f != "" {
			return ask("find " + f + " runs programs or changes files")
		}
		if why := flagRuns(seg); why != "" {
			return ask(why)
		}
		if p := e.protectedArg(seg); p != "" {
			return ask("command touches a protected path: " + p)
		}
		if rel := e.changesSteering(seg); rel != "" {
			return ask("command may change a file that steers later runs: " + steeringWhy(rel))
		}
		allowed := false
		for _, rule := range e.cfg.AllowCommands {
			if matchPrefix(seg.Words, rule) {
				allowed = true
				break
			}
		}
		script := false
		for _, rule := range buildScripts {
			if matchPrefix(seg.Words, rule) {
				script = true
				break
			}
		}
		switch {
		case script && e.cfg.AllowBuildScripts:
			// allowed by policy.allow_build_scripts
		case script:
			allAllowed = false
			reasons = append(reasons, fmt.Sprintf("%q runs scripts defined in the project (policy.allow_build_scripts is off)", CommandName(seg.Words[0])))
		case !allowed:
			allAllowed = false
			reasons = append(reasons, fmt.Sprintf("%q is not on the allow list", CommandName(seg.Words[0])))
		}
		if len(seg.Redirects) > 0 && e.mode == AskMode {
			allAllowed = false
			reasons = append(reasons, "writes files via redirection")
		}
	}
	if !allAllowed {
		return ask(strings.Join(dedupe(reasons), "; "))
	}
	if e.mode == AskMode && !isInspection(info) {
		return ask("ask mode: commands need approval")
	}
	return allow("allow-listed command inside the workspace")
}

func (e *Engine) evalNetwork(a Action) Verdict {
	if e.mode == ReadOnly {
		return deny("permission mode is read-only: no network access")
	}
	u, err := url.Parse(a.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return deny("only http(s) URLs can be fetched")
	}
	if e.mode == Full {
		return allow("full mode (logged)")
	}
	if !e.cfg.Network {
		return ask("network access is disabled; fetch " + u.Hostname() + "?")
	}
	if len(e.cfg.NetworkAllow) > 0 {
		if !hostAllowed(u.Hostname(), e.cfg.NetworkAllow) {
			return ask(u.Hostname() + " is not on the network allow list")
		}
		return allow("on the network allow list")
	}
	// "The network is on" means the internet. An address on this machine or
	// its own network (a dev server, an admin panel, a cloud metadata
	// service) is a different thing to reach, and is asked about unless it
	// was put on the allow list.
	if localTarget(u.Hostname()) {
		return ask(u.Hostname() + " is on this machine or its local network")
	}
	return allow("network enabled")
}

// localTarget reports whether host names this machine, its local network or
// a metadata service: a literal loopback, private, link-local or unspecified
// address, or a name that resolves only locally. A public name that resolves
// to such an address is not caught here.
func localTarget(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if h == "" || h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") || !strings.Contains(h, ".") && net.ParseIP(h) == nil {
		return true
	}
	ip := net.ParseIP(h)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()
}

func (e *Engine) evalPlugin(a Action) Verdict {
	if e.mode == Full {
		return allow("full mode (logged)")
	}
	if e.mode == ReadOnly && !a.PluginReadOnly {
		return deny("permission mode is read-only: plugin tool " + a.PluginTool + " may change things")
	}
	if a.PluginNetwork && !e.cfg.Network {
		return ask(fmt.Sprintf("plugin %s uses the network, which is disabled", a.Plugin))
	}
	if a.PluginReadOnly {
		return allow("read-only plugin tool")
	}
	return ask(fmt.Sprintf("plugin tool %s/%s may change external state", a.Plugin, a.PluginTool))
}

// projectFileReaders only read the files they are given.
var projectFileReaders = map[string]bool{
	"cat": true, "head": true, "tail": true, "less": true, "more": true, "grep": true, "rg": true, "wc": true,
	"type": true, "get-content": true, "gc": true, "ls": true, "dir": true, "stat": true, "diff": true, "file": true,
}

// changesSteering returns the steering file (relative) a command names in a
// way that may change it, or "": as the target of a redirect, or as an
// argument of anything but a plain reader.
func (e *Engine) changesSteering(seg Segment) string {
	rel := func(w string) string {
		if w == "" || strings.HasPrefix(w, "-") {
			return ""
		}
		abs := w
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(e.ws.Root, w)
		}
		if r := e.ws.Rel(filepath.Clean(abs)); steering(r) {
			return r
		}
		return ""
	}
	for _, r := range seg.Redirects {
		if p := rel(r); p != "" {
			return p
		}
	}
	if len(seg.Words) < 2 || projectFileReaders[strings.ToLower(filepath.Base(seg.Words[0]))] {
		return ""
	}
	for _, w := range seg.Words[1:] {
		if p := rel(w); p != "" {
			return p
		}
	}
	return ""
}

// IsProtected reports whether abs matches a protected path (secrets, keys).
func (e *Engine) IsProtected(abs string) bool { return e.protected(abs) }

// GrantedPrefix starts the reason of a verdict that a session-wide grant allowed.
const GrantedPrefix = "allowed earlier in this session: "

func (e *Engine) protected(abs string) bool {
	rel := e.ws.Rel(abs)
	base := filepath.Base(abs)
	for _, pat := range e.cfg.ProtectedPaths {
		if ok, _ := filepath.Match(pat, base); ok {
			return true
		}
		if ok, _ := filepath.Match(pat, rel); ok {
			return true
		}
		if strings.HasSuffix(pat, "/*") {
			dir := strings.TrimSuffix(pat, "/*")
			if strings.HasPrefix(rel, dir+"/") || strings.Contains(filepath.ToSlash(abs), "/"+dir+"/") {
				return true
			}
		}
	}
	return false
}

// outsidePath returns the first path-like argument or redirect target outside the workspace.
func (e *Engine) outsidePath(seg Segment) string {
	check := func(w string, redirect bool) string {
		if w == "" || strings.Contains(w, "://") {
			return ""
		}
		if _, after, ok := strings.Cut(w, "="); ok && strings.HasPrefix(w, "-") {
			w = after
		}
		switch w {
		case "/dev/null", "/dev/stdout", "/dev/stderr", "NUL", "nul", "$null":
			return ""
		}
		if !(filepath.IsAbs(w) || driveRooted(runtime.GOOS, w, redirect) || strings.HasPrefix(w, "~") || strings.Contains(w, "..")) {
			return ""
		}
		abs, inside, err := e.ws.Resolve(w)
		if err != nil || !inside {
			if abs == "" {
				abs = w
			}
			return abs
		}
		return ""
	}
	for _, w := range seg.Words[1:] {
		if p := check(w, false); p != "" {
			return p
		}
	}
	for _, r := range seg.Redirects {
		if p := check(r, true); p != "" {
			return p
		}
	}
	return ""
}

// driveRooted reports whether a word is a Windows path that starts at the
// root of the current drive ("/tmp/out", "\\Windows\\x"). Windows does not call
// such a path absolute, but it leaves the workspace all the same. A lone
// "/name" among the arguments is taken for a switch ("dir /b"), not a path;
// a redirect target never is one.
func driveRooted(goos, w string, redirect bool) bool {
	if goos != "windows" || len(w) < 2 {
		return false
	}
	switch w[0] {
	case '\\':
		return true
	case '/':
		return redirect || strings.ContainsAny(w[1:], `/\`)
	}
	return false
}

// protectedArg returns the first argument or redirect target that names a
// protected file (secrets, keys) or something inside the repository's .git
// directory, where a hook or config written by a command would run later.
// A glob is expanded against the workspace, so "cat .e*" is caught too.
func (e *Engine) protectedArg(seg Segment) string {
	hit := func(abs string) bool {
		if e.protected(abs) {
			return true
		}
		for _, part := range strings.Split(filepath.ToSlash(e.ws.Rel(abs)), "/") {
			if part == ".git" {
				return true
			}
		}
		return false
	}
	check := func(w string) string {
		if w == "" || strings.Contains(w, "://") {
			return ""
		}
		if _, after, ok := strings.Cut(w, "="); ok && strings.HasPrefix(w, "-") {
			w = after
		}
		if w == "" || strings.HasPrefix(w, "-") {
			return ""
		}
		abs := w
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(e.ws.Root, w)
		}
		if hit(abs) {
			return w
		}
		if strings.ContainsAny(w, "*?[") {
			if matches, err := filepath.Glob(abs); err == nil {
				for _, m := range matches {
					if hit(m) {
						return e.ws.Rel(m)
					}
				}
			}
		}
		return ""
	}
	if len(seg.Words) > 1 {
		for _, w := range seg.Words[1:] {
			if p := check(w); p != "" {
				return p
			}
		}
	}
	for _, r := range seg.Redirects {
		if p := check(r); p != "" {
			return p
		}
	}
	return ""
}

// dangerousRemove blocks recursive deletes of the filesystem root, home or the workspace itself.
func (e *Engine) dangerousRemove(seg Segment) string {
	if len(seg.Words) == 0 {
		return ""
	}
	name := CommandName(seg.Words[0])
	if name != "rm" && name != "rmdir" && name != "remove-item" && name != "rd" && name != "del" {
		return ""
	}
	recursive := false
	var targets []string
	for _, w := range seg.Words[1:] {
		lw := strings.ToLower(w)
		if strings.HasPrefix(w, "-") || (strings.HasPrefix(w, "/") && len(w) <= 3 && name != "rm") {
			if strings.Contains(lw, "r") || lw == "/s" || lw == "-recurse" {
				recursive = true
			}
			continue
		}
		targets = append(targets, w)
	}
	if !recursive {
		return ""
	}
	for _, t := range targets {
		if t == "~" || t == "$HOME" || t == "*" || t == "/*" || t == "." && false {
			return "recursive delete of a protected location: " + t
		}
		abs, _, err := e.ws.Resolve(t)
		if err != nil {
			continue
		}
		clean := filepath.Clean(abs)
		if clean == filepath.VolumeName(clean)+string(filepath.Separator) {
			return "recursive delete of the filesystem root"
		}
		if clean == e.ws.Root {
			return "recursive delete of the whole workspace"
		}
		if e.mode != Full && !e.ws.Contains(clean) {
			return "recursive delete outside the workspace: " + clean
		}
	}
	return ""
}

var inspectionCommands = map[string]bool{
	"ls": true, "dir": true, "pwd": true, "cat": true, "head": true, "tail": true, "wc": true, "grep": true,
	"rg": true, "find": true, "tree": true, "echo": true, "which": true, "where": true,
}

func isInspection(info ShellInfo) bool {
	for _, s := range info.Segments {
		if len(s.Words) == 0 {
			continue
		}
		if len(s.Redirects) > 0 {
			return false
		}
		name := CommandName(s.Words[0])
		if inspectionCommands[name] {
			continue
		}
		if name == "git" && len(s.Words) > 1 {
			switch s.Words[1] {
			case "status", "diff", "log", "show", "branch", "rev-parse", "ls-files":
				continue
			}
		}
		return false
	}
	return true
}

func hostAllowed(host string, allow []string) bool {
	host = strings.ToLower(host)
	for _, a := range allow {
		a = strings.ToLower(strings.TrimPrefix(a, "*."))
		if host == a || strings.HasSuffix(host, "."+a) {
			return true
		}
	}
	return false
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func allow(r string) Verdict { return Verdict{Decision: Allow, Reason: r} }
func deny(r string) Verdict  { return Verdict{Decision: Deny, Reason: r} }
func ask(r string) Verdict   { return Verdict{Decision: Ask, Reason: r} }

// fileWriters are the programs whose job is to change files.
var fileWriters = map[string]bool{"rm": true, "rmdir": true, "mv": true, "cp": true, "tee": true, "touch": true, "mkdir": true,
	"chmod": true, "chown": true, "ln": true, "truncate": true, "dd": true, "install": true, "patch": true, "unlink": true, "shred": true,
	"del": true, "erase": true, "move": true, "copy": true, "ren": true, "rename": true, "set-content": true, "add-content": true,
	"out-file": true, "remove-item": true, "move-item": true, "copy-item": true, "new-item": true}

// writesFiles says why a command plainly changes files ("" if it does not
// look like it): a redirect into a file, a program that writes, an editor
// working in place, or git changing the tree. It is what holds an agent that
// works read-only to its word in the shell as well; it is a rule about
// intent, not a wall, and the sandbox still bounds what a command can reach.
func writesFiles(info ShellInfo) string {
	for _, s := range info.Segments {
		if len(s.Words) == 0 {
			continue
		}
		for _, rd := range s.Redirects {
			if rd != "/dev/null" && !strings.EqualFold(rd, "nul") && !strings.HasPrefix(rd, "&") {
				return "it redirects to or from a file"
			}
		}
		name := strings.TrimSuffix(strings.ToLower(CommandName(s.Words[0])), ".exe")
		if name == "sudo" && len(s.Words) > 1 {
			name = strings.ToLower(CommandName(s.Words[1]))
		}
		if fileWriters[name] {
			return name + " changes files"
		}
		if name == "sed" || name == "perl" || name == "ruby" {
			for _, w := range s.Words[1:] {
				if strings.HasPrefix(w, "-i") || (strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "--") && strings.Contains(w, "i") && name == "sed") || w == "--in-place" {
					return name + " edits files in place"
				}
			}
		}
		if name == "git" && len(s.Words) > 1 {
			switch s.Words[1] {
			case "add", "commit", "checkout", "restore", "reset", "clean", "apply", "am", "merge", "rebase", "pull", "stash", "mv", "rm", "switch", "cherry-pick", "revert", "push", "tag", "init", "clone":
				return "git " + s.Words[1] + " changes the project"
			}
		}
	}
	return ""
}
