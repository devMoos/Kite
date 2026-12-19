package mcpserver

func obj(props map[string]any, required ...string) map[string]any {
	o := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		o["required"] = required
	}
	return o
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }

func num(kind, desc string) map[string]any { return map[string]any{"type": kind, "description": desc} }

func annotations(title string, readOnly, destructive, idempotent bool) map[string]any {
	return map[string]any{"title": title, "readOnlyHint": readOnly, "destructiveHint": destructive, "idempotentHint": idempotent, "openWorldHint": false}
}

var (
	sessionID = str("the session id that kite_run returned")
	wait      = func(def string) map[string]any {
		return num("integer", "seconds to wait for the task to finish or to stop for an approval (0 to 600, default "+def+")")
	}
)

var tools = []map[string]any{
	{
		"name": "kite_run",
		"description": "Start a Kite agent on a task in a workspace (a project directory inside Kite's server.workspace_roots). " +
			"Kite works with its own sandbox, budget and verification; it may stop to ask for approval, which kite_approve answers. " +
			"Returns the session id and, when it finishes within wait_seconds, its result.",
		"inputSchema": obj(map[string]any{
			"workspace":    str("absolute path of the project directory"),
			"task":         str("what Kite should do, in plain words"),
			"permission":   map[string]any{"type": "string", "enum": []string{"read-only", "workspace-write", "full"}, "description": "what the agent may do (default: Kite's policy; capped by server.max_permission)"},
			"mode":         str("optional mode, e.g. plan or code"),
			"budget_usd":   num("number", "spending limit for this task in US dollars (default: Kite's budget)"),
			"invariants":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "guardrails: no_write:<glob>, only_write:<glob>, no_command:<command>, no_network"},
			"wait_seconds": wait("60"),
		}, "workspace", "task"),
		"annotations": annotations("Run a Kite task", false, true, false),
	},
	{
		"name":        "kite_continue",
		"description": "Send a follow-up message to a Kite session that has finished its turn.",
		"inputSchema": obj(map[string]any{"session_id": sessionID, "message": str("the follow-up instruction"), "wait_seconds": wait("60")}, "session_id", "message"),
		"annotations": annotations("Continue a Kite session", false, true, false),
	},
	{
		"name":        "kite_status",
		"description": "Where a Kite session is: running or not, status, cost, its last message, the result once done and any approvals it waits on.",
		"inputSchema": obj(map[string]any{"session_id": sessionID, "wait_seconds": wait("0")}, "session_id"),
		"annotations": annotations("Kite session status", true, false, true),
	},
	{
		"name":        "kite_approvals",
		"description": "The approvals and questions a Kite session is waiting on.",
		"inputSchema": obj(map[string]any{"session_id": sessionID}, "session_id"),
		"annotations": annotations("Pending Kite approvals", true, false, true),
	},
	{
		"name": "kite_approve",
		"description": "Answer a pending approval (decision allow, always or deny) or a question (answer). " +
			"Ask the user before allowing anything they have not already agreed to.",
		"inputSchema": obj(map[string]any{
			"session_id":   sessionID,
			"approval_id":  str("the id from kite_approvals or kite_status"),
			"decision":     map[string]any{"type": "string", "enum": []string{"allow", "always", "deny"}},
			"answer":       str("the reply, when the request is a question"),
			"wait_seconds": wait("30"),
		}, "session_id", "approval_id"),
		"annotations": annotations("Answer a Kite approval", false, true, false),
	},
	{
		"name":        "kite_cancel",
		"description": "Stop the turn a Kite session is working on.",
		"inputSchema": obj(map[string]any{"session_id": sessionID}, "session_id"),
		"annotations": annotations("Cancel a Kite task", false, true, true),
	},
	{
		"name":        "kite_sessions",
		"description": "Recent Kite sessions, newest first.",
		"inputSchema": obj(map[string]any{"limit": num("integer", "how many (1 to 100, default 20)")}),
		"annotations": annotations("List Kite sessions", true, false, true),
	},
}
