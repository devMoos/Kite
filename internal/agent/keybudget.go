package agent

import (
	"context"
	"fmt"
	"time"

	"github.com/devmoos/kite/internal/cost"
)

// keyOverBudget reports whether the API key this run belongs to has reached
// its own daily limit. The spend is read from the store on every call, so two
// runs that share a key stop each other: together they can pass the limit by
// at most the one model call each of them has in flight. A limit that cannot
// be read stops the run too: spending on without knowing it is the worse error.
func (a *Agent) keyOverBudget(ctx context.Context) (bool, string) {
	if a.sess == nil || a.sess.APIKeyID == "" {
		return false, ""
	}
	limit, spent, err := a.deps.Store.KeyBudget(ctx, a.sess.APIKeyID, startOfDay(time.Now()))
	if err != nil {
		return true, "the daily budget of this API key could not be checked: " + err.Error()
	}
	if limit <= 0 || spent < limit {
		return false, ""
	}
	return true, fmt.Sprintf("the daily budget of this API key, %s, is reached (spent %s today)", cost.Format(limit), cost.Format(spent))
}

// refreshDailySpend reads today's spend again, so a run sees what other runs
// spent since it started. The number only goes up: this run's own calls are
// counted before they reach the store. A spend that cannot be read stops the
// run, as a key's budget does: with a daily limit set, spending on without
// knowing the spend is the worse error.
func (a *Agent) refreshDailySpend(ctx context.Context) error {
	if a.budget.snapshot().DailyLimit <= 0 {
		return nil
	}
	spent, err := a.deps.Store.SpentSince(ctx, startOfDay(time.Now()))
	if err != nil {
		return fmt.Errorf("today's spend could not be checked against the daily budget: %w", err)
	}
	a.budget.mu.Lock()
	if spent > a.budget.b.SpentToday {
		a.budget.b.SpentToday = spent
	}
	a.budget.mu.Unlock()
	return nil
}
