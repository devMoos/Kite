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
	IsolationAuto     = "auto"     // the best the platform offers, or none with a warning
	IsolationNone     = "none"     // no OS isolation
	IsolationBwrap    = "bwrap"    // Linux: bubblewrap
	IsolationSeatbelt = "seatbelt" // macOS: sandbox-exec
	IsolationJob      = "job"      // Windows: job object
	IsolationStrict   = "strict"   // Windows: job object and a low-integrity token
)

// Isolations are the values sandbox.isolation accepts. The default in the
// configuration is auto.
var Isolations = []string{IsolationAuto, IsolationNone, IsolationBwrap, IsolationSeatbelt, IsolationJob, IsolationStrict}

// IsolationPlan is what a configured isolation turns into on this machine.
type IsolationPlan struct {
	Asked  string `json:"asked"`
	Mode   string `json:"mode"`   // what is used: none, bwrap, seatbelt, job, strict
	Detail string `json:"detail"` // one line for a person
	// Degraded: isolation was wanted (auto) and is not available here.
	Degraded bool `json:"degraded"`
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
	native := map[string]string{"linux": IsolationBwrap, "darwin": IsolationSeatbelt, "windows": IsolationJob}[runtime.GOOS]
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
			plan.Mode, plan.Degraded, plan.Detail = IsolationNone, true, native+" is not usable here: "+err.Error()
			return plan, nil
		}
		plan.Mode = native
	default:
		want := map[string]string{IsolationBwrap: "linux", IsolationSeatbelt: "darwin", IsolationJob: "windows", IsolationStrict: "windows"}[asked]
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
		IsolationBwrap:    "bubblewrap: the filesystem is read-only outside the workspace and build caches; ~/.ssh, cloud credentials and Kite's own data are hidden",
		IsolationSeatbelt: "sandbox-exec: writes only inside the workspace, temp and build caches; ~/.ssh, cloud credentials and Kite's own data cannot be read",
		IsolationJob:      "job object: every process a command starts is contained and ends with it; files are not restricted (use strict for that)",
		IsolationStrict:   "job object and low-integrity token: commands cannot write outside the workspace and temp",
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
	case IsolationSeatbelt:
		if _, err = os.Stat("/usr/bin/sandbox-exec"); err != nil {
			err = errors.New("/usr/bin/sandbox-exec is missing")
		}
	}
	probeCache[mode] = err
	return err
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
var cachePlaces = []string{".cache", "go/pkg", ".npm", ".cargo/registry", ".cargo/git", ".gradle", ".m2", ".local/share/pnpm", "Library/Caches"}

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
			if e.Workspace.Contains(f) || under(e.Workspace.Root, f) {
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
	e.planOnce.Do(func() { e.planned, e.planErr = ResolveIsolation(e.Isolation) })
	return e.planned, e.planErr
}

// Plan reports the isolation this executor runs commands under.
func (e *Executor) Plan() (IsolationPlan, error) { return e.plan() }

// build turns an argv into a command that runs under the executor's
// isolation. started must be called once the command has been started.
func (e *Executor) build(argv []string) (cmd *exec.Cmd, started func(*exec.Cmd) error, err error) {
	plan, err := e.plan()
	if err != nil {
		return nil, nil, err
	}
	switch plan.Mode {
	case IsolationBwrap:
		if argv, err = e.bwrapArgs(argv); err != nil {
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
	for _, d := range dirs {
		out = append(out, "--tmpfs", d)
	}
	for _, f := range files {
		out = append(out, "--ro-bind", "/dev/null", f)
	}
	// the workspace is mounted last, so it wins over anything above it
	out = append(out, "--bind", e.Workspace.Root, e.Workspace.Root)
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
	sb.WriteString("(allow file-write* (subpath " + q(e.Workspace.Root) + ") (subpath \"/private/tmp\") (subpath \"/private/var/folders\") (subpath \"/dev\"))\n")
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
	if !e.AllowNetwork {
		sb.WriteString("(deny network*)\n(allow network* (local unix))\n")
	}
	return sb.String()
}
