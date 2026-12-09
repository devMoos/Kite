//go:build !windows

package tools

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeBrowser writes a shell script that stands in for Chrome. Each call
// appends its arguments to calls.txt; the calls listed in hangOn start a
// background child that holds stdout (as Chrome's renderer does) and never
// finish, the others print a page.
func fakeBrowser(t *testing.T, hangOn string) (dir string) {
	dir = t.TempDir()
	script := `#!/bin/sh
d='` + dir + `'
echo "$*" >> "$d/calls.txt"
n=$(wc -l < "$d/calls.txt" | tr -d ' ')
case " ` + hangOn + ` " in
*" $n "*) sleep 300 & echo $! >> "$d/children.txt"; exec sleep 300 ;;
esac
echo '<html><body><p>ok from call '"$n"'</p></body></html>'
`
	p := filepath.Join(dir, "chrome")
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KITE_CHROME", p)
	old := renderGrace
	renderGrace = time.Second
	t.Cleanup(func() { renderGrace = old })
	return dir
}

func lines(t *testing.T, path string) []string {
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func profileOf(args string) string {
	for _, f := range strings.Fields(args) {
		if strings.HasPrefix(f, "--user-data-dir=") {
			return f
		}
	}
	return ""
}

func checkNoLeftovers(t *testing.T, dir string) {
	t.Helper()
	for _, s := range lines(t, filepath.Join(dir, "children.txt")) {
		pid, _ := strconv.Atoi(s)
		// a killed child is a zombie until init reaps it: give that a moment
		for i := 0; i < 50 && pid > 0 && syscall.Kill(pid, 0) == nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
		if pid > 0 && syscall.Kill(pid, 0) == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Errorf("the hung browser's child %d was left running", pid)
		}
	}
}

func TestRenderPageRecoversFromAHungBrowser(t *testing.T) {
	dir := fakeBrowser(t, "1")
	env, _ := newEnv(t)
	start := time.Now()
	out, err := callX(t, env, "render_page", map[string]any{"url": "http://127.0.0.1:1/", "wait_ms": 100})
	if err != nil || !strings.Contains(out, "ok from call 2") {
		t.Fatalf("after one hang: %v %q", err, out)
	}
	if d := time.Since(start); d > 8*time.Second {
		t.Errorf("took %v: the hang was not cut off at wait_ms + grace", d)
	}
	calls := lines(t, filepath.Join(dir, "calls.txt"))
	if len(calls) != 2 || !strings.Contains(calls[1], "--virtual-time-budget=100") || profileOf(calls[0]) == profileOf(calls[1]) {
		t.Fatalf("attempts: %q", calls)
	}
	checkNoLeftovers(t, dir)
}

func TestRenderPageReportsABrowserThatKeepsHanging(t *testing.T) {
	dir := fakeBrowser(t, "1 2")
	env, _ := newEnv(t)
	_, err := callX(t, env, "render_page", map[string]any{"url": "http://127.0.0.1:1/", "wait_ms": 100})
	if err == nil || !strings.Contains(err.Error(), "did not finish rendering") || strings.Contains(err.Error(), "signal: killed") {
		t.Fatalf("got %v", err)
	}
	if n := len(lines(t, filepath.Join(dir, "calls.txt"))); n != 2 {
		t.Fatalf("%d attempts, want 2", n)
	}
	checkNoLeftovers(t, dir)
}
