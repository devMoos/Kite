// Package cli implements the `kite` command.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/otlp"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/update"
	"github.com/devmoos/kite/internal/vault"
	"github.com/devmoos/kite/internal/version"
)

// App holds shared state for commands.
type App struct {
	Dir   string
	Cfg   *config.Config
	Store *store.Store
	Vault *vault.Vault
	Out   io.Writer
	Err   io.Writer
	// tracer sends traces of runs to a collector, once a run was started
	tracer *otlp.Exporter
}

type command struct {
	name    string
	summary string
	usage   string
	run     func(ctx context.Context, app *App, args []string) error
}

var commands []command

func register(c command) { commands = append(commands, c) }

// Main runs the CLI and returns the process exit code.
func Main(ctx context.Context, args []string) int {
	if runtime.GOOS == "windows" {
		// a previous `kite update --install` moved the old binary aside
		if exe, err := os.Executable(); err == nil {
			update.CleanOld(exe)
			// kitew.exe, the build without a console that the Start menu
			// runs, opens the app when it is given nothing to do
			if len(args) == 0 && guiDefault != "" && strings.EqualFold(filepath.Base(exe), "kitew.exe") {
				args = []string{guiDefault}
			}
		}
	}
	if len(args) > 0 {
		switch args[0] {
		case "-h", "--help", "help":
			printHelp(os.Stdout, args[1:])
			return 0
		case "-v", "--version", "version":
			fmt.Printf("kite %s (%s)\n", version.Version, version.Commit)
			return 0
		}
	}
	app, err := open()
	if err != nil {
		fmt.Fprintln(os.Stderr, "kite:", err)
		return 1
	}
	defer app.Store.Close()
	defer app.closeTracer()
	vault.HoldProviderKeys(app.Cfg)

	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		// `kite` or `kite --mode smart`: interactive session in the current directory
		promptUnlock(app)
		err = cmdInteractive(ctx, app, args)
	} else {
		var c *command
		for i := range commands {
			if commands[i].name == args[0] {
				c = &commands[i]
			}
		}
		if c == nil {
			fmt.Fprintf(os.Stderr, "kite: unknown command %q (see `kite help`)\n", args[0])
			return 2
		}
		if c.name != "secrets" && c.name != "help" && c.name != "version" {
			promptUnlock(app)
		}
		err = c.run(ctx, app, args[1:])
	}
	if err != nil {
		var ee exitError
		if errors.As(err, &ee) {
			return int(ee)
		}
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintln(os.Stderr, "kite:", err)
		return 1
	}
	return 0
}

type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit %d", int(e)) }

func open() (*App, error) {
	dir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	st, err := store.Open(filepath.Join(dir, "kite.db"))
	if err != nil {
		return nil, err
	}
	app := &App{Dir: dir, Cfg: cfg, Store: st, Vault: vault.Open(dir), Out: os.Stdout, Err: os.Stderr}
	if err := keyAuditChain(context.Background(), app); err != nil {
		fmt.Fprintln(os.Stderr, "warning:", err)
	}
	return app, nil
}

// traced makes the sink also feed the traces, when a collector is configured.
func (app *App) traced(sink func(agent.Event)) func(agent.Event) {
	if app.Cfg.Telemetry.TracesTo == "" {
		return sink
	}
	if app.tracer == nil {
		t, err := otlp.New(app.Cfg.Telemetry, func(name string) (string, bool) {
			if app.Vault == nil {
				return "", false
			}
			v, ok, err := app.Vault.Get(name)
			return v, ok && err == nil
		}, version.Version)
		if err != nil {
			fmt.Fprintln(app.Err, "kite: no traces are sent:", err)
			return sink
		}
		app.tracer = t
	}
	return func(ev agent.Event) {
		app.tracer.Observe(ev)
		if sink != nil {
			sink(ev)
		}
	}
}

// closeTracer sends the traces that are left; a collector that does not
// answer holds the exit for a few seconds at most.
func (app *App) closeTracer() {
	if app.tracer == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	app.tracer.Close(ctx)
	if _, dropped, why := app.tracer.Status(); why != "" {
		fmt.Fprintf(app.Err, "kite: traces were not sent (%s; %d given up)\n", why, dropped)
	}
}

func (app *App) deps(approver agent.Approver, sink func(agent.Event)) agent.Deps {
	sink = app.traced(sink)
	return agent.Deps{Config: app.Cfg, Store: app.Store, Vault: app.Vault, Approver: approver, Sink: sink, KiteDir: app.Dir}
}

func printHelp(w io.Writer, args []string) {
	if len(args) > 0 {
		for _, c := range commands {
			if c.name == args[0] {
				fmt.Fprintf(w, "kite %s — %s\n\nusage: kite %s\n", c.name, c.summary, c.usage)
				return
			}
		}
	}
	fmt.Fprintf(w, `Kite %s — lightweight, secure agent runtime for coding and automation.

Usage:
  kite                      interactive session in the current directory
  kite <command> [flags]

Commands:
`, version.Version)
	sorted := append([]command(nil), commands...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].name < sorted[j].name })
	for _, c := range sorted {
		fmt.Fprintf(w, "  %-10s %s\n", c.name, c.summary)
	}
	fmt.Fprintf(w, `
Quick start:
  kite auth set deepseek          store your DeepSeek API key (encrypted, local)
  kite run "fix the failing test and run the test suite"
  kite serve                      HTTP API + web dashboard on http://127.0.0.1:7878

Config and data live in %s (override with KITE_HOME).
Run 'kite help <command>' for details.
`, configDirHint())
}

func configDirHint() string {
	if d, err := config.Dir(); err == nil {
		return d
	}
	return "the user config directory"
}

// parseFlags parses flags that may appear before or after positional arguments.
func parseFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if strings.Contains(name, "=") {
				continue
			}
			f := fs.Lookup(name)
			if f == nil {
				return nil, fmt.Errorf("unknown flag %s", a)
			}
			if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
				continue
			}
			if i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		pos = append(pos, a)
	}
	if err := fs.Parse(flags); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printFlagHelp(fs)
		}
		return nil, err
	}
	return pos, nil
}

func printFlagHelp(fs *flag.FlagSet) {
	fs.SetOutput(os.Stdout)
	fmt.Printf("flags for kite %s:\n", fs.Name())
	fs.PrintDefaults()
}

func cwd() string {
	d, err := os.Getwd()
	if err != nil {
		return "."
	}
	return d
}
