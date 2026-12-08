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

type testRedactor struct{ secret string }

func (r testRedactor) Redact(s string) string { return strings.ReplaceAll(s, r.secret, "[REDACTED]") }
func (r testRedactor) TrimPartial(head, tail string) (string, string) {
	for n := len(r.secret) - 1; n >= 4; n-- {
		if strings.HasSuffix(head, r.secret[:n]) {
			head = head[:len(head)-n]
			break
		}
	}
	for n := len(r.secret) - 1; n >= 4; n-- {
		if strings.HasPrefix(tail, r.secret[len(r.secret)-n:]) {
			tail = tail[n:]
			break
		}
	}
	return head, tail
}

// The capture is cut to MaxOutput. A secret lying across the cut must not
// come out as two recognisable halves.
func TestSecretAcrossTheOutputCutIsHidden(t *testing.T) {
	const secret = "tok-ABCDEFGHIJKLMNOPQRSTUVWXYZ-0123456789"
	for _, offset := range []int{0, 7, 20, 33} {
		b := &capBuffer{max: 200}
		// half is 100 bytes: place the secret so that it straddles byte 100
		pad := strings.Repeat("a", 100-offset)
		_, _ = b.Write([]byte(pad + secret + strings.Repeat("b", 500) + secret + strings.Repeat("c", 80-offset)))
		out := b.output(testRedactor{secret})
		for n := 6; n <= len(secret); n++ {
			if strings.Contains(out, secret[:n]) && n > 8 || strings.Contains(out, secret[len(secret)-n:]) && n > 8 {
				t.Fatalf("offset %d: part of the secret survived the cut:\n%s", offset, out)
			}
		}
	}
}
