---
name: new-api-route
description: Add an HTTP route to kite serve. Use when a task adds or changes an API endpoint.
---
1. Register the route with `api(...)` next to its neighbours in `internal/server`; it is then served under `/v1` too.
2. Decide who may call it: any key, a full key only, or only the machine Kite runs on (`localRequest`). Say which and why.
3. Add the route to the table in `internal/server/openapi.go`.
4. Add a handler test: the status codes for success, bad input and no key.
5. Document it in docs/API.md and, if clients need it, in `pkg/client` and the SDKs.
6. Run `go test ./internal/server ./pkg/client`, then `go test ./...`.
