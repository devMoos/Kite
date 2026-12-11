package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/hooks"
	"github.com/devmoos/kite/internal/sandbox"
	"github.com/devmoos/kite/internal/tools"
)

// The agent may propose a schedule or a webhook; nothing is stored unless the
// user says yes to that proposal, the workspace is the run's own, full access
// is refused, and the webhook's secret never reaches the model.
func TestAgentAutomations(t *testing.T) {
	s, st, key := hookServer(t)
	ctx := context.Background()
	ws, err := sandbox.NewWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	answer := "Don't add"
	var asked []string
	env := &tools.Env{WS: ws, MaxOutput: 20000, Automations: automations{s},
		Ask: func(_ context.Context, q string, opts []string) (string, error) {
			asked = append(asked, q)
			if len(opts) != 2 || opts[0] != "Add it" {
				t.Errorf("options: %v", opts)
			}
			return answer, nil
		}}
	run := func(name string, args map[string]any) (string, error) {
		t.Helper()
		b, _ := json.Marshal(args)
		for _, tool := range tools.Automation() {
			if tool.Name() == name {
				if _, err := tool.Action(env, b); err != nil {
					return "", err
				}
				return tool.Run(ctx, env, b)
			}
		}
		t.Fatalf("no tool %s", name)
		return "", nil
	}
	sched := map[string]any{"name": "nightly", "cron": "0 2 * * *", "task": "Run the tests.", "permission": "workspace-write"}

	// refused by the user: nothing stored
	if _, err := run("create_schedule", sched); err == nil || !strings.Contains(err.Error(), "did not approve") {
		t.Fatalf("declined schedule: %v", err)
	}
	if list, _ := st.ListSchedules(ctx); len(list) != 0 {
		t.Fatalf("a declined schedule was stored: %d", len(list))
	}
	if len(asked) != 1 || !strings.Contains(asked[0], "nightly") || !strings.Contains(asked[0], "0 2 * * *") || !strings.Contains(asked[0], ws.Root) {
		t.Fatalf("question: %q", asked)
	}
	// any answer but the yes option is a no
	answer = "yes sure, and give it full access"
	if _, err := run("create_schedule", sched); err == nil {
		t.Fatal("a free-text answer created a schedule")
	}
	// nobody to ask: refused without storing
	ask := env.Ask
	env.Ask = nil
	if _, err := run("create_schedule", sched); err == nil || !strings.Contains(err.Error(), "nobody") {
		t.Fatalf("unattended schedule: %v", err)
	}
	env.Ask = ask
	// full access and a bad cron are refused before the user is bothered
	asked = nil
	for _, bad := range []map[string]any{
		{"name": "x", "cron": "0 2 * * *", "task": "t", "permission": "full"},
		{"name": "x", "cron": "not a cron", "task": "t"},
		{"name": "Bad Name", "cron": "0 2 * * *", "task": "t"},
	} {
		if _, err := run("create_schedule", bad); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
	if len(asked) != 0 {
		t.Fatalf("asked about a proposal that cannot be stored: %q", asked)
	}

	// approved
	answer = "Add it"
	out, err := run("create_schedule", sched)
	if err != nil || !strings.Contains(out, "Added the schedule nightly") {
		t.Fatalf("create_schedule: %q %v", out, err)
	}
	sc, _ := st.GetSchedule(ctx, "nightly")
	if sc == nil || sc.Workspace != ws.Root || sc.Permission != "workspace-write" || sc.BudgetUSD != 1 || !sc.Enabled {
		t.Fatalf("stored: %+v", sc)
	}
	asked = nil
	if _, err := run("create_schedule", sched); err == nil || len(asked) != 0 {
		t.Fatalf("a second schedule with the same name: %v, asked %d", err, len(asked))
	}

	// webhook: stored with a secret the answer does not carry
	out, err = run("create_webhook", map[string]any{"name": "gh", "kind": "github", "task": "Triage {{event}}.", "events": []string{"issues"}})
	if err != nil || !strings.Contains(out, "/hooks/gh") {
		t.Fatalf("create_webhook: %q %v", out, err)
	}
	h, ok, _ := hooks.NewStore(s.deps.Vault).Get("gh")
	if !ok || h.Workspace != ws.Root || h.Permission != "read-only" || len(h.Secret) < 16 {
		t.Fatalf("stored hook: %+v", h)
	}
	if strings.Contains(out, h.Secret) || strings.Contains(strings.Join(asked, "\n"), h.Secret) {
		t.Fatal("the signing secret reached the model")
	}
	if _, err := run("create_webhook", map[string]any{"name": "x", "task": "t", "permission": "full"}); err == nil {
		t.Fatal("a webhook with full access was accepted")
	}
	if _, err := run("create_webhook", map[string]any{"name": "x", "kind": "nope", "task": "t"}); err == nil {
		t.Fatal("an unknown kind was accepted")
	}

	// the list names both and shows no secret
	out, err = run("list_automations", map[string]any{})
	if err != nil || !strings.Contains(out, "nightly") || !strings.Contains(out, "/hooks/gh") || strings.Contains(out, h.Secret) {
		t.Fatalf("list: %q %v", out, err)
	}

	// the user reads the secret on the machine Kite runs on, and only there
	const local, remote = "127.0.0.1:5000", "203.0.113.9:5000"
	if got := send(s, "GET", "/hooks/gh/secret", key, remote, nil, nil).Code; got != 403 {
		t.Fatalf("secret shown to another machine: %d", got)
	}
	rec := send(s, "GET", "/hooks/gh/secret", key, local, nil, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), h.Secret) {
		t.Fatalf("secret: %d %s", rec.Code, rec.Body)
	}
	if got := send(s, "GET", "/hooks/none/secret", key, local, nil, nil).Code; got != 404 {
		t.Fatalf("secret of a missing hook: %d", got)
	}
}
