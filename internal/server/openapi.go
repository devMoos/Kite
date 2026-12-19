package server

import (
	"regexp"
	"sort"
	"strings"

	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/version"
)

// routeDoc is what the OpenAPI document says about one route. The document
// is built from the routes the server really registers, and a test fails when
// a route has no entry here or an entry has no route.
type routeDoc struct {
	Tag     string
	Summary string
	Query   string // comma-separated query parameters
	Body    string // name of a schema below; "" with a body means a free-form object
	Result  string // name of a schema below, or "[]Name" for a list
}

// openRouteDocs describes the routes without the key check. signedIn lists
// those that take a sign-in token (kses_) in place of a key; the rest need
// nothing, and say themselves what they accept.
var openRouteDocs = map[string]routeDoc{
	"GET /api/health":            {"server", "Whether the server is up, and its version. No key needed.", "", "", ""},
	"GET /openapi.json":          {"server", "This document. No key needed.", "", "", ""},
	"GET /oauth/callback":        {"connections", "Where a service sends the browser back after a connection's sign-in.", "code,state", "", ""},
	"POST /hooks/{name}":         {"automation", "Deliver a webhook. Authenticated by the hook's own signature, not by an API key.", "", "", ""},
	"GET /auth/oidc":             {"sign-in", "Whether single sign-on is set up, and its name.", "", "", ""},
	"GET /auth/oidc/login":       {"sign-in", "Start a single sign-on: redirects to the identity provider.", "", "", ""},
	"GET /auth/oidc/callback":    {"sign-in", "Where the identity provider sends the browser back; ends on the dashboard with a one-time code.", "code,state", "", ""},
	"POST /auth/oidc/exchange":   {"sign-in", "Trade the one-time code of a single sign-on for a sign-in token (good once, for a minute).", "", "", ""},
	"POST /auth/oidc/signout":    {"sign-in", "End the sign-in whose token is sent.", "", "", ""},
	"GET /auth/password":         {"sign-in", "Whether accounts with a password exist, and the shortest password.", "", "", ""},
	"POST /auth/password/login":  {"sign-in", "Sign in with an email and a password: a sign-in token, the account's role and how long it lasts.", "", "", ""},
	"POST /auth/password/change": {"sign-in", "A new password for the signed-in account; its other sign-ins end.", "", "", ""},
	"POST /auth/invite":          {"sign-in", "What the token of an invitation or reset link is for (kind, email, role, expires_at, min_password).", "", "", ""},
	"GET /auth/invite":           {"sign-in", "Deprecated: POST /auth/invite with the token in the body. Removed in the next version.", "token", "", ""},
	"POST /auth/signup":          {"sign-in", "Make the account of an invitation and sign it in.", "", "", ""},
	"POST /auth/reset":           {"sign-in", "Set the password of a reset link's account and sign it in.", "", "", ""},
	"GET /auth/signins":          {"sign-in", "The devices the signed-in account is signed in on.", "", "", ""},
	"DELETE /auth/signins/{id}":  {"sign-in", "Sign one of the account's devices out.", "", "", ""},
}

var signedIn = map[string]bool{"POST /auth/password/change": true, "GET /auth/signins": true, "DELETE /auth/signins/{id}": true, "POST /auth/oidc/signout": true}

var routeDocs = map[string]routeDoc{
	"POST /sessions":                           {"sessions", "Create a session and start its task, if one is given. Send Idempotency-Key to make a retry safe.", "", "CreateSession", "Session"},
	"GET /sessions":                            {"sessions", "Sessions the key may see, newest change first. The Next-Cursor response header, when present, is the value of before for the next page.", "limit,before", "", "[]Session"},
	"GET /sessions/{id}":                       {"sessions", "One session and whether a task is running in it.", "", "", "SessionDetail"},
	"GET /sessions/{id}/machine":               {"sessions", "Where the session's commands run: in a machine of its own (running, asleep or not made yet) or on the server.", "", "", ""},
	"POST /sessions/{id}/machine":              {"sessions", "Put the session's machine to sleep, wake it, or reset it to a fresh one.", "", "", ""},
	"GET /machines":                            {"sessions", "Every session's machine and what it uses (admin keys).", "", "", ""},
	"DELETE /sessions/{id}":                    {"sessions", "Delete a session and what belongs to it.", "", "", ""},
	"POST /sessions/{id}/messages":             {"sessions", "Send a follow-up message; 409 while a task runs.", "", "Message", ""},
	"POST /sessions/{id}/cancel":               {"sessions", "Cancel the running task.", "", "", ""},
	"GET /sessions/{id}/events":                {"sessions", "Events of a session: a Server-Sent Events stream, or a list with format=json.", "after,format,stream_token", "", ""},
	"GET /sessions/{id}/diff":                  {"sessions", "The latest set of changed files.", "", "", ""},
	"POST /sessions/{id}/revert":               {"sessions", "Undo the file changes of the session.", "", "", ""},
	"GET /sessions/{id}/approvals":             {"approvals", "Approval requests nobody has answered.", "", "", "[]Approval"},
	"POST /sessions/{id}/approvals/{aid}":      {"approvals", "Answer an approval request or a question.", "", "ApprovalAnswer", ""},
	"GET /sessions/{id}/audit":                 {"accounting", "Every policy decision of a session.", "", "", "[]AuditRecord"},
	"GET /sessions/{id}/cost":                  {"accounting", "Usage and cost of a session.", "", "", ""},
	"GET /sessions/{id}/receipt":               {"accounting", "The signed record of a run.", "", "", ""},
	"GET /sessions/{id}/trajectory":            {"accounting", "The steps of a run, for review.", "", "", ""},
	"POST /sessions/{id}/trajectory":           {"accounting", "What a run would have done under other invariants.", "", "", ""},
	"GET /sessions/{id}/processes":             {"sessions", "Background commands of a session.", "", "", ""},
	"POST /sessions/{id}/processes/{pid}/stop": {"sessions", "Stop a background command.", "", "", ""},
	"GET /audit":                               {"accounting", "Policy decisions across the sessions the key may see, newest first. Next-Cursor, when present, is the value of before for the next page.", "limit,before", "", "[]AuditRecord"},
	"GET /cost":                                {"accounting", "Usage by model, provider, day and session; budgets; spend per key.", "days,mine", "", ""},
	"GET /stats":                               {"accounting", "Counts and outcomes over a number of days.", "days", "", ""},
	"GET /metrics":                             {"accounting", "Prometheus text format. Not for keys made over the API.", "", "", ""},
	"GET /forecast":                            {"accounting", "What a task in a workspace is likely to cost.", "workspace,mode", "", ""},
	"POST /auth/stream-token":                  {"keys", "A short-lived token for an event stream, for clients that cannot send headers.", "", "", ""},
	"GET /keys":                                {"keys", "API keys, without their secrets.", "", "", "[]ApiKey"},
	"POST /keys":                               {"keys", "Create an API key; the token is in this answer and nowhere else.", "", "CreateKey", "CreatedKey"},
	"POST /keys/{id}/revoke":                   {"keys", "Revoke a key.", "", "", ""},
	"POST /keys/{id}/budget":                   {"keys", "Set the most a key's runs may spend in a day; 0 removes the limit.", "", "KeyBudget", ""},
	"GET /secrets":                             {"secrets", "Names of the vault's secrets; never values.", "", "", ""},
	"PUT /secrets/{name}":                      {"secrets", "Set a secret. This machine only.", "", "", ""},
	"DELETE /secrets/{name}":                   {"secrets", "Delete a secret. This machine only.", "", "", ""},
	"POST /secrets/unlock":                     {"secrets", "Unlock a vault that has a passphrase. This machine only.", "", "", ""},
	"GET /connections":                         {"connections", "Connected services and the providers that can be connected.", "", "", ""},
	"POST /connections":                        {"connections", "Connect a service.", "", "", ""},
	"GET /connections/providers/{name}":        {"connections", "What connecting one provider needs.", "", "", ""},
	"POST /connections/{name}/test":            {"connections", "Check that a connection works.", "", "", ""},
	"DELETE /connections/{name}":               {"connections", "Remove a connection.", "", "", ""},
	"GET /hooks":                               {"automation", "Webhooks and their recent deliveries.", "", "", ""},
	"POST /hooks":                              {"automation", "Create a webhook. This machine only.", "", "", ""},
	"DELETE /hooks/{name}":                     {"automation", "Remove a webhook. This machine only.", "", "", ""},
	"GET /hooks/{name}/secret":                 {"automation", "The signing secret of a webhook. This machine only.", "", "", ""},
	"GET /schedules":                           {"automation", "Scheduled tasks.", "", "", ""},
	"POST /schedules":                          {"automation", "Create a scheduled task. This machine only.", "", "", ""},
	"PATCH /schedules/{name}":                  {"automation", "Enable or disable a scheduled task.", "", "", ""},
	"POST /schedules/{name}/run":               {"automation", "Run a scheduled task now.", "", "", ""},
	"DELETE /schedules/{name}":                 {"automation", "Remove a scheduled task.", "", "", ""},
	"GET /guards":                              {"project", "Invariants that protect a workspace.", "workspace", "", ""},
	"POST /guards":                             {"project", "Add an invariant to a workspace.", "", "", ""},
	"DELETE /guards":                           {"project", "Remove an invariant from a workspace.", "", "", ""},
	"GET /memory":                              {"project", "What Kite remembers about a workspace.", "workspace", "", ""},
	"GET /files":                               {"project", "Files of a workspace, for pickers.", "workspace,q", "", ""},
	"GET /folders":                             {"project", "Folders under the workspace roots.", "path", "", ""},
	"GET /folders/projects":                    {"project", "Workspaces used before.", "", "", ""},
	"POST /folders/pick":                       {"project", "Open the system folder dialog. This machine only.", "", "", ""},
	"POST /folders/new":                        {"project", "Make a project folder inside the workspace roots, empty or cloned from an https Git address.", "", "", ""},
	"GET /skills":                              {"project", "Skills available to a workspace.", "workspace", "", ""},
	"GET /proofs":                              {"project", "Learned lessons and skills put forward for proof in a workspace, and where each stands.", "workspace", "", ""},
	"GET /users":                               {"keys", "The accounts that sign in with a password, and the invitations and reset links still open. Needs an admin.", "", "", ""},
	"POST /users/invite":                       {"keys", "Make an invitation: a link that lets someone create their account, once, until it expires. Needs an admin.", "", "", ""},
	"DELETE /users/invites/{id}":               {"keys", "Withdraw an invitation or a reset link that was not used. Needs an admin.", "", "", ""},
	"POST /users/{id}/reset":                   {"keys", "Make a link that lets an account set a new password. Needs an admin.", "", "", ""},
	"POST /users/{id}/unlock":                  {"keys", "Forget the wrong passwords counted against an account, so it can sign in again at once. Needs an admin.", "", "", ""},
	"POST /users/{id}/role":                    {"keys", "Change an account's role. Needs an admin.", "", "", ""},
	"DELETE /users/{id}":                       {"keys", "Remove an account and end its sign-ins. Needs an admin.", "", "", ""},
	"POST /proofs/decide":                      {"project", "A person's decision about a learned artifact: approve, reject or retire. Needs an admin key.", "", "", ""},
	"GET /harness":                             {"project", "Which layers of the agent harness are in place in a project, and the next step for the rest.", "workspace", "", ""},
	"POST /harness/init":                       {"project", "Write the files a project needs for the superagent; never changes one that is there. Local requests only.", "", "", ""},
	"GET /agents":                              {"project", "The built-in agents; a task that starts with @name runs under that agent's brief.", "", "", ""},
	"POST /skills":                             {"project", "Create a skill.", "", "", ""},
	"GET /skills/{name}":                       {"project", "One skill with its text.", "workspace", "", ""},
	"GET /plugins":                             {"apps", "Installed apps (MCP servers) and the catalog.", "", "", ""},
	"POST /plugins":                            {"apps", "Install an app from the catalog.", "", "", ""},
	"PATCH /plugins/{name}":                    {"apps", "Enable or disable an app.", "", "", ""},
	"DELETE /plugins/{name}":                   {"apps", "Remove an app.", "", "", ""},
	"POST /plugins/{name}/test":                {"apps", "Start an app and list its tools.", "", "", ""},
	"GET /models":                              {"settings", "Configured models and tiers.", "", "", ""},
	"GET /setup":                               {"settings", "Providers, keys present, and settings.", "", "", ""},
	"PATCH /setup/settings":                    {"settings", "Change settings.", "", "", ""},
	"POST /setup/auto":                         {"settings", "Find providers and models and configure them.", "", "", ""},
	"POST /setup/discover":                     {"settings", "Look for providers reachable from this machine.", "", "", ""},
	"GET /setup/local":                         {"settings", "Local model servers found on this machine.", "", "", ""},
	"POST /setup/local":                        {"settings", "Configure a local model server.", "", "", ""},
	"POST /setup/providers":                    {"settings", "Add a provider.", "", "", ""},
	"DELETE /setup/providers/{name}":           {"settings", "Remove a provider.", "", "", ""},
	"PUT /setup/providers/{name}/key":          {"settings", "Store a provider's API key in the vault.", "", "", ""},
	"DELETE /setup/providers/{name}/key":       {"settings", "Remove a provider's API key.", "", "", ""},
	"GET /setup/providers/{name}/models":       {"settings", "Models a provider offers.", "", "", ""},
	"POST /setup/providers/{name}/models":      {"settings", "Add models of a provider to the configuration.", "", "", ""},
	"POST /setup/providers/{name}/scan":        {"settings", "Ask a provider which models it has.", "", "", ""},
	"POST /setup/providers/{name}/test":        {"settings", "Check that a provider answers.", "", "", ""},
	"GET /notifications":                       {"notifications", "What needs attention, newest first.", "limit", "", ""},
	"GET /notifications/events":                {"notifications", "A Server-Sent Events stream of notifications.", "stream_token", "", ""},
	"POST /notifications/read":                 {"notifications", "Mark notifications read; no ids marks all.", "", "", ""},
	"GET /update":                              {"settings", "Whether a newer Kite exists.", "refresh", "", ""},
}

func prop(kind, desc string) map[string]any {
	return map[string]any{"type": kind, "description": desc}
}

func object(required []string, props map[string]any) map[string]any {
	o := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		o["required"] = required
	}
	return o
}

// apiSchemas describes the shapes clients build and read most.
var apiSchemas = map[string]any{
	"Error": object([]string{"error"}, map[string]any{"error": prop("string", "What went wrong.")}),
	"Session": object([]string{"id", "workspace", "status"}, map[string]any{
		"id": prop("string", ""), "parent_id": prop("string", "Set for a subagent's session."), "title": prop("string", ""),
		"workspace": prop("string", "Absolute path on the server machine."), "mode": prop("string", ""), "permission": prop("string", ""),
		"status": prop("string", ""), "state": prop("string", "State of the task machine."), "api_key_id": prop("string", "The key that created it."),
		"created_at": map[string]any{"type": "string", "format": "date-time"}, "updated_at": map[string]any{"type": "string", "format": "date-time"},
		"cost_usd": prop("number", ""),
	}),
	"SessionDetail": object([]string{"session", "busy"}, map[string]any{
		"session": map[string]any{"$ref": "#/components/schemas/Session"}, "busy": prop("boolean", "True while a task runs."),
	}),
	"CreateSession": object([]string{"workspace"}, map[string]any{
		"workspace": prop("string", "An existing directory inside server.workspace_roots."), "task": prop("string", "Start this task right away."),
		"mode": prop("string", ""), "permission": prop("string", ""), "model": prop("string", "Model alias to pin."),
		"budget_usd": prop("number", "Per-task budget; 0 means the configured default."), "no_verify": prop("boolean", ""), "off_peak": prop("boolean", ""),
		"invariants": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "no_write:<glob>, only_write:<glob>, no_command:<command>, no_network."},
	}),
	"Message": object([]string{"content"}, map[string]any{"content": prop("string", "")}),
	"Approval": object([]string{"id"}, map[string]any{
		"id": prop("string", ""), "tool": prop("string", ""), "summary": prop("string", ""), "reason": prop("string", ""),
	}),
	"ApprovalAnswer": object(nil, map[string]any{
		"decision": map[string]any{"type": "string", "enum": []string{"allow", "always", "deny"}},
		"answer":   prop("string", "The answer to a question the agent asked."),
	}),
	"ApiKey": object([]string{"id", "name", "prefix"}, map[string]any{
		"id": prop("string", ""), "name": prop("string", ""), "prefix": prop("string", "The first characters of the token."),
		"created_at": map[string]any{"type": "string", "format": "date-time"}, "last_used": map[string]any{"type": "string", "format": "date-time"},
		"revoked": prop("boolean", ""), "limited": prop("boolean", "Made over the API: cannot manage keys."), "created_by": prop("string", ""),
		"budget_usd_daily": prop("number", ""), "tenant": prop("string", "Empty for the installation itself."),
		"role": map[string]any{"type": "string", "enum": []string{store.RoleAdmin, store.RoleOperator, store.RoleViewer}},
	}),
	"CreateKey": object([]string{"name"}, map[string]any{
		"name": prop("string", ""), "role": map[string]any{"type": "string", "enum": []string{store.RoleAdmin, store.RoleOperator, store.RoleViewer}},
		"tenant": prop("string", "A tenant of config.yaml; cannot be changed later."),
	}),
	"CreatedKey": object([]string{"key", "token"}, map[string]any{
		"key": map[string]any{"$ref": "#/components/schemas/ApiKey"}, "token": prop("string", "Shown once."),
	}),
	"KeyBudget": object([]string{"budget_usd_daily"}, map[string]any{"budget_usd_daily": prop("number", "0 removes the limit.")}),
	"AuditRecord": object([]string{"id", "session_id", "decision"}, map[string]any{
		"id": prop("integer", ""), "session_id": prop("string", ""), "time": map[string]any{"type": "string", "format": "date-time"},
		"tool": prop("string", ""), "kind": prop("string", ""), "summary": prop("string", ""), "decision": prop("string", ""),
		"reason": prop("string", ""), "decided_by": prop("string", "policy, user or auto."), "outcome": prop("string", ""),
	}),
}

var pathParam = regexp.MustCompile(`\{([^}]+)\}`)

// minRole is the least role that may call a route.
func minRole(method, path string) string {
	for _, role := range []string{store.RoleViewer, store.RoleOperator} {
		if roleRefuses(role, method, path) == "" {
			return role
		}
	}
	return store.RoleAdmin
}

// openAPI is the OpenAPI 3.0 description of the HTTP API, built from the
// routes this server registered.
func (s *Server) openAPI() map[string]any {
	schemaRef := func(name string) map[string]any {
		if inner, ok := strings.CutPrefix(name, "[]"); ok {
			return map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/" + inner}}
		}
		return map[string]any{"$ref": "#/components/schemas/" + name}
	}
	errAnswer := map[string]any{"description": "An error.", "content": map[string]any{"application/json": map[string]any{"schema": schemaRef("Error")}}}
	paths := map[string]any{}
	routes := append(append([]string(nil), s.apiRoutes...), s.openRoutes...)
	sort.Strings(routes)
	for _, route := range routes {
		method, path, _ := strings.Cut(route, " ")
		doc, open := openRouteDocs[route]
		if !open {
			doc = routeDocs[route]
		}
		op := map[string]any{
			"operationId": strings.ToLower(method) + strings.NewReplacer("/", "_", "{", "", "}", "", "-", "_", ".", "_").Replace(path),
			"tags":        []string{doc.Tag},
			"summary":     doc.Summary,
		}
		switch {
		case !open:
			op["x-kite-role"] = minRole(method, path)
		case !signedIn[route]:
			op["security"] = []any{}
		}
		if strings.HasPrefix(doc.Summary, "Deprecated") {
			op["deprecated"] = true
		}
		var params []any
		for _, m := range pathParam.FindAllStringSubmatch(path, -1) {
			params = append(params, map[string]any{"name": m[1], "in": "path", "required": true, "schema": map[string]any{"type": "string"}})
		}
		if doc.Query != "" {
			for _, q := range strings.Split(doc.Query, ",") {
				params = append(params, map[string]any{"name": q, "in": "query", "schema": map[string]any{"type": "string"}})
			}
		}
		if len(params) > 0 {
			op["parameters"] = params
		}
		if doc.Body != "" {
			op["requestBody"] = map[string]any{"required": true, "content": map[string]any{"application/json": map[string]any{"schema": schemaRef(doc.Body)}}}
		} else if method != "GET" && method != "DELETE" {
			op["requestBody"] = map[string]any{"content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"type": "object"}}}}
		}
		ok := map[string]any{"description": "OK"}
		if doc.Result != "" {
			ok["content"] = map[string]any{"application/json": map[string]any{"schema": schemaRef(doc.Result)}}
		}
		op["responses"] = map[string]any{"200": ok, "default": errAnswer}
		item, _ := paths[path].(map[string]any)
		if item == nil {
			item = map[string]any{}
			paths[path] = item
		}
		item[strings.ToLower(method)] = op
	}
	return map[string]any{
		"openapi": "3.0.3",
		"info": map[string]any{
			"title": "Kite", "version": version.Version,
			"description": "The HTTP API of kite serve. Every path is also served under /v1. Request and answer shapes are given for the routes clients build on; the others are described in docs/API.md.",
		},
		"servers":  []any{map[string]any{"url": "/v1"}, map[string]any{"url": "/"}},
		"security": []any{map[string]any{"apiKey": []string{}}},
		"paths":    paths,
		"components": map[string]any{
			"securitySchemes": map[string]any{"apiKey": map[string]any{"type": "http", "scheme": "bearer", "description": "A key made with `kite keys create`."}},
			"schemas":         apiSchemas,
		},
	}
}
