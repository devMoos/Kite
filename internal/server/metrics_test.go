package server

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
)

func TestMetrics(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: config.Default(), Store: st, KiteDir: t.TempDir()})
	full, token, _ := st.CreateAPIKey(ctx, "ops")
	_, limited, _ := st.CreateAPIKeyBy(ctx, "ci", full.ID)
	_ = st.RecordUsage(ctx, store.UsageRecord{SessionID: "ses_1", Time: time.Now(), Model: `odd"name`, Provider: "p", PromptTokens: 100, CachedTokens: 40,
		CompletionTokens: 7, CostUSD: 0.25, Latency: 300 * time.Millisecond})
	_, _ = st.Audit(ctx, store.AuditRecord{SessionID: "ses_1", Tool: "t", Kind: "k", Summary: "s", Decision: "allow", Reason: "r", DecidedBy: "policy"})

	get := func(tok string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/metrics", nil)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}
	if rec := get(""); rec.Code != 401 {
		t.Fatalf("metrics without a key: %d", rec.Code)
	}
	if rec := get(limited); rec.Code != 403 {
		t.Fatalf("metrics with a limited key: %d", rec.Code)
	}
	rec := get(token)
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("metrics: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	body := rec.Body.String()
	for _, want := range []string{
		"# TYPE kite_info gauge",
		`kite_model_calls_total{model="odd\"name"} 1`,
		`kite_model_cost_usd_total{model="odd\"name"} 0.25`,
		`kite_model_tokens_total{model="odd\"name",kind="cached"} 40`,
		`kite_model_latency_p95_ms{model="odd\"name"} 300`,
		"kite_spend_usd_today 0.25",
		"kite_runs_active 0",
		"kite_approvals_waiting 0",
		`kite_audit_decisions_total{decision="allow"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %q\n%s", want, body)
		}
	}
}
