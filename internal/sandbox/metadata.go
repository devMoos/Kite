package sandbox

import (
	"errors"
	"log"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
)

// metadataRules close the cloud's metadata service (it hands out the VM's
// identity and tokens) and Azure's platform endpoint to every container,
// machines included. Name lookups go to the same Azure address over UDP and
// stay open. Each rule is in DOCKER-USER, the chain Docker leaves to its user.
var metadataRules = [][]string{
	{"DOCKER-USER", "-d", "169.254.169.254", "-j", "REJECT"},
	{"DOCKER-USER", "-p", "tcp", "-d", "168.63.129.16", "-j", "REJECT"},
}

// iptables runs iptables; isRoot says whether this process may. Variables,
// so a test can stand in for both.
var (
	iptables = func(args ...string) error {
		out, err := exec.Command("iptables", args...).CombinedOutput()
		if err != nil {
			return errors.New(firstLine(string(out)))
		}
		return nil
	}
	isRoot = func() bool { return runtime.GOOS == "linux" && os.Geteuid() == 0 }
)

var metadataOnce sync.Once

// closeMetadata puts the rules in place once, when Kite may (it runs as
// root on Linux), and otherwise says once in the log what to run. It never
// stops a machine from being made: on a laptop there is no metadata service.
func closeMetadata() {
	metadataOnce.Do(func() {
		if msg := applyMetadataRules(); msg != "" {
			log.Print(msg)
		}
	})
}

// applyMetadataRules adds the rules that are missing; the answer is what
// the log should say, empty when everything is in place.
func applyMetadataRules() string {
	if !isRoot() {
		var cmds []string
		for _, r := range metadataRules {
			cmds = append(cmds, "iptables -I "+strings.Join(r, " "))
		}
		return "machines can reach the cloud's metadata service unless root runs: " + strings.Join(cmds, "; ")
	}
	for _, r := range metadataRules {
		if iptables(append([]string{"-C"}, r...)...) == nil {
			continue
		}
		if err := iptables(append([]string{"-I"}, r...)...); err != nil {
			return "machines can reach the cloud's metadata service: iptables -I " + strings.Join(r, " ") + ": " + err.Error()
		}
	}
	return ""
}
