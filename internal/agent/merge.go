package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/devmoos/kite/internal/router"
	"sync"
	"sync/atomic"
	"time"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/cost"
	"github.com/devmoos/kite/internal/llm"
)

// Request merging: identical model requests that are in flight at the same
// time (same provider, model, messages, tools and parameters) are sent once;
// the other callers wait for and share that response. This happens with
// parallel subagents asking the same auxiliary question, and with several
// sessions running the same task (evals, retries from clients). A shared
// response costs nothing extra and is recorded as merged, not billed twice.

type flight struct {
	done chan struct{}
	resp *llm.Response
	err  error
}

type requestMerger struct {
	mu     sync.Mutex
	m      map[string]*flight
	merged atomic.Int64
}

var merger = &requestMerger{m: map[string]*flight{}}

// MergedRequests reports how many model requests were answered by an
// identical request already in flight (process lifetime).
func MergedRequests() int64 { return merger.merged.Load() }

func requestKey(provider string, req llm.Request) string {
	b, _ := json.Marshal(req)
	h := sha256.New()
	h.Write([]byte(provider))
	h.Write([]byte{0})
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}

// do runs fn once for each set of identical in-flight requests. shared is
// true when the response came from another caller's request.
func (r *requestMerger) do(ctx context.Context, key string, fn func() (*llm.Response, error)) (resp *llm.Response, shared bool, err error) {
	r.mu.Lock()
	if f, ok := r.m[key]; ok {
		r.mu.Unlock()
		select {
		case <-f.done:
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
		// The leader was cancelled or failed for its own reasons: try ourselves.
		if f.err != nil && (errors.Is(f.err, context.Canceled) || errors.Is(f.err, context.DeadlineExceeded)) {
			resp, err = fn()
			return resp, false, err
		}
		if f.err == nil {
			r.merged.Add(1)
		}
		return f.resp, f.err == nil, f.err
	}
	f := &flight{done: make(chan struct{})}
	r.m[key] = f
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.m, key)
		r.mu.Unlock()
		close(f.done)
	}()
	f.resp, f.err = fn()
	return f.resp, false, f.err
}

// OffPeakWait returns how long to wait for the nearest discounted window among
// the given models (0 when one is open now). ok is false when none of them
// has an off-peak window.
func OffPeakWait(cfg *config.Config, models []string, now time.Time) (wait time.Duration, model string, ok bool) {
	best := time.Duration(-1)
	for _, name := range models {
		m, found := cfg.Models[name]
		if !found || m.Price.OffPeak == nil {
			continue
		}
		w := m.Price.OffPeak
		if cost.InWindow(now, w.StartUTC, w.EndUTC) {
			return 0, name, true
		}
		start, err := config.ParseClock(w.StartUTC)
		if err != nil {
			continue
		}
		u := now.UTC()
		midnight := time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
		next := midnight.Add(start)
		if !next.After(u) {
			next = next.Add(24 * time.Hour)
		}
		if d := next.Sub(u); best < 0 || d < best {
			best, model = d, name
		}
	}
	if best < 0 {
		return 0, "", false
	}
	return best, model, true
}

// plannedModel is the model the router would pick for this task right now:
// the one whose price window is worth waiting for.
func (a *Agent) plannedModel(class router.Class) string {
	if a.opts.Pin != "" {
		return a.opts.Pin
	}
	dec, err := a.router.Route(router.Input{Mode: a.opts.Mode, Class: class, Used: a.budgetUsed(), Sticky: a.stickyModel()})
	if err != nil {
		return ""
	}
	return dec.Primary()
}

// waitOffPeak defers the run to the next off-peak window when asked to.
func (a *Agent) waitOffPeak(ctx context.Context, class router.Class) error {
	if !a.opts.OffPeak || a.opts.Subagent {
		return nil
	}
	planned := a.plannedModel(class)
	wait, model, ok := OffPeakWait(a.cfg, []string{planned}, time.Now())
	switch {
	case !ok:
		a.emit("warning", map[string]any{"message": fmt.Sprintf("off-peak requested, but %q, the model this task would use, has no off_peak price window: running now", planned)})
		return nil
	case wait <= 0:
		return nil
	}
	until := time.Now().Add(wait)
	a.emit("deferred", map[string]any{"until": until.UTC().Format(time.RFC3339), "wait_s": int(wait.Seconds()), "model": model,
		"reason": "waiting for the off-peak price window of " + model})
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
