//go:build !windows

package sandbox

import (
	"errors"
	"os/exec"
	"syscall"
)

// NoWindow does nothing here: only Windows opens a console window for a
// program started by one that has none.
func NoWindow(cmd *exec.Cmd) {}

func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killTree kills the whole process group so background children die too.
func killTree(cmd *exec.Cmd) {
	boxStop(cmd)
	if cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Process.Kill()
}

// platformIsolate applies isolation that needs the process itself. On Unix
// the wrapper program (bwrap, sandbox-exec) does all the work.
func platformIsolate(cmd *exec.Cmd, mode string, e *Executor) (func(*exec.Cmd) error, error) {
	return func(*exec.Cmd) error { return nil }, nil
}

// platformPrepare gets the machine ready for a plan; nothing is needed here.
func platformPrepare(e *Executor, plan IsolationPlan, err error) (IsolationPlan, error) {
	return plan, err
}

func strictProbe() error { return errors.New("integrity levels are a Windows mechanism") }
