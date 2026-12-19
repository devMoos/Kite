package agent

import (
	"context"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/store"
)

// Subagents share their parent's budget; each reports only what its own calls
// cost, and the parent's task total counts both once.
func TestSubagentReportsItsOwnCost(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	deps := Deps{Config: testConfig("http://127.0.0.1:1"), Store: st}
	parent, err := New(ctx, deps, t.TempDir(), "workspace-write", Options{Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	var kids []*Agent
	for range 2 {
		child := &store.Session{ParentID: parent.sess.ID, Workspace: parent.ws.Root, Mode: "fast", Permission: "read-only"}
		if err := st.CreateSession(ctx, child); err != nil {
			t.Fatal(err)
		}
		kid, err := build(ctx, deps, child, parent.ws, Options{Mode: "fast", Subagent: true, NoCompile: true, NoVerify: true, NoPlugins: true}, parent)
		if err != nil {
			t.Fatal(err)
		}
		kid.resetRunState(ctx)
		kids = append(kids, kid)
	}
	m := deps.Config.Models["fake"]
	for _, kid := range kids {
		kid.recordUsage(ctx, "fake", m, llm.Usage{PromptTokens: 660}, time.Millisecond)
	}
	near := func(got, want float64) bool { return math.Abs(got-want) < 1e-9 }
	for i, kid := range kids {
		if got := kid.runCost(); !near(got, 0.00066) {
			t.Errorf("subagent %d reports %.6f, want 0.00066", i, got)
		}
	}
	if got := parent.runCost(); !near(got, 0.00132) {
		t.Errorf("the parent's task costs %.6f, want 0.00132", got)
	}
}
