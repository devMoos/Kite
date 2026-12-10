package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
)

func TestScheduleCommand(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Server.WorkspaceRoots = []string{os.TempDir()}
	var out bytes.Buffer
	app := &App{Dir: dir, Cfg: cfg, Store: st, Out: &out, Err: &out}
	ctx := context.Background()
	ws := t.TempDir()
	run := func(args ...string) error {
		out.Reset()
		return cmdSchedule(ctx, app, args)
	}

	if err := run(); err != nil || !strings.Contains(out.String(), "no schedules") {
		t.Fatalf("empty list: %v %q", err, out.String())
	}
	if err := run("add", "morning", "--cron", "0 9 * * 1-5", "--task", "summarize open issues", "--workspace", ws, "--permission", "full"); err == nil {
		t.Fatal("full permission accepted")
	}
	if err := run("add", "morning", "--cron", "0 9 * * 1-5", "--task", "summarize open issues", "--workspace", ws); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "next run:") {
		t.Fatalf("add output: %q", out.String())
	}
	if err := run("list"); err != nil || !strings.Contains(out.String(), "morning") || !strings.Contains(out.String(), "0 9 * * 1-5") || !strings.Contains(out.String(), "never") {
		t.Fatalf("list: %v %q", err, out.String())
	}
	if err := run("disable", "morning"); err != nil {
		t.Fatal(err)
	}
	if sc, _ := st.GetSchedule(ctx, "morning"); sc.Enabled {
		t.Fatal("still enabled")
	}
	if err := run("enable", "nothing"); err == nil {
		t.Fatal("enabled a missing schedule")
	}
	if err := run("remove", "morning"); err != nil {
		t.Fatal(err)
	}
	if err := run("remove", "morning"); err == nil {
		t.Fatal("removed twice")
	}
	if err := run("frobnicate"); err == nil {
		t.Fatal("unknown subcommand accepted")
	}
}
