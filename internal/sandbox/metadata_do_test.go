package sandbox

import (
	"errors"
	"strings"
	"testing"
)

func TestMachinesAreKeptFromTheMetadataService(t *testing.T) {
	oldRun, oldRoot := iptables, isRoot
	t.Cleanup(func() { iptables, isRoot = oldRun, oldRoot })
	var ran []string
	have := map[string]bool{"DOCKER-USER -d 169.254.169.254 -j REJECT": true}
	iptables = func(args ...string) error {
		rule := strings.Join(args[1:], " ")
		ran = append(ran, strings.Join(args, " "))
		if args[0] == "-C" && !have[rule] {
			return errors.New("no such rule")
		}
		return nil
	}

	isRoot = func() bool { return true }
	if msg := applyMetadataRules(); msg != "" {
		t.Fatal(msg)
	}
	want := "-C DOCKER-USER -d 169.254.169.254 -j REJECT|-C DOCKER-USER -p tcp -d 168.63.129.16 -j REJECT|-I DOCKER-USER -p tcp -d 168.63.129.16 -j REJECT"
	if got := strings.Join(ran, "|"); got != want {
		t.Fatalf("iptables calls:\n%s\nwant (a rule that is there is not added twice):\n%s", got, want)
	}

	ran = nil
	isRoot = func() bool { return false }
	if msg := applyMetadataRules(); !strings.Contains(msg, "iptables -I DOCKER-USER -d 169.254.169.254 -j REJECT") || len(ran) != 0 {
		t.Fatalf("without root: %q, ran %v", msg, ran)
	}
}
