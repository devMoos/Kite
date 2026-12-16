package agent

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/mcp"
	"github.com/devmoos/kite/internal/router"
	"github.com/devmoos/kite/internal/store"
)

// A diff review that could not run is not a pass: the run ends unverified,
// and it is not sent into a repair either.
func TestReviewThatCannotRunIsNotAPass(t *testing.T) {
	for _, tc := range []struct {
		name     string
		review   string
		state    State
		verified bool
	}{
		{"answer is not JSON", "I could not look at this.", StateUnverified, false},
		{"review passes", `{"pass":true,"issues":[]}`, StateDone, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeProvider{}
			fake.aux = func(kind string, req llm.Request) string {
				switch kind {
				case "compile":
					return `{"goal":"create hello.txt greeting","deliverables":["hello.txt"],"postconditions":[],
					  "constraints":[],"risky_actions":[],"acceptance_criteria":["the greeting is polite"],"parallel_subtasks":[],"critical":false}`
				case "review":
					return tc.review
				}
				return `{}`
			}
			fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
				if n == 1 {
					return "", []llm.ToolCall{call("c1", "write_file", map[string]any{"path": "hello.txt", "content": "Hello Kite\n"})}
				}
				return "Created hello.txt.", nil
			}
			srv := httptest.NewServer(fake)
			defer srv.Close()
			st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			sink := &recordingSink{}
			ctx := context.Background()
			a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st, Sink: sink.add}, t.TempDir(), "workspace-write", Options{Mode: "auto"})
			if err != nil {
				t.Fatal(err)
			}
			res, err := a.Run(ctx, "Create hello.txt containing a greeting and verify it")
			if err != nil {
				t.Fatalf("run failed: %v (state %s)", err, res.State)
			}
			if res.State != tc.state || res.Verified != tc.verified || res.Repairs != 0 {
				t.Fatalf("state=%s verified=%v repairs=%d, want %s %v 0\n%s", res.State, res.Verified, res.Repairs, tc.state, tc.verified, res.VerifyReport)
			}
			if !tc.verified && !strings.Contains(res.VerifyReport, "[NOT RUN] diff_review") {
				t.Fatalf("the report does not say the review did not run:\n%s", res.VerifyReport)
			}
			sink.mu.Lock()
			defer sink.mu.Unlock()
			for _, e := range sink.events {
				if e.Type != "verify" {
					continue
				}
				if ok, _ := e.Data["ok"].(bool); ok != tc.verified {
					t.Fatalf("verify event ok=%v, want %v: %+v", ok, tc.verified, e.Data)
				}
			}
		})
	}
}

// A key's budget that cannot be read stops the run instead of letting it spend.
func TestKeyBudgetErrorStopsRun(t *testing.T) {
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) { return "hello", nil }
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	key, _, err := st.CreateAPIKey(ctx, "ci")
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st}, t.TempDir(), "workspace-write", Options{NoCompile: true, APIKeyID: key.ID})
	if err != nil {
		t.Fatal(err)
	}
	if over, why := a.keyOverBudget(ctx); over {
		t.Fatalf("a key without a limit was stopped: %s", why)
	}
	// a cancelled context makes the store's read fail
	gone, cancel := context.WithCancel(ctx)
	cancel()
	over, why := a.keyOverBudget(gone)
	if !over || !strings.Contains(why, "could not be checked") {
		t.Fatalf("an unreadable budget let the run go on: over=%v why=%q", over, why)
	}
	if _, err := a.callModel(gone, router.Classify("say hello")); err == nil || !strings.Contains(err.Error(), "could not be checked") {
		t.Fatalf("callModel went on without the budget: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.requests) != 0 {
		t.Fatalf("%d model calls were made without a readable budget", len(fake.requests))
	}
}

// What other runs spend today counts while a run is going, not only at its start.
func TestDailyBudgetSeenDuringRun(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		if n == 2 {
			// another run spends the rest of the day's budget
			if err := st.RecordUsage(ctx, store.UsageRecord{Time: time.Now(), Model: "fake", Provider: "fake", CostUSD: 5}); err != nil {
				panic(err)
			}
		}
		return "", []llm.ToolCall{call(fmt.Sprint("c", n), "list_files", map[string]any{})}
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	cfg := testConfig(srv.URL)
	cfg.Budget.PerTaskUSD = 0
	cfg.Budget.DailyUSD = 5
	a, err := New(ctx, Deps{Config: cfg, Store: st}, t.TempDir(), "workspace-write", Options{NoCompile: true, MaxSteps: 8})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Run(ctx, "fix the bug")
	if err == nil || res.State != StateFailed || !strings.Contains(err.Error(), "daily budget") {
		t.Fatalf("expected a daily budget stop, got %v state=%s", err, res.State)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.main != 2 {
		t.Fatalf("the run made %d model calls, want it stopped after the second", fake.main)
	}
}

// A manifest that is not valid is reported and left out; the other apps of
// the installation are still started.
func TestBadManifestDoesNotDisableOtherApps(t *testing.T) {
	kiteDir := t.TempDir()
	if err := mcp.SaveManifest(kiteDir, &mcp.Manifest{Name: "good", Version: "1", Command: "kite-no-such-command", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mcp.PluginDir(kiteDir), "broken.yaml"), []byte("name: [not, a, name\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sink := &recordingSink{}
	a, err := New(context.Background(), Deps{Config: testConfig("http://127.0.0.1:1"), Store: st, Sink: sink.add, KiteDir: kiteDir}, t.TempDir(), "workspace-write", Options{NoCompile: true})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	// the good app is started (its command does not exist, so it ends as failed: that is its own report)
	deadline := time.Now().Add(30 * time.Second)
	for {
		warned, started := false, false
		sink.mu.Lock()
		for _, e := range sink.events {
			msg, _ := e.Data["message"].(string)
			if e.Type == "warning" && strings.Contains(msg, "skipped broken.yaml") {
				warned = true
			}
			if e.Type == "plugin" && e.Data["name"] == "good" {
				started = true
			}
		}
		sink.mu.Unlock()
		if warned && started {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("warned about the broken manifest: %v, good app started: %v", warned, started)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
