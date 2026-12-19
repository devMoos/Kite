# Kite as an MCP server

`kite mcp` serves Kite over the [Model Context Protocol](https://modelcontextprotocol.io) on stdio. An MCP client such as Claude Desktop, Claude Code, Cursor or VS Code can then hand a task to Kite. Kite runs it with its own agent, sandbox, budget, verification and approvals, and the client follows it and answers its questions.

Kite is also an MCP *client*: `kite plugin add` gives Kite's own agent other servers' tools. This page covers the other direction.

## Tools

| Tool | What it does |
|---|---|
| `kite_run` | Starts a task in a workspace. Waits up to `wait_seconds` (default 60) and returns the session id, then the result or the approvals the task stopped for. |
| `kite_status` | Returns the session's status, cost, last message, result, and the approvals it is waiting on. With `wait_seconds`, it waits for the task first. |
| `kite_approvals` | Lists the approvals and questions the session is waiting on. |
| `kite_approve` | Answers an approval with `decision` set to `allow`, `always` or `deny`, or a question with `answer`. |
| `kite_continue` | Sends a follow-up message to a session that has finished its turn. |
| `kite_cancel` | Stops the running turn. |
| `kite_sessions` | Lists recent sessions. |

## Limits

`kite mcp` runs tasks through the same code as the HTTP API, so the same limits apply:

- **Workspace.** It must be an absolute path inside `server.workspace_roots`. When that list is empty, your home directory is used.
- **Concurrency.** At most 8 tool calls run at once; more wait for a slot. `kite_approve`, `kite_approvals`, `kite_cancel` and `kite_sessions` never wait, so an approval gets through. A `notifications/cancelled` from the client stops the request it names, and that request gets no answer.
- **Permission.** The default is `policy.permission`. A request above `server.max_permission` (default `workspace-write`) is refused.
- **Approvals.** Anything the policy marks "ask" waits for `kite_approve`. If nobody answers within 15 minutes, it counts as a denial.
- **Audit.** Every decision goes into the audit log (`kite audit`), and the sessions appear in `kite sessions` and the dashboard.

The process prints only protocol messages on stdout and its own notes on stderr. A vault locked with a passphrase cannot be asked for it over MCP. Set `KITE_PASSPHRASE` in the server's `env` in the client configuration; otherwise model keys and connections stored in the vault are unavailable.

## Set it up

`kite` must be on your PATH; otherwise give the full path to the binary.

**Claude Code:**

```bash
claude mcp add kite -- kite mcp
```

**Claude Desktop:** add this to `claude_desktop_config.json` (Settings → Developer → Edit Config):

```json
{
  "mcpServers": {
    "kite": { "command": "kite", "args": ["mcp"] }
  }
}
```

**Cursor:** add this to `~/.cursor/mcp.json`, or to `.cursor/mcp.json` in a project:

```json
{
  "mcpServers": {
    "kite": { "command": "kite", "args": ["mcp"] }
  }
}
```

**VS Code** (agent mode): add this to `.vscode/mcp.json`:

```json
{
  "servers": {
    "kite": { "type": "stdio", "command": "kite", "args": ["mcp"] }
  }
}
```

Then ask the client something like *"Use Kite to add input validation to the signup form in C:\code\shop and run its tests."* It calls `kite_run`, shows you any approval Kite asks for, and reports the result.

## Example exchange

```text
→ kite_run {"workspace": "/home/me/shop", "task": "fix the failing test in cart_test.go"}
← {"session_id": "ses_…", "running": true, "approvals": [{"id": "apr_…", "action": {"tool": "run_command", "summary": "go test ./..."}, …}],
   "next": "the task is waiting: answer each approval with kite_approve …"}
→ kite_approve {"session_id": "ses_…", "approval_id": "apr_…", "decision": "allow"}
← {"session_id": "ses_…", "running": false, "status": "done", "cost_usd": 0.04,
   "last_message": "The test compared prices as floats …", "result": {"state": "done", "verified": […], …}}
```
