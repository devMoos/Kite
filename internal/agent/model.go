package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/cost"
	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/router"
	"github.com/devmoos/kite/internal/store"
)

func (a *Agent) client(provider string) (ModelClient, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if c, ok := a.clients[provider]; ok {
		return c, nil
	}
	p, ok := a.cfg.Providers[provider]
	if !ok {
		return nil, fmt.Errorf("unknown provider %q", provider)
	}
	key, _, ok := a.creds.Key(provider)
	if !ok {
		return nil, fmt.Errorf("no API key for %s: run `kite auth set %s`", provider, provider)
	}
	timeout := time.Duration(p.TimeoutSec) * time.Second
	c := llm.NewClient(p.BaseURL, key, p.Headers, timeout)
	a.clients[provider] = c
	return c, nil
}

func (a *Agent) budgetUsed() float64 {
	b := a.budget.snapshot()
	return b.UsedFraction()
}

func (a *Agent) stickyModel() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastModel
}

// callModel routes, calls with retry and fallback, and records usage.
func (a *Agent) callModel(ctx context.Context, class router.Class) (*llm.Response, error) {
	dec, err := a.router.Route(router.Input{Mode: a.opts.Mode, Class: class, Failures: a.failures, Used: a.budgetUsed(), Pin: a.opts.Pin, Sticky: a.stickyModel()})
	if err != nil {
		return nil, err
	}
	a.emit("route", map[string]any{"tier": dec.Tier, "model": dec.Primary(), "candidates": dec.Candidates, "reason": dec.Reason, "step": a.fsm.Steps})
	defs := a.reg.Defs()
	var lastErr error
	down := map[string]bool{} // providers that refused the connection in this call
	for i, name := range dec.Candidates {
		m := a.cfg.Models[name]
		if down[m.Provider] {
			continue
		}
		if i > 0 {
			a.emit("fallback", map[string]any{"model": name, "reason": errString(lastErr)})
		}
		c, err := a.client(m.Provider)
		if err != nil {
			lastErr = err
			continue
		}
		msgs := a.contextMessages(m)
		req := llm.Request{Model: m.ID, Messages: msgs, MaxTokens: m.MaxOutput}
		if !m.NoTools {
			req.Tools = defs
		}
		if a.cfg.Agent.Temperature > 0 {
			t := a.cfg.Agent.Temperature
			req.Temperature = &t
		}
		for attempt := 0; attempt < 3; attempt++ {
			start := time.Now()
			var firstToken time.Duration
			resp, shared, err := merger.do(ctx, requestKey(m.Provider, req), func() (*llm.Response, error) {
				return c.Chat(ctx, req, func(d llm.Delta) {
					if firstToken == 0 {
						firstToken = time.Since(start)
					}
					if d.Content != "" {
						a.emit("delta", map[string]any{"text": d.Content})
					}
					if d.Reasoning != "" {
						a.emit("reasoning", map[string]any{"text": d.Reasoning})
					}
				})
			})
			if err == nil && shared {
				a.recordMerged(name, resp.Usage, time.Since(start))
				a.mu.Lock()
				a.lastWindow = m.ContextWindow
				a.lastModel = name
				a.mu.Unlock()
				return resp, nil
			}
			if err == nil {
				a.router.Health().Success(m.Provider)
				if firstToken == 0 {
					firstToken = time.Since(start)
				}
				a.router.Health().Observe(m.Provider, firstToken)
				a.recordUsage(ctx, name, m, resp.Usage, time.Since(start))
				a.mu.Lock()
				a.lastWindow = m.ContextWindow
				a.lastModel = name
				a.mu.Unlock()
				return resp, nil
			}
			lastErr = err
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			a.router.Health().Failure(m.Provider)
			a.emit("model_error", map[string]any{"model": name, "attempt": attempt + 1, "error": err.Error()})
			if llm.Unreachable(err) {
				down[m.Provider] = true
			}
			if !llm.Retryable(err) {
				break
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(1+attempt*3) * time.Second):
			}
		}
	}
	if lastErr == nil {
		lastErr = errors.New("no model candidates")
	}
	return nil, fmt.Errorf("all models failed (%s): %w", strings.Join(dec.Candidates, ", "), lastErr)
}

// auxCall is a small, non-streaming helper call (intent compiler, foresight, review,
// reflection, compaction) on the fast tier. It counts against the budget.
func (a *Agent) auxCall(ctx context.Context, purpose string, msgs []llm.Message, maxTokens int) (string, error) {
	mode := "fast"
	if a.opts.Mode == "local" {
		mode = "local"
	}
	dec, err := a.router.Route(router.Input{Mode: mode, Used: a.budgetUsed()})
	if err != nil {
		return "", err
	}
	if over, why := a.budget.snapshot().Exceeded(); over {
		return "", errors.New(why)
	}
	var lastErr error
	down := map[string]bool{}
	for _, name := range dec.Candidates {
		m := a.cfg.Models[name]
		if down[m.Provider] {
			continue
		}
		c, err := a.client(m.Provider)
		if err != nil {
			lastErr = err
			continue
		}
		start := time.Now()
		cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		req := llm.Request{Model: m.ID, Messages: msgs, MaxTokens: maxTokens}
		resp, shared, err := merger.do(cctx, requestKey(m.Provider, req), func() (*llm.Response, error) { return c.Chat(cctx, req, nil) })
		cancel()
		if err != nil {
			lastErr = err
			a.router.Health().Failure(m.Provider)
			down[m.Provider] = llm.Unreachable(err)
			continue
		}
		if shared {
			a.recordMerged(name, resp.Usage, time.Since(start))
		} else {
			a.router.Health().Success(m.Provider)
			a.recordUsage(ctx, name, m, resp.Usage, time.Since(start))
		}
		a.emit("aux", map[string]any{"purpose": purpose, "model": name})
		return resp.Message.Content, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no model available")
	}
	return "", lastErr
}

func (a *Agent) recordUsage(ctx context.Context, alias string, m config.Model, u llm.Usage, latency time.Duration) {
	now := time.Now()
	usd := cost.Compute(m.Price, u, now)
	_, _, _, offPeak := cost.Rates(m.Price, now)
	a.budget.add(usd)
	_ = a.deps.Store.RecordUsage(ctx, store.UsageRecord{
		SessionID: a.sess.ID, Time: now, Model: alias, Provider: m.Provider, PromptTokens: u.PromptTokens,
		CachedTokens: u.CachedTokens, CompletionTokens: u.CompletionTokens, CostUSD: usd, Latency: latency,
		OffPeak: offPeak, Estimated: u.Estimated, APIKeyID: a.sess.APIKeyID,
	})
	b := a.budget.snapshot()
	hit := 0.0
	if u.PromptTokens > 0 {
		hit = float64(u.CachedTokens) / float64(u.PromptTokens)
	}
	a.emit("usage", map[string]any{
		"model": alias, "prompt_tokens": u.PromptTokens, "cached_tokens": u.CachedTokens, "completion_tokens": u.CompletionTokens,
		"cache_hit_rate": hit, "cost_usd": usd, "task_cost_usd": b.SpentTask, "latency_ms": latency.Milliseconds(),
		"off_peak": offPeak, "estimated": u.Estimated,
	})
}

// recordMerged reports a response shared with an identical in-flight request:
// no extra tokens were billed, so it adds nothing to the budget or the cost log.
func (a *Agent) recordMerged(alias string, u llm.Usage, latency time.Duration) {
	b := a.budget.snapshot()
	a.emit("usage", map[string]any{
		"model": alias, "prompt_tokens": 0, "cached_tokens": 0, "completion_tokens": 0, "merged_prompt_tokens": u.PromptTokens,
		"cache_hit_rate": 0.0, "cost_usd": 0.0, "task_cost_usd": b.SpentTask, "latency_ms": latency.Milliseconds(),
		"off_peak": false, "estimated": false, "merged": true,
	})
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
