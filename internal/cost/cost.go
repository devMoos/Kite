// Package cost turns token usage into money and enforces budgets.
package cost

import (
	"fmt"
	"time"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/llm"
)

// Rates returns the effective price at time t (off-peak aware).
func Rates(p config.Price, t time.Time) (input, cached, output float64, offPeak bool) {
	if w := p.OffPeak; w != nil && InWindow(t, w.StartUTC, w.EndUTC) {
		return w.Input, w.CachedInput, w.Output, true
	}
	return p.Input, p.CachedInput, p.Output, false
}

// InWindow reports whether t (converted to UTC) falls in [start, end); windows may wrap midnight.
func InWindow(t time.Time, start, end string) bool {
	s, err1 := config.ParseClock(start)
	e, err2 := config.ParseClock(end)
	if err1 != nil || err2 != nil || s == e {
		return false
	}
	u := t.UTC()
	now := time.Duration(u.Hour())*time.Hour + time.Duration(u.Minute())*time.Minute
	if s < e {
		return now >= s && now < e
	}
	return now >= s || now < e
}

// Compute returns the USD cost of a call.
func Compute(p config.Price, u llm.Usage, t time.Time) float64 {
	in, cached, out, _ := Rates(p, t)
	cachedTok := u.CachedTokens
	if cachedTok > u.PromptTokens {
		cachedTok = u.PromptTokens
	}
	miss := u.PromptTokens - cachedTok
	return (float64(miss)*in + float64(cachedTok)*cached + float64(u.CompletionTokens)*out) / 1e6
}

// Format renders a USD amount with enough precision for cheap models.
func Format(usd float64) string {
	switch {
	case usd == 0:
		return "$0.00"
	case usd < 0.01:
		return fmt.Sprintf("$%.4f", usd)
	case usd < 1:
		return fmt.Sprintf("$%.3f", usd)
	default:
		return fmt.Sprintf("$%.2f", usd)
	}
}

// Budget tracks spend for one task against per-task and daily limits.
type Budget struct {
	TaskLimit  float64 // 0 = unlimited
	DailyLimit float64 // 0 = unlimited
	SpentTask  float64
	SpentToday float64 // spend today before this task started, plus this task
}

// Add records spend.
func (b *Budget) Add(usd float64) {
	b.SpentTask += usd
	b.SpentToday += usd
}

// Exceeded returns a reason when any limit is reached.
func (b Budget) Exceeded() (bool, string) {
	if b.TaskLimit > 0 && b.SpentTask >= b.TaskLimit {
		return true, fmt.Sprintf("task budget %s reached (spent %s)", Format(b.TaskLimit), Format(b.SpentTask))
	}
	if b.DailyLimit > 0 && b.SpentToday >= b.DailyLimit {
		return true, fmt.Sprintf("daily budget %s reached (spent %s today)", Format(b.DailyLimit), Format(b.SpentToday))
	}
	return false, ""
}

// UsedFraction is the highest fraction of any budget used (0 when unlimited).
func (b Budget) UsedFraction() float64 {
	f := 0.0
	if b.TaskLimit > 0 {
		f = b.SpentTask / b.TaskLimit
	}
	if b.DailyLimit > 0 {
		if d := b.SpentToday / b.DailyLimit; d > f {
			f = d
		}
	}
	return f
}
