<img src="docs/img/mascot-glass.png" alt="" width="96" align="right">

# Kite

[![CI](https://github.com/devmoos/kite/actions/workflows/ci.yml/badge.svg)](https://github.com/devmoos/kite/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/devmoos/kite?sort=semver)](https://github.com/devmoos/kite/releases/latest)
[![Go Reference](https://pkg.go.dev/badge/github.com/devmoos/kite.svg)](https://pkg.go.dev/github.com/devmoos/kite/pkg/client)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue)](LICENSE)

**A lightweight, secure, cost-aware agent runtime for coding and automation.**
One Go binary for Windows, macOS and Linux, with a command line, a desktop app
and an HTTP API. Works with any model provider; DeepSeek by default.

[![Watch the Kite trailer, 54 s with sound](docs/img/trailer.png)](https://github.com/devmoos/kite/blob/main/internal/server/web/trailer.mp4)

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/demo-dark.gif">
  <img alt="Kite in the dashboard: a task is typed, planned, edited, tested and verified, then its diff is opened" src="docs/img/demo-light.gif">
</picture>

<sub>Kite fixes a signup validator, runs `go test`, checks the result against the spec and shows the diff. Recorded with a scripted demo model.</sub>

<img alt="How Kite runs a task: compile, plan, execute, verify, learn; a failed check goes back to execute" src="docs/img/how-it-works.svg">

Kite takes a task in plain language and works through it in a fixed order:

1. **Compile** it into a spec with checkable pre- and postconditions.
2. **Plan and execute** with real tools (files, shell, git, web, MCP apps). A policy gate on the host checks every action first.
3. **Verify** the result against the spec and the project's own build and test commands.
4. **Repair** what failed, then **learn** a lesson for next time.

Every step, cost and permission decision is visible in the CLI, the dashboard and the API.

- **Cheap by default.** A fast model does most of the work. Kite moves to a stronger one only when a task is complex or keeps failing, and drops a tier when the budget runs low.
- **Secure by default.** Workspace jail, protected paths, a command allow/ask/deny list, network rules and OS-level isolation. The model never sees a secret, and every decision is logged.
- **Local-first.** Keys, sessions, memory and cost history stay in your user profile, encrypted where it matters. `--mode local` uses only Ollama or vLLM.
- **Verified, not just "done".** A task is done only when its checks pass. Otherwise Kite repairs it within a budget, or reports it as **not verified**.

## Install

| System | How |
|---|---|
| **Windows** | **Microsoft Store** (from v0.3.0): search for *Kite Agent*. Signed by Microsoft and updated by the Store. Gives you *Kite Agent* in the Start menu and `kite` in every terminal. |
| Windows, other ways | `scoop install https://github.com/devmoos/kite/releases/latest/download/kite.json` · [kite-windows-amd64.exe](https://github.com/devmoos/kite/releases/latest/download/kite-windows-amd64.exe) ([arm64](https://github.com/devmoos/kite/releases/latest/download/kite-windows-arm64.exe)) |
| macOS, Linux | `brew tap devmoos/kite https://github.com/devmoos/kite && brew install kite` |
| Linux, macOS (script) | `curl -fsSL https://raw.githubusercontent.com/devmoos/kite/HEAD/scripts/install.sh \| sh` |
| Debian, Ubuntu, Fedora | the `.deb` or `.rpm` from the [latest release](https://github.com/devmoos/kite/releases/latest): `sudo apt install ./kite_*.deb` or `sudo dnf install ./kite-*.rpm` |
| **Android** | [kite-android.apk](https://github.com/devmoos/kite/releases/latest/download/kite-android.apk) from the latest release: the dashboard of your Kite server as an app, with notifications. See [docs/ANDROID.md](docs/ANDROID.md). |
| Container | `docker run -p 7878:7878 -v kite-data:/home/kite/.kite -v "$PWD:/home/kite/work" ghcr.io/devmoos/kite` |
| From source (Go 1.26+) | `go install github.com/devmoos/kite/cmd/kite@latest` |

On Windows only the Store package is code-signed; the Android app is signed with the release key, and `checksums.txt` of every release is signed for `kite update`. The plain `.exe` (also through Scoop) is not, so SmartScreen warns the first time, and Windows 11 with **Smart App Control** on blocks it: use the Store version there.

**Updates.** `kite update` says whether a newer release exists, and `kite update --install` downloads it, checks the signature of the release's `checksums.txt` and the file against it, and replaces the binary (an unsigned release is refused). Kite installed by the Store or a package manager is left to it; `kite update` prints the command.

## Quick start

```bash
kite app                          # the dashboard in its own window, plus a tray icon on Windows (the Start menu entry does this)
kite auth set deepseek            # or paste any provider's key in the dashboard's Settings
cd my-project
kite init                         # optional: finds build and test commands, writes .kite/project.yaml
kite run "fix the failing test and run the test suite"
kite                              # interactive session (/diff /undo /cost /mode /tools /memory)
```

In **Settings**, paste an API key from any provider: Kite works out whose key it is, lists every model the key opens with its context, price and strengths, and picks a model for each tier. A model on your own server is added by its address, and so is a provider Kite does not recognize: give its address and Kite scans the models the key can use.

New to Kite? The **?** at the bottom of the sidebar opens a tutorial: eight short lessons, each with an animated demo, and a button that takes you to the real place.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/tutorial-dark.png">
  <img alt="The tutorial: a lesson about calling an agent by name, with an animated demo" src="docs/img/tutorial-light.png">
</picture>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/settings-dark.png">
  <img alt="Settings: paste any API key and Kite sets up its models" src="docs/img/settings-light.png">
</picture>

Other providers from the command line: `kite auth set openai|anthropic|gemini|openrouter|kimi|qwen|glm|…`. Environment variables such as `DEEPSEEK_API_KEY` and `OPENROUTER_API_KEY` work too.

## Agents

Kite comes with 27 agents, each a brief for one kind of work: `@debugger` reproduces a bug and fixes its cause, `@reviewer` reviews a change, `@tester` writes the missing tests, `@security` audits, `@pr` and `@issues` work with GitHub. Start a task with `@` and a name and it runs under that brief; the permission of the task stays as you set it. `@superagent` owns one task from understanding it to verified completion, in small committed steps with evidence for every claim. A project can make one of them its default with `agent:` in `.kite/project.yaml`.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/agents-dark.png">
  <img alt="The Agents page: the superagent form and the built-in agents" src="docs/img/agents-light.png">
</picture>

A task does not end as done on the agent's word. Acceptance criteria written as commands are run by Kite itself, a `@verifier` judges the result without the author's account, and a denial is final for the rest of the run.

**The harness.** What a project gives its agents decides how well they work: rules (`KITE.md`), checks, skills, memory, evals and limits. The Harness page checks all 17 layers and writes the missing files with one button; `kite eval` runs the project's own tasks and keeps a baseline. [docs/HARNESS.md](docs/HARNESS.md)

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/harness-dark.png">
  <img alt="The Harness page: every layer of a project checked" src="docs/img/harness-light.png">
</picture>

## What it can do

**Tools.** 43 built-in tools, each behind the policy gate: files and patches, code search and symbols, shell and test runners, background processes, git, web fetch and search, a headless browser, checkpoints, memory, subagents and `ask_user`. [docs/TOOLS.md](docs/TOOLS.md)

**Connections.** `kite connect add github` turns a service's API into tools, with credentials added by Kite and never shown to the model. 71 services are built in (GitHub, GitLab, Slack, Gmail, Notion, Linear, Jira, Stripe, …), and your own is one YAML file. Reading is allowed; anything that changes data asks first. [docs/CONNECTIONS.md](docs/CONNECTIONS.md)

**Apps (MCP).** A catalog of 23 MCP servers (`kite plugin catalog`), from GitHub and Slack to Postgres and Kubernetes. They start in the background and their tools are looked up on demand.

**In your editor.** `kite mcp` makes Kite an MCP server for Claude Desktop, Claude Code (`claude mcp add kite -- kite mcp`), Cursor and VS Code. [docs/MCP.md](docs/MCP.md)

**Triggers.** Webhooks (`kite hook add`) start tasks from GitHub, Slack, Stripe or any service, with the signature checked. `kite schedule add` runs a task on a cron schedule. A Telegram, Discord or Slack bot takes `/run <project> <task>` from people you allow and asks for approvals with buttons. [docs/BOTS.md](docs/BOTS.md)

**Skills and hooks.** Skills are instructions the agent reads only when a task needs them (`.kite/skills/<name>/SKILL.md`). Hooks in `.kite/project.yaml` run your formatter after every edit and your linter before a task may finish.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/session-dark.png">
  <img alt="A finished task with its changes open" src="docs/img/session-light.png">
</picture>

## Models and cost

| Mode | What it does |
|---|---|
| `auto` (default) | Classifies the task: questions to the fast tier, coding to standard, complex work to strong, long research to long-context models. |
| `fast` / `cheap` | The cheapest, quickest model; `cheap` with a hard budget. |
| `smart` | Standard, escalating to strong after repeated failures. |
| `max` | The strongest available model. |
| `local` | Ollama or vLLM only. Nothing leaves the machine. |

Each tier is a fallback chain: a failing provider trips a circuit breaker, a slow one is demoted, and at 80% of the budget the router drops a tier. The Stats page shows which models answered, how fast and at what price. Prices live in `config.yaml`; check them, providers change them often.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/stats-dark.gif">
  <img alt="The Stats page: spend, verified tasks and the route each task took to a model" src="docs/img/stats-light.gif">
</picture>

## Permissions and secrets

| Level | Reads | Edits in workspace | Commands | Network |
|---|---|---|---|---|
| `read-only` | ✓ | ✗ | ✗ | ✗ |
| `ask` | ✓ | ask | ask | ask |
| `workspace-write` (default) | ✓ | ✓ | allowlist runs, the rest asks | ask |
| `full` | ✓ (also outside) | ✓ (also outside) | ✓ | ✓ |

Below `full`, writes outside the workspace are refused and protected paths (`.env`, keys, `.ssh`, cloud credentials) ask first. No level lifts the command denylist (`sudo`, `rm -rf /`, `git push --force`, …). Commands run under OS isolation where the platform offers it: bubblewrap or Landlock on Linux, `sandbox-exec` on macOS, a job object with a low-integrity token on Windows. [docs/SECURITY.md](docs/SECURITY.md)

Secrets live in an encrypted local vault. The model writes `{{secret:github_token}}`, you approve it for that host once, and Kite fills in the value at the moment of the request; output is redacted and no API route returns a value. [docs/SECRETS.md](docs/SECRETS.md)

![A secret approval in the dashboard](docs/img/dashboard-secret-approval.png)

## Commands

```
kite                      interactive session in the current directory
kite app                  the dashboard as a desktop app (starts the server when needed)
kite run "<task>"         run a task to completion (--mode --permission --model --budget --yes --json)
kite resume [id]          continue a session
kite sessions | show | diff | cost | audit
kite check <session>      re-verify a run against its invariants, offline
kite eval <suite.yaml>    run a task suite: pass rate, cost per solved task, time
kite auth | models        provider keys; models, prices, tiers, availability
kite plugin | plugins     MCP apps; the list of them
kite connect              service APIs as tools
kite secrets | skills     local vault; instructions loaded on demand
kite hook | schedule      webhooks; cron schedules
kite mcp                  Kite as an MCP server
kite receipt <session>    signed summary of a run, checkable on any machine
kite security [path]      security review by the built-in SecurityBot
kite serve                HTTP API and dashboard on http://127.0.0.1:7878
kite keys create <name>   API keys for the HTTP API
kite users                accounts that sign in to the dashboard with a password
kite bot                  chat bots (Telegram, Discord, Slack): check and test them
kite proof                prove a learned lesson or skill on a task suite before it is used
kite harness              which layers of the agent harness are in place in this project
kite feedback             teach Kite a lesson for this project
kite config | db          show or change the configuration; database copies made before an update
kite init | memory | doctor | update
```

`kite help <command>` shows the flags of each.

## HTTP API and SDKs

`kite serve` exposes the whole runtime: API keys (stored as hashes) with rate limits, server-sent events, remote approvals, and the dashboard at the root URL. [docs/API.md](docs/API.md)

```go
c := client.New("http://127.0.0.1:7878", os.Getenv("KITE_API_KEY"))
s, _ := c.CreateSession(ctx, client.CreateSession{Workspace: "/path/to/repo", Task: "add input validation to the signup form"})
c.Stream(ctx, s.ID, 0, func(e client.Event) bool { fmt.Println(e.Type); return e.Type != "done" })
```

| Package | Where |
|---|---|
| Go client | [`github.com/devmoos/kite/pkg/client`](https://pkg.go.dev/github.com/devmoos/kite/pkg/client) |
| TypeScript SDK | [`@devmoos/kite-sdk`](sdk/typescript) on GitHub Packages (no dependencies, Node 18+ and browsers) |
| Python client | [`kite_client`](sdk/python), installed from this repository (standard library only, Python 3.9+) |
| Container image | [`ghcr.io/devmoos/kite`](https://github.com/devmoos/kite/pkgs/container/kite) |

## Where your data lives

Everything is per user, on your machine: `%AppData%\kite` on Windows, `~/Library/Application Support/kite` on macOS, `~/.config/kite` on Linux (override with `KITE_HOME`). It holds `config.yaml`, `kite.db` (sessions, events, usage, audit log, memory), `secrets.enc` (AES-256-GCM) and `master.key` (DPAPI-wrapped on Windows). Kite has no telemetry; see [PRIVACY.md](PRIVACY.md).

## Documentation

| | |
|---|---|
| [ARCHITECTURE.md](docs/ARCHITECTURE.md) | components and the life of a task |
| [SECURITY-MODEL.md](docs/SECURITY-MODEL.md) | each layer, what it protects and its known limits, on one page |
| [SECURITY.md](docs/SECURITY.md) | threat model and policy gate |
| [API.md](docs/API.md) | HTTP API |
| [TOOLS.md](docs/TOOLS.md) | every tool with its permission kind; skills, hooks, apps |
| [HARNESS.md](docs/HARNESS.md) | the 17 layers around the model, `kite harness`, the superagent |
| [PROOF.md](docs/PROOF.md) | learned lessons and skills are used only once a task suite shows they help: `kite proof` |
| [CONNECTIONS.md](docs/CONNECTIONS.md) | service APIs, tokens, OAuth, writing a provider |
| [SECRETS.md](docs/SECRETS.md) | the vault and how tasks use a secret unseen |
| [MCP.md](docs/MCP.md) · [BOTS.md](docs/BOTS.md) | Kite in your editor; chat bots |
| [SECURITYBOT.md](docs/SECURITYBOT.md) | the built-in security-review agent |
| [STORE.md](docs/STORE.md) | the Microsoft Store package |
| [CLOUD.md](docs/CLOUD.md) | Kite on a server: accounts, single sign-on, a machine per session |
| [ANDROID.md](docs/ANDROID.md) | the Android app |
| [AGENT-OS.md](docs/AGENT-OS.md) | the longer-term vision |

## Status

Kite is an early release (0.x), on SQLite. API keys and accounts have roles (admin, operator, viewer); people sign in with a password (`kite users`, invitations) or single sign-on (OIDC), and keys can belong to tenants with directories of their own (see [docs/API.md](docs/API.md) and [docs/CLOUD.md](docs/CLOUD.md)). Model prices in the default config must be checked against the providers.

## Development

```bash
go test ./...                   # unit and end-to-end tests (fake model provider, fake MCP server)
go test -race ./...
make build                      # ./kite   (Windows without make: .\scripts\build.ps1)
make dist                       # every OS and architecture into dist/
```

Changes go through pull requests with green CI; [CONTRIBUTING.md](CONTRIBUTING.md) describes branches, reviews and releases. Report security problems privately as described in [SECURITY.md](SECURITY.md). Everyone taking part follows the [code of conduct](CODE_OF_CONDUCT.md).

## License

[Apache License 2.0](LICENSE). Copyright 2026 devMoos.

The app logos in the dashboard are trademarks of their owners; the icon files come from Simple Icons and SVG Logos (CC0) and LobeHub Icons (MIT).
