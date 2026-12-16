//go:build !linux

package cli

// GuardProcess does nothing here: only Linux lets one process of a user read
// the environment of another from the file system.
func GuardProcess() {}
