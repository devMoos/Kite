package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/hooks"
	"github.com/devmoos/kite/internal/schedule"
	"github.com/devmoos/kite/internal/tools"
)

// automations lets a run propose schedules and webhooks (the create_schedule
// and create_webhook tools). The tools ask the user first; what is stored
// passes the same checks as the dashboard's forms: a workspace inside the
// roots, at most workspace-write, never above server.max_permission.
type automations struct{ s *Server }

func (a automations) List(ctx context.Context) (string, error) {
	var sb strings.Builder
	list, err := a.s.deps.Store.ListSchedules(ctx)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(&sb, "Schedules (%d):\n", len(list))
	for _, sc := range list {
		row := a.s.scheduleRow(sc)
		state := "enabled"
		if !sc.Enabled {
			state = "disabled"
		}
		fmt.Fprintf(&sb, "- %s · %s · %s · %s · %s", sc.Name, sc.Cron, state, sc.Permission, sc.Workspace)
		if row.NextRun != nil {
			fmt.Fprintf(&sb, " · next %s", row.NextRun.Format(time.RFC3339))
		}
		if sc.LastResult != "" {
			fmt.Fprintf(&sb, " · last %s", sc.LastResult)
		}
		fmt.Fprintf(&sb, "\n  task: %s\n", oneLine(sc.Task, 300))
	}
	st, err := a.hookStore()
	if err != nil {
		fmt.Fprintf(&sb, "Webhooks: %s\n", err.Error())
		return sb.String(), nil
	}
	hs, err := st.List()
	if err != nil {
		return "", err
	}
	fmt.Fprintf(&sb, "Webhooks (%d):\n", len(hs))
	for _, h := range hs {
		events := "all events"
		if len(h.Events) > 0 {
			events = strings.Join(h.Events, ", ")
		}
		fmt.Fprintf(&sb, "- %s · /hooks/%s · %s · %s · %s · %s\n  task: %s\n", h.Name, h.Name, h.Kind, events, h.Permission, h.Workspace, oneLine(h.Task, 300))
	}
	return sb.String(), nil
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > max {
		s = s[:max] + "…"
	}
	return s
}

func (a automations) hookStore() (*hooks.Store, error) {
	if a.s.deps.Vault == nil {
		return nil, errors.New("this server has no secret vault, so it cannot keep webhooks")
	}
	if !a.s.deps.Vault.Unlocked() {
		return nil, errors.New("the vault is locked; the user has to unlock it before webhooks can be read or added")
	}
	return hooks.NewStore(a.s.deps.Vault), nil
}

func scheduleInput(workspace string, sp tools.ScheduleSpec) ScheduleInput {
	return ScheduleInput{Name: sp.Name, Cron: sp.Cron, Workspace: workspace, Task: sp.Task, Permission: sp.Permission, BudgetUSD: sp.BudgetUSD}
}

func (a automations) CheckSchedule(ctx context.Context, workspace string, sp tools.ScheduleSpec) error {
	sc, err := a.s.checkSchedule(scheduleInput(workspace, sp))
	if err != nil {
		return err
	}
	if old, _ := a.s.deps.Store.GetSchedule(ctx, sc.Name); old != nil {
		return fmt.Errorf("a schedule named %q exists; pick another name", sc.Name)
	}
	return nil
}

func (a automations) AddSchedule(ctx context.Context, workspace string, sp tools.ScheduleSpec) (string, error) {
	sc, err := a.s.AddSchedule(ctx, scheduleInput(workspace, sp))
	if err != nil {
		return "", err
	}
	out := fmt.Sprintf("Added the schedule %s (%s, %s) for %s.", sc.Name, sc.Cron, sc.Permission, sc.Workspace)
	if spec, err := schedule.Parse(sc.Cron); err == nil {
		if n := spec.Next(time.Now()); !n.IsZero() {
			out += " Next run: " + n.Format(time.RFC3339) + "."
		}
	}
	return out + " It runs while Kite's server is running; the user can change or remove it under Automations.", nil
}

func hookReq(workspace string, sp tools.WebhookSpec) addHookReq {
	return addHookReq{Name: sp.Name, Kind: sp.Kind, Workspace: workspace, Task: sp.Task, Permission: sp.Permission, BudgetUSD: sp.BudgetUSD, Events: sp.Events}
}

func (a automations) CheckWebhook(ctx context.Context, workspace string, sp tools.WebhookSpec) error {
	st, err := a.hookStore()
	if err != nil {
		return err
	}
	// the same checks as storing it, with a stand-in secret
	h := &hooks.Hook{Name: strings.TrimSpace(sp.Name), Kind: sp.Kind, Secret: hooks.NewSecret(), Workspace: workspace, Task: sp.Task, Permission: sp.Permission, BudgetUSD: sp.BudgetUSD}
	if err := h.Validate(); err != nil {
		return err
	}
	if err := a.s.schedulePermission(sp.Permission); err != nil {
		return errors.New(strings.NewReplacer("schedule", "webhook").Replace(err.Error()))
	}
	if err := a.s.dirInRoots(workspace); err != nil {
		return err
	}
	if _, exists, _ := st.Get(h.Name); exists {
		return fmt.Errorf("a webhook named %q exists; pick another name", h.Name)
	}
	return nil
}

func (a automations) AddWebhook(ctx context.Context, workspace string, sp tools.WebhookSpec) (string, error) {
	if err := a.CheckWebhook(ctx, workspace, sp); err != nil {
		return "", err
	}
	st, err := a.hookStore()
	if err != nil {
		return "", err
	}
	h, _, _, err := a.s.putHook(st, hookReq(workspace, sp))
	if err != nil {
		return "", err
	}
	// The secret stays out of the answer: the model has no use for it, and
	// what the model reads leaves this machine.
	return fmt.Sprintf("Added the webhook %s (%s, %s). The service calls POST /hooks/%s on Kite's address and signs each delivery. "+
		"Tell the user to open Automations, copy the address and the signing secret from the webhook's menu, and paste both into the service's webhook settings.",
		h.Name, h.Kind, h.Permission, h.Name), nil
}
