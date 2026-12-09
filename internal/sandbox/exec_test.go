package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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

func TestIsolationPlan(t *testing.T) {
	if p, err := ResolveIsolation("none"); err != nil || p.Mode != IsolationNone || p.Degraded {
		t.Fatalf("none: %+v %v", p, err)
	}
	// auto never fails; when nothing is available it says so
	p, err := ResolveIsolation("auto")
	if err != nil {
		t.Fatalf("auto: %v", err)
	}
	if p.Mode == IsolationNone && !p.Degraded {
		t.Fatalf("auto fell back to none without saying so: %+v", p)
	}
	if p.Detail == "" {
		t.Fatal("no explanation for a person")
	}
	if _, err := ResolveIsolation("chroot"); err == nil {
		t.Fatal("an unknown mode was accepted")
	}
	// a mode of another platform asked for by name is an error, not a silent none
	other := map[string]string{"linux": "seatbelt", "darwin": "bwrap", "windows": "bwrap"}[runtime.GOOS]
	if other != "" {
		if _, err := ResolveIsolation(other); err == nil {
			t.Fatalf("%s accepted on %s", other, runtime.GOOS)
		}
	}
}

// The sandbox must leave build caches writable and credentials unreadable,
// with the workspace mounted last so that it wins.
func TestSandboxHidesCredentials(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, d := range []string{".ssh", ".aws", ".cache", "go/pkg"} {
		if err := os.MkdirAll(filepath.Join(home, filepath.FromSlash(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".netrc"), []byte("machine x"), 0o600); err != nil {
		t.Fatal(err)
	}
	kiteDir := filepath.Join(t.TempDir(), "kite-data")
	_ = os.MkdirAll(kiteDir, 0o755)
	ws, err := NewWorkspace(filepath.Join(home, "project"))
	if err != nil {
		_ = os.MkdirAll(filepath.Join(home, "project"), 0o755)
		if ws, err = NewWorkspace(filepath.Join(home, "project")); err != nil {
			t.Fatal(err)
		}
	}
	e := &Executor{Workspace: ws, Hidden: []string{kiteDir}}
	dirs, files := e.hidden()
	has := func(list []string, p string) bool {
		for _, x := range list {
			if x == p {
				return true
			}
		}
		return false
	}
	if !has(dirs, filepath.Join(home, ".ssh")) || !has(dirs, filepath.Join(home, ".aws")) || !has(dirs, kiteDir) || !has(files, filepath.Join(home, ".netrc")) {
		t.Fatalf("hidden: dirs=%v files=%v", dirs, files)
	}
	if w := e.writable(); !has(w, filepath.Join(home, ".cache")) || !has(w, filepath.Join(home, "go", "pkg")) {
		t.Fatalf("writable caches: %v", w)
	}
	// a workspace inside a credential directory is not hidden from itself
	inner, err := NewWorkspace(filepath.Join(home, ".ssh"))
	if err != nil {
		t.Fatal(err)
	}
	if d, _ := (&Executor{Workspace: inner}).hidden(); has(d, filepath.Join(home, ".ssh")) {
		t.Fatal("the workspace itself would be hidden")
	}

	profile := e.seatbeltProfile()
	// the profile names real paths: the sandbox matches after symlinks are followed
	realSSH, err := filepath.EvalSymlinks(filepath.Join(home, ".ssh"))
	if err != nil {
		t.Fatal(err)
	}
	denySSH := `(deny file-read* file-write* (subpath "` + strings.ReplaceAll(realSSH, `\`, `\\`)
	if strings.Count(profile, denySSH) != 1 {
		t.Errorf("the profile should deny %s exactly once:\n%s", realSSH, profile)
	}
	for _, want := range []string{"(deny file-write*)", denySSH, "(deny network*)"} {
		if !strings.Contains(profile, want) {
			t.Errorf("seatbelt profile lacks %q:\n%s", want, profile)
		}
	}
	if _, err := exec.LookPath("bwrap"); err == nil {
		args, err := e.bwrapArgs([]string{"true"})
		if err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(args, " ")
		ssh, wsBind := strings.Index(joined, "--tmpfs "+filepath.Join(home, ".ssh")), strings.Index(joined, "--bind "+ws.Root)
		if ssh < 0 || wsBind < ssh || !strings.Contains(joined, "--unshare-net") {
			t.Fatalf("bwrap arguments: %s", joined)
		}
	}
}

func TestDriveRootedPathsAreOutside(t *testing.T) {
	for _, c := range []struct{ goos, root, p, want string }{
		{"windows", `C:\work\proj`, `/tmp/out`, `C:/tmp/out`},
		{"windows", `D:\proj`, `\Windows\x`, `D:\Windows\x`},
		{"windows", `C:\work`, `//server/share`, ""},
		{"windows", `C:\work`, `src/a.go`, ""},
		{"windows", `C:\work`, `C:\other`, ""},
		{"linux", `/work`, `/tmp/out`, ""},
	} {
		got, ok := driveRooted(c.goos, c.root, c.p)
		if (c.want == "") == ok || got != c.want {
			t.Errorf("driveRooted(%s, %q, %q) = %q, %v; want %q", c.goos, c.root, c.p, got, ok, c.want)
		}
	}
	if got := shellScript(`C:\Program Files\PowerShell\7\pwsh.exe`, "make test"); !strings.Contains(got, "exit $LASTEXITCODE") || !strings.HasPrefix(got, "make test\n") {
		t.Errorf("PowerShell does not pass the exit code on: %q", got)
	}
	if got := shellScript("/bin/bash", "make test"); got != "make test" {
		t.Errorf("a POSIX shell command was changed: %q", got)
	}
}
