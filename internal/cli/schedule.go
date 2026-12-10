package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/schedule"
	"github.com/devmoos/kite/internal/server"
	"github.com/devmoos/kite/internal/store"
)

func init() {
	register(command{name: "schedule", summary: "scheduled tasks: run a task on a cron schedule while `kite serve` runs",
		usage: `schedule [list] | add <name> --cron "0 9 * * 1-5" --task TEXT [--workspace DIR] [--permission read-only|workspace-write] [--mode M] [--budget USD] [--disabled] | remove <name> | enable <name> | disable <name> | run <name>`,
		run:   cmdSchedule})
}

func cmdSchedule(ctx context.Context, app *App, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	srv := server.New(agent.Deps{Config: app.Cfg, Store: app.Store, Vault: app.Vault, KiteDir: app.Dir})
	need := func(what string) (string, error) {
		if len(args) < 2 || strings.HasPrefix(args[1], "-") {
			return "", fmt.Errorf("usage: kite schedule %s <name>", what)
		}
		return args[1], nil
	}
	switch args[0] {
	case "list", "ls":
		list, err := app.Store.ListSchedules(ctx)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			fmt.Fprintln(app.Out, `no schedules; add one with: kite schedule add <name> --cron "0 9 * * 1-5" --task "..."`)
			return nil
		}
		for _, sc := range list {
			state, next := "on", "-"
			if !sc.Enabled {
				state = "off"
			} else if spec, err := schedule.Parse(sc.Cron); err == nil {
				if n := spec.Next(time.Now()); !n.IsZero() {
					next = n.Local().Format("2006-01-02 15:04")
				}
			}
			last := "never"
			if !sc.LastRun.IsZero() {
				last = sc.LastRun.Local().Format("2006-01-02 15:04") + " " + sc.LastResult
				if sc.LastError != "" {
					last += ": " + oneLine(sc.LastError, 60)
				}
			}
			fmt.Fprintf(app.Out, "%-16s %-3s %-22s %-16s next %s\n  %s   last: %s\n  task: %s\n",
				sc.Name, state, sc.Cron, sc.Permission, next, sc.Workspace, last, oneLine(sc.Task, 70))
		}
		return nil
	case "add":
		name, err := need("add")
		if err != nil {
			return err
		}
		fs := flag.NewFlagSet("schedule add", flag.ContinueOnError)
		cron := fs.String("cron", "", `when: five cron fields ("0 9 * * 1-5") or @hourly, @daily, @weekly, @monthly; prefix CRON_TZ=Zone for a time zone`)
		task := fs.String("task", "", "what to do")
		ws := fs.String("workspace", ".", "project the task runs in")
		perm := fs.String("permission", "read-only", "read-only or workspace-write")
		mode := fs.String("mode", "", "run mode")
		budget := fs.Float64("budget", 1, "spending limit per run in USD")
		disabled := fs.Bool("disabled", false, "add it switched off")
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		sc, err := srv.AddSchedule(ctx, server.ScheduleInput{Name: name, Cron: *cron, Workspace: *ws, Task: *task,
			Permission: *perm, Mode: *mode, BudgetUSD: *budget, Disabled: *disabled})
		if err != nil {
			return err
		}
		fmt.Fprintf(app.Out, "added schedule %s (%s) in %s\n", sc.Name, sc.Cron, sc.Workspace)
		if spec, err := schedule.Parse(sc.Cron); err == nil && sc.Enabled {
			if n := spec.Next(time.Now()); !n.IsZero() {
				fmt.Fprintf(app.Out, "next run: %s\n", n.Local().Format("Mon 2006-01-02 15:04"))
			} else {
				fmt.Fprintln(app.Out, "warning: this expression names no time in the next five years")
			}
		}
		fmt.Fprintln(app.Out, "Schedules run while `kite serve` runs; runs missed while it is stopped are not made up.")
		return nil
	case "remove", "rm", "delete":
		name, err := need("remove")
		if err != nil {
			return err
		}
		ok, err := app.Store.DeleteSchedule(ctx, name)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("no schedule named %s", name)
		}
		fmt.Fprintf(app.Out, "removed schedule %s\n", name)
		return nil
	case "enable", "disable":
		name, err := need(args[0])
		if err != nil {
			return err
		}
		ok, err := app.Store.SetScheduleEnabled(ctx, name, args[0] == "enable")
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("no schedule named %s", name)
		}
		fmt.Fprintf(app.Out, "schedule %s %sd\n", name, args[0])
		return nil
	case "run":
		name, err := need("run")
		if err != nil {
			return err
		}
		sess, err := srv.RunSchedule(ctx, name, "manual")
		if err != nil {
			return err
		}
		fmt.Fprintf(app.Out, "started %s (session %s)\n", name, sess.ID)
		return followRun(ctx, app, srv, sess.ID)
	}
	return fmt.Errorf("unknown subcommand %q (list, add, remove, enable, disable, run)", args[0])
}

// followRun waits for a run started in this process, asking in the terminal
// about each approval it stops for (denying when there is no terminal).
func followRun(ctx context.Context, app *App, srv *server.Server, id string) error {
	interactive := isTerminal(os.Stdin)
	for srv.Busy(id) {
		for _, p := range srv.Pending(id) {
			decision, text := "deny", ""
			if p.Question != "" {
				fmt.Fprintf(app.Out, "Kite asks: %s\n", p.Question)
				if len(p.Options) > 0 {
					fmt.Fprintf(app.Out, "  options: %s\n", strings.Join(p.Options, " | "))
				}
				if interactive {
					text, _ = readLine("answer (empty to skip): ")
				}
			} else {
				fmt.Fprintf(app.Out, "approval needed: %s\n  %s\n", p.Action.Summary, p.Reason)
				if interactive {
					ans, _ := readLine("allow? [y]es / [a]lways / [N]o: ")
					switch strings.ToLower(strings.TrimSpace(ans)) {
					case "y", "yes":
						decision = "allow"
					case "a", "always":
						decision = "always"
					}
				}
			}
			if err := srv.Answer(ctx, id, p.ID, decision, strings.TrimSpace(text)); err != nil {
				fmt.Fprintln(app.Err, "kite:", err)
			}
		}
		select {
		case <-ctx.Done():
			srv.Cancel(id)
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
	sess, err := app.Store.GetSession(ctx, id)
	if err != nil {
		return err
	}
	fmt.Fprintf(app.Out, "%s: %s, $%.4f (kite show %s)\n", id, sess.Status, sess.CostUSD, id)
	if sess.Status == store.StatusFailed {
		return errors.New("the run failed")
	}
	return nil
}
