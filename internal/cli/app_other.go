//go:build !windows

package cli

import (
	"os/exec"
	"syscall"
)

// detach starts cmd in a session of its own, so closing a terminal does not
// stop it.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func showAppError(string) {}

const guiDefault = ""
