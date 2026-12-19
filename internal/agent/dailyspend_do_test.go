package agent

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/store"
)

// With a daily budget set, a spend that cannot be read stops the run before
// it calls a model.
func TestUnreadableDailySpendStopsTheRun(t *testing.T) {
	fake := &fakeProvider{aux: func(string, llm.Request) string { return "{}" }}
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) { return "hello", nil }
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(srv.URL)
	cfg.Budget.DailyUSD = 5
	ctx := context.Background()
	a, err := New(ctx, Deps{Config: cfg, Store: st}, t.TempDir(), "workspace-write", Options{NoCompile: true, Foresight: "off"})
	if err != nil {
		t.Fatal(err)
	}
	st.Close() // every read of the store fails from here on
	_, err = a.Run(ctx, "say hello")
	if err == nil || !strings.Contains(err.Error(), "daily budget") {
		t.Fatalf("the run went on without its daily spend: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.requests) != 0 {
		t.Fatalf("%d model calls were made without a readable spend", len(fake.requests))
	}
}
