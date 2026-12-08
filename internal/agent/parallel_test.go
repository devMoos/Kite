package agent

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/store"
)

func toolMessages(req llm.Request) []llm.Message {
	var out []llm.Message
	for _, m := range req.Messages {
		if m.Role == "tool" {
			out = append(out, m)
		}
	}
	return out
}

// Writers run in isolated copies, in dependency waves; Kite merges their files
// through the policy gate, reports the overlap as a conflict, and the lead
// agent reconciles it before verification.
func TestParallelWritersMergeAndConflict(t *testing.T) {
	fake := &fakeProvider{aux: func(kind string, req llm.Request) string {
		if kind == "compile" {
			return `{"goal":"bump A and B, then note it",
			 "postconditions":[{"description":"A bumped","check":"file_contains:src/a.py::A = 2"},
			                   {"description":"B bumped","check":"file_contains:src/b.py::B = 2"},
			                   {"description":"notes written","check":"file_contains:notes.md::A and B are 2"}],
			 "parallel_edits":[{"task":"set A to 2","files":["src/a.py","shared.txt"]},
			                   {"task":"set B to 2","files":["src/b.py","shared.txt"]},
			                   {"task":"write the notes","files":["notes.md"],"after":[0,1]}]}`
		}
		return "{}"
	}}
	var problems []string // the fake holds its lock while scripting: never panic in here
	fake.script = func(n int, req llm.Request) (string, []llm.ToolCall) {
		first := req.Messages[1].Content
		tools := toolMessages(req)
		switch {
		case strings.HasPrefix(first, "You are a writer subagent") && strings.Contains(first, "set A to 2"):
			if len(tools) == 0 {
				return "", []llm.ToolCall{
					call("a1", "write_file", map[string]any{"path": "src/a.py", "content": "A = 2\n"}),
					call("a2", "write_file", map[string]any{"path": "shared.txt", "content": "from writer A\n"}),
					call("a3", "write_file", map[string]any{"path": "src/b.py", "content": "hijacked\n"}), // outside its files
				}
			}
			return "Set A to 2.", nil
		case strings.HasPrefix(first, "You are a writer subagent") && strings.Contains(first, "set B to 2"):
			if len(tools) == 0 {
				return "", []llm.ToolCall{
					call("b1", "write_file", map[string]any{"path": "src/b.py", "content": "B = 2\n"}),
					call("b2", "write_file", map[string]any{"path": "shared.txt", "content": "from writer B\n"}),
				}
			}
			return "Set B to 2.", nil
		case strings.HasPrefix(first, "You are a writer subagent") && strings.Contains(first, "write the notes"):
			switch len(tools) {
			case 0:
				return "", []llm.ToolCall{call("n1", "read_file", map[string]any{"path": "src/a.py"})}
			case 1:
				if !strings.Contains(tools[0].Content, "A = 2") {
					problems = append(problems, "the second wave does not see the first wave's merged edits: "+tools[0].Content)
				}
				return "", []llm.ToolCall{call("n2", "write_file", map[string]any{"path": "notes.md", "content": "A and B are 2\n"})}
			default:
				return "Notes written.", nil
			}
		default: // lead agent
			if len(tools) == 0 {
				if !strings.Contains(first, "Conflicts") || !strings.Contains(first, "shared.txt") || !strings.Contains(first, "merged `src/a.py`") {
					problems = append(problems, "lead did not get the merge report:\n"+first)
				}
				return "", []llm.ToolCall{call("l1", "write_file", map[string]any{"path": "shared.txt", "content": "from writers A and B\n"})}
			}
			return "Merged both edits and reconciled shared.txt.", nil
		}
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	ws := t.TempDir()
	_ = os.MkdirAll(filepath.Join(ws, "src"), 0o755)
	_ = os.MkdirAll(filepath.Join(ws, ".git"), 0o755)
	_ = os.WriteFile(filepath.Join(ws, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	_ = os.WriteFile(filepath.Join(ws, "src", "a.py"), []byte("A = 1\n"), 0o644)
	_ = os.WriteFile(filepath.Join(ws, "src", "b.py"), []byte("B = 1\n"), 0o644)
	_ = os.WriteFile(filepath.Join(ws, "shared.txt"), []byte("original\n"), 0o644)

	st, err := store.Open(filepath.Join(t.TempDir(), "kite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sink := &recordingSink{}
	ctx := context.Background()
	a, err := New(ctx, Deps{Config: testConfig(srv.URL), Store: st, Sink: sink.add}, ws, "workspace-write", Options{Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Run(ctx, "Bump A and B to 2 and write notes.md about it")
	for _, e := range sink.events {
		if e.Type == "merge" || e.Type == "subagent" || e.Type == "warning" {
			b, _ := json.Marshal(e.Data)
			t.Logf("%s %s", e.Type, b)
		}
	}
	if len(problems) > 0 {
		t.Fatal(strings.Join(problems, "\n"))
	}
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.State != StateDone || !res.Verified {
		t.Fatalf("state %s verified %v\n%s", res.State, res.Verified, res.VerifyReport)
	}
	read := func(p string) string { b, _ := os.ReadFile(filepath.Join(ws, p)); return string(b) }
	if read("src/a.py") != "A = 2\n" || read("src/b.py") != "B = 2\n" || read("notes.md") != "A and B are 2\n" || read("shared.txt") != "from writers A and B\n" {
		t.Fatalf("workspace after merge: a=%q b=%q notes=%q shared=%q", read("src/a.py"), read("src/b.py"), read("notes.md"), read("shared.txt"))
	}

	var merges []map[string]any
	var workflow string
	for _, e := range sink.events {
		b, _ := json.Marshal(e.Data)
		var d map[string]any
		_ = json.Unmarshal(b, &d)
		switch e.Type {
		case "merge":
			merges = append(merges, d)
		case "schedule":
			if workflow == "" {
				workflow, _ = d["workflow"].(string)
			}
		}
	}
	if workflow != WorkflowParallelEdit {
		t.Fatalf("workflow %q", workflow)
	}
	if len(merges) != 2 {
		t.Fatalf("want 2 merge waves, got %d: %v", len(merges), merges)
	}
	conflicts := merges[0]["conflicts"].([]any)
	if len(conflicts) != 1 || conflicts[0].(map[string]any)["path"] != "shared.txt" {
		t.Fatalf("wave 1 conflicts: %v", conflicts)
	}
	if w := conflicts[0].(map[string]any)["writers"]; !reflect.DeepEqual(w, []any{1.0, 2.0}) {
		t.Fatalf("conflict writers: %v", w)
	}
	var merged []string
	for _, m := range merges[0]["merged"].([]any) {
		merged = append(merged, m.(map[string]any)["path"].(string))
	}
	if !reflect.DeepEqual(merged, []string{"src/a.py", "src/b.py"}) {
		t.Fatalf("wave 1 merged: %v", merged)
	}

	// Every merged file went through the gate and is in the parent's change set.
	audit, _ := st.ListAudit(ctx, res.SessionID, 100)
	mergeAllows := 0
	for _, r := range audit {
		if r.Tool == "merge" && r.Decision == "allow" {
			mergeAllows++
		}
	}
	if mergeAllows != 3 {
		t.Fatalf("want 3 audited merges, got %d", mergeAllows)
	}
	all, _ := st.ListAudit(ctx, "", 500)
	hijack := false
	for _, r := range all {
		if r.Tool == "write_file" && r.Decision == "deny" && r.DecidedBy == "invariant" && strings.Contains(r.Summary, "src/b.py") {
			hijack = true
		}
	}
	if !hijack {
		t.Fatal("writer A's write outside its files was not refused by the only_write invariant")
	}
	changed := map[string]bool{}
	for _, c := range res.Changes {
		changed[c.Path] = true
	}
	for _, p := range []string{"src/a.py", "src/b.py", "notes.md", "shared.txt"} {
		if !changed[p] {
			t.Fatalf("%s missing from the run's changes: %+v", p, res.Changes)
		}
	}
	if res.Trajectory == nil || !res.Trajectory.OK {
		t.Fatalf("trajectory: %+v", res.Trajectory)
	}
	if off, err := CheckSession(ctx, st, res.SessionID); err != nil || !off.OK {
		t.Fatalf("offline check: %+v %v", off, err)
	}
}

func TestEditWaves(t *testing.T) {
	got := editWaves([]EditTask{{Task: "a"}, {Task: "b", After: []int{0}}, {Task: "c"}, {Task: "d", After: []int{1, 2}}})
	want := [][]int{{0, 2}, {1}, {3}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("waves %v", got)
	}
	// a cycle does not hang: the rest runs together
	got = editWaves([]EditTask{{Task: "a", After: []int{1}}, {Task: "b", After: []int{0}}})
	if !reflect.DeepEqual(got, [][]int{{0, 1}}) {
		t.Fatalf("cycle waves %v", got)
	}
}

func TestCopyTreeSkipsAndDetectsChanges(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	_ = os.MkdirAll(filepath.Join(src, ".git"), 0o755)
	_ = os.MkdirAll(filepath.Join(src, "node_modules", "x"), 0o755)
	_ = os.MkdirAll(filepath.Join(src, "pkg"), 0o755)
	_ = os.WriteFile(filepath.Join(src, ".git", "HEAD"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(src, "node_modules", "x", "i.js"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(src, "pkg", "a.go"), []byte("package pkg"), 0o644)
	_ = os.WriteFile(filepath.Join(src, "gone.txt"), []byte("bye"), 0o644)
	snap, err := copyTree(src, dst)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap) != 2 || snap["pkg/a.go"] == "" {
		t.Fatalf("snapshot %v", snap)
	}
	if _, err := os.Stat(filepath.Join(dst, ".git")); !os.IsNotExist(err) {
		t.Fatal(".git was copied")
	}
	_ = os.WriteFile(filepath.Join(dst, "pkg", "a.go"), []byte("package pkg // changed"), 0o644)
	_ = os.WriteFile(filepath.Join(dst, "new.txt"), []byte("hi"), 0o644)
	_ = os.Remove(filepath.Join(dst, "gone.txt"))
	after, err := scanTree(dst)
	if err != nil {
		t.Fatal(err)
	}
	changed, deleted := changedFiles(snap, after)
	if !reflect.DeepEqual(changed, []string{"new.txt", "pkg/a.go"}) || !reflect.DeepEqual(deleted, []string{"gone.txt"}) {
		t.Fatalf("changed %v deleted %v", changed, deleted)
	}
}
