package cli

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/hooks"
)

func init() {
	register(command{name: "hook", summary: "webhooks: let GitHub, Slack, Stripe or any service start a task",
		usage: "hook [list] | add <name> --workspace DIR --task TEXT [--kind github|slack|stripe|generic] [--secret-env VAR] [--permission read-only|workspace-write] [--mode M] [--budget USD] [--on event,...] | remove <name> | test <name> [--event E] [--payload JSON] [--url http://127.0.0.1:7878]",
		run:   cmdHook})
}

func cmdHook(ctx context.Context, app *App, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	if app.Vault == nil {
		return errors.New("no vault")
	}
	st := hooks.NewStore(app.Vault)
	switch args[0] {
	case "list", "ls":
		list, err := st.List()
		if err != nil {
			return err
		}
		if len(list) == 0 {
			fmt.Println("no webhooks; add one with: kite hook add <name> --workspace . --task \"...\"")
			return nil
		}
		for _, h := range list {
			ev := "all events"
			if len(h.Events) > 0 {
				ev = strings.Join(h.Events, ",")
			}
			fmt.Printf("%-16s %-8s %-16s %-14s %s\n  POST /hooks/%s   task: %s\n", h.Name, h.Kind, h.Permission, ev, h.Workspace, h.Name, oneLine(h.Task, 70))
		}
		return nil
	case "add":
		if len(args) < 2 || strings.HasPrefix(args[1], "-") {
			return errors.New("usage: kite hook add <name> --workspace DIR --task TEXT [...]")
		}
		fs := flag.NewFlagSet("hook add", flag.ContinueOnError)
		kind := fs.String("kind", hooks.Generic, "signature scheme: github, slack, stripe or generic")
		ws := fs.String("workspace", ".", "project the task runs in")
		task := fs.String("task", "", "what to do; {{event}} and {{payload}} are filled in")
		secretEnv := fs.String("secret-env", "", "environment variable holding the signing secret (otherwise one is generated)")
		perm := fs.String("permission", "read-only", "read-only or workspace-write")
		mode := fs.String("mode", "", "run mode")
		budget := fs.Float64("budget", 1, "spending limit per run in USD")
		on := fs.String("on", "", "comma-separated events to run for, e.g. issues.opened,pull_request")
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		abs, err := filepath.Abs(*ws)
		if err != nil {
			return err
		}
		h := &hooks.Hook{Name: args[1], Kind: *kind, Workspace: abs, Task: *task, Permission: *perm, Mode: *mode, BudgetUSD: *budget, Created: time.Now().UTC()}
		if *on != "" {
			for _, e := range strings.Split(*on, ",") {
				if e = strings.TrimSpace(e); e != "" {
					h.Events = append(h.Events, e)
				}
			}
		}
		generated := false
		if *secretEnv != "" {
			h.Secret = os.Getenv(*secretEnv)
			if h.Secret == "" {
				return fmt.Errorf("%s is empty", *secretEnv)
			}
		} else {
			h.Secret, generated = hooks.NewSecret(), true
		}
		if _, exists, _ := st.Get(h.Name); exists {
			return fmt.Errorf("a hook named %s exists; remove it first", h.Name)
		}
		if err := st.Put(h); err != nil {
			return err
		}
		fmt.Printf("added webhook %s: POST http://<this machine>%s/hooks/%s\n", h.Name, portOf(app.Cfg.Server.Addr), h.Name)
		if generated {
			fmt.Printf("signing secret (shown once; give it to the service): %s\n", h.Secret)
		}
		switch h.Kind {
		case hooks.GitHub:
			fmt.Println("GitHub: repository Settings, Webhooks: content type application/json, this secret.")
		case hooks.Slack:
			fmt.Println("Slack: app settings, Event Subscriptions: the request URL; the secret is the app's Signing Secret (use --secret-env).")
		case hooks.Stripe:
			fmt.Println("Stripe: Developers, Webhooks: the endpoint; the secret is its signing secret whsec_... (use --secret-env).")
		default:
			fmt.Println("Sign each request with X-Kite-Timestamp (unix seconds) and X-Kite-Signature: sha256=HMAC-SHA256(secret, timestamp + \".\" + body).")
		}
		fmt.Println("The service must reach `kite serve` over the network: run it on a reachable address or behind a tunnel.")
		fmt.Println("The workspace must be inside server.workspace_roots (your home directory unless set). Check it with: kite hook test " + h.Name)
		return nil
	case "remove", "rm", "delete":
		if len(args) < 2 {
			return errors.New("usage: kite hook remove <name>")
		}
		ok, err := st.Delete(args[1])
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("no hook named %s", args[1])
		}
		fmt.Println("removed", args[1])
		return nil
	case "test":
		if len(args) < 2 {
			return errors.New("usage: kite hook test <name>")
		}
		h, ok, err := st.Get(args[1])
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("no hook named %s", args[1])
		}
		fs := flag.NewFlagSet("hook test", flag.ContinueOnError)
		event := fs.String("event", "", "event name to send")
		payload := fs.String("payload", "", "JSON body to send")
		base := fs.String("url", "http://"+app.Cfg.Server.Addr, "address of the running kite serve")
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		body, ev := sample(h.Kind, *event, *payload)
		hdr := hooks.Sign(h, body, time.Now(), ev, fmt.Sprintf("kite-test-%d", time.Now().UnixNano()))
		req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(*base, "/")+"/hooks/"+h.Name, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header = hdr
		resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
		if err != nil {
			return fmt.Errorf("is `kite serve` running? %w", err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		fmt.Printf("HTTP %d %s\n", resp.StatusCode, strings.TrimSpace(string(out)))
		if resp.StatusCode >= 300 {
			return errors.New("the delivery was not accepted")
		}
		return nil
	}
	return fmt.Errorf("unknown hook subcommand %q", args[0])
}

// sample returns a small delivery of the kind's shape.
func sample(kind, event, payload string) ([]byte, string) {
	if payload != "" {
		return []byte(payload), event
	}
	switch kind {
	case hooks.GitHub:
		if event == "" {
			event = "issues"
		}
		return []byte(`{"action":"opened","issue":{"number":1,"title":"Test issue from kite hook test","body":"This is a test delivery."}}`), event
	case hooks.Slack:
		return []byte(`{"type":"event_callback","event_id":"Ev` + fmt.Sprint(time.Now().UnixNano()) + `","event":{"type":"app_mention","text":"test from kite hook test"}}`), event
	case hooks.Stripe:
		return []byte(`{"id":"evt_test_` + fmt.Sprint(time.Now().UnixNano()) + `","type":"invoice.paid","data":{"object":{"amount_paid":100}}}`), event
	}
	if event == "" {
		event = "test"
	}
	return []byte(`{"message":"test delivery from kite hook test"}`), event
}

func portOf(addr string) string {
	if i := strings.LastIndex(addr, ":"); i >= 0 {
		return addr[i:]
	}
	return ""
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = s[:n] + "…"
	}
	return s
}
