package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/policy"
)

// ScheduleSpec is a schedule the agent proposes: a task that starts on a cron
// expression in the workspace of the run that proposed it.
type ScheduleSpec struct {
	Name       string  `json:"name"`
	Cron       string  `json:"cron"`
	Task       string  `json:"task"`
	Permission string  `json:"permission"`
	BudgetUSD  float64 `json:"budget_usd"`
}

// WebhookSpec is a webhook the agent proposes: a task that starts when a
// service calls it, in the workspace of the run that proposed it.
type WebhookSpec struct {
	Name       string   `json:"name"`
	Kind       string   `json:"kind"`
	Task       string   `json:"task"`
	Permission string   `json:"permission"`
	Events     []string `json:"events"`
	BudgetUSD  float64  `json:"budget_usd"`
}

// Automations is what the automation tools need from the server. A run that
// has no server behind it (kite run) has none, and the tools are not offered.
type Automations interface {
	// List describes the schedules and webhooks that exist, without secrets.
	List(ctx context.Context) (string, error)
	// CheckSchedule and CheckWebhook report why a proposal cannot be stored,
	// so the user is only asked about one that can.
	CheckSchedule(ctx context.Context, workspace string, s ScheduleSpec) error
	CheckWebhook(ctx context.Context, workspace string, w WebhookSpec) error
	// AddSchedule stores a schedule and says when it runs next.
	AddSchedule(ctx context.Context, workspace string, s ScheduleSpec) (string, error)
	// AddWebhook stores a webhook and returns its path. The signing secret is
	// never part of the answer: the model must not see it.
	AddWebhook(ctx context.Context, workspace string, w WebhookSpec) (string, error)
}

// Automation returns the tools that list and create schedules and webhooks.
func Automation() []Tool {
	return []Tool{listAutomations{}, createSchedule{}, createWebhook{}}
}

// The two answers offered for a proposal. Only the first one creates anything.
const (
	automationYes = "Add it"
	automationNo  = "Don't add"
)

// confirmAutomation asks the user about one proposal. An automation starts
// tasks later with nobody watching, so it is never created on the run's
// permission alone: a person has to say yes to this one, every time.
func confirmAutomation(ctx context.Context, env *Env, question string) error {
	if env.Ask == nil {
		return errors.New("nobody is there to confirm in this run, and an automation is only added after the user says yes. Describe it in your final answer instead")
	}
	ans, err := env.Ask(ctx, question, []string{automationYes, automationNo})
	if err != nil {
		return err
	}
	if strings.TrimSpace(ans) != automationYes {
		return fmt.Errorf("the user did not approve it (answer: %s). Nothing was added; do not ask again unless they change the request", truncate(ans, 200))
	}
	return nil
}

func automationPermission(p string) (string, error) {
	switch p {
	case "":
		return "read-only", nil
	case "read-only", "workspace-write":
		return p, nil
	}
	return "", errors.New("permission: use read-only or workspace-write; an automation runs with nobody watching")
}

func noAutomations() error {
	return errors.New("automations are not available in this run")
}

// ---------- list_automations ----------

type listAutomations struct{}

func (listAutomations) Name() string { return "list_automations" }
func (listAutomations) Def() llm.ToolDef {
	return def("list_automations", "List the schedules and webhooks that start tasks in Kite without the user: names, when they run, their task and last result.", `{"type":"object","properties":{}}`)
}
func (listAutomations) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	return policy.Action{Tool: "list_automations", Kind: policy.KindMeta, Summary: "list schedules and webhooks"}, nil
}
func (listAutomations) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	if env.Automations == nil {
		return "", noAutomations()
	}
	out, err := env.Automations.List(ctx)
	if err != nil {
		return "", err
	}
	return env.cut(out), nil
}

// ---------- create_schedule ----------

type createSchedule struct{}

func (createSchedule) Name() string { return "create_schedule" }
func (createSchedule) Def() llm.ToolDef {
	return def("create_schedule", "Propose a schedule: a task Kite starts on a cron expression in this workspace, with nobody watching. Use it only when the user asked for something recurring. The user is asked to confirm before it is added. The task must stand on its own: the scheduled run does not see this conversation.", `{
 "type":"object","properties":{
  "name":{"type":"string","description":"1 to 40 lowercase letters, digits, - or _"},
  "cron":{"type":"string","description":"minute hour day month weekday, or @hourly, @daily, @weekly"},
  "task":{"type":"string","description":"what the scheduled run should do, in full"},
  "permission":{"type":"string","enum":["read-only","workspace-write"],"description":"default read-only"},
  "budget_usd":{"type":"number","description":"spending limit per run; default 1"}},
 "required":["name","cron","task"]}`)
}

func (createSchedule) args(raw json.RawMessage) (ScheduleSpec, error) {
	var a ScheduleSpec
	if err := parse(raw, &a); err != nil {
		return a, err
	}
	a.Name, a.Cron, a.Task = strings.TrimSpace(a.Name), strings.TrimSpace(a.Cron), strings.TrimSpace(a.Task)
	if a.Name == "" || a.Cron == "" || a.Task == "" {
		return a, errors.New("name, cron and task are required")
	}
	p, err := automationPermission(a.Permission)
	if err != nil {
		return a, err
	}
	a.Permission = p
	if a.BudgetUSD < 0 {
		return a, errors.New("budget_usd cannot be negative")
	}
	if a.BudgetUSD == 0 {
		a.BudgetUSD = 1
	}
	return a, nil
}

func (t createSchedule) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	a, err := t.args(raw)
	if err != nil {
		return policy.Action{}, err
	}
	return policy.Action{Tool: "create_schedule", Kind: policy.KindMeta, Summary: "propose schedule " + a.Name + " (" + a.Cron + ")"}, nil
}

func (t createSchedule) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	a, err := t.args(raw)
	if err != nil {
		return "", err
	}
	if env.Automations == nil {
		return "", noAutomations()
	}
	if err := env.Automations.CheckSchedule(ctx, env.WS.Root, a); err != nil {
		return "", err
	}
	q := fmt.Sprintf("Add the schedule %q?\nWhen: %s\nProject: %s\nAccess: %s, at most $%.2f a run\nTask: %s",
		a.Name, a.Cron, env.WS.Root, a.Permission, a.BudgetUSD, truncate(a.Task, 600))
	if err := confirmAutomation(ctx, env, q); err != nil {
		return "", err
	}
	return env.Automations.AddSchedule(ctx, env.WS.Root, a)
}

// ---------- create_webhook ----------

type createWebhook struct{}

func (createWebhook) Name() string { return "create_webhook" }
func (createWebhook) Def() llm.ToolDef {
	return def("create_webhook", "Propose a webhook: an address a service (GitHub, Slack, Stripe, Linear, Sentry or any other) calls to start a task in this workspace, with nobody watching. Use it only when the user asked for it. The user is asked to confirm before it is added. You get the path back, not the signing secret: the user copies that from the menu of the webhook under Automations.", `{
 "type":"object","properties":{
  "name":{"type":"string","description":"1 to 40 lowercase letters, digits, - or _; it becomes the path /hooks/<name>"},
  "kind":{"type":"string","description":"how deliveries are signed: generic, github, slack, stripe, linear or sentry; default generic"},
  "task":{"type":"string","description":"what a run started by a delivery should do; the payload reaches it as data"},
  "events":{"type":"array","items":{"type":"string"},"description":"event names to react to; empty means all"},
  "permission":{"type":"string","enum":["read-only","workspace-write"],"description":"default read-only"},
  "budget_usd":{"type":"number","description":"spending limit per run; default 1"}},
 "required":["name","task"]}`)
}

func (createWebhook) args(raw json.RawMessage) (WebhookSpec, error) {
	var a WebhookSpec
	if err := parse(raw, &a); err != nil {
		return a, err
	}
	a.Name, a.Kind, a.Task = strings.TrimSpace(a.Name), strings.TrimSpace(a.Kind), strings.TrimSpace(a.Task)
	if a.Name == "" || a.Task == "" {
		return a, errors.New("name and task are required")
	}
	if a.Kind == "" {
		a.Kind = "generic"
	}
	p, err := automationPermission(a.Permission)
	if err != nil {
		return a, err
	}
	a.Permission = p
	if a.BudgetUSD < 0 {
		return a, errors.New("budget_usd cannot be negative")
	}
	if a.BudgetUSD == 0 {
		a.BudgetUSD = 1
	}
	if len(a.Events) > 32 {
		return a, errors.New("at most 32 events")
	}
	return a, nil
}

func (t createWebhook) Action(env *Env, raw json.RawMessage) (policy.Action, error) {
	a, err := t.args(raw)
	if err != nil {
		return policy.Action{}, err
	}
	return policy.Action{Tool: "create_webhook", Kind: policy.KindMeta, Summary: "propose webhook " + a.Name + " (" + a.Kind + ")"}, nil
}

func (t createWebhook) Run(ctx context.Context, env *Env, raw json.RawMessage) (string, error) {
	a, err := t.args(raw)
	if err != nil {
		return "", err
	}
	if env.Automations == nil {
		return "", noAutomations()
	}
	if err := env.Automations.CheckWebhook(ctx, env.WS.Root, a); err != nil {
		return "", err
	}
	events := "all"
	if len(a.Events) > 0 {
		events = strings.Join(a.Events, ", ")
	}
	q := fmt.Sprintf("Add the webhook %q?\nSigned as: %s · events: %s\nProject: %s\nAccess: %s, at most $%.2f a run\nTask: %s",
		a.Name, a.Kind, truncate(events, 200), env.WS.Root, a.Permission, a.BudgetUSD, truncate(a.Task, 600))
	if err := confirmAutomation(ctx, env, q); err != nil {
		return "", err
	}
	return env.Automations.AddWebhook(ctx, env.WS.Root, a)
}
