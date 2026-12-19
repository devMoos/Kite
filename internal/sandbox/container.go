package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// IsolationContainer gives a session a machine of its own: a container that
// sees the workspace and nothing else of the host. Commands run inside it as
// a user who may use sudo there, so an agent can install what a task needs
// without touching the server or another agent's machine. It needs Docker
// (or a program that takes the same arguments, set with KITE_CONTAINER_CLI).
const IsolationContainer = "container"

// DefaultBoxImage is the image a machine is made from when none is set.
const DefaultBoxImage = "kite-box"

// boxLabel marks the containers Kite made.
const boxLabel = "kite.box=1"

// boxRunMarker is $0 of the wrapper inside the machine; killTree finds the
// machine and the pid file of a command by it.
const boxRunMarker = "kite-box-run"

func boxCLI() string {
	if c := os.Getenv("KITE_CONTAINER_CLI"); c != "" {
		return c
	}
	return "docker"
}

func containerProbe() error {
	if runtime.GOOS == "windows" {
		return errors.New("a workspace on Windows cannot be mounted at its own path; run Kite on Linux or macOS for this")
	}
	cli, err := exec.LookPath(boxCLI())
	if err != nil {
		return fmt.Errorf("%s is not installed", boxCLI())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, cli, "version", "--format", "{{.Server.Version}}").CombinedOutput(); err != nil {
		return fmt.Errorf("%s cannot reach its daemon (%s)", boxCLI(), strings.TrimSpace(firstLine(string(out))))
	}
	return nil
}

// BoxName is the name of the machine of a session (or of any other id).
func BoxName(id string) string {
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + 'a' - 'A')
		default:
			b.WriteByte('-')
		}
	}
	return "kite-" + b.String()
}

func (e *Executor) boxName() string {
	if e.Box != "" {
		return BoxName(e.Box)
	}
	sum := sha256.Sum256([]byte(e.Workspace.Root))
	return "kite-ws-" + hex.EncodeToString(sum[:6])
}

// boxSetup runs once in a new machine, as root: a place for pid files, the
// user commands run as (the user Kite runs as, so files in the workspace
// keep their owner), sudo for that user, and the wrapper that lets a
// command and everything it started be stopped from outside.
const boxSetup = `set -e
uid="$1"; gid="$2"
mkdir -p /tmp/.kite-run && chmod 1777 /tmp/.kite-run
if [ "$uid" != 0 ]; then
  if ! grep -q "^[^:]*:[^:]*:$uid:" /etc/passwd; then
    grep -q "^[^:]*:[^:]*:$gid:" /etc/group || groupadd -g "$gid" agent 2>/dev/null || echo "agent:x:$gid:" >> /etc/group
    # a full account: sudo refuses a user the account database does not know
    if ! useradd -u "$uid" -g "$gid" -m -s /bin/bash agent 2>/dev/null; then
      echo "agent:x:$uid:$gid:agent:/home/agent:/bin/bash" >> /etc/passwd
      if [ -f /etc/shadow ]; then echo "agent:*:19000:0:99999:7:::" >> /etc/shadow; fi
      mkdir -p /home/agent && chown "$uid:$gid" /home/agent
    fi
  fi
  if [ -d /etc/sudoers.d ]; then
    echo "#$uid ALL=(ALL) NOPASSWD:ALL" > /etc/sudoers.d/kite && chmod 440 /etc/sudoers.d/kite
  fi
fi
cat > /usr/local/bin/kite-run <<'EOS'
#!/bin/sh
f="$1"; shift 2
if command -v setsid >/dev/null 2>&1 && setsid -w true 2>/dev/null; then
  setsid -w sh -c 'echo $$ > "$0"; exec "$@"' "$f" "$@"
  s=$?
else
  "$@" &
  echo $! > "$f"
  wait $!
  s=$?
fi
rm -f "$f"
exit $s
EOS
chmod 755 /usr/local/bin/kite-run
`

var (
	boxMu    sync.Mutex
	boxLocks = map[string]*sync.Mutex{}
	boxSeen  = map[string]time.Time{} // when a machine was last known to run
	boxUsed  = map[string]time.Time{} // when a command last went into it
	boxSeq   uint64
)

func boxLock(name string) *sync.Mutex {
	boxMu.Lock()
	defer boxMu.Unlock()
	if boxLocks[name] == nil {
		boxLocks[name] = &sync.Mutex{}
	}
	return boxLocks[name]
}

func boxDo(timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, boxCLI(), args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// boxCaps are the only capabilities root keeps in a machine: what sudo
// apt-get (and the setup that makes the agent's account) needs, and no
// more. CHOWN, DAC_OVERRIDE and FOWNER let dpkg put files in place and
// own them; FSETID keeps the set-id bits of what it installs; SETUID and
// SETGID let sudo become root and apt drop to its _apt user; KILL lets
// Kite stop a command the agent's user started; AUDIT_WRITE lets sudo log
// through PAM. Everything else, raw packets and device nodes among it, is
// gone.
var boxCaps = []string{"CHOWN", "DAC_OVERRIDE", "FOWNER", "FSETID", "SETUID", "SETGID", "KILL", "AUDIT_WRITE"}

// protectedInBox are paths inside the workspace a machine sees read-only
// whatever the invariants say: the project's checks and what git would run
// on the host (its hooks and config).
var protectedInBox = []string{".kite/project.yaml", ".git/hooks", ".git/config"}

// boxCreateArgs are the arguments that make the machine of e.
func (e *Executor) boxCreateArgs(name string) ([]string, error) {
	root := e.Workspace.Root
	image := e.BoxImage
	if image == "" {
		image = DefaultBoxImage
	}
	args := []string{"run", "-d", "--name", name, "--hostname", name, "--label", boxLabel, "--label", "kite.workspace=" + root,
		"--init", "-v", root + ":" + root, "-w", root, "--pids-limit", "2048", "--cap-drop", "ALL"}
	for _, c := range boxCaps {
		args = append(args, "--cap-add", c)
	}
	if e.BoxNoSudo {
		// set-id programs, sudo among them, no longer raise privileges
		args = append(args, "--security-opt", "no-new-privileges")
	}
	if e.BoxUserNS != "" {
		args = append(args, "--userns", e.BoxUserNS)
	}
	args = append(args, e.boxMounts()...)
	network, err := e.boxNetwork()
	if err != nil {
		return nil, err
	}
	args = append(args, "--network", network)
	if e.BoxMemory != "" {
		args = append(args, "--memory", e.BoxMemory)
	}
	if e.BoxCPUs != "" {
		args = append(args, "--cpus", e.BoxCPUs)
	}
	return append(args, image, "sleep", "infinity"), nil
}

// boxMounts lay what is protected inside the workspace over its mount: the
// read-only paths read-only, the hidden ones empty. They are fixed when the
// machine is made, so a hidden file a command was later allowed to name
// stays hidden in it (closed rather than open).
func (e *Executor) boxMounts() []string {
	var out []string
	seen := map[string]bool{}
	ro := append([]string(nil), e.readOnly()...)
	for _, rel := range protectedInBox {
		p := filepath.Join(e.Workspace.Root, filepath.FromSlash(rel))
		if _, err := os.Lstat(p); err == nil {
			ro = append(ro, p)
		}
	}
	for _, p := range ro {
		if !seen[p] {
			seen[p] = true
			out = append(out, "-v", p+":"+p+":ro")
		}
	}
	dirs, files := e.hidden()
	for _, d := range dirs {
		if e.Workspace.Contains(d) {
			out = append(out, "--tmpfs", d+":ro")
		}
	}
	for _, f := range files {
		if e.Workspace.Contains(f) {
			out = append(out, "-v", "/dev/null:"+f+":ro")
		}
	}
	return out
}

// BoxNetwork is the network machines with network access are put on. On it
// one machine cannot reach another, and the cloud's metadata address is
// closed (closeMetadata).
const BoxNetwork = "kite-boxes"

var (
	boxNetMu sync.Mutex
	boxNetOK bool
)

// ensureBoxNetwork makes the network of the machines if it is not there.
// A variable, so a test can stand in for Docker.
var ensureBoxNetwork = func() error {
	if _, err := boxDo(20*time.Second, "network", "inspect", BoxNetwork); err == nil {
		return nil
	}
	out, err := boxDo(time.Minute, "network", "create", "--label", boxLabel,
		"-o", "com.docker.network.bridge.enable_icc=false", BoxNetwork)
	if err != nil {
		return fmt.Errorf("make the network %s for the machines: %s", BoxNetwork, firstLine(out))
	}
	return nil
}

// boxNetwork is the network the machine of e belongs on: none, or the
// network of the machines. Where that one cannot be made there is no
// machine with a network: the default bridge lets machines reach each
// other and the cloud's metadata address. Only success is remembered, so
// a network that could not be made is tried again next time.
func (e *Executor) boxNetwork() (string, error) {
	if !e.AllowNetwork {
		return "none", nil
	}
	boxNetMu.Lock()
	defer boxNetMu.Unlock()
	if !boxNetOK {
		if err := ensureBoxNetwork(); err != nil {
			return "", err
		}
		boxNetOK = true
		closeMetadata()
	}
	return BoxNetwork, nil
}

// boxSyncNetwork puts a machine that exists on the network e asks for. A
// machine keeps the network it was made with, so one made while the network
// was allowed would keep it after the permission is taken back.
func (e *Executor) boxSyncNetwork(name string) error {
	want, err := e.boxNetwork()
	if err != nil {
		return err
	}
	out, err := boxDo(20*time.Second, "inspect", "-f", "{{range $k, $v := .NetworkSettings.Networks}}{{$k}} {{end}}", name)
	if err != nil {
		return nil // judged when the command runs
	}
	have := strings.Fields(out)
	if len(have) == 1 && have[0] == want {
		return nil
	}
	for _, n := range have {
		if n != want {
			if out, err := boxDo(time.Minute, "network", "disconnect", "-f", n, name); err != nil {
				return fmt.Errorf("take the machine off the network %s: %s", n, firstLine(out))
			}
		}
	}
	for _, n := range have {
		if n == want {
			return nil
		}
	}
	if out, err := boxDo(time.Minute, "network", "connect", want, name); err != nil {
		return fmt.Errorf("put the machine on the network %s: %s", want, firstLine(out))
	}
	return nil
}

// ensureBox makes sure the machine of e exists and runs, and returns its name.
func (e *Executor) ensureBox() (string, error) {
	name := e.boxName()
	l := boxLock(name)
	l.Lock()
	defer l.Unlock()
	boxMu.Lock()
	fresh := time.Since(boxSeen[name]) < 10*time.Second
	boxUsed[name] = time.Now()
	boxMu.Unlock()
	if fresh && e.netSynced {
		return name, nil
	}
	state, err := boxDo(20*time.Second, "inspect", "-f", "{{.State.Running}}", name)
	switch {
	case err != nil:
		// no such machine: make it (the first one also pulls the image)
		args, err := e.boxCreateArgs(name)
		if err != nil {
			return "", err
		}
		if out, err := boxDo(10*time.Minute, args...); err != nil {
			return "", fmt.Errorf("start the machine of this session: %s", firstLine(out))
		}
		if out, err := boxDo(time.Minute, "exec", "-u", "0", name, "sh", "-c", boxSetup, "sh", strconv.Itoa(os.Getuid()), strconv.Itoa(os.Getgid())); err != nil {
			_, _ = boxDo(time.Minute, "rm", "-f", name)
			return "", fmt.Errorf("set up the machine of this session: %s", firstLine(out))
		}
	default:
		if err := e.boxSyncNetwork(name); err != nil {
			return "", err
		}
		if state != "true" {
			if out, err := boxDo(time.Minute, "start", name); err != nil {
				return "", fmt.Errorf("wake the machine of this session: %s", firstLine(out))
			}
		}
	}
	boxMu.Lock()
	boxSeen[name] = time.Now()
	boxMu.Unlock()
	e.netSynced = true
	return name, nil
}

// boxArgs turns argv into the command that runs it inside the machine. The
// values of the variables in env are read by the client from its own
// environment, so no secret is written into the arguments.
func (e *Executor) boxArgs(name string, argv []string, env []string) []string {
	boxMu.Lock()
	boxSeq++
	pidFile := fmt.Sprintf("/tmp/.kite-run/%d-%d", os.Getpid(), boxSeq)
	boxMu.Unlock()
	args := []string{boxCLI(), "exec", "-i", "-u", strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid()), "-w", e.Workspace.Root}
	seen := map[string]bool{}
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if ok && k != "" && !seen[k] {
			seen[k] = true
			args = append(args, "-e", k)
		}
	}
	args = append(args, name, "/usr/local/bin/kite-run", pidFile, boxRunMarker)
	return append(args, argv...)
}

// boxStop ends a command inside its machine, with everything it started.
// Ending the client alone would leave it running there.
func boxStop(cmd *exec.Cmd) {
	a := cmd.Args
	for i := 3; i < len(a); i++ {
		if a[i] != boxRunMarker || a[i-2] != "/usr/local/bin/kite-run" {
			continue
		}
		name, pidFile := a[i-3], a[i-1]
		_, _ = boxDo(20*time.Second, "exec", "-u", "0", name, "sh", "-c",
			`p=$(cat "$0" 2>/dev/null) || exit 0; kill -9 "-$p" 2>/dev/null; kill -9 "$p" 2>/dev/null; rm -f "$0"`, pidFile)
		return
	}
}

// RemoveBox deletes the machine with this name, and what was installed in
// it. The workspace is not part of the machine and stays.
func RemoveBox(name string) {
	if _, err := exec.LookPath(boxCLI()); err != nil {
		return
	}
	l := boxLock(name)
	l.Lock()
	defer l.Unlock()
	_, _ = boxDo(time.Minute, "rm", "-f", name)
	boxMu.Lock()
	delete(boxSeen, name)
	delete(boxUsed, name)
	boxMu.Unlock()
}

// StopIdleBoxes stops the machines no command has gone into for idle. A
// stopped machine keeps what was installed and wakes with the next command.
func StopIdleBoxes(idle time.Duration) {
	boxMu.Lock()
	var names []string
	for name, t := range boxUsed {
		if time.Since(t) > idle {
			names = append(names, name)
		}
	}
	boxMu.Unlock()
	for _, name := range names {
		l := boxLock(name)
		l.Lock()
		boxMu.Lock()
		still := time.Since(boxUsed[name]) > idle
		if still {
			delete(boxUsed, name)
			delete(boxSeen, name)
		}
		boxMu.Unlock()
		if still {
			_, _ = boxDo(time.Minute, "stop", "-t", "5", name)
		}
		l.Unlock()
	}
}

// AdoptBoxes counts the machines that already run as used now, so that
// StopIdleBoxes stops them too once nobody uses them. A server that ends
// leaves its machines running: a restart or an update takes seconds, and
// what an agent started in its machine should not end with it.
func AdoptBoxes() {
	if _, err := exec.LookPath(boxCLI()); err != nil {
		return
	}
	out, err := boxDo(20*time.Second, "ps", "--filter", "label="+boxLabel, "--format", "{{.Names}}")
	if err != nil {
		return
	}
	boxMu.Lock()
	for _, name := range strings.Fields(out) {
		if _, ok := boxUsed[name]; !ok {
			boxUsed[name] = time.Now()
		}
	}
	boxMu.Unlock()
}

// BoxState says whether the machine with this name is "running", "asleep"
// (stopped; it wakes with the next command) or "none" (not made yet, or
// removed), and how long ago a command last went into it (0: not since this
// server started).
func BoxState(name string) (state string, idle time.Duration) {
	if _, err := exec.LookPath(boxCLI()); err != nil {
		return "none", 0
	}
	out, err := boxDo(10*time.Second, "inspect", "-f", "{{.State.Running}}", name)
	if err != nil {
		return "none", 0
	}
	if strings.TrimSpace(out) != "true" {
		return "asleep", 0
	}
	boxMu.Lock()
	t, ok := boxUsed[name]
	boxMu.Unlock()
	if ok {
		idle = time.Since(t)
	}
	return "running", idle
}

// StopBox puts the machine with this name to sleep. What was installed in
// it stays, what was running in it ends; it wakes with the next command.
func StopBox(name string) error {
	l := boxLock(name)
	l.Lock()
	defer l.Unlock()
	boxMu.Lock()
	delete(boxUsed, name)
	delete(boxSeen, name)
	boxMu.Unlock()
	if out, err := boxDo(time.Minute, "stop", "-t", "5", name); err != nil {
		return errors.New(firstLine(out))
	}
	return nil
}

// StartBox wakes a machine that is asleep.
func StartBox(name string) error {
	l := boxLock(name)
	l.Lock()
	defer l.Unlock()
	if out, err := boxDo(time.Minute, "start", name); err != nil {
		return errors.New(firstLine(out))
	}
	boxMu.Lock()
	boxUsed[name] = time.Now()
	boxMu.Unlock()
	return nil
}

// BoxMemory is the memory a running machine uses now, in bytes (0 when it
// cannot be read).
func BoxMemory(name string) int64 {
	out, err := boxDo(5*time.Second, "exec", name, "cat", "/sys/fs/cgroup/memory.current")
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	return n
}

// Box is one machine Kite made.
type Box struct {
	Name    string
	Running bool
}

// Boxes lists the machines Kite made, running or asleep.
func Boxes() []Box {
	if _, err := exec.LookPath(boxCLI()); err != nil {
		return nil
	}
	out, err := boxDo(20*time.Second, "ps", "-a", "--filter", "label="+boxLabel, "--format", "{{.Names}} {{.State}}")
	if err != nil {
		return nil
	}
	var boxes []Box
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 2 {
			boxes = append(boxes, Box{Name: f[0], Running: f[1] == "running"})
		}
	}
	return boxes
}
