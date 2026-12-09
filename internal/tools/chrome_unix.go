//go:build !windows

package tools

import (
	"os/exec"
	"syscall"
)

// browserProcessTree puts Chrome in its own process group and makes a cancel
// kill the whole group, so its renderer and zygote children cannot outlive it
// (and keep the output pipes open).
func browserProcessTree(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		return cmd.Process.Kill()
	}
}

// reapBrowserTree kills what is left of Chrome's process group after it
// exited (children it did not take down with it).
func reapBrowserTree(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
