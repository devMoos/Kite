package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/policy"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/tools"
)

type stubTool struct{ name, desc string }

func (s stubTool) Name() string { return s.name }
func (s stubTool) Def() llm.ToolDef {
	return llm.ToolDef{Type: "function", Function: llm.FunctionDef{Name: s.name, Description: s.desc, Parameters: json.RawMessage(`{"type":"object"}`)}}
}
func (s stubTool) Action(*tools.Env, json.RawMessage) (policy.Action, error) {
	return policy.Action{Tool: s.name, Kind: policy.KindPlugin, Plugin: "x", PluginTool: s.name, PluginReadOnly: true, Summary: s.name}, nil
}
func (s stubTool) Run(context.Context, *tools.Env, json.RawMessage) (string, error) {
	return "ran " + s.name, nil
}

func TestToolsAreDeferredPastTheLimitAndFoundOnDemand(t *testing.T) {
	fake := &fakeProvider{aux: func(string, llm.Request) string { return `{}` }}
	var offered [][]string
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		var names []string
		for _, d := range req.Tools {
			names = append(names, d.Function.Name)
		}
		offered = append(offered, names)
		switch n {
		case 1:
			return "", []llm.ToolCall{call("c1", "find_tools", map[string]any{"query": "create issue", "limit": 2})}
		case 2:
			return "", []llm.ToolCall{call("c2", "mcp__tracker__create_issue", map[string]any{})}
		}
		return "Done.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	ws := filepath.Join(t.TempDir(), "project")
	_ = os.Mkdir(ws, 0o755)
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sink := &recordingSink{}
	cfg := testConfig(srv.URL)
	cfg.Plugins.DeferAbove = 3
	ctx := context.Background()
	a, err := New(ctx, Deps{Config: cfg, Store: st, Sink: sink.add}, ws, "full", Options{NoVerify: true, NoCompile: true, Foresight: "off"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	has := func(names []string, n string) bool {
		for _, x := range names {
			if x == n {
				return true
			}
		}
		return false
	}
	// few app tools: all are sent, find_tools is not
	a.reg.Add(stubTool{"mcp__tracker__create_issue", "Create an issue in the tracker"})
	a.reg.Add(stubTool{"mcp__tracker__list_issues", "List issues"})
	var few []string
	for _, d := range a.toolDefs() {
		few = append(few, d.Function.Name)
	}
	if has(few, "find_tools") || !has(few, "mcp__tracker__create_issue") || !has(few, "read_file") {
		t.Fatalf("below the limit: %v", few)
	}
	for i := 0; i < 6; i++ {
		a.reg.Add(stubTool{fmt.Sprintf("mcp__other__thing_%d", i), "Unrelated tool"})
	}
	if _, err := a.Run(ctx, "file an issue"); err != nil {
		t.Fatal(err)
	}
	if len(offered) < 3 {
		t.Fatalf("model calls: %d", len(offered))
	}
	if !has(offered[0], "find_tools") || has(offered[0], "mcp__tracker__create_issue") || has(offered[0], "mcp__other__thing_0") || !has(offered[0], "read_file") {
		t.Fatalf("first request should defer app tools: %v", offered[0])
	}
	if !has(offered[1], "mcp__tracker__create_issue") || has(offered[1], "mcp__other__thing_0") {
		t.Fatalf("second request should carry the found tool only: %v", offered[1])
	}
	results := map[string]string{}
	sink.mu.Lock()
	for _, e := range sink.events {
		if e.Type == "tool_result" {
			results[strOf(e.Data["id"])] = strOf(e.Data["output"])
		}
	}
	sink.mu.Unlock()
	if !strings.Contains(results["c1"], "mcp__tracker__create_issue") || strings.Contains(results["c1"], "thing_") || results["c2"] != "ran mcp__tracker__create_issue" {
		t.Fatalf("results: %v", results)
	}
	if !parallelSafe("x", policy.Action{Kind: policy.KindPlugin, PluginReadOnly: true}) || parallelSafe("x", policy.Action{Kind: policy.KindPlugin}) || parallelSafe("x", policy.Action{Kind: policy.KindWrite}) || parallelSafe("update_plan", policy.Action{Kind: policy.KindMeta}) || !parallelSafe("read_file", policy.Action{Kind: policy.KindRead}) {
		t.Fatal("parallelSafe")
	}
}

func TestSkillsLoadOnDemandAndHooksRunAfterWrites(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hooks in this test use sh")
	}
	fake := &fakeProvider{aux: func(string, llm.Request) string { return `{}` }}
	var system string
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		system = req.Messages[0].Content
		switch n {
		case 1:
			return "", []llm.ToolCall{call("c1", "use_skill", map[string]any{"name": "release-notes"}), call("c2", "use_skill", map[string]any{"name": "nope"})}
		case 2:
			return "", []llm.ToolCall{call("c3", "write_file", map[string]any{"path": "ok.txt", "content": "fine\n"})}
		case 3:
			return "", []llm.ToolCall{call("c4", "write_file", map[string]any{"path": "it's bad.txt", "content": "FORBIDDEN\n"})}
		}
		return "Done.", nil
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	ws := filepath.Join(t.TempDir(), "project")
	kiteDir := t.TempDir()
	mk := func(path, text string) {
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mk(filepath.Join(ws, ".kite", "skills", "release-notes", "SKILL.md"), "---\nname: release-notes\ndescription: How we write release notes\n---\n\nSECRET-STEP: group changes by area.\n")
	mk(filepath.Join(kiteDir, "skills", "my-style", "SKILL.md"), "# My style\n\nShort sentences.\n")
	mk(filepath.Join(kiteDir, "skills", "release-notes", "SKILL.md"), "---\ndescription: the user's copy, hidden by the project's\n---\nUSER-COPY\n")
	mk(filepath.Join(ws, ".kite", "project.yaml"), "hooks:\n  after_write:\n    - \"echo {path} >> hook.log\"\n    - \"! grep -q FORBIDDEN {path} || (echo found a forbidden word; exit 4)\"\n  before_done:\n    - \"echo before-done-ran\"\n")
	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sink := &recordingSink{}
	ctx := context.Background()
	a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st, Sink: sink.add, KiteDir: kiteDir}, ws, "full", Options{NoVerify: true, NoCompile: true, Foresight: "off"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if v := a.verifyCommands(); len(v) == 0 || v[len(v)-1] != "echo before-done-ran" {
		t.Fatalf("before_done hooks are not part of verification: %v", v)
	}
	if _, err := a.Run(ctx, "write the notes"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(system, "- release-notes: How we write release notes") || !strings.Contains(system, "- my-style: My style") ||
		strings.Contains(system, "SECRET-STEP") || strings.Contains(system, "the user's copy") {
		t.Fatalf("system prompt should list skills by name only:\n%s", system[len(system)-600:])
	}
	results := map[string]string{}
	hooks := 0
	sink.mu.Lock()
	for _, e := range sink.events {
		switch e.Type {
		case "tool_result":
			results[strOf(e.Data["id"])] = strOf(e.Data["output"])
		case "hook":
			hooks++
		}
	}
	sink.mu.Unlock()
	if !strings.Contains(results["c1"], "SECRET-STEP: group changes by area.") || strings.Contains(results["c1"], "USER-COPY") {
		t.Errorf("use_skill: %q", results["c1"])
	}
	if !strings.Contains(results["c2"], `no skill named "nope". Skills: release-notes, my-style`) {
		t.Errorf("unknown skill: %q", results["c2"])
	}
	if strings.Contains(results["c3"], "hook") {
		t.Errorf("a passing hook should add nothing: %q", results["c3"])
	}
	if !strings.Contains(results["c4"], "after_write hook failed (exit 4)") || !strings.Contains(results["c4"], "found a forbidden word") {
		t.Errorf("failing hook should reach the model: %q", results["c4"])
	}
	log, _ := os.ReadFile(filepath.Join(ws, "hook.log"))
	if string(log) != "ok.txt\nit's bad.txt\n" || hooks != 4 {
		t.Errorf("hook.log = %q, hook events = %d", log, hooks)
	}
}
