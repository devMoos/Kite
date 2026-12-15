package sandbox

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// The policy gate decides whether a command may run. OS isolation decides
// what a command that runs can reach, whatever its text says: it is the layer
// that still holds when the gate misreads a command line.
const (
	IsolationAuto     = "auto"     // the best the platform offers, or less with a warning
	IsolationNone     = "none"     // no OS isolation
	IsolationBwrap    = "bwrap"    // Linux: bubblewrap
	IsolationLandlock = "landlock" // Linux: Landlock, where bubblewrap cannot start
	IsolationSeatbelt = "seatbelt" // macOS: sandbox-exec
	IsolationJob      = "job"      // Windows: job object
	IsolationStrict   = "strict"   // Windows: job object and a low-integrity token (what auto uses)
)

// Isolations are the values sandbox.isolation accepts. The default in the
// configuration is auto.
var Isolations = []string{IsolationAuto, IsolationNone, IsolationBwrap, IsolationLandlock, IsolationSeatbelt, IsolationJob, IsolationStrict, IsolationContainer}

// IsolationPlan is what a configured isolation turns into on this machine.
type IsolationPlan struct {
	Asked  string `json:"asked"`
	Mode   string `json:"mode"`   // what is used: none, bwrap, landlock, seatbelt, job, strict
	Detail string `json:"detail"` // one line for a person
	// Degraded: isolation was wanted (auto) and is not available here.
	Degraded bool `json:"degraded"`
}

// ConfinesWrites reports whether commands under this plan cannot write
// outside the workspace, temp and build caches.
func (p IsolationPlan) ConfinesWrites() bool {
	return p.EnforcesReadOnly() || p.Mode == IsolationLandlock || p.Mode == IsolationStrict || p.Mode == IsolationContainer
}

// EnforcesReadOnly reports whether the paths a run forbids writing are
// read-only for commands, so that a forbidden write fails in the command.
func (p IsolationPlan) EnforcesReadOnly() bool {
	return p.Mode == IsolationBwrap || p.Mode == IsolationSeatbelt
}

// HidesProtected reports whether commands cannot read the workspace's
// protected files (the credential places outside it are hidden under every
// mode that confines writes, except strict).
func (p IsolationPlan) HidesProtected() bool {
	return p.Mode == IsolationBwrap || p.Mode == IsolationSeatbelt
}

var (
	probeMu    sync.Mutex
	probeCache = map[string]error{}
)

// ResolveIsolation says which isolation commands will really run under.
// "auto" never fails: where nothing is available it resolves to none and says
// so. A mode asked for by name that cannot work is an error.
func ResolveIsolation(asked string) (IsolationPlan, error) {
	if asked == "" {
		// an executor built without a setting (tests, the eval grader) is not
		// isolated; the configuration's own default is auto
		asked = IsolationNone
	}
	plan := IsolationPlan{Asked: asked}
	native := map[string]string{"linux": IsolationBwrap, "darwin": IsolationSeatbelt, "windows": IsolationStrict}[runtime.GOOS]
	switch asked {
	case IsolationNone:
		plan.Mode, plan.Detail = IsolationNone, "off: commands can reach whatever your user can"
		return plan, nil
	case IsolationAuto:
		if native == "" {
			plan.Mode, plan.Degraded, plan.Detail = IsolationNone, true, "no OS isolation is implemented for "+runtime.GOOS
			return plan, nil
		}
		if err := probe(native); err != nil {
			why := native + " is not usable here: " + err.Error()
			if native == IsolationStrict && probe(IsolationJob) == nil {
				// a low-integrity token cannot be made here: contain processes at least
				plan.Mode, plan.Degraded = IsolationJob, true
				plan.Detail = "files are not restricted (" + err.Error() + "); every process a command starts is still contained and ends with it"
				return plan, nil
			}
			if native != IsolationBwrap || probe(IsolationLandlock) != nil {
				plan.Mode, plan.Degraded, plan.Detail = IsolationNone, true, why
				return plan, nil
			}
			// bubblewrap cannot start (not installed, or user namespaces are
			// off): Landlock needs neither
			plan.Mode, plan.Detail = IsolationLandlock, landlockDetail()+". "+why+bwrapHint(err)
			return plan, nil
		}
		plan.Mode = native
	case IsolationContainer:
		if err := probe(asked); err != nil {
			return plan, fmt.Errorf("sandbox.isolation=%s: %w", asked, err)
		}
		plan.Mode = asked
	default:
		want := map[string]string{IsolationBwrap: "linux", IsolationLandlock: "linux", IsolationSeatbelt: "darwin", IsolationJob: "windows", IsolationStrict: "windows"}[asked]
		if want == "" {
			return plan, fmt.Errorf("sandbox.isolation %q is not one of %s", asked, strings.Join(Isolations, ", "))
		}
		if want != runtime.GOOS {
			return plan, fmt.Errorf("sandbox.isolation=%s only works on %s", asked, want)
		}
		if err := probe(asked); err != nil {
			return plan, fmt.Errorf("sandbox.isolation=%s: %w", asked, err)
		}
		plan.Mode = asked
	}
	plan.Detail = map[string]string{
		IsolationBwrap:     "bubblewrap: the filesystem is read-only outside the workspace and build caches; ~/.ssh, cloud credentials and Kite's own data are hidden",
		IsolationLandlock:  landlockDetail(),
		IsolationSeatbelt:  "sandbox-exec: writes only inside the workspace, temp and build caches; ~/.ssh, cloud credentials and Kite's own data cannot be read",
		IsolationJob:       "job object: every process a command starts is contained and ends with it; files are not restricted (use strict for that)",
		IsolationContainer: "a machine of its own for every session: a container that sees the workspace and nothing else of this computer; commands may use sudo inside it",
		IsolationStrict:    "job object and low-integrity token: commands write only inside the workspace, their temp directory and build caches; ~/.ssh, cloud credentials and Kite's own data are labelled unreadable for them",
	}[plan.Mode]
	return plan, nil
}

// probe checks once that a mode works on this machine.
func probe(mode string) error {
	probeMu.Lock()
	defer probeMu.Unlock()
	if err, ok := probeCache[mode]; ok {
		return err
	}
	var err error
	switch mode {
	case IsolationBwrap:
		var bw string
		if bw, err = exec.LookPath("bwrap"); err != nil {
			err = errors.New("bubblewrap (bwrap) is not installed")
		} else if out, runErr := exec.Command(bw, "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "true").CombinedOutput(); runErr != nil {
			// installed but unusable: user namespaces are switched off, or we are inside a container
			err = fmt.Errorf("bwrap cannot start a sandbox (%s)", strings.TrimSpace(firstLine(string(out))))
		}
	case IsolationLandlock:
		err = landlockProbe()
	case IsolationStrict:
		err = strictProbe()
	case IsolationContainer:
		err = containerProbe()
	case IsolationSeatbelt:
		if _, err = os.Stat("/usr/bin/sandbox-exec"); err != nil {
			err = errors.New("/usr/bin/sandbox-exec is missing")
		}
	}
	probeCache[mode] = err
	return err
}

// bwrapHint says how bubblewrap is made usable where the system refuses it.
func bwrapHint(err error) string {
	if err == nil || !strings.Contains(err.Error(), "cannot start") {
		return ""
	}
	if b, rerr := os.ReadFile("/proc/sys/kernel/apparmor_restrict_unprivileged_userns"); rerr == nil && strings.TrimSpace(string(b)) == "1" {
		return ". AppArmor restricts user namespaces on this system; an administrator can allow them for bubblewrap with an AppArmor profile for /usr/bin/bwrap that contains \"userns,\", " +
			"or for everything with: sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0"
	}
	return ""
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// secretPlaces are files and directories under the home directory that hold
// credentials. Commands have no business reading them.
var secretPlaces = []string{
	".ssh", ".aws", ".gnupg", ".kube", ".docker", ".azure", ".config/gcloud", ".config/gh", ".kite",
	".netrc", ".npmrc", ".pypirc", ".git-credentials", ".cargo/credentials.toml", ".cargo/credentials",
}

// cachePlaces are build caches under the home directory that tools must be
// able to write, or nothing compiles.
var cachePlaces = []string{".cache", "go/pkg", ".npm", ".cargo/registry", ".cargo/git", ".gradle", ".m2", ".local/share/pnpm", "Library/Caches",
	"AppData/Local/go-build", "AppData/Local/npm-cache", "AppData/Roaming/npm-cache", "AppData/Local/pip/Cache", "AppData/Local/Yarn/Cache", "AppData/Local/pnpm",
	// uv keeps the tools uvx runs outside ~/.cache
	".local/share/uv", "AppData/Local/uv", "AppData/Roaming/uv"}

// hidden returns the credential places that exist, plus the executor's own.
func (e *Executor) hidden() (dirs, files []string) {
	seen := map[string]bool{}
	add := func(p string) {
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		// The workspace root is a resolved path; compare like with like, or a
		// home reached through a symlink or a Windows short name slips past.
		forms := []string{p}
		if real, err := resolveExisting(p); err == nil && real != p {
			forms = append(forms, real)
		}
		for _, f := range forms {
			if under(e.Workspace.Root, f) {
				return // never hide the workspace itself or a parent of it
			}
		}
		st, err := os.Stat(p)
		if err != nil {
			return
		}
		for _, f := range forms {
			if st.IsDir() {
				dirs = append(dirs, f)
			} else {
				files = append(files, f)
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		for _, s := range secretPlaces {
			add(filepath.Join(home, filepath.FromSlash(s)))
		}
	}
	for _, h := range e.Hidden {
		add(expandHome(h))
	}
	return dirs, files
}

// readOnly returns the existing workspace paths commands must not change.
func (e *Executor) readOnly() []string {
	var out []string
	for _, p := range e.ReadOnly {
		if _, err := os.Lstat(p); err == nil && e.Workspace.Contains(p) && p != e.Workspace.Root {
			out = append(out, p)
		}
	}
	return out
}

// under reports whether path is dir or lies below it.
func under(path, dir string) bool {
	sep := string(filepath.Separator)
	a, b := path+sep, dir+sep
	if runtime.GOOS == "windows" {
		return strings.HasPrefix(strings.ToLower(a), strings.ToLower(b))
	}
	return strings.HasPrefix(a, b)
}

// writable returns the directories outside the workspace a command may write:
// existing build caches and the configured extras.
func (e *Executor) writable() []string {
	var out []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		for _, c := range cachePlaces {
			p := filepath.Join(home, filepath.FromSlash(c))
			if st, err := os.Stat(p); err == nil && st.IsDir() {
				out = append(out, p)
			}
		}
	}
	for _, w := range e.Writable {
		w = expandHome(w)
		if err := os.MkdirAll(w, 0o755); err == nil {
			out = append(out, w)
		}
	}
	return out
}

// plan resolves the executor's isolation once.
func (e *Executor) plan() (IsolationPlan, error) {
	e.planOnce.Do(func() {
		e.planned, e.planErr = ResolveIsolation(e.Isolation)
		e.planned, e.planErr = platformPrepare(e, e.planned, e.planErr)
	})
	return e.planned, e.planErr
}

// Plan reports the isolation this executor runs commands under.
func (e *Executor) Plan() (IsolationPlan, error) { return e.plan() }

// build turns an argv into a command that runs under the executor's
// isolation. started must be called once the command has been started.
//
// env is what the caller will add to the command's environment: a machine
// has to be told which variables to pass in.
func (e *Executor) build(argv []string, env ...string) (cmd *exec.Cmd, started func(*exec.Cmd) error, err error) {
	plan, err := e.plan()
	if err != nil {
		return nil, nil, err
	}
	switch plan.Mode {
	case IsolationContainer:
		name, err := e.ensureBox()
		if err != nil {
			return nil, nil, err
		}
		argv = e.boxArgs(name, argv, append(append([]string{}, e.ExtraEnv...), env...))
	case IsolationBwrap:
		if argv, err = e.bwrapArgs(argv); err != nil {
			return nil, nil, err
		}
	case IsolationLandlock:
		if argv, err = e.landlockWrap(argv); err != nil {
			return nil, nil, err
		}
	case IsolationSeatbelt:
		argv = append([]string{"/usr/bin/sandbox-exec", "-p", e.seatbeltProfile()}, argv...)
	}
	cmd = exec.Command(argv[0], argv[1:]...)
	cmd.Dir = e.Workspace.Root
	cmd.Env = append(ScrubEnv(os.Environ()), e.ExtraEnv...)
	cmd.Stdin = nil
	setProcessGroup(cmd)
	started, err = platformIsolate(cmd, plan.Mode, e)
	if err != nil {
		return nil, nil, err
	}
	return cmd, started, nil
}

func (e *Executor) bwrapArgs(argv []string) ([]string, error) {
	bw, err := exec.LookPath("bwrap")
	if err != nil {
		return nil, errors.New("sandbox.isolation=bwrap but bubblewrap (bwrap) is not installed")
	}
	out := []string{bw,
		"--ro-bind", "/", "/",
		"--dev", "/dev",
		"--proc", "/proc",
		"--tmpfs", "/tmp",
	}
	// build caches stay writable, or nothing compiles
	for _, w := range e.writable() {
		out = append(out, "--bind", w, w)
	}
	// credentials are replaced by empty mounts: the read-only bind of / above
	// would otherwise leave every key in the home directory readable
	dirs, files := e.hidden()
	hide := func(inside bool) {
		for _, d := range dirs {
			if e.Workspace.Contains(d) == inside {
				out = append(out, "--tmpfs", d)
			}
		}
		for _, f := range files {
			if e.Workspace.Contains(f) == inside {
				out = append(out, "--ro-bind", "/dev/null", f)
			}
		}
	}
	hide(false)
	// the workspace is mounted after them, so it wins over anything above it;
	// what is hidden inside it comes after
	if e.WorkspaceReadOnly {
		out = append(out, "--ro-bind", e.Workspace.Root, e.Workspace.Root)
	} else {
		out = append(out, "--bind", e.Workspace.Root, e.Workspace.Root)
	}
	hide(true)
	for _, p := range e.readOnly() {
		out = append(out, "--ro-bind", p, p)
	}
	out = append(out, "--die-with-parent", "--new-session", "--chdir", e.Workspace.Root)
	if !e.AllowNetwork {
		out = append(out, "--unshare-net")
	}
	return append(out, argv...), nil
}

// seatbeltProfile is the sandbox-exec profile for macOS. Later rules win.
func (e *Executor) seatbeltProfile() string {
	q := func(p string) string {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			p = real
		}
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(p) + `"`
	}
	var sb strings.Builder
	sb.WriteString("(version 1)\n(allow default)\n(deny file-write*)\n")
	sb.WriteString("(allow file-write* (subpath \"/private/tmp\") (subpath \"/private/var/folders\") (subpath \"/dev\"))\n")
	if !e.WorkspaceReadOnly {
		sb.WriteString("(allow file-write* (subpath " + q(e.Workspace.Root) + "))\n")
	}
	for _, w := range e.writable() {
		sb.WriteString("(allow file-write* (subpath " + q(w) + "))\n")
	}
	dirs, files := e.hidden()
	said := map[string]bool{} // a path and its resolved form name one place
	for _, d := range dirs {
		if rule := "(deny file-read* file-write* (subpath " + q(d) + "))\n"; !said[rule] {
			said[rule] = true
			sb.WriteString(rule)
		}
	}
	for _, f := range files {
		if rule := "(deny file-read* file-write* (literal " + q(f) + "))\n"; !said[rule] {
			said[rule] = true
			sb.WriteString(rule)
		}
	}
	for _, p := range e.readOnly() {
		kind := "literal"
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			kind = "subpath"
		}
		sb.WriteString("(deny file-write* (" + kind + " " + q(p) + "))\n")
	}
	if e.GuardReadOnly {
		// a guarded place that does not exist yet must not be created
		// either, so these rules are written whether it exists or not
		for _, p := range e.ReadOnly {
			rel, err := filepath.Rel(e.Workspace.Root, p)
			if err != nil || rel == "." || !e.Workspace.Contains(p) {
				continue
			}
			root := strings.TrimSuffix(strings.TrimPrefix(q(e.Workspace.Root), `"`), `"`)
			sb.WriteString("(deny file-write* (subpath \"" + root + "/" + filepath.ToSlash(rel) + "\"))\n")
		}
	}
	if !e.AllowNetwork {
		sb.WriteString("(deny network*)\n(allow network* (local unix))\n")
	}
	return sb.String()
}

// Command builds a long-running process (an MCP server) under the executor's
// isolation, with the given environment. Unlike Run, the caller owns its
// pipes and its lifetime. started must be called once the process has been
// started.
func (e *Executor) Command(argv, env []string) (cmd *exec.Cmd, started func(*exec.Cmd) error, err error) {
	// what the caller set beyond this process's own environment goes into a machine
	own := map[string]bool{}
	for _, kv := range os.Environ() {
		own[kv] = true
	}
	var added []string
	for _, kv := range env {
		if !own[kv] {
			added = append(added, kv)
		}
	}
	cmd, started, err = e.build(argv, added...)
	if err != nil {
		return nil, nil, err
	}
	cmd.Env = env
	return cmd, started, nil
}

// RestrictsNetwork reports whether a mode keeps a process off the network
// when it was not allowed one, on this machine.
func RestrictsNetwork(mode string) bool {
	switch mode {
	case IsolationBwrap, IsolationSeatbelt, IsolationContainer:
		return true
	case IsolationLandlock:
		return restrictsNetwork(mode)
	}
	return false
}
