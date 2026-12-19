package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/devmoos/kite/internal/skills"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"golang.org/x/term"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/auditexport"
	"github.com/devmoos/kite/internal/bots"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/cost"
	"github.com/devmoos/kite/internal/mcp"
	"github.com/devmoos/kite/internal/memory"
	"github.com/devmoos/kite/internal/sandbox"
	"github.com/devmoos/kite/internal/server"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/ui"
	"github.com/devmoos/kite/internal/vault"
	"github.com/devmoos/kite/internal/version"
)

func init() {
	register(command{name: "sessions", summary: "list recent sessions", usage: "sessions [--limit N]", run: cmdSessions})
	register(command{name: "show", summary: "show a session's event log", usage: "show <session-id> [-v]", run: cmdShow})
	register(command{name: "diff", summary: "show the file changes of a session", usage: "diff <session-id>", run: cmdDiff})
	register(command{name: "check", summary: "re-verify a session's trajectory against its invariants (offline, from the event log)", usage: "check <session-id> [--program] [--json]", run: cmdCheck})
	register(command{name: "cost", summary: "cost dashboard: per session, model, provider, day", usage: "cost [--session id] [--days N]", run: cmdCost})
	register(command{name: "audit", summary: "permission log (every policy decision)", usage: "audit [--session id] [--limit N] | audit verify [--head file] | audit export [--out file] [--after N] | audit export --to <dir|https address|syslog+tls://host>", run: cmdAudit})
	register(command{name: "db", summary: "copies of the database made before an update", usage: "db backups | db prune-backups [--keep N]", run: cmdDB})
	register(command{name: "auth", summary: "manage model provider API keys (stored encrypted, locally)", usage: "auth set <provider> | auth list | auth remove <provider>", run: cmdAuth})
	register(command{name: "secrets", summary: "manage plugin secrets in the local vault", usage: "secrets set <name> | list | remove <name> | lock | unlock | passwd | rotate | keychain [on|off] | export --out <file> | import <file> [--overwrite]", run: cmdSecrets})
	register(command{name: "skills", summary: "list or create skills (instructions the agent loads on demand)", usage: "skills list | new <name> [--user] [--description <text>] | show <name>", run: cmdSkills})
	register(command{name: "models", summary: "list models, prices, tiers and availability", usage: "models [--check]", run: cmdModels})
	register(command{name: "config", summary: "show or change configuration", usage: "config [path | show | set <key> <value>]", run: cmdConfig})
	register(command{name: "plugin", summary: "manage MCP plugins", usage: "plugin add <name> | add <name> --command <cmd> [--args a,b] [--permissions network,secrets:x] | list | catalog | remove <name> | permissions <name> | tools <name> | enable <name> | disable <name>", run: cmdPlugin})
	register(command{name: "plugins", summary: "alias for `plugin list`", usage: "plugins", run: func(ctx context.Context, app *App, args []string) error {
		return cmdPlugin(ctx, app, append([]string{"list"}, args...))
	}})
	register(command{name: "serve", summary: "start the HTTP API and web dashboard", usage: "serve [--addr 127.0.0.1:7878]", run: cmdServe})
	register(command{name: "keys", summary: "manage API keys for the HTTP API", usage: "keys create <name> [--role admin|operator|viewer] [--tenant <name>] | keys list | keys role <id|prefix> <admin|operator|viewer> | keys revoke <id|prefix> | keys budget <id|prefix> <usd>", run: cmdKeys})
	register(command{name: "users", summary: "accounts that sign in to the dashboard with a password", usage: "users add <email> [--role admin|operator|viewer] [--password-env NAME] | users invite [email] [--role ...] | users reset <email> | users list | users password <email> [--password-env NAME] | users unlock <email> | users remove <email>", run: cmdUsers})
	register(command{name: "init", summary: "set up Kite in this project (.kite/project.yaml, KITE.md)", usage: "init [--template nextjs|python-api|landing|data|go]", run: cmdInit})
	register(command{name: "doctor", summary: "check configuration, keys, shell and sandbox", usage: "doctor", run: cmdDoctor})
	register(command{name: "memory", summary: "show or edit persistent project memory", usage: "memory [list] | memory add <kind> \"<text>\" | memory forget <id>", run: cmdMemory})
	register(command{name: "feedback", summary: "teach Kite a lesson for this project (procedural memory)", usage: `feedback "<lesson>"`, run: cmdFeedback})
}

// ---------- sessions / show / diff ----------

func cmdSessions(ctx context.Context, app *App, args []string) error {
	fs := flag.NewFlagSet("sessions", flag.ContinueOnError)
	limit := fs.Int("limit", 20, "number of sessions")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	list, err := app.Store.ListSessions(ctx, *limit, "")
	if err != nil {
		return err
	}
	if len(list) == 0 {
		fmt.Println("no sessions yet — try: kite run \"<task>\"")
		return nil
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSTATUS\tMODE\tCOST\tUPDATED\tTITLE")
	for _, s := range list {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", s.ID, s.Status, s.Mode, cost.Format(s.CostUSD), s.UpdatedAt.Format("01-02 15:04"), truncate(s.Title, 60))
	}
	return tw.Flush()
}

func cmdShow(ctx context.Context, app *App, args []string) error {
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	verbose := fs.Bool("v", false, "verbose")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return errors.New("usage: kite show <session-id>")
	}
	sess, err := app.Store.GetSession(ctx, pos[0])
	if err != nil {
		return err
	}
	fmt.Printf("%s  %s\n%s · %s · %s · %s\n\n", sess.ID, sess.Title, sess.Workspace, sess.Status, sess.Mode, cost.Format(sess.CostUSD))
	evs, err := app.Store.ListEvents(ctx, sess.ID, 0, 100000)
	if err != nil {
		return err
	}
	r := ui.NewRenderer(*verbose, false)
	for _, e := range evs {
		var data map[string]any
		_ = json.Unmarshal(e.Data, &data)
		switch e.Type {
		case "assistant":
			fmt.Println(data["content"])
		case "spec":
			fmt.Printf("◆ intent: %v\n", nested(data, "spec", "goal"))
			if *verbose {
				fmt.Print(data["formal"])
			}
		case "plan", "foresight", "memory":
			fmt.Printf("%s: %s\n", e.Type, compactJSON(e.Data, 300))
		case "done":
			fmt.Printf("\n%s · %v steps · %s\n", data["state"], data["steps"], cost.Format(toF(data["cost_usd"])))
		default:
			r.Handle(agent.Event{Type: e.Type, Data: data, Time: e.Time})
		}
	}
	return nil
}

func cmdCheck(ctx context.Context, app *App, args []string) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	program := fs.Bool("program", false, "print the logic program (rules) that was checked")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	id, rest := splitID(args)
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if id == "" && fs.NArg() > 0 {
		id = fs.Arg(0)
	}
	if id == "" {
		return errors.New("usage: kite check <session-id> [--program] [--json]")
	}
	sess, err := app.Store.GetSession(ctx, id)
	if err != nil {
		return err
	}
	rep, err := agent.CheckSession(ctx, app.Store, sess.ID)
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(app.Out)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	fmt.Fprintf(app.Out, "session   %s\nfacts     %d\nrules     %d\n", sess.ID, rep.Facts, rep.Rules)
	if len(rep.Invariants) > 0 {
		fmt.Fprintf(app.Out, "invariants %s\n", strings.Join(rep.Invariants, ", "))
	}
	if *program {
		fmt.Fprintf(app.Out, "\n%s\n", rep.Program)
	}
	if rep.OK {
		fmt.Fprintln(app.Out, "\nOK: no invariant is violated")
		return nil
	}
	fmt.Fprintf(app.Out, "\n%s\n", rep.Text())
	return exitError(1)
}

// splitID takes a leading positional argument so flags may follow it.
func splitID(args []string) (string, []string) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return args[0], args[1:]
	}
	return "", args
}

func cmdDiff(ctx context.Context, app *App, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: kite diff <session-id>")
	}
	sess, err := app.Store.GetSession(ctx, args[0])
	if err != nil {
		return err
	}
	evs, err := app.Store.ListEvents(ctx, sess.ID, 0, 100000)
	if err != nil {
		return err
	}
	var latest json.RawMessage
	for _, e := range evs {
		if e.Type == "changes" {
			latest = e.Data
		}
	}
	if latest == nil {
		fmt.Println("no file changes recorded for this session")
		return nil
	}
	var ch struct {
		Files []struct {
			Diff string `json:"diff"`
		} `json:"files"`
	}
	if err := json.Unmarshal(latest, &ch); err != nil {
		return err
	}
	for _, f := range ch.Files {
		ui.PrintDiff(os.Stdout, f.Diff)
	}
	return nil
}

// ---------- cost / audit ----------

func cmdCost(ctx context.Context, app *App, args []string) error {
	fs := flag.NewFlagSet("cost", flag.ContinueOnError)
	session := fs.String("session", "", "only this session (and its subagents)")
	days := fs.Int("days", 30, "look back this many days")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if *session == "" && len(pos) > 0 {
		*session = pos[0]
	}
	if *session != "" {
		s, err := app.Store.GetSession(ctx, *session)
		if err != nil {
			return err
		}
		return printCost(ctx, app, s.ID, 0)
	}
	return printCost(ctx, app, "", *days)
}

func printCost(ctx context.Context, app *App, sessionID string, days int) error {
	f := store.CostFilter{SessionID: sessionID}
	if days > 0 {
		f.Since = time.Now().AddDate(0, 0, -days)
	}
	total, err := app.Store.CostBy(ctx, "total", f)
	if err != nil {
		return err
	}
	if len(total) == 0 {
		fmt.Println("no model usage recorded yet")
		return nil
	}
	t := total[0]
	scope := "session " + sessionID
	if sessionID == "" {
		scope = fmt.Sprintf("last %d days", days)
	}
	fmt.Printf("%s: %s · %d calls · %d in (%.0f%% cached) · %d out · p95 %.1fs\n\n", scope, cost.Format(t.CostUSD), t.Calls,
		t.PromptTokens, t.CacheHitRate()*100, t.CompletionTokens, float64(t.P95LatencyMs)/1000)
	groups := []string{"model", "provider"}
	if sessionID == "" {
		groups = append(groups, "day", "session")
	}
	for _, g := range groups {
		rows, err := app.Store.CostBy(ctx, g, f)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', tabwriter.AlignRight)
		fmt.Fprintf(tw, "%s\tcalls\tin\tcached\tout\tp95\tcost\t\n", strings.ToUpper(g))
		for i, r := range rows {
			if g == "session" && i >= 10 {
				break
			}
			p95 := "—"
			if r.P95LatencyMs > 0 {
				p95 = fmt.Sprintf("%.1fs", float64(r.P95LatencyMs)/1000)
			}
			fmt.Fprintf(tw, "%s\t%d\t%d\t%.0f%%\t%d\t%s\t%s\t\n", r.Key, r.Calls, r.PromptTokens, r.CacheHitRate()*100, r.CompletionTokens, p95, cost.Format(r.CostUSD))
		}
		_ = tw.Flush()
		fmt.Println()
	}
	b := app.Cfg.Budget
	if sessionID == "" && b.DailyUSD > 0 {
		today, _ := app.Store.SpentSince(ctx, startOfToday())
		fmt.Printf("today: %s of %s daily budget\n", cost.Format(today), cost.Format(b.DailyUSD))
	}
	return nil
}

func startOfToday() time.Time {
	y, m, d := time.Now().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.Local)
}

func cmdAudit(ctx context.Context, app *App, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "verify":
			return auditVerify(ctx, app, args[1:])
		case "export":
			return auditExport(ctx, app, args[1:])
		}
	}
	fs := flag.NewFlagSet("audit", flag.ContinueOnError)
	session := fs.String("session", "", "only this session")
	limit := fs.Int("limit", 50, "entries")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	id := ""
	if *session != "" {
		s, err := app.Store.GetSession(ctx, *session)
		if err != nil {
			return err
		}
		id = s.ID
	}
	recs, err := app.Store.ListAudit(ctx, id, *limit)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "TIME\tSESSION\tDECISION\tBY\tACTION\tREASON\tOUTCOME")
	for _, r := range recs {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Time.Format("01-02 15:04:05"), truncate(r.SessionID, 16), r.Decision, r.DecidedBy,
			truncate(r.Summary, 50), truncate(r.Reason, 50), truncate(r.Outcome, 30))
	}
	return tw.Flush()
}

// ---------- auth / secrets ----------

func cmdAuth(ctx context.Context, app *App, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	creds := vault.NewCredentials(app.Cfg, app.Vault)
	switch args[0] {
	case "list":
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "PROVIDER\tSTATUS\tSOURCE\tBASE URL")
		for _, p := range sortedKeys(app.Cfg.Providers) {
			_, src, ok := creds.Key(p)
			status := "missing"
			if ok {
				status = "ready"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", p, status, src, app.Cfg.Providers[p].BaseURL)
		}
		return tw.Flush()
	case "set", "add", "login":
		if len(args) < 2 {
			return fmt.Errorf("usage: kite auth set <provider>   (providers: %s)", strings.Join(sortedKeys(app.Cfg.Providers), ", "))
		}
		p := args[1]
		if _, ok := app.Cfg.Providers[p]; !ok {
			return fmt.Errorf("unknown provider %q (add it under providers: in %s)", p, app.Cfg.Path())
		}
		key, err := readSecret(fmt.Sprintf("API key for %s: ", p))
		if err != nil {
			return err
		}
		if err := app.Vault.Set(vault.ProviderSecret(p), key); err != nil {
			return err
		}
		fmt.Printf("saved %s key to the local encrypted vault (%s)\n", p, app.Dir)
		return nil
	case "remove", "rm", "logout":
		if len(args) < 2 {
			return errors.New("usage: kite auth remove <provider>")
		}
		ok, err := app.Vault.Delete(vault.ProviderSecret(args[1]))
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("no stored key for %s", args[1])
		}
		fmt.Println("removed")
		return nil
	}
	return fmt.Errorf("unknown auth subcommand %q", args[0])
}

func cmdSecrets(ctx context.Context, app *App, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch args[0] {
	case "lock":
		if app.Vault.Locked() {
			return errors.New("the vault already has a passphrase; change it with `kite secrets passwd`")
		}
		next, err := newPassphrase()
		if err != nil {
			return err
		}
		if err := app.Vault.SetPassphrase("", next); err != nil {
			return err
		}
		fmt.Println("vault locked: Kite now asks for the passphrase when it starts (or reads KITE_PASSPHRASE)")
		return nil
	case "unlock":
		if !app.Vault.Locked() {
			fmt.Println("the vault has no passphrase")
			return nil
		}
		old, err := readSecret("passphrase: ")
		if err != nil {
			return err
		}
		if err := app.Vault.SetPassphrase(old, ""); err != nil {
			return err
		}
		fmt.Println("passphrase removed: the vault key is a plain file again (still only readable by you)")
		return nil
	case "passwd":
		old := ""
		if app.Vault.Locked() {
			var err error
			if old, err = readSecret("current passphrase: "); err != nil {
				return err
			}
		}
		next, err := newPassphrase()
		if err != nil {
			return err
		}
		if err := app.Vault.SetPassphrase(old, next); err != nil {
			return err
		}
		fmt.Println("passphrase set")
		return nil
	case "keychain":
		name := vault.KeychainName()
		sub := "status"
		if len(args) > 1 {
			sub = args[1]
		}
		switch sub {
		case "status":
			switch {
			case runtime.GOOS == "windows":
				fmt.Println("On Windows the master key is already bound to your account (DPAPI); there is nothing to turn on.")
			case app.Vault.Locked():
				fmt.Println("The vault has a passphrase; whether the key is also under the OS keychain shows once it is unlocked.")
			case app.Vault.InKeychain():
				fmt.Printf("The master key is kept under the %s.\n", name)
			case name == "":
				fmt.Println("No OS keychain Kite can use was found (macOS: /usr/bin/security; Linux: secret-tool with a running Secret Service). The master key is in master.key, readable by your user only.")
			default:
				fmt.Printf("The master key is in master.key, readable by your user only. `kite secrets keychain on` moves it under the %s.\n", name)
			}
			return nil
		case "on", "off":
			if err := app.Vault.UseKeychain(sub == "on"); err != nil {
				return err
			}
			if sub == "on" {
				fmt.Printf("The master key is now kept under the %s. A copy of the Kite directory alone no longer opens the vault; neither does this directory on another machine or account. Keep an export (kite secrets export) if you need to move.\n", name)
			} else {
				fmt.Println("The master key is back in master.key, and the keychain item is removed.")
			}
			return nil
		}
		return errors.New("usage: kite secrets keychain [status|on|off]")
	case "rotate":
		pass := ""
		if app.Vault.Locked() {
			var err error
			if pass = os.Getenv("KITE_PASSPHRASE"); pass == "" {
				if pass, err = readSecret("passphrase: "); err != nil {
					return err
				}
			}
		}
		n, err := app.Vault.Rotate(pass)
		if err != nil {
			return err
		}
		fmt.Printf("new master key; %d encrypted file(s) written again under it. Restart Kite if it is running: a running server with a passphrase still holds the old key.\n", n)
		return nil
	case "export":
		fs := flag.NewFlagSet("secrets export", flag.ContinueOnError)
		out := fs.String("out", "kite-secrets.kitevault", "file to write")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if !unlockOrFail(app) {
			return vault.ErrLocked
		}
		pass, err := newPassphrase()
		if err != nil {
			return err
		}
		data, err := app.Vault.Export(pass)
		if err != nil {
			return err
		}
		if err := os.WriteFile(*out, data, 0o600); err != nil {
			return err
		}
		fmt.Printf("wrote %s (encrypted with the passphrase you entered)\n", *out)
		return nil
	case "import":
		fs := flag.NewFlagSet("secrets import", flag.ContinueOnError)
		overwrite := fs.Bool("overwrite", false, "replace secrets that already exist")
		var file string
		rest := args[1:]
		if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
			file, rest = rest[0], rest[1:]
		}
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if file == "" && fs.NArg() > 0 {
			file = fs.Arg(0)
		}
		if file == "" {
			return errors.New("usage: kite secrets import <file> [--overwrite]")
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		if !unlockOrFail(app) {
			return vault.ErrLocked
		}
		pass, err := readSecret("passphrase of the export: ")
		if err != nil {
			return err
		}
		n, err := app.Vault.Import(data, pass, *overwrite)
		if err != nil {
			return err
		}
		fmt.Printf("imported %d secrets\n", n)
		return nil
	case "list":
		if !unlockOrFail(app) {
			return vault.ErrLocked
		}
		names, err := app.Vault.Names()
		if err != nil {
			return err
		}
		if len(names) == 0 {
			fmt.Println("vault is empty")
		}
		usage, _ := app.Store.SecretUsageByName(ctx)
		for _, n := range names {
			if u, ok := usage[n]; ok {
				fmt.Printf("%-28s used %d×, last %s for %s\n", n, u.Uses, u.Last.At.Format("2006-01-02 15:04"), u.Last.Target)
			} else {
				fmt.Println(n)
			}
		}
		if app.Vault.Locked() {
			fmt.Println("(protected by a passphrase)")
		}
		return nil
	case "set":
		if len(args) < 2 {
			return errors.New("usage: kite secrets set <name>")
		}
		if !unlockOrFail(app) {
			return vault.ErrLocked
		}
		v, err := readSecret(fmt.Sprintf("value for %s: ", args[1]))
		if err != nil {
			return err
		}
		if err := app.Vault.Set(args[1], v); err != nil {
			return err
		}
		fmt.Println("saved")
		return nil
	case "remove", "rm":
		if len(args) < 2 {
			return errors.New("usage: kite secrets remove <name>")
		}
		if !unlockOrFail(app) {
			return vault.ErrLocked
		}
		ok, err := app.Vault.Delete(args[1])
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("no secret named %s", args[1])
		}
		fmt.Println("removed")
		return nil
	}
	return fmt.Errorf("unknown secrets subcommand %q", args[0])
}

// promptUnlock asks for the vault passphrase when the vault is locked and
// someone is at the terminal. Without a terminal the vault stays locked and
// whatever needs a secret says so.
func promptUnlock(app *App) {
	if app.Vault == nil || app.Vault.Unlocked() || !isTerminal(os.Stdin) {
		return
	}
	for i := 0; i < 3; i++ {
		pass, err := readSecret("vault passphrase: ")
		if err != nil {
			return
		}
		if err := app.Vault.Unlock(pass); err == nil {
			return
		}
		fmt.Fprintln(os.Stderr, "wrong passphrase")
	}
}

func unlockOrFail(app *App) bool {
	if app.Vault.Unlocked() {
		return true
	}
	if isTerminal(os.Stdin) {
		promptUnlock(app)
	} else if line, err := bufio.NewReader(os.Stdin).ReadString('\n'); err == nil || line != "" {
		_ = app.Vault.Unlock(strings.TrimSpace(line))
	}
	return app.Vault.Unlocked()
}

func newPassphrase() (string, error) {
	a, err := readSecret("new passphrase (8+ characters): ")
	if err != nil {
		return "", err
	}
	if isTerminal(os.Stdin) {
		b, err := readSecret("again: ")
		if err != nil {
			return "", err
		}
		if a != b {
			return "", errors.New("the two entries differ")
		}
	}
	return a, nil
}

func readSecret(prompt string) (string, error) {
	if isTerminal(os.Stdin) {
		fmt.Fprint(os.Stderr, prompt)
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		s := strings.TrimSpace(string(b))
		if s == "" {
			return "", errors.New("nothing entered")
		}
		return s, nil
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", errors.New("no value on stdin")
	}
	s := strings.TrimSpace(line)
	if s == "" {
		return "", errors.New("empty value")
	}
	return s, nil
}

// ---------- models / config ----------

func cmdModels(ctx context.Context, app *App, args []string) error {
	fs := flag.NewFlagSet("models", flag.ContinueOnError)
	check := fs.Bool("check", false, "ping each available provider")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	creds := vault.NewCredentials(app.Cfg, app.Vault)
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ALIAS\tPROVIDER\tMODEL ID\tCONTEXT\tIN $/M\tCACHED\tOUT $/M\tTIERS\tKEY")
	for _, n := range app.Cfg.ModelNames() {
		m := app.Cfg.Models[n]
		var tiers []string
		for _, t := range sortedKeys(app.Cfg.Tiers) {
			for _, x := range app.Cfg.Tiers[t] {
				if x == n {
					tiers = append(tiers, t)
				}
			}
		}
		key := "missing"
		if creds.Has(m.Provider) {
			key = "ready"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%.4g\t%.4g\t%.4g\t%s\t%s\n", n, m.Provider, m.ID, m.ContextWindow, m.Price.Input, m.Price.CachedInput, m.Price.Output, strings.Join(tiers, ","), key)
	}
	_ = tw.Flush()
	fmt.Printf("\ndefault mode: %s · prices are USD per 1M tokens from %s — verify them with your provider\n", app.Cfg.DefaultMode, app.Cfg.Path())
	if *check {
		fmt.Println()
		for _, p := range sortedKeys(app.Cfg.Providers) {
			key, _, ok := creds.Key(p)
			if !ok {
				continue
			}
			status := pingProvider(ctx, app.Cfg.Providers[p], key)
			fmt.Printf("%-12s %s\n", p, status)
		}
	}
	return nil
}

func pingProvider(ctx context.Context, p config.Provider, key string) string {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(p.BaseURL, "/")+"/models", nil)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "unreachable: " + err.Error()
	}
	resp.Body.Close()
	return fmt.Sprintf("HTTP %d in %dms", resp.StatusCode, time.Since(start).Milliseconds())
}

func cmdConfig(ctx context.Context, app *App, args []string) error {
	if len(args) == 0 || args[0] == "path" {
		fmt.Println(app.Cfg.Path())
		return nil
	}
	switch args[0] {
	case "show":
		data, err := os.ReadFile(app.Cfg.Path())
		if err != nil {
			return err
		}
		os.Stdout.Write(data)
		return nil
	case "set":
		if len(args) < 3 {
			return errors.New("usage: kite config set <key> <value>  (keys: default_mode, permission, network, budget.per_task_usd, budget.daily_usd, server.addr, sandbox.isolation, agent.max_steps, agent.auto_verify)")
		}
		k, v := args[1], args[2]
		c := app.Cfg
		var err error
		switch k {
		case "default_mode":
			c.DefaultMode = v
		case "permission", "policy.permission":
			c.Policy.Permission = v
		case "network", "policy.network":
			c.Policy.Network, err = strconv.ParseBool(v)
		case "budget.per_task_usd":
			c.Budget.PerTaskUSD, err = strconv.ParseFloat(v, 64)
		case "budget.daily_usd":
			c.Budget.DailyUSD, err = strconv.ParseFloat(v, 64)
		case "server.addr":
			c.Server.Addr = v
		case "sandbox.isolation":
			c.Sandbox.Isolation = v
		case "agent.max_steps":
			c.Agent.MaxSteps, err = strconv.Atoi(v)
		case "agent.auto_verify":
			c.Agent.AutoVerify, err = strconv.ParseBool(v)
		default:
			return fmt.Errorf("unsupported key %q; edit %s directly", k, c.Path())
		}
		if err != nil {
			return fmt.Errorf("invalid value for %s: %w", k, err)
		}
		if err := c.Validate(); err != nil {
			return err
		}
		if err := c.Save(); err != nil {
			return err
		}
		fmt.Printf("%s = %s\n", k, v)
		return nil
	}
	return fmt.Errorf("unknown config subcommand %q", args[0])
}

// ---------- plugins ----------

func cmdPlugin(ctx context.Context, app *App, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch args[0] {
	case "list":
		ms, bad, err := mcp.LoadUsableManifests(app.Dir)
		if err != nil {
			return err
		}
		for _, e := range bad {
			fmt.Fprintf(os.Stderr, "skipped a broken manifest: %v\n", e)
		}
		if len(ms) == 0 {
			fmt.Printf("no plugins installed. Available: %s\ninstall with: kite plugin add <name>\n", strings.Join(mcp.CatalogNames(), ", "))
			return nil
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tENABLED\tPERMISSIONS\tCOMMAND")
		for _, m := range ms {
			fmt.Fprintf(tw, "%s\t%v\t%s\t%s\n", m.Name, m.Enabled, strings.Join(m.Permissions, ","), truncate(pluginTarget(m), 60))
		}
		return tw.Flush()
	case "catalog":
		for _, n := range mcp.CatalogNames() {
			m := mcp.Catalog[n]
			fmt.Printf("%-11s %s\n", n, m.Description)
		}
		return nil
	case "add", "install":
		fs := flag.NewFlagSet("plugin add", flag.ContinueOnError)
		command := fs.String("command", "", "command that starts the MCP server (custom plugin)")
		argList := fs.String("args", "", "comma-separated arguments")
		perms := fs.String("permissions", "", "comma-separated permissions, e.g. network,secrets:my_token")
		env := fs.String("env", "", "comma-separated KEY=value (use secret:<name> for vault secrets)")
		readonly := fs.String("readonly", "", "comma-separated tools that may run without approval")
		remoteURL := fs.String("url", "", "address of an MCP server reached over HTTP (instead of --command)")
		headers := fs.String("header", "", "comma-separated Name=value sent to --url (use secret:<name> for vault secrets)")
		pos, err := parseFlags(fs, args[1:])
		if err != nil {
			return err
		}
		if len(pos) == 0 {
			return fmt.Errorf("usage: kite plugin add <name> (catalog: %s)", strings.Join(mcp.CatalogNames(), ", "))
		}
		name := pos[0]
		var m mcp.Manifest
		if *remoteURL != "" {
			m = mcp.Manifest{Name: name, Version: "1.0.0", URL: *remoteURL, Permissions: splitList(*perms), ReadOnlyTools: splitList(*readonly)}
			if !m.NeedsNetwork() {
				m.Permissions = append([]string{"network"}, m.Permissions...)
			}
			for _, kv := range splitList(*headers) {
				k, v, ok := strings.Cut(kv, "=")
				if !ok {
					return fmt.Errorf("--header entries must be Name=value")
				}
				if m.Headers == nil {
					m.Headers = map[string]string{}
				}
				m.Headers[k] = v
			}
			if *command != "" {
				return fmt.Errorf("give --command or --url, not both")
			}
		} else if *command != "" {
			m = mcp.Manifest{Name: name, Version: "1.0.0", Command: *command, Args: splitList(*argList), Permissions: splitList(*perms), ReadOnlyTools: splitList(*readonly)}
			if *env != "" {
				m.Env = map[string]string{}
				for _, kv := range splitList(*env) {
					k, v, ok := strings.Cut(kv, "=")
					if !ok {
						return fmt.Errorf("--env entries must be KEY=value")
					}
					m.Env[k] = v
				}
			}
		} else {
			cat, ok := mcp.Catalog[name]
			if !ok {
				return fmt.Errorf("%q is not in the catalog (%s); for a custom server use --command or --url", name, strings.Join(mcp.CatalogNames(), ", "))
			}
			m = cat
		}
		m.Enabled = true
		if err := mcp.SaveManifest(app.Dir, &m); err != nil {
			return err
		}
		fmt.Printf("installed plugin %s\n", m.Name)
		printPermissions(&m)
		if m.Setup != "" {
			fmt.Println("setup:", m.Setup)
		}
		for _, s := range m.Secrets() {
			if _, ok, _ := app.Vault.Get(s); !ok {
				fmt.Printf("missing secret: kite secrets set %s\n", s)
			}
		}
		return nil
	case "remove", "rm", "uninstall":
		if len(args) < 2 {
			return errors.New("usage: kite plugin remove <name>")
		}
		if err := mcp.RemoveManifest(app.Dir, args[1]); err != nil {
			return err
		}
		fmt.Println("removed", args[1])
		return nil
	case "permissions", "tools", "enable", "disable":
		if len(args) < 2 {
			return fmt.Errorf("usage: kite plugin %s <name>", args[0])
		}
		m, err := findPlugin(app, args[1])
		if err != nil {
			return err
		}
		switch args[0] {
		case "permissions":
			printPermissions(m)
		case "enable", "disable":
			m.Enabled = args[0] == "enable"
			if err := mcp.SaveManifest(app.Dir, m); err != nil {
				return err
			}
			fmt.Printf("%s %sd\n", m.Name, args[0])
		case "tools":
			ws, err := sandbox.NewWorkspace(cwd())
			if err != nil {
				return err
			}
			m.Enabled = true
			iso := &mcp.Isolation{Mode: app.Cfg.PluginIsolation(), Hidden: []string{app.Dir}, Writable: app.Cfg.Sandbox.Writable, AllowUnisolated: app.Cfg.Plugins.AllowUnisolated}
			mgr := mcp.StartAllIn(ctx, iso, []*mcp.Manifest{m}, ws, func(n string) (string, bool) {
				v, ok, err := app.Vault.Get(n)
				return v, ok && err == nil
			})
			defer mgr.Close()
			for _, e := range mgr.Errors {
				fmt.Fprintln(os.Stderr, e)
			}
			for _, t := range mgr.Tools() {
				d := t.Def()
				fmt.Printf("%-50s %s\n", d.Function.Name, truncate(d.Function.Description, 90))
			}
		}
		return nil
	}
	return fmt.Errorf("unknown plugin subcommand %q", args[0])
}

func findPlugin(app *App, name string) (*mcp.Manifest, error) {
	ms, _, err := mcp.LoadUsableManifests(app.Dir)
	if err != nil {
		return nil, err
	}
	for _, m := range ms {
		if m.Name == name {
			return m, nil
		}
	}
	return nil, fmt.Errorf("plugin %q is not installed", name)
}

// pluginTarget is what a plugin is: the command that starts it or the address
// it is reached at.
func pluginTarget(m *mcp.Manifest) string {
	if m.URL != "" {
		return m.URL
	}
	return m.Command + " " + strings.Join(m.Args, " ")
}

func printPermissions(m *mcp.Manifest) {
	if m.URL != "" {
		fmt.Printf("  url:          %s\n", m.URL)
	} else {
		fmt.Printf("  command:      %s %s\n", m.Command, strings.Join(m.Args, " "))
	}
	perms := strings.Join(m.Permissions, ", ")
	if perms == "" {
		perms = "none"
	}
	fmt.Printf("  permissions:  %s\n", perms)
	if m.URL == "" {
		if m.MayWrite() {
			fmt.Println("  workspace:    may change files (not .git or .kite)")
		} else {
			fmt.Println("  workspace:    read-only (add the \"write\" permission to let it change files)")
		}
	}
	ro := strings.Join(m.ReadOnlyTools, ", ")
	if ro == "" {
		ro = "none (every call needs approval in workspace-write mode)"
	}
	fmt.Printf("  no-approval:  %s\n", ro)
	if len(m.Tools) > 0 {
		fmt.Printf("  exposed:      %s\n", strings.Join(m.Tools, ", "))
	}
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ---------- serve / keys ----------

func cmdServe(ctx context.Context, app *App, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", app.Cfg.Server.Addr, "listen address")
	tlsCert := fs.String("tls-cert", app.Cfg.Server.TLSCert, "PEM certificate file; with --tls-key the server speaks HTTPS")
	tlsKey := fs.String("tls-key", app.Cfg.Server.TLSKey, "PEM private key file")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		return err
	}
	if (*tlsCert == "") != (*tlsKey == "") {
		return errors.New("--tls-cert and --tls-key go together")
	}
	useTLS := *tlsCert != ""
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		fmt.Fprintf(os.Stderr, "warning: listening on %s exposes Kite beyond this machine. Use strong API keys, and TLS: server.tls_cert with server.tls_key, or a TLS proxy named in server.trusted_proxies.\n", *addr)
	}
	n, err := app.Store.CountActiveAPIKeys(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		k, token, err := app.Store.CreateAPIKey(ctx, "default")
		if err != nil {
			return err
		}
		if fi, serr := os.Stdout.Stat(); serr == nil && fi.Mode()&os.ModeCharDevice != 0 {
			fmt.Printf("created API key %q (shown once, store it safely):\n\n  %s\n\n", k.Name, token)
		} else {
			// Not a terminal: the output goes to a log (the journal of a
			// service), which is no place for a key. It is left in a file
			// only the owner reads.
			p := filepath.Join(app.Dir, "first-api-key.txt")
			if werr := os.WriteFile(p, []byte(token+"\n"), 0o600); werr != nil {
				return fmt.Errorf("save the first API key: %w", werr)
			}
			fmt.Printf("created API key %q; it is in %s (read it, then delete the file)\n", k.Name, p)
		}
	}
	srv := server.New(agent.Deps{Config: app.Cfg, Store: app.Store, Vault: app.Vault, KiteDir: app.Dir})
	srv.StartBackground(ctx)
	hs := &http.Server{Addr: *addr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second,
		// a request is read within a minute; answers get their deadline in
		// the handler, which leaves event streams open
		ReadTimeout: time.Minute, IdleTimeout: 2 * time.Minute}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	fmt.Printf("Kite %s API and dashboard on %s://%s\n", version.Version, map[bool]string{false: "http", true: "https"}[useTLS], ln.Addr())
	botCtx, stopBots := context.WithCancel(ctx)
	defer stopBots()
	for _, line := range bots.Start(botCtx, app.Cfg.Bots, srv, app.Store, app.Vault) {
		fmt.Println(line)
	}
	sig := make(chan os.Signal, 1)
	// a service manager ends a service with SIGTERM: the runs are cancelled
	// and saved the same way as with Ctrl+C
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case <-sig:
		case <-ctx.Done():
		}
		stopBots()
		srv.Shutdown()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
	}()
	if useTLS {
		// the files are read again when they change, so a renewed
		// certificate needs no restart
		certs, cerr := server.NewCertReloader(*tlsCert, *tlsKey)
		if cerr != nil {
			return fmt.Errorf("TLS certificate: %w", cerr)
		}
		hs.TLSConfig = certs.TLSConfig()
		err = hs.ServeTLS(ln, "", "")
	} else {
		err = hs.Serve(ln)
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func cmdKeys(ctx context.Context, app *App, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch args[0] {
	case "create", "new":
		fs := flag.NewFlagSet("keys create", flag.ContinueOnError)
		role := fs.String("role", "", "admin (default), operator (works with sessions) or viewer (reads)")
		tenant := fs.String("tenant", "", "put the key into a tenant of config.yaml (cannot be changed later)")
		pos, err := parseFlags(fs, args[1:])
		if err != nil {
			return err
		}
		name := "default"
		if len(pos) > 0 {
			name = pos[0]
		}
		if _, ok := app.Cfg.Tenants[*tenant]; *tenant != "" && !ok {
			return fmt.Errorf("no tenant %q in config.yaml; add it first:\n\ntenants:\n  %s:\n    workspace_roots: [<directory>]", *tenant, *tenant)
		}
		k, token, err := app.Store.CreateAPIKeyIn(ctx, *tenant, name, "", *role)
		if err != nil {
			return err
		}
		if k.Tenant != "" {
			defer fmt.Printf("\ntenant: %s (sees only this tenant's sessions; no apps, secrets or settings)\n", k.Tenant)
		}
		fmt.Printf("API key %q (%s) — shown once:\n\n  %s\n", k.Name, k.ID, token)
		if k.Role != "" {
			fmt.Printf("\nrole: %s\n", k.Role)
		}
		return nil
	case "role":
		if len(args) < 3 {
			return errors.New("usage: kite keys role <id|prefix> <admin|operator|viewer>")
		}
		ok, err := app.Store.SetAPIKeyRole(ctx, args[1], args[2])
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("no such key")
		}
		fmt.Printf("this key is now %s\n", args[2])
		return nil
	case "list":
		ks, err := app.Store.ListAPIKeys(ctx)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tNAME\tPREFIX\tCREATED\tLAST USED\tSTATUS\tDAILY BUDGET\tROLE\tTENANT")
		for _, k := range ks {
			last := "never"
			if !k.LastUsed.IsZero() {
				last = k.LastUsed.Format("2006-01-02 15:04")
			}
			status := "active"
			if k.Revoked {
				status = "revoked"
			}
			limit := "-"
			if k.BudgetUSDDaily > 0 {
				limit = cost.Format(k.BudgetUSDDaily)
			}
			role := k.Role
			if role == "" {
				role = store.RoleAdmin
			}
			fmt.Fprintf(tw, "%s\t%s\t%s…\t%s\t%s\t%s\t%s\t%s\t%s\n", k.ID, k.Name, k.Prefix, k.CreatedAt.Format("2006-01-02"), last, status, limit, role, k.Tenant)
		}
		return tw.Flush()
	case "budget":
		if len(args) < 3 {
			return errors.New("usage: kite keys budget <id|prefix> <usd per day, 0 for no limit>")
		}
		usd, err := strconv.ParseFloat(strings.TrimPrefix(args[2], "$"), 64)
		if err != nil || usd < 0 {
			return errors.New("the budget must be a number of dollars, 0 or more")
		}
		ok, err := app.Store.SetAPIKeyBudget(ctx, args[1], usd)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("no such key")
		}
		if usd == 0 {
			fmt.Println("no daily limit for this key")
		} else {
			fmt.Printf("this key may spend %s a day\n", cost.Format(usd))
		}
		return nil
	case "revoke":
		if len(args) < 2 {
			return errors.New("usage: kite keys revoke <id|prefix>")
		}
		ok, err := app.Store.RevokeAPIKey(ctx, args[1])
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("no such key")
		}
		fmt.Println("revoked")
		return nil
	}
	return fmt.Errorf("unknown keys subcommand %q", args[0])
}

// ---------- init / templates ----------

var templates = map[string]config.Project{
	"nextjs": {Template: "nextjs", Verify: []string{"npm run lint", "npx tsc --noEmit", "npm test --if-present"},
		Instructions: "Next.js (App Router) + TypeScript. Use server components by default, keep client components small, colocate tests, no new dependencies without asking."},
	"python-api": {Template: "python-api", Verify: []string{"ruff check .", "python -m pytest -q"},
		Instructions: "Python API (FastAPI style). Type-hint everything, validate input with pydantic models, keep handlers thin, add pytest tests for new endpoints."},
	"landing": {Template: "landing", Verify: []string{"npm run build --if-present"},
		Instructions: "Static landing page. Semantic HTML, accessible contrast and alt text, no layout shift, mobile first, minimal JavaScript."},
	"data": {Template: "data", Verify: []string{"python -m pytest -q"},
		Instructions: "Data analysis project. Never modify raw data in place; write outputs to ./output; make notebooks/scripts reproducible; state assumptions explicitly."},
	"go": {Template: "go", Verify: []string{"go build ./...", "go vet ./...", "go test ./..."},
		Instructions: "Go project. gofmt everything, wrap errors with context, table-driven tests, no global state."},
}

func cmdInit(ctx context.Context, app *App, args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	tpl := fs.String("template", "", "nextjs, python-api, landing, data, go")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	ws := cwd()
	var p config.Project
	if *tpl != "" {
		t, ok := templates[*tpl]
		if !ok {
			return fmt.Errorf("unknown template %q (nextjs, python-api, landing, data, go)", *tpl)
		}
		p = t
	} else {
		p.Verify = config.DetectVerify(ws)
	}
	if err := config.SaveProject(ws, &p); err != nil {
		return err
	}
	notes := ws + string(os.PathSeparator) + "KITE.md"
	if _, err := os.Stat(notes); errors.Is(err, os.ErrNotExist) {
		content := "# Project notes for Kite\n\nDescribe the project, conventions, and anything an agent must know.\nKite reads this file at the start of every session.\n"
		if err := os.WriteFile(notes, []byte(content), 0o644); err != nil {
			return err
		}
	}
	fmt.Printf("initialised Kite in %s\n  .kite/project.yaml  verify: %s\n  KITE.md             project notes for the agent\n", ws, strings.Join(p.Verify, " ; "))
	return nil
}

// ---------- doctor ----------

func cmdDoctor(ctx context.Context, app *App, args []string) error {
	c := ui.C()
	ok := func(b bool, msg string) {
		mark := c.Green() + "✔" + c.Reset()
		if !b {
			mark = c.Yellow() + "!" + c.Reset()
		}
		fmt.Printf("%s %s\n", mark, msg)
	}
	fmt.Printf("Kite %s on %s/%s\n", version.Version, runtime.GOOS, runtime.GOARCH)
	ok(true, "config: "+app.Cfg.Path())
	ok(app.Cfg.Validate() == nil, "config is valid")
	if err := agent.ValidateGraph(); err != nil {
		ok(false, err.Error())
	} else {
		ok(true, "task state machine verified (reachable, terminating, no unbounded cycles)")
	}
	creds := vault.NewCredentials(app.Cfg, app.Vault)
	ready := 0
	for _, p := range sortedKeys(app.Cfg.Providers) {
		if app.Cfg.Providers[p].Local {
			continue
		}
		if creds.Has(p) {
			ready++
		}
	}
	ok(ready > 0, fmt.Sprintf("%d cloud provider(s) with API keys (kite auth list)", ready))
	shell, _ := sandbox.Shell()
	ok(true, "shell: "+shell)
	_, gitErr := exec.LookPath("git")
	ok(gitErr == nil, "git available")
	if plan, err := sandbox.ResolveIsolation(app.Cfg.Sandbox.Isolation); err != nil {
		ok(false, "OS isolation: "+err.Error())
	} else if plan.Degraded {
		hint := map[string]string{"linux": " Install bubblewrap (apt install bubblewrap) to isolate commands; without it Kite uses Landlock where the kernel has it."}[runtime.GOOS]
		if plan.Mode != sandbox.IsolationNone {
			hint = ""
		}
		ok(false, "OS isolation: "+plan.Mode+". "+plan.Detail+"."+hint+" The policy gate still decides what runs.")
	} else {
		ok(true, fmt.Sprintf("OS isolation: %s (%s)", plan.Mode, plan.Detail))
	}
	ok(true, fmt.Sprintf("permission: %s · network: %v · budget: %s/task, %s/day", app.Cfg.Policy.Permission, app.Cfg.Policy.Network,
		cost.Format(app.Cfg.Budget.PerTaskUSD), cost.Format(app.Cfg.Budget.DailyUSD)))
	if v, err := app.Store.VerifyAudit(ctx); err != nil {
		ok(false, "audit log does not verify: "+err.Error())
	} else if v.Records > 0 {
		// the chain shows a change only against a head kept somewhere else
		last := auditexport.ReadLast(app.Dir)
		switch {
		case last == nil || last.Time.IsZero():
			ok(false, "audit log: no copy has been sent outside this machine (kite audit export --to <dir|https address>, or audit.export_to for kite serve)")
		case time.Since(last.Time) > 24*time.Hour:
			ok(false, fmt.Sprintf("audit log: the newest copy outside this machine is from %s (%s)", last.Time.Local().Format("2006-01-02 15:04"), last.To))
		default:
			ok(true, fmt.Sprintf("audit log: copied to %s at %s", last.To, last.Time.Local().Format("2006-01-02 15:04")))
		}
		if last != nil && last.Error != "" {
			ok(false, "audit log: the last attempt to copy it failed: "+last.Error)
		}
	}
	if bs, _ := store.SchemaBackups(filepath.Join(app.Dir, "kite.db")); len(bs) > 0 {
		ok(true, fmt.Sprintf("%d copy(ies) of the database from before an update (kite db backups); they keep what was deleted since", len(bs)))
	}
	ms, bad, err := mcp.LoadUsableManifests(app.Dir)
	ok(err == nil, fmt.Sprintf("%d plugin(s) installed", len(ms)))
	for _, e := range bad {
		ok(false, fmt.Sprintf("a plugin manifest is skipped: %v", e))
	}
	if status := pingProvider(ctx, app.Cfg.Providers["ollama"], ""); strings.HasPrefix(status, "HTTP 200") {
		ok(true, "Ollama reachable (local mode available)")
	} else {
		ok(false, "Ollama not reachable (local mode needs Ollama or vLLM)")
	}
	return nil
}

// ---------- memory / feedback ----------

func cmdMemory(ctx context.Context, app *App, args []string) error {
	ws, err := resolveWorkspace(cwd())
	if err != nil {
		return err
	}
	if len(args) == 0 || args[0] == "list" {
		return listMemory(ctx, app, ws)
	}
	switch args[0] {
	case "add":
		if len(args) < 3 {
			return errors.New(`usage: kite memory add <fact|decision|bug|preference|skill|lesson> "<text>"`)
		}
		id, err := memory.New(app.Store, ws, "").Remember(ctx, args[1], strings.Join(args[2:], " "), nil)
		if err != nil {
			return err
		}
		fmt.Printf("remembered #%d\n", id)
		return nil
	case "forget", "rm":
		if len(args) < 2 {
			return errors.New("usage: kite memory forget <id>")
		}
		id, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil {
			return err
		}
		ok, err := app.Store.DeleteMemory(ctx, id)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("no such memory")
		}
		fmt.Println("forgotten")
		return nil
	}
	return fmt.Errorf("unknown memory subcommand %q", args[0])
}

func listMemory(ctx context.Context, app *App, ws string) error {
	ms, err := app.Store.ListMemories(ctx, ws, nil, 200)
	if err != nil {
		return err
	}
	if len(ms) == 0 {
		fmt.Println("no memories for", ws)
		return nil
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tKIND\tSCORE\tUSES\tDATE\tCONTENT")
	for _, m := range ms {
		fmt.Fprintf(tw, "%d\t%s\t%.1f\t%d\t%s\t%s\n", m.ID, m.Kind, m.Score, m.Uses, m.CreatedAt.Format("2006-01-02"), truncate(m.Content, 90))
	}
	return tw.Flush()
}

func cmdFeedback(ctx context.Context, app *App, args []string) error {
	if len(args) == 0 {
		return errors.New(`usage: kite feedback "<what Kite should do differently in this project>"`)
	}
	ws, err := resolveWorkspace(cwd())
	if err != nil {
		return err
	}
	id, err := memory.New(app.Store, ws, "").Remember(ctx, memory.Lesson, strings.Join(args, " "), []string{"user-feedback"})
	if err != nil {
		return err
	}
	_ = app.Store.AdjustMemoryScore(ctx, id, 2) // user feedback outranks self-reflection
	fmt.Printf("lesson #%d saved; it will be part of Kite's instructions in this project\n", id)
	return nil
}

// ---------- helpers ----------

func resolveWorkspace(dir string) (string, error) {
	ws, err := sandbox.NewWorkspace(dir)
	if err != nil {
		return "", err
	}
	return ws.Root, nil
}

func isTerminal(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

func truncate(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func nested(m map[string]any, keys ...string) any {
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[k]
	}
	return cur
}

func compactJSON(raw json.RawMessage, n int) string { return truncate(string(raw), n) }

func toF(v any) float64 {
	f, _ := v.(float64)
	return f
}

func cmdSkills(ctx context.Context, app *App, args []string) error {
	ws, err := os.Getwd()
	if err != nil {
		return err
	}
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch args[0] {
	case "list":
		all := skills.Load(ws, app.Dir)
		if len(all) == 0 {
			fmt.Println("no skills yet. Create one with `kite skills new <name>`")
			fmt.Printf("project skills: %s\nyour skills:    %s\n", skills.ProjectDir(ws), skills.UserDir(app.Dir))
			return nil
		}
		for _, sk := range all {
			fmt.Printf("%-24s %-8s %s\n", sk.Name, sk.Source, sk.Description)
		}
		return nil
	case "new":
		name, desc, user := "", "", false
		for i := 1; i < len(args); i++ {
			switch {
			case args[i] == "--user":
				user = true
			case args[i] == "--description" && i+1 < len(args):
				i++
				desc = args[i]
			case strings.HasPrefix(args[i], "-"):
				return fmt.Errorf("unknown flag %s", args[i])
			default:
				name = args[i]
			}
		}
		if name == "" {
			return errors.New("usage: kite skills new <name> [--user] [--description <text>]")
		}
		dir := skills.ProjectDir(ws)
		if user {
			dir = skills.UserDir(app.Dir)
		}
		path, err := skills.Create(dir, name, desc)
		if err != nil {
			return err
		}
		fmt.Println("created", path)
		fmt.Println("edit it: the description tells the agent when to use the skill, the rest is what it reads then")
		return nil
	case "show":
		if len(args) < 2 {
			return errors.New("usage: kite skills show <name>")
		}
		for _, sk := range skills.Load(ws, app.Dir) {
			if sk.Name == args[1] {
				body, err := skills.Body(sk)
				if err != nil {
					return err
				}
				fmt.Println(body)
				return nil
			}
		}
		return fmt.Errorf("no skill named %q", args[1])
	}
	return fmt.Errorf("unknown subcommand %q (list, new, show)", args[0])
}
