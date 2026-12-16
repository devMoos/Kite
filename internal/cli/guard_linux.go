//go:build linux

package cli

import "syscall"

// GuardProcess closes this process to the other processes of the same user.
// Model provider keys reach Kite in its environment, and on Linux a process
// can read the environment of any other process of its user from /proc:
// a command an agent runs could read the keys of the Kite that started it.
// A process marked as not dumpable is read (and traced) by root only. The
// mark does not pass to the programs Kite starts.
func GuardProcess() {
	const prSetDumpable = 4
	_, _, _ = syscall.RawSyscall(syscall.SYS_PRCTL, prSetDumpable, 0, 0)
}
