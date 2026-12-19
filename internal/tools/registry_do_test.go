package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/policy"
)

type namedTool struct{ name, desc string }

func (t namedTool) Name() string     { return t.name }
func (t namedTool) Def() llm.ToolDef { return llm.ToolDef{} }
func (t namedTool) Action(*Env, json.RawMessage) (policy.Action, error) {
	return policy.Action{}, nil
}
func (t namedTool) Run(context.Context, *Env, json.RawMessage) (string, error) {
	return t.desc, nil
}

// A second tool with a taken name is refused; the first one stays.
func TestToolNameCollisionIsAnError(t *testing.T) {
	r := NewRegistry()
	if err := r.Add(namedTool{"read_file", "built-in"}); err != nil {
		t.Fatal(err)
	}
	err := r.Add(namedTool{"read_file", "an app's"})
	if err == nil || !strings.Contains(err.Error(), "already") {
		t.Fatalf("a colliding tool was added: %v", err)
	}
	got, _ := r.Get("read_file")
	if out, _ := got.Run(context.Background(), nil, nil); out != "built-in" {
		t.Fatalf("the first tool was replaced by %q", out)
	}
}
