//go:build !windows

package sandbox

import (
	"errors"
	"os/exec"
	"syscall"
)

func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killTree kills the whole process group so background children die too.
func killTree(cmd *exec.Cmd) {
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
