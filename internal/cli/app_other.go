//go:build !windows

package cli

import (
	"context"
	"errors"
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

// ownWindow says whether Kite can make the app window itself.
const ownWindow = false

func runAppWindow(string) error { return errors.New("no window of its own on this system") }

// There is no tray outside Windows yet: `kite app` opens the window and ends.
const trayAvailable = false

func runTray(context.Context, *App, string, string) error { return nil }

var errAlreadyRunning = errors.New("the Kite tray is already running")

func hasConsole() bool { return true }
