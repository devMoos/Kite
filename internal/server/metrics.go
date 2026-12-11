package server

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/version"
)

// metrics is GET /metrics: the numbers an operator watches, in the Prometheus
// text format. It needs an API key like every other route, and a full one:
// the numbers cover every key's runs.
func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	if k := apiKey(r); k != nil && k.Limited {
		writeErr(w, 403, "metrics cover the runs of every key; use a key made with `kite keys create`")
		return
	}
	ctx := r.Context()
	var b strings.Builder
	metric := func(name, help, typ string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
	}
	label := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace
	sample := func(name string, value float64, labels ...string) {
		b.WriteString(name)
		if len(labels) > 0 {
			b.WriteByte('{')
			for i := 0; i+1 < len(labels); i += 2 {
				if i > 0 {
					b.WriteByte(',')
				}
				fmt.Fprintf(&b, `%s="%s"`, labels[i], label(labels[i+1]))
			}
			b.WriteByte('}')
		}
		fmt.Fprintf(&b, " %g\n", value)
	}
	sorted := func(m map[string]int) []string {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return keys
	}

	metric("kite_info", "The running Kite version.", "gauge")
	sample("kite_info", 1, "version", version.Version)

	if by, err := s.deps.Store.CountBy(ctx, "sessions"); err == nil {
		metric("kite_sessions", "Sessions by their current status.", "gauge")
		for _, k := range sorted(by) {
			sample("kite_sessions", float64(by[k]), "status", k)
		}
	}

	active, waiting := 0, 0
	s.mu.Lock()
	runs := make([]*run, 0, len(s.runs))
	for _, rn := range s.runs {
		runs = append(runs, rn)
	}
	s.mu.Unlock()
	for _, rn := range runs {
		rn.mu.Lock()
		if rn.busy {
			active++
		}
		waiting += len(rn.pending)
		rn.mu.Unlock()
	}
	metric("kite_runs_active", "Runs that are working right now.", "gauge")
	sample("kite_runs_active", float64(active))
	metric("kite_approvals_waiting", "Approval requests and questions nobody has answered yet.", "gauge")
	sample("kite_approvals_waiting", float64(waiting))

	now := time.Now()
	if today, err := s.deps.Store.SpentSince(ctx, startOfToday(now)); err == nil {
		metric("kite_spend_usd_today", "Model spend since local midnight, in US dollars.", "gauge")
		sample("kite_spend_usd_today", today)
		metric("kite_budget_usd_daily", "The configured daily budget (0: none).", "gauge")
		sample("kite_budget_usd_daily", s.deps.Config.Budget.DailyUSD)
	}

	if rows, err := s.deps.Store.CostBy(ctx, "model", store.CostFilter{}); err == nil {
		metric("kite_model_calls_total", "Model calls.", "counter")
		for _, m := range rows {
			sample("kite_model_calls_total", float64(m.Calls), "model", m.Key)
		}
		metric("kite_model_cost_usd_total", "Model spend in US dollars.", "counter")
		for _, m := range rows {
			sample("kite_model_cost_usd_total", m.CostUSD, "model", m.Key)
		}
		metric("kite_model_tokens_total", "Tokens by kind: prompt, cached (part of prompt) and completion.", "counter")
		for _, m := range rows {
			sample("kite_model_tokens_total", float64(m.PromptTokens), "model", m.Key, "kind", "prompt")
			sample("kite_model_tokens_total", float64(m.CachedTokens), "model", m.Key, "kind", "cached")
			sample("kite_model_tokens_total", float64(m.CompletionTokens), "model", m.Key, "kind", "completion")
		}
	}
	if rows, err := s.deps.Store.CostBy(ctx, "model", store.CostFilter{Since: now.Add(-24 * time.Hour)}); err == nil {
		metric("kite_model_latency_p95_ms", "95th percentile of model call latency over the last 24 hours, in milliseconds.", "gauge")
		for _, m := range rows {
			sample("kite_model_latency_p95_ms", float64(m.P95LatencyMs), "model", m.Key)
		}
	}

	if s.deps.Health != nil {
		names := make([]string, 0, len(s.deps.Config.Providers))
		for name := range s.deps.Config.Providers {
			names = append(names, name)
		}
		sort.Strings(names)
		metric("kite_provider_healthy", "1 when the provider is in use, 0 while it is avoided after failures.", "gauge")
		for _, name := range names {
			v := 0.0
			if s.deps.Health.OK(name) {
				v = 1
			}
			sample("kite_provider_healthy", v, "provider", name)
		}
	}

	if by, err := s.deps.Store.CountBy(ctx, "audit"); err == nil {
		metric("kite_audit_decisions_total", "Policy decisions in the audit log.", "counter")
		for _, k := range sorted(by) {
			sample("kite_audit_decisions_total", float64(by[k]), "decision", k)
		}
	}

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = w.Write([]byte(b.String()))
}
