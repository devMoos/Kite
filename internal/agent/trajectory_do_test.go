package agent

import "testing"

// wouldBreak reports whether running command breaks the invariant.
func wouldBreak(inv, command string) bool {
	tr := NewTrajectory([]string{inv})
	return len(tr.WouldViolate("run_shell", "exec", nil, nil, nil, command, "", "grant")) > 0
}

// no_command names a command, not a piece of text: rm is not in format, and
// is the command in rm -f and /bin/rm.
func TestNoCommandMatchesWholeCommands(t *testing.T) {
	for cmd, want := range map[string]bool{
		"format disk.img":         false,
		"echo rm":                 false,
		"rm -f a.txt":             true,
		"/bin/rm a.txt":           true,
		"ls && sudo rm -rf build": true,
	} {
		if got := wouldBreak("no_command:rm", cmd); got != want {
			t.Errorf("no_command:rm on %q: %v, want %v", cmd, got, want)
		}
	}
	if !wouldBreak("no_command:git push", "git push origin main") || wouldBreak("no_command:git push", "git status") {
		t.Error("no_command with a subcommand")
	}
}

// no_network also counts shell commands that reach the network.
func TestNoNetworkCountsShellNetworkCommands(t *testing.T) {
	for cmd, want := range map[string]bool{
		"curl https://example.com": true,
		"git clone https://x/y":    true,
		"npm install left-pad":     true,
		"git status":               false,
		"go test ./...":            false,
	} {
		if got := wouldBreak("no_network", cmd); got != want {
			t.Errorf("no_network on %q: %v, want %v", cmd, got, want)
		}
	}
}
