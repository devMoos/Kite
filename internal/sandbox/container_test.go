package sandbox

import (
	"os/exec"
	"strings"
	"testing"
)

func TestMachineArguments(t *testing.T) {
	ws, err := NewWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Executor{Workspace: ws, Box: "ses_AB/12", BoxImage: "img", BoxMemory: "2g", BoxCPUs: "1.5"}
	name := e.boxName()
	if name != "kite-ses_ab-12" {
		t.Fatalf("name: %s", name)
	}
	if other := (&Executor{Workspace: ws}).boxName(); !strings.HasPrefix(other, "kite-ws-") {
		t.Fatalf("a workspace without a session: %s", other)
	}

	stubBoxNetwork(t, nil)
	created, err := e.boxCreateArgs(name)
	if err != nil {
		t.Fatal(err)
	}
	create := strings.Join(created, " ")
	for _, want := range []string{"run -d --name " + name, "-v " + ws.Root + ":" + ws.Root, "--network none", "--cap-drop ALL", "--memory 2g", "--cpus 1.5", "--label " + boxLabel, " img sleep infinity"} {
		if !strings.Contains(create, want) {
			t.Fatalf("%q is not in: %s", want, create)
		}
	}
	e.AllowNetwork = true
	withArgs, _ := e.boxCreateArgs(name)
	if with := strings.Join(withArgs, " "); strings.Contains(with, "--network none") || !strings.Contains(with, "--network ") {
		t.Fatalf("a session with a network is not on one: %s", with)
	}

	// a secret's value never appears in the arguments: only its name does
	args := e.boxArgs(name, []string{"bash", "-c", "echo hi"}, []string{"API_TOKEN=s3cret-value", "API_TOKEN=again", "broken"})
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "s3cret-value") || strings.Count(joined, "-e API_TOKEN") != 1 {
		t.Fatalf("environment: %s", joined)
	}
	if !strings.HasSuffix(joined, boxRunMarker+" bash -c echo hi") || !strings.Contains(joined, " -w "+ws.Root+" ") {
		t.Fatalf("command: %s", joined)
	}

	// stopping finds the machine and the pid file again from the arguments
	cmd := exec.Command(args[0], args[1:]...)
	var at int
	for i, a := range cmd.Args {
		if a == boxRunMarker {
			at = i
			break
		}
	}
	if at < 3 || cmd.Args[at-3] != name || cmd.Args[at-2] != "/usr/local/bin/kite-run" || !strings.HasPrefix(cmd.Args[at-1], "/tmp/.kite-run/") {
		t.Fatalf("the wrapper's arguments moved: %q", cmd.Args)
	}
	// the wrapper drops the pid file and the marker before the command
	if !strings.Contains(boxSetup, `f="$1"; shift 2`) {
		t.Fatal("the wrapper would run the marker as the command")
	}
}
