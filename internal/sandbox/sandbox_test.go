package sandbox

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestExecutor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix shell syntax")
	}
	ws, err := NewWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Executor{Workspace: ws, MaxOutput: 200}
	t.Setenv("MY_API_KEY", "should-not-leak")
	res, err := e.Run(context.Background(), "pwd; echo key=$MY_API_KEY; exit 3", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 || !strings.Contains(res.Output, ws.Root) || strings.Contains(res.Output, "should-not-leak") {
		t.Fatalf("result: %+v", res)
	}
	res, _ = e.Run(context.Background(), "sleep 5 & sleep 5", 300*time.Millisecond)
	if !res.TimedOut || res.Duration > 3*time.Second {
		t.Fatalf("timeout: %+v", res)
	}
	res, _ = e.Run(context.Background(), "for i in $(seq 1 500); do echo line$i; done", time.Minute)
	if !strings.Contains(res.Output, "omitted") || !strings.Contains(res.Output, "line500") || !strings.Contains(res.Output, "line1\n") {
		t.Fatalf("output cap: %q", res.Output)
	}
}

func TestRefusesDangerousRoots(t *testing.T) {
	if _, err := NewWorkspace("/"); err == nil && runtime.GOOS != "windows" {
		t.Fatal("/ accepted as workspace")
	}
}
