package cli

import (
	"os/exec"
	"syscall"
	"unsafe"
)

const (
	createNoWindow        = 0x08000000
	createNewProcessGroup = 0x00000200
)

// detach starts cmd with no console window and outside this process's
// console group, so closing a terminal does not stop it.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow | createNewProcessGroup}
}

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	user32           = syscall.NewLazyDLL("user32.dll")
	getConsoleWindow = kernel32.NewProc("GetConsoleWindow")
	messageBox       = user32.NewProc("MessageBoxW")
)

// showAppError puts msg in a message box when Kite runs without a console
// (kitew.exe from the Start menu), where nobody would see stderr.
func showAppError(msg string) {
	if hwnd, _, _ := getConsoleWindow.Call(); hwnd != 0 {
		return
	}
	text, err1 := syscall.UTF16PtrFromString(msg)
	title, err2 := syscall.UTF16PtrFromString("Kite")
	if err1 != nil || err2 != nil {
		return
	}
	const mbIconError = 0x10
	messageBox.Call(0, uintptr(unsafe.Pointer(text)), uintptr(unsafe.Pointer(title)), mbIconError)
}

// guiDefault is the command kitew.exe (the build without a console, which
// the Start menu runs) falls back to when it is started with no arguments.
const guiDefault = "app"

// ownWindow says whether Kite can make the app window itself (see
// window_windows.go).
const ownWindow = true

// hasConsole reports whether Kite runs in a terminal (kite.exe) rather than
// from the Start menu or at sign-in (kitew.exe, no console).
func hasConsole() bool {
	hwnd, _, _ := getConsoleWindow.Call()
	return hwnd != 0
}
