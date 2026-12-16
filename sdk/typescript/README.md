# @devmoos/kite-sdk

TypeScript client for the Kite HTTP API (`kite serve`). No runtime dependencies. It uses the global `fetch`, so it runs on Node 18+ and in browsers. ESM only.

See [docs/API.md](../../docs/API.md) for the endpoints.

## Install

The package is published to [GitHub Packages](https://github.com/devmoos/kite/pkgs/npm/kite-sdk) with every release. Point the `@devmoos` scope at that registry once, then install:

```bash
echo "@devmoos:registry=https://npm.pkg.github.com" >> .npmrc
npm install @devmoos/kite-sdk
```

GitHub Packages asks for a login even for public packages: add a token with the `read:packages` scope as `//npm.pkg.github.com/:_authToken=…` in your user `~/.npmrc`.

## Build

```bash
npm install
npm run build   # tsc -> dist/
npm test        # node:test against a fake server
```

## Usage

```ts
import { KiteClient, KiteError } from "@devmoos/kite-sdk";

const kite = new KiteClient({ baseUrl: "http://127.0.0.1:7878", apiKey: process.env.KITE_API_KEY });

const session = await kite.createSession({
  workspace: "/home/me/app",
  task: "add a /health endpoint with a test",
  permission: "ask",
});

for await (const e of kite.stream(session.id)) {
  if (e.type === "delta") process.stdout.write(e.data.text);
  if (e.type === "approval_request") {
    console.log("\napproving:", e.data.action.summary);
    await kite.approve(session.id, e.data.id); // or kite.deny(session.id, e.data.id)
  }
  if (e.type === "done") {
    console.log(`\n${e.data.state}, $${e.data.cost_usd.toFixed(4)}`);
    break; // closes the connection
  }
}
```

The stream replays stored events, then follows live ones. The server keeps it open, so leave with `break` or an `AbortSignal`. To resume, pass the last `seq` you saw: `kite.stream(id, { after: seq })`. With `reconnect: true` the client does this itself when the connection drops.

Failed requests throw `KiteError` with `status`, the server's `message`, and `retryAfter` for 429.

## Methods

| Method | Endpoint |
|---|---|
| `health()` | `GET /api/health` |
| `listSessions({ limit })` | `GET /sessions` |
| `getSession(id)` | `GET /sessions/{id}` |
| `createSession(req)` | `POST /sessions` |
| `sendMessage(id, content)` | `POST /sessions/{id}/messages` |
| `cancel(id)` | `POST /sessions/{id}/cancel` |
| `events(id, { after })` | `GET /sessions/{id}/events?format=json` |
| `stream(id, { after, signal, reconnect })` | `GET /sessions/{id}/events` (SSE) |
| `listApprovals(id)` | `GET /sessions/{id}/approvals` |
| `approve(id, approvalId, "allow" \| "always")`, `deny(id, approvalId)` | `POST /sessions/{id}/approvals/{approval_id}` |
| `diff(id)` | `GET /sessions/{id}/diff` |
| `sessionCost(id)`, `cost({ days, mine })` | `GET /sessions/{id}/cost`, `GET /cost` |
| `sessionAudit(id)`, `audit()` | `GET /sessions/{id}/audit`, `GET /audit` |
| `trajectory(id)` | `GET /sessions/{id}/trajectory`: re-check the run's invariants |
| `models()`, `plugins()` | `GET /models`, `GET /plugins` |
| `listKeys()`, `createKey(name)`, `revokeKey(idOrPrefix)` | `GET /keys`, `POST /keys`, `POST /keys/{id}/revoke` |
| `signIn(email, password)`, `changePassword(current, next)` | `POST /auth/password/login`, `POST /auth/password/change` |
| `machine(id)`, `machineAction(id, "sleep" \| "wake" \| "reset")`, `machines()` | `GET /sessions/{id}/machine`, `POST /sessions/{id}/machine`, `GET /machines` |
| `memory(workspace)` | `GET /memory` |
| `files(workspace, q)` | `GET /files` |

Events are typed as the `KiteEvent` union; check `e.type` to get the matching `e.data` shape.
