package sandbox

import (
	"os"
	"os/exec"
	"sync"
	"time"
)

// Process is a command left running in the background (a dev server, a watcher).
type Process struct {
	Command string
	Started time.Time

	cmd  *exec.Cmd
	buf  *capBuffer
	done chan struct{}
	mu   sync.Mutex
	code int
}

// Start launches command in the workspace without waiting for it, under the
// same shell, environment scrubbing and isolation as Run.
func (e *Executor) Start(command string) (*Process, error) {
	shell, args := Shell()
	argv := append(append([]string{shell}, args...), command)
	if e.Isolation == "bwrap" {
		wrapped, err := e.bwrapArgs(argv)
		if err != nil {
			return nil, err
		}
		argv = wrapped
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = e.Workspace.Root
	cmd.Env = append(ScrubEnv(os.Environ()), e.ExtraEnv...)
	buf := &capBuffer{max: e.MaxOutput}
	cmd.Stdout = buf
	cmd.Stderr = buf
	setProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &Process{Command: command, Started: time.Now(), cmd: cmd, buf: buf, done: make(chan struct{})}
	go func() {
		err := cmd.Wait()
		p.mu.Lock()
		if ee, ok := err.(*exec.ExitError); ok {
			p.code = ee.ExitCode()
		} else if err != nil {
			p.code = -1
		}
		p.mu.Unlock()
		close(p.done)
	}()
	return p, nil
}

// Output returns what the process has printed so far (head and tail when long).
func (p *Process) Output() string { return p.buf.String() }

// Done is closed when the process has exited.
func (p *Process) Done() <-chan struct{} { return p.done }

// Exited reports whether the process has ended, and its exit code.
func (p *Process) Exited() (bool, int) {
	select {
	case <-p.done:
		p.mu.Lock()
		defer p.mu.Unlock()
		return true, p.code
	default:
		return false, 0
	}
}

// Stop kills the process and its children and waits for it to end.
func (p *Process) Stop() {
	if ended, _ := p.Exited(); ended {
		return
	}
	killTree(p.cmd)
	select {
	case <-p.done:
	case <-time.After(3 * time.Second):
	}
}
