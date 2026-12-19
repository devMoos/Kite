package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Executor runs shell commands inside a workspace.
type Executor struct {
	Workspace *Workspace
	// Timeout is the default per-command timeout.
	Timeout time.Duration
	// MaxOutput caps captured output (head and tail are kept).
	MaxOutput int
	// Isolation is one of Isolations ("" means auto).
	Isolation string
	// Writable are extra directories commands may write under isolation.
	Writable []string
	// Hidden are extra files and directories commands must not read under
	// isolation (Kite's own data directory when it is not ~/.kite).
	Hidden []string
	// ReadOnly are files and directories inside the workspace that commands
	// may read but not change under isolation (paths a no_write invariant
	// names). Without isolation the agent undoes such a change afterwards.
	ReadOnly []string
	// WorkspaceReadOnly makes the whole workspace read-only under isolation
	// (an app without the write permission).
	WorkspaceReadOnly bool
	// GuardReadOnly makes ReadOnly hold under Landlock too, which cannot take
	// a right away below a tree it allows: a directory with a ReadOnly path
	// inside it is not made writable as a whole, its other entries are. The
	// price is that nothing new can be created in such a directory (for
	// .git, that is the top of the workspace). Under sandbox-exec it also
	// keeps a ReadOnly path that does not exist yet from being created.
	GuardReadOnly bool
	// AllowNetwork controls whether isolated commands have a network.
	AllowNetwork bool
	// netSynced is set once the machine of this executor is known to be on
	// the network AllowNetwork asks for.
	netSynced bool
	// Box names the machine commands run in under container isolation (a
	// session ID). Empty: one machine per workspace.
	Box string
	// BoxImage, BoxMemory and BoxCPUs are the image the machine is made
	// from and its limits (as docker run takes them; empty: no limit).
	BoxImage, BoxMemory, BoxCPUs string
	// BoxUserNS is passed to docker run --userns (sandbox.container.userns).
	BoxUserNS string
	// BoxNoSudo makes the machine with no-new-privileges, which takes sudo
	// away from the agent (sandbox.container.no_sudo).
	BoxNoSudo bool

	planOnce sync.Once
	planned  IsolationPlan
	planErr  error
	// ExtraEnv is added to the environment of the next commands (KEY=value).
	// The agent uses it to hand a vault secret to one command.
	ExtraEnv []string
	// Redactor hides secret values in captured output. It runs here, on the
	// whole capture, because output is cut to MaxOutput in this package and
	// a secret cut in half can no longer be recognised afterwards.
	Redactor OutputRedactor
}

// OutputRedactor hides secrets in command output.
type OutputRedactor interface {
	Redact(s string) string
	// TrimPartial removes the remains of a secret on either side of a cut.
	TrimPartial(head, tail string) (string, string)
}

// Result of a command.
type Result struct {
	Output   string
	ExitCode int
	TimedOut bool
	Duration time.Duration
	Shell    string
}

// Shell returns the shell program and argument prefix used on this OS.
func Shell() (string, []string) {
	if runtime.GOOS == "windows" {
		if p, err := exec.LookPath("pwsh.exe"); err == nil {
			return p, []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command"}
		}
		if p, err := exec.LookPath("powershell.exe"); err == nil {
			return p, []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command"}
		}
		return "cmd.exe", []string{"/C"}
	}
	if p, err := exec.LookPath("bash"); err == nil {
		return p, []string{"-c"}
	}
	return "/bin/sh", []string{"-c"}
}

// shellScript is the text handed to the shell. PowerShell reports 1 for any
// failed program, whatever the program returned; the added line passes the
// real exit code on, so "make test" failing with 2 is seen as 2.
func shellScript(shell, command string) string {
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(shell, `\`, "/")))
	switch strings.TrimSuffix(base, ".exe") {
	case "pwsh", "powershell":
		return command + "\nif (-not $? -and $LASTEXITCODE) { exit $LASTEXITCODE }"
	}
	return command
}

// EnvRef is how the shell Kite runs commands in reads the environment
// variable name: ${NAME} in a POSIX shell, $env:NAME in PowerShell, %NAME%
// in cmd.exe.
func EnvRef(name string) string {
	shell, _ := Shell()
	return envRefFor(shell, name)
}

func envRefFor(shell, name string) string {
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(shell, `\`, "/")))
	switch strings.TrimSuffix(base, ".exe") {
	case "pwsh", "powershell":
		return "$env:" + name
	case "cmd":
		return "%" + name + "%"
	}
	return "${" + name + "}"
}

// Run executes command with the workspace as working directory.
func (e *Executor) Run(ctx context.Context, command string, timeout time.Duration) (*Result, error) {
	if timeout <= 0 {
		timeout = e.Timeout
	}
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	shell, args := Shell()
	return e.run(ctx, append(append([]string{shell}, args...), shellScript(shell, command)), timeout, filepath.Base(shell))
}

// RunArgv executes a program with its arguments, without a shell: no
// expansion, no redirection, no second command. It runs under the same
// isolation, environment scrubbing and limits as Run.
//
// env is added to the command's environment for this call only (KEY=value).
func (e *Executor) RunArgv(ctx context.Context, argv []string, timeout time.Duration, env ...string) (*Result, error) {
	if len(argv) == 0 || argv[0] == "" {
		return nil, errors.New("no program to run")
	}
	if timeout <= 0 {
		timeout = e.Timeout
	}
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return e.run(ctx, argv, timeout, "", env...)
}

func (e *Executor) run(ctx context.Context, argv []string, timeout time.Duration, shellName string, env ...string) (*Result, error) {
	cmd, started, err := e.build(argv, env...)
	if err != nil {
		return nil, err
	}
	cmd.Env = append(cmd.Env, env...)
	buf := &capBuffer{max: e.MaxOutput}
	cmd.Stdout = buf
	cmd.Stderr = buf

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start command: %w", err)
	}
	if err := started(cmd); err != nil {
		killTree(cmd)
		_ = cmd.Wait()
		return nil, fmt.Errorf("isolate command: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var waitErr error
	timedOut := false
	select {
	case waitErr = <-done:
	case <-ctx.Done():
		killTree(cmd)
		waitErr = <-done
		timedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
		if !timedOut {
			return nil, ctx.Err()
		}
	}
	res := &Result{Output: buf.output(e.Redactor), Duration: time.Since(start), TimedOut: timedOut, Shell: shellName}
	if waitErr != nil {
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			res.ExitCode = ee.ExitCode()
		} else if !timedOut {
			return nil, waitErr
		}
	}
	if timedOut {
		res.ExitCode = -1
		res.Output += fmt.Sprintf("\n[kite] command timed out after %s and was killed", timeout)
	}
	return res, nil
}

// secretEnv matches environment variables that must not reach agent commands.
var secretEnvMarkers = []string{"KEY", "TOKEN", "SECRET", "PASSWORD", "PASSWD", "CREDENTIAL", "PRIVATE", "SESSION", "COOKIE", "AUTH"}

var safeEnv = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "USERNAME": true, "LANG": true, "LC_ALL": true, "TERM": true,
	"SHELL": true, "TMPDIR": true, "TEMP": true, "TMP": true, "SYSTEMROOT": true, "SystemRoot": true,
	"COMSPEC": true, "PATHEXT": true, "WINDIR": true, "USERPROFILE": true, "APPDATA": true, "LOCALAPPDATA": true,
	"PROGRAMFILES": true, "PROGRAMDATA": true, "GOPATH": true, "GOROOT": true, "GOCACHE": true, "GOMODCACHE": true,
	"GOFLAGS": true, "GOPROXY": true, "NODE_ENV": true, "VIRTUAL_ENV": true, "PYTHONPATH": true, "CARGO_HOME": true,
	"RUSTUP_HOME": true, "JAVA_HOME": true, "XDG_CACHE_HOME": true, "XDG_CONFIG_HOME": true, "CI": true,
	"HTTP_PROXY": true, "HTTPS_PROXY": true, "NO_PROXY": true, "http_proxy": true, "https_proxy": true, "no_proxy": true,
	"SSL_CERT_FILE": true, "NODE_EXTRA_CA_CERTS": true, "REQUESTS_CA_BUNDLE": true,
}

// ScrubEnv drops environment variables that look like credentials.
func ScrubEnv(env []string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if safeEnv[name] {
			out = append(out, kv)
			continue
		}
		upper := strings.ToUpper(name)
		secret := strings.HasPrefix(upper, "KITE_") || strings.HasPrefix(upper, "AWS_") || strings.HasPrefix(upper, "AZURE_") || strings.HasPrefix(upper, "GCP_") || strings.HasPrefix(upper, "GOOGLE_") ||
			// git's injected config comes as COUNT/KEY_n/VALUE_n; the values can carry
			// credentials and half the set makes git fail, so the whole family goes.
			strings.HasPrefix(upper, "GIT_CONFIG_")
		for _, m := range secretEnvMarkers {
			if strings.Contains(upper, m) {
				secret = true
				break
			}
		}
		if !secret {
			out = append(out, kv)
		}
	}
	return append(out, "KITE_AGENT=1", "GIT_TERMINAL_PROMPT=0")
}

// capBuffer keeps the first and last max/2 bytes of output.
type capBuffer struct {
	mu      sync.Mutex
	max     int
	head    bytes.Buffer
	tail    []byte
	dropped int
}

func (b *capBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	max := b.max
	if max <= 0 {
		max = 64 * 1024
	}
	half := max / 2
	n := len(p)
	if room := half - b.head.Len(); room > 0 {
		k := room
		if k > len(p) {
			k = len(p)
		}
		b.head.Write(p[:k])
		p = p[k:]
	}
	if len(p) > 0 {
		b.tail = append(b.tail, p...)
		if over := len(b.tail) - half; over > 0 {
			b.dropped += over
			b.tail = append(b.tail[:0], b.tail[over:]...)
		}
	}
	return n, nil
}

func (b *capBuffer) String() string { return b.output(nil) }

// output is the capture with secrets hidden. When the middle was dropped, the
// two kept parts are cleaned of half a secret at the cut first.
func (b *capBuffer) output(r OutputRedactor) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	head, tail := b.head.String(), string(b.tail)
	if b.dropped == 0 {
		if r != nil {
			return r.Redact(head + tail)
		}
		return head + tail
	}
	if r != nil {
		head, tail = r.TrimPartial(head, tail)
		head, tail = r.Redact(head), r.Redact(tail)
	}
	return head + fmt.Sprintf("\n[kite] … %d bytes of output omitted …\n", b.dropped) + tail
}
