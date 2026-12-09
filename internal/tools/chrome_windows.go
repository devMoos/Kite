//go:build windows

package tools

import "os/exec"

// On Windows Chrome's children end with the browser process; WaitDelay in
// runBrowser covers pipes they might still hold.
func browserProcessTree(cmd *exec.Cmd) {}

func reapBrowserTree(cmd *exec.Cmd) {}
