package connect

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/devmoos/kite/internal/llm"
	"github.com/devmoos/kite/internal/policy"
	"github.com/devmoos/kite/internal/tools"
)

// ToolPrefix starts the name of every connection tool.
const ToolPrefix = "api__"

// rawOp is the general request tool every connection has.
const rawOp = "request"

// ToolName is the name an operation has for the model. Providers cap tool
// names at 64 characters; a longer one is cut and ends in a hash of the whole.
func ToolName(connection, op string) string {
	n := ToolPrefix + connection + "__" + op
	if len(n) <= 64 {
		return n
	}
	sum := sha256.Sum256([]byte(connection + "\x00" + op))
	return n[:55] + "_" + hex.EncodeToString(sum[:4])
}

// Tools returns one tool per operation of the client's provider, and the
// general request tool.
func Tools(c *Client) []tools.Tool {
	out := make([]tools.Tool, 0, len(c.P.Operations)+1)
	for i := range c.P.Operations {
		out = append(out, &opTool{c: c, op: &c.P.Operations[i]})
	}
	return append(out, &rawTool{c: c})
}

type opTool struct {
	c  *Client
	op *Operation
}

func (t *opTool) Name() string { return ToolName(t.c.Conn.Name, t.op.Name) }

// ReadOnly reports whether the tool can only read, whatever its arguments.
func (t *opTool) ReadOnly() bool { return t.op.IsReadOnly() }

func title(p *Provider) string {
	if p.Title != "" {
		return p.Title
	}
	return p.Name
}

func (t *opTool) Def() llm.ToolDef {
	desc := fmt.Sprintf("[%s] %s", title(t.c.P), strings.Join(strings.Fields(t.op.Description), " "))
	switch {
	case t.op.IsReadOnly():
		desc += " Read-only."
	case t.op.Destructive:
		desc += " Destructive: the user is asked first."
	default:
		desc += " Changes data: the user is asked first."
	}
	if len(desc) > 1024 {
		desc = desc[:1024]
	}
	return llm.ToolDef{Type: "function", Function: llm.FunctionDef{Name: t.Name(), Description: desc, Parameters: Schema(t.c.P, t.op)}}
}

// Schema builds the JSON schema of an operation's arguments.
func Schema(p *Provider, op *Operation) json.RawMessage {
	props := map[string]any{}
	required := []string{}
	for _, prm := range append(append([]Param{}, op.Params...), pagingParams(p, op)...) {
		typ := prm.Type
		if typ == "" {
			typ = "string"
		}
		s := map[string]any{"type": typ}
		if prm.Description != "" {
			s["description"] = prm.Description
		}
		if len(prm.Enum) > 0 {
			s["enum"] = prm.Enum
		}
		if typ == "array" {
			s["items"] = map[string]any{}
		}
		props[prm.Name] = s
		if prm.Required && prm.Default == nil {
			required = append(required, prm.Name)
		}
	}
	if op.Paginate && p.Pagination != nil {
		props["pages"] = map[string]any{"type": "integer", "description": fmt.Sprintf("How many pages to read in this one call (default 1, at most %d).", maxPages)}
	}
	if len(op.Pick) > 0 {
		props["all_fields"] = map[string]any{"type": "boolean", "description": "Return every field instead of the short form (" + strings.Join(op.Pick, ", ") + "). Large."}
	}
	return mustJSON(map[string]any{"type": "object", "properties": props, "required": required})
}

func compact(raw json.RawMessage, max int) string {
	s := strings.Join(strings.Fields(string(raw)), " ")
	if len(s) > max {
		s = s[:max] + "…"
	}
	return s
}

func (t *opTool) Action(env *tools.Env, args json.RawMessage) (policy.Action, error) {
	return policy.Action{Tool: t.Name(), Kind: policy.KindPlugin, Plugin: t.c.Conn.Name, PluginTool: t.op.Name,
		PluginNetwork: true, PluginReadOnly: t.op.IsReadOnly(),
		Summary: fmt.Sprintf("%s/%s %s", t.c.Conn.Name, t.op.Name, compact(args, 200))}, nil
}

func parseArgs(raw json.RawMessage) (map[string]any, error) {
	args := map[string]any{}
	if len(raw) == 0 || string(raw) == "null" {
		return args, nil
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, errors.New("arguments must be a JSON object")
	}
	return args, nil
}

func cut(env *tools.Env, text string) string {
	if env != nil && env.MaxOutput > 0 && len(text) > env.MaxOutput {
		return text[:env.MaxOutput] + "\n… [answer cut; ask for fewer results or fewer pages]"
	}
	return text
}

func (t *opTool) Run(ctx context.Context, env *tools.Env, raw json.RawMessage) (string, error) {
	args, err := parseArgs(raw)
	if err != nil {
		return "", err
	}
	out, err := t.c.Call(ctx, t.op, args)
	return cut(env, out), err
}

// rawTool sends any request to the connection's API, for what the catalog
// has no operation for.
type rawTool struct{ c *Client }

func (t *rawTool) Name() string { return ToolName(t.c.Conn.Name, rawOp) }

func (t *rawTool) Def() llm.ToolDef {
	desc := fmt.Sprintf("[%s] Send any request to the %s API (%s) when no dedicated tool fits. The path is relative to the API's base address; authentication is added for you. GET is read-only; anything else asks the user first.",
		title(t.c.P), title(t.c.P), t.c.P.BaseURL)
	if t.c.P.Docs != "" {
		desc += " API reference: " + t.c.P.Docs
	}
	return llm.ToolDef{Type: "function", Function: llm.FunctionDef{Name: t.Name(), Description: desc,
		Parameters: json.RawMessage(`{"type":"object","properties":{"method":{"type":"string","enum":["GET","POST","PUT","PATCH","DELETE"]},"path":{"type":"string","description":"e.g. /repos/owner/name/issues"},"query":{"type":"object","description":"query parameters"},"body":{"type":"object","description":"request body"}},"required":["method","path"]}`)}}
}

type rawArgs struct {
	Method string         `json:"method"`
	Path   string         `json:"path"`
	Query  map[string]any `json:"query"`
	Body   map[string]any `json:"body"`
}

func (t *rawTool) Action(env *tools.Env, args json.RawMessage) (policy.Action, error) {
	var a rawArgs
	if err := json.Unmarshal(args, &a); err != nil || a.Method == "" || a.Path == "" {
		return policy.Action{}, errors.New("method and path are required")
	}
	m := strings.ToUpper(a.Method)
	return policy.Action{Tool: t.Name(), Kind: policy.KindPlugin, Plugin: t.c.Conn.Name, PluginTool: rawOp,
		PluginNetwork: true, PluginReadOnly: m == "GET" || m == "HEAD",
		Summary: fmt.Sprintf("%s %s %s", t.c.Conn.Name, m, compact(json.RawMessage(a.Path), 200))}, nil
}

func (t *rawTool) Run(ctx context.Context, env *tools.Env, raw json.RawMessage) (string, error) {
	var a rawArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", err
	}
	out, err := t.c.Raw(ctx, a.Method, a.Path, a.Query, a.Body)
	return cut(env, out), err
}
