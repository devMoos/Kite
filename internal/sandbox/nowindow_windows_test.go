//go:build windows

package sandbox

import (
	"os/exec"
	"testing"
)

// Kite started from the Start menu has no console; a command it starts must
// not open one on screen.
func TestCommandsStartWithoutAConsoleWindow(t *testing.T) {
	ws, err := NewWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Executor{Workspace: ws, Isolation: IsolationNone}
	cmd, _, err := e.Command([]string{"cmd.exe", "/C", "exit 0"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cmd.SysProcAttr == nil || cmd.SysProcAttr.CreationFlags&createNoWindow == 0 {
		t.Fatalf("a command would open a console window: %+v", cmd.SysProcAttr)
	}
	plain := exec.Command("cmd.exe", "/C", "exit 0")
	NoWindow(plain)
	if plain.SysProcAttr.CreationFlags&createNoWindow == 0 {
		t.Fatal("NoWindow did not set the flag")
	}
	if err := plain.Run(); err != nil {
		t.Fatal(err)
	}
}
