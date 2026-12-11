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
// at most the one model call each of them has in flight.
func (a *Agent) keyOverBudget(ctx context.Context) (bool, string) {
	if a.sess == nil || a.sess.APIKeyID == "" {
		return false, ""
	}
	limit, spent, err := a.deps.Store.KeyBudget(ctx, a.sess.APIKeyID, startOfDay(time.Now()))
	if err != nil || limit <= 0 || spent < limit {
		return false, ""
	}
	return true, fmt.Sprintf("the daily budget of this API key, %s, is reached (spent %s today)", cost.Format(limit), cost.Format(spent))
}
