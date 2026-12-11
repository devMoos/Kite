package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/agent"
	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/store"
)

// A key with a daily budget cannot start runs once it is spent, runs that
// share the key stop each other, and GET /cost shows spend and limit per key.
func TestAPIKeyDailyBudget(t *testing.T) {
	llmSrv := fakeLLM()
	defer llmSrv.Close()
	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{"fake": {BaseURL: llmSrv.URL, Local: true}}
	cfg.Models = map[string]config.Model{"fake": {Provider: "fake", ID: "f", ContextWindow: 10000, Price: config.Price{Input: 1, Output: 1}}}
	cfg.Tiers = map[string][]string{"fast": {"fake"}, "standard": {"fake"}, "strong": {"fake"}, "long": {"fake"}}
	cfg.Server.WorkspaceRoots = []string{os.TempDir()}
	cfg.Server.RatePerMinute = 100000 // the test polls
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(agent.Deps{Config: cfg, Store: st, KiteDir: t.TempDir()})
	defer s.Shutdown()
	h := s.Handler()
	ctx := context.Background()
	do := func(token, method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	today := time.Now()
	since := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, today.Location())

	// a key that has spent its limit starts nothing; another key is not affected
	spent, spentToken, _ := st.CreateAPIKey(ctx, "spent")
	_, otherToken, _ := st.CreateAPIKey(ctx, "other")
	if ok, err := st.SetAPIKeyBudget(ctx, spent.ID, 0.5); err != nil || !ok {
		t.Fatalf("set budget: %v %v", ok, err)
	}
	if err := st.RecordUsage(ctx, store.UsageRecord{SessionID: "ses_x", Time: time.Now(), Model: "fake", Provider: "fake", CostUSD: 0.6, APIKeyID: spent.ID}); err != nil {
		t.Fatal(err)
	}
	rec := do(spentToken, "POST", "/sessions", map[string]any{"workspace": t.TempDir(), "task": "hello"})
	if rec.Code != 402 || !strings.Contains(rec.Body.String(), "daily budget of this API key") {
		t.Fatalf("a key over its budget started a run: %d %s", rec.Code, rec.Body)
	}
	if rec := do(otherToken, "POST", "/sessions", map[string]any{"workspace": t.TempDir()}); rec.Code != 201 {
		t.Fatalf("another key was refused: %d %s", rec.Code, rec.Body)
	}

	// GET /cost reports spend and limit per key
	var costOut struct {
		Keys []struct {
			ID     string  `json:"id"`
			Spent  float64 `json:"spent_today"`
			Budget float64 `json:"budget_usd_daily"`
		} `json:"keys"`
	}
	_ = json.Unmarshal(do(otherToken, "GET", "/cost", nil).Body.Bytes(), &costOut)
	found := false
	for _, k := range costOut.Keys {
		if k.ID == spent.ID {
			found = k.Spent == 0.6 && k.Budget == 0.5
		}
	}
	if !found {
		t.Fatalf("GET /cost does not show the key's spend and limit: %+v", costOut.Keys)
	}

	// raising the limit over the API lets the key work again
	if rec := do(otherToken, "POST", "/keys/"+spent.ID+"/budget", map[string]any{"budget_usd_daily": 5}); rec.Code != 200 {
		t.Fatalf("set budget over the API: %d %s", rec.Code, rec.Body)
	}
	if rec := do(otherToken, "POST", "/keys/"+spent.ID+"/budget", map[string]any{"budget_usd_daily": -1}); rec.Code != 400 {
		t.Fatalf("a negative budget: %d", rec.Code)
	}
	if rec := do(spentToken, "POST", "/sessions", map[string]any{"workspace": t.TempDir()}); rec.Code != 201 {
		t.Fatalf("after raising the limit: %d %s", rec.Code, rec.Body)
	}

	// two runs at once on a key whose limit the first model call passes:
	// together they make at most one call each
	tiny, tinyToken, _ := st.CreateAPIKey(ctx, "tiny")
	_, _ = st.SetAPIKeyBudget(ctx, tiny.ID, 0.000001)
	var ids []string
	for i := 0; i < 2; i++ {
		rec := do(tinyToken, "POST", "/sessions", map[string]any{"workspace": t.TempDir(), "task": "say hello"})
		if i > 0 && rec.Code == 402 {
			// the first run has already spent the limit: the refusal is the
			// behaviour under test, only sooner
			continue
		}
		if rec.Code != 201 {
			t.Fatalf("start run %d: %d %s", i, rec.Code, rec.Body)
		}
		var sess store.Session
		_ = json.Unmarshal(rec.Body.Bytes(), &sess)
		ids = append(ids, sess.ID)
	}
	deadline := time.Now().Add(60 * time.Second)
	for _, id := range ids {
		for {
			var got struct {
				Busy    bool          `json:"busy"`
				Session store.Session `json:"session"`
			}
			body := do(tinyToken, "GET", "/sessions/"+id, nil).Body.Bytes()
			_ = json.Unmarshal(body, &got)
			if os.Getenv("KITE_TEST_DEBUG") != "" {
				t.Logf("%s", body)
			}
			if !got.Busy && got.Session.Status != "running" && got.Session.Status != "idle" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("run %s did not end", id)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	const oneCall = 15.0 / 1e6 // 10 prompt + 5 completion tokens at $1 per million
	_, total, err := st.KeyBudget(ctx, tiny.ID, since)
	if err != nil || total <= 0 {
		t.Fatalf("the runs recorded no spend: %v %v", total, err)
	}
	if total > 2*oneCall+1e-12 {
		t.Fatalf("two runs on one key spent %.8f, more than one model call each (%.8f)", total, 2*oneCall)
	}
	if rec := do(tinyToken, "POST", "/sessions", map[string]any{"workspace": t.TempDir(), "task": "again"}); rec.Code != 402 {
		t.Fatalf("a third run started on the spent key: %d", rec.Code)
	}
}
