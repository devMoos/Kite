package sandbox

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestEnvRefMatchesTheShell(t *testing.T) {
	for shell, want := range map[string]string{
		"/bin/bash": "${K}", "/bin/sh": "${K}", `C:\Program Files\PowerShell\7\pwsh.exe`: "$env:K",
		`C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`: "$env:K", "cmd.exe": "%K%",
	} {
		if got := envRefFor(shell, "K"); got != want {
			t.Errorf("%s: got %q, want %q", shell, got, want)
		}
	}
	// the reference must expand in the shell commands really run in
	ws, err := NewWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Executor{Workspace: ws, Timeout: time.Minute, MaxOutput: 4000, ExtraEnv: []string{"KITE_SECRET_T=marker-7421"}}
	res, err := e.Run(context.Background(), "echo "+EnvRef("KITE_SECRET_T"), 0)
	if err != nil || !strings.Contains(res.Output, "marker-7421") {
		t.Fatalf("the shell did not expand %s: %v %+v", EnvRef("KITE_SECRET_T"), err, res)
	}
}
