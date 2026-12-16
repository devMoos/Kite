//go:build linux

package cli

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

func TestGuardProcessHidesTheEnvironment(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every process")
	}
	t.Setenv("KITE_TEST_PROVIDER_KEY", "sk-not-for-children")
	read := func() string {
		out, _ := exec.Command("cat", "/proc/"+strconv.Itoa(os.Getpid())+"/environ").CombinedOutput()
		return string(out)
	}
	GuardProcess()
	if got := read(); strings.Contains(got, "PATH=") || strings.Contains(got, "sk-not-for-children") {
		t.Fatalf("a child process still reads the environment of its parent: %d bytes", len(got))
	}
}
