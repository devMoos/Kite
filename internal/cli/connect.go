package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/connect"
	"github.com/devmoos/kite/internal/vault"
)

func init() {
	register(command{name: "connect", summary: "connect outside services (GitHub, Slack, Jira, ...) the agent can then use",
		usage: "connect [list] | providers [word] | show <provider> | add <provider> [--name n] [--set key=value] [--token-env VAR] [--secret-env name=VAR] [--user u] [--client-id id --client-secret-env VAR --scopes a,b --port N --redirect url] | test <name> | call <name> <operation> [json] | remove <name>",
		run:   cmdConnect})
}

type kvFlag map[string]string

func (k kvFlag) String() string { return "" }
func (k kvFlag) Set(s string) error {
	key, val, ok := strings.Cut(s, "=")
	if !ok || key == "" {
		return errors.New("write it as key=value")
	}
	k[key] = val
	return nil
}

func cmdConnect(ctx context.Context, app *App, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	catalog := connect.LoadCatalog(app.Dir)
	for _, p := range catalog.Problems {
		fmt.Fprintln(app.Err, "warning:", p)
	}
	switch args[0] {
	case "providers", "catalog":
		word := ""
		if len(args) > 1 {
			word = strings.ToLower(args[1])
		}
		n := 0
		for _, name := range catalog.Names() {
			p, _ := catalog.Get(name)
			if word != "" && !strings.Contains(name, word) && !strings.Contains(strings.ToLower(p.Title), word) {
				continue
			}
			how := p.Auth.Type
			if p.OAuth != nil {
				how += " or OAuth"
			}
			fmt.Printf("%-18s %-22s %3d operations   %s\n", name, p.Title, len(p.Operations), how)
			n++
		}
		if n == 0 {
			fmt.Println("no provider matches; write your own definition in", connect.Dir(app.Dir))
		} else {
			fmt.Printf("\n%d providers. Details: kite connect show <provider>. Your own definitions go in %s\n", n, connect.Dir(app.Dir))
		}
		return nil
	case "show":
		if len(args) < 2 {
			return errors.New("usage: kite connect show <provider>")
		}
		p, ok := catalog.Get(args[1])
		if !ok {
			return fmt.Errorf("no provider called %q (see: kite connect providers)", args[1])
		}
		fmt.Printf("%s (%s)\n  API: %s\n  definition: %s\n", p.Title, p.Name, p.BaseURL, p.Source)
		if p.Docs != "" {
			fmt.Println("  reference:", p.Docs)
		}
		if p.Auth.Help != "" {
			fmt.Println("  credential:", p.Auth.Help)
		}
		for _, e := range p.Auth.Also {
			fmt.Printf("  --secret-env %s=VAR  %s\n", e.Name, e.Help)
		}
		for _, v := range p.Vars {
			def := ""
			if v.Default != "" {
				def = " (default " + v.Default + ")"
			}
			fmt.Printf("  --set %s=...  %s%s\n", v.Name, v.Description, def)
		}
		if p.OAuth != nil && len(p.OAuth.Scopes) > 0 {
			fmt.Println("  OAuth scopes asked for:", strings.Join(p.OAuth.Scopes, " "))
		}
		fmt.Println()
		for i := range p.Operations {
			op := &p.Operations[i]
			kind := "changes"
			if op.IsReadOnly() {
				kind = "reads"
			} else if op.Destructive {
				kind = "DESTROYS"
			}
			var names []string
			for _, prm := range op.Params {
				n := prm.Name
				if prm.Required {
					n += "*"
				}
				names = append(names, n)
			}
			fmt.Printf("  %-28s %-8s %s\n      (%s)\n", op.Name, kind, strings.Join(strings.Fields(op.Description), " "), strings.Join(names, ", "))
		}
		return nil
	}

	if !unlockOrFail(app) {
		return vault.ErrLocked
	}
	store := connect.NewStore(app.Vault)
	switch args[0] {
	case "list":
		conns, err := store.List()
		if err != nil {
			return err
		}
		if len(conns) == 0 {
			fmt.Println("nothing is connected. See what can be: kite connect providers\nthen: kite connect add <provider>")
			return nil
		}
		for _, c := range conns {
			state := "token"
			switch {
			case c.User != "":
				state = "user " + c.User
			case c.ClientID != "" && !c.Expiry.IsZero() && time.Now().After(c.Expiry) && c.Refresh == "":
				state = "expired; add it again"
			case c.ClientID != "" && c.Refresh != "":
				state = "OAuth, renews itself"
			case c.ClientID != "":
				state = "OAuth"
			}
			ops := "?"
			if p, ok := catalog.Get(c.Provider); ok {
				ops = fmt.Sprint(len(p.Operations) + 1)
			} else {
				state = "provider definition is missing"
			}
			vars := ""
			if len(c.Vars) > 0 {
				keys := make([]string, 0, len(c.Vars))
				for k := range c.Vars {
					keys = append(keys, k+"="+c.Vars[k])
				}
				sort.Strings(keys)
				vars = "  " + strings.Join(keys, " ")
			}
			fmt.Printf("%-18s %-14s %3s tools   %s%s\n", c.Name, c.Provider, ops, state, vars)
		}
		return nil
	case "add":
		return connectAdd(ctx, app, catalog, store, args[1:])
	case "remove", "rm":
		if len(args) < 2 {
			return errors.New("usage: kite connect remove <name>")
		}
		ok, err := store.Delete(args[1])
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("no connection named %q", args[1])
		}
		fmt.Printf("removed %s. Kite forgot its credentials; revoke the token at the service if it should stop working.\n", args[1])
		return nil
	case "test", "call":
		if len(args) < 2 {
			return fmt.Errorf("usage: kite connect %s <name> ...", args[0])
		}
		conn, err := store.Get(args[1])
		if err != nil {
			return err
		}
		p, ok := catalog.Get(conn.Provider)
		if !ok {
			return fmt.Errorf("connection %s: no provider called %s", conn.Name, conn.Provider)
		}
		c := connect.NewClient(p, conn, store)
		if args[0] == "test" {
			if err := c.Test(ctx); err != nil {
				return fmt.Errorf("%s does not work: %w", conn.Name, err)
			}
			fmt.Printf("%s works\n", conn.Name)
			return nil
		}
		if len(args) < 3 {
			return errors.New("usage: kite connect call <name> <operation> ['{\"arg\": \"value\"}']")
		}
		op, ok := p.Op(args[2])
		if !ok {
			return fmt.Errorf("%s has no operation %q (see: kite connect show %s)", p.Name, args[2], p.Name)
		}
		in := map[string]any{}
		if len(args) > 3 {
			if err := json.Unmarshal([]byte(args[3]), &in); err != nil {
				return fmt.Errorf("arguments must be a JSON object: %w", err)
			}
		}
		out, err := c.Call(ctx, op, in)
		if out != "" {
			fmt.Println(vault.NewRedactor(conn.Secrets()...).Redact(out))
		}
		return err
	}
	return fmt.Errorf("unknown: kite connect %s", args[0])
}

func connectAdd(ctx context.Context, app *App, catalog *connect.Catalog, store *connect.Store, args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errors.New("usage: kite connect add <provider> [flags]   (providers: kite connect providers)")
	}
	p, ok := catalog.Get(args[0])
	if !ok {
		return fmt.Errorf("no provider called %q (see: kite connect providers)", args[0])
	}
	fs := flag.NewFlagSet("connect add", flag.ContinueOnError)
	name := fs.String("name", p.Name, "name of the connection (several accounts of one service need different names)")
	vars := kvFlag{}
	fs.Var(vars, "set", "per-account setting, key=value (repeatable)")
	tokenEnv := fs.String("token-env", "", "environment variable that holds the token or key (otherwise it is asked for)")
	secretEnvs := kvFlag{}
	fs.Var(secretEnvs, "secret-env", "environment variable for a further secret the service needs, name=VAR (repeatable; otherwise it is asked for)")
	user := fs.String("user", "", "user name, for services that use a user name and password or token")
	clientID := fs.String("client-id", "", "OAuth client ID: sign in through the browser instead of a token")
	secretEnv := fs.String("client-secret-env", "", "environment variable that holds the OAuth client secret")
	scopes := fs.String("scopes", "", "OAuth scopes, comma-separated (default: the provider's)")
	port := fs.Int("port", 8737, "local port the browser is sent back to")
	redirect := fs.String("redirect", "", "redirect address registered with the service, when it is not http://127.0.0.1:<port>/callback; you then paste the address the browser ends on")
	noTest := fs.Bool("no-test", false, "do not try the credentials")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	// fill in what was not given on the command line
	token := ""
	extra := map[string]string{}
	for k, env := range secretEnvs {
		if extra[k] = os.Getenv(env); extra[k] == "" {
			return fmt.Errorf("%s is empty", env)
		}
	}
	oauth := *clientID != ""
	if !oauth && p.Auth.Type != "none" {
		if *tokenEnv != "" {
			if token = os.Getenv(*tokenEnv); token == "" {
				return fmt.Errorf("%s is empty", *tokenEnv)
			}
		} else {
			if p.Auth.Help != "" {
				fmt.Fprintln(app.Err, p.Auth.Help)
			}
			var err error
			if token, err = readSecret(fmt.Sprintf("token or key for %s: ", p.Title)); err != nil {
				return err
			}
		}
	}
	for _, e := range p.Auth.Also {
		if extra[e.Name] != "" {
			continue
		}
		if e.Help != "" {
			fmt.Fprintln(app.Err, e.Help)
		}
		v, err := readSecret(fmt.Sprintf("%s for %s: ", e.Name, p.Title))
		if err != nil {
			return err
		}
		extra[e.Name] = v
	}
	if oauth {
		token = "pending" // replaced by the sign-in below
	}
	conn, err := connect.NewConnection(p, connect.Credentials{Name: *name, Vars: vars, User: *user, Token: token, Extra: extra})
	if err != nil {
		return err
	}
	hc := &http.Client{Timeout: 60 * time.Second}
	if oauth {
		conn.Token = ""
		if p.OAuth == nil {
			return fmt.Errorf("%s has no OAuth sign-in; connect it with a token", p.Name)
		}
		conn.ClientID = *clientID
		conn.Scopes = splitList(*scopes)
		if *secretEnv != "" {
			if conn.ClientSecret = os.Getenv(*secretEnv); conn.ClientSecret == "" {
				return fmt.Errorf("%s is empty", *secretEnv)
			}
		}
		if p.OAuth.Grant == "client_credentials" {
			if conn.ClientSecret == "" {
				return errors.New("this sign-in needs the client secret: --client-secret-env VAR")
			}
			if err := connect.ClientCredentials(ctx, hc, p, conn); err != nil {
				return err
			}
		} else if err := browserLogin(ctx, app, hc, p, conn, *port, *redirect); err != nil {
			return err
		}
	}

	if !*noTest {
		if err := connect.Verify(ctx, p, conn); err != nil {
			return fmt.Errorf("the credentials were not accepted, nothing was saved: %w\n(save them anyway with --no-test)", err)
		}
	}
	if err := store.Put(conn); err != nil {
		return err
	}
	fmt.Printf("connected %s: the agent now has %d tools named api__%s__<operation>\n", conn.Name, len(p.Operations)+1, conn.Name)
	fmt.Println("reading is allowed without asking; anything that changes data asks you first")
	return nil
}

// browserLogin runs the OAuth sign-in: Kite prints the address, the user
// approves in a browser, and the browser is sent back to this machine.
func browserLogin(ctx context.Context, app *App, hc *http.Client, p *connect.Provider, conn *connect.Connection, port int, redirect string) error {
	manual := redirect != ""
	var ln net.Listener
	if !manual {
		redirect = fmt.Sprintf("http://127.0.0.1:%d/callback", port)
		var err error
		ln, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			return fmt.Errorf("cannot listen on port %d (choose another with --port): %w", port, err)
		}
		defer ln.Close()
	} else if u, err := url.Parse(redirect); err != nil || u.Host == "" {
		return fmt.Errorf("--redirect %q is not an address", redirect)
	}
	login, err := connect.StartLogin(p, conn, redirect)
	if err != nil {
		return err
	}
	fmt.Fprintf(app.Err, "The redirect address registered for your OAuth app must be exactly:\n  %s\n\nOpen this address in a browser and approve:\n\n  %s\n\n", redirect, login.URL)
	if manual {
		back, err := readLine("Paste the address the browser ended on: ")
		if err != nil {
			return err
		}
		return login.Finish(ctx, hc, back)
	}
	fmt.Fprintln(app.Err, "Waiting for the browser (5 minutes)...")
	wctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	return login.Wait(wctx, hc, ln)
}

// readLine reads one visible line from the terminal or standard input.
func readLine(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	var sb strings.Builder
	buf := make([]byte, 1)
	for {
		n, err := os.Stdin.Read(buf)
		if n == 1 {
			if buf[0] == '\n' {
				break
			}
			sb.WriteByte(buf[0])
		}
		if err != nil {
			break
		}
	}
	s := strings.TrimSpace(sb.String())
	if s == "" {
		return "", errors.New("nothing entered")
	}
	return s, nil
}
