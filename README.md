# Kite

[![CI](https://github.com/devmoos/kite/actions/workflows/ci.yml/badge.svg)](https://github.com/devmoos/kite/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/devmoos/kite?sort=semver)](https://github.com/devmoos/kite/releases/latest)
[![Go Reference](https://pkg.go.dev/badge/github.com/devmoos/kite.svg)](https://pkg.go.dev/github.com/devmoos/kite/pkg/client)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue)](LICENSE)

**A lightweight, secure, cost-aware agent runtime for coding and automation.**
Single Go binary, runs on Linux, Windows and macOS. Model-agnostic, DeepSeek by default.

> Compile the intent. Verify the plan. Execute safely. Learn from every run.

![Kite dashboard](docs/img/dashboard-home.png)

Kite takes a task in plain language and works through it in a fixed order:
1. **Compiles** it into a spec with checkable pre- and postconditions.
2. **Plans** and **executes** with real tools: files, shell, git, fetch and MCP plugins. A host-side policy gate checks every action first.
3. **Verifies** the result against the spec and the project's own build and test commands.
4. **Repairs** what failed, then **learns** a lesson for next time.

You see every step, cost and permission decision in the CLI, the web dashboard or the HTTP API.

- **Cheap by default.** DeepSeek V4 Flash handles most of the work. Kite escalates to Pro or Kimi only when the task is complex or keeps failing, and drops a tier when the budget runs low. It stays on the model that holds the provider's prompt cache.
- **Secure by default.** The policy gate runs on the host, outside the model. It enforces a workspace jail, protected paths, a command allow/ask/deny list and network rules. Secrets are scrubbed from the environment and redacted from output, and every decision is logged.
- **Local-first.** API keys, sessions, memory and cost history live in your user profile, encrypted where it matters. `--mode local` uses only Ollama or vLLM.
- **Verified, not just "done".** A task counts as done only after its postconditions and the project's checks pass. Otherwise Kite enters a bounded repair loop. When there was nothing to check, the run ends **not verified** instead of done, and `kite run` exits with code 2 (0 for done, 1 for failed).

## Download

| System | File |
|---|---|
| **Windows** (x64) | [kite-windows-amd64.exe](https://github.com/devmoos/kite/releases/latest/download/kite-windows-amd64.exe) |
| Windows (ARM) | [kite-windows-arm64.exe](https://github.com/devmoos/kite/releases/latest/download/kite-windows-arm64.exe) |
| Linux, macOS | on the [latest release](https://github.com/devmoos/kite/releases/latest) page, or the install script below |

`kite.exe` is a single file: put it in a folder on your `PATH` (or let the PowerShell script below do it) and run `kite` in a terminal. Check the download against `checksums.txt` of the release (`Get-FileHash kite-windows-amd64.exe`). The file is not code-signed, so Windows SmartScreen may warn the first time: *More info*, then *Run anyway*. On Windows 11 with **Smart App Control** turned on, an unsigned program is blocked with no way to run it. Use Kite in WSL instead (`wsl --install`, then the Linux install script below), or turn Smart App Control off under *Windows Security → App & browser control*. On older Windows 11 builds, turning it back on requires reinstalling Windows.

### Code signing policy

Kite has applied to the [SignPath Foundation](https://signpath.org) for free code signing of open-source software. Once approved, the Windows binaries will be signed with a certificate issued by SignPath Foundation, and this section will say so.

- Signed files are built only by the [release workflow](.github/workflows/release.yml) on GitHub Actions, from a tagged commit on `main`; nothing built on a personal machine is signed.
- Approver of every release: [@devMoos](https://github.com/devMoos) (maintainer). Changes to `main` go through reviewed pull requests with green CI ([CONTRIBUTING.md](CONTRIBUTING.md)).
- Privacy: Kite sends no data to the project and has no telemetry. It talks to the model providers and services you configure, and the release check reads the public latest-release page of this repository on GitHub (`KITE_UPDATE_URL` changes the address).

## Install

**From source (any OS, Go 1.26+):**

```bash
go install github.com/devmoos/kite/cmd/kite@latest
```

**Linux / macOS (release binary):**

```bash
curl -fsSL https://raw.githubusercontent.com/devmoos/kite/HEAD/scripts/install.sh | sh
```

**Windows (PowerShell):**

```powershell
irm https://raw.githubusercontent.com/devmoos/kite/HEAD/scripts/install.ps1 | iex
```

The scripts install the latest release; set `KITE_VERSION=v0.2.0` (PowerShell: `$env:KITE_VERSION = "v0.2.0"`) for another one.

**Package managers** (from v0.3.0 on):

| | Install | Update |
|---|---|---|
| Homebrew (macOS, Linux) | `brew tap devmoos/kite https://github.com/devmoos/kite` then `brew install kite` | `brew upgrade kite` |
| Scoop (Windows) | `scoop install https://github.com/devmoos/kite/releases/latest/download/kite.json` | `scoop update kite` |
| winget (Windows) | `winget install devMoos.Kite` (once the package is accepted into winget-pkgs) | `winget upgrade devMoos.Kite` |
| Debian, Ubuntu | download `kite_<version>_amd64.deb` (or `_arm64`) from the release, then `sudo apt install ./kite_*.deb` | install the newer `.deb` the same way |
| Fedora, RHEL, openSUSE | download the `.rpm` from the release, then `sudo dnf install ./kite-*.rpm` | the same with the newer file |

Installed with a script or by hand, Kite updates itself: `kite update` says whether a newer release exists, and `kite update --install` downloads it, checks it against the release's `checksums.txt` and replaces the binary. A binary installed by a package manager is left to that manager, and `kite update` prints its command. Until the Windows binaries are code-signed, Smart App Control blocks `kite.exe` however it was installed (see [Download](#download)).

To build it yourself:

```bash
make build          # ./kite
make dist           # cross-compile linux/windows/darwin × amd64/arm64 into dist/
```

**Container (Linux amd64/arm64):**

```bash
docker run -p 7878:7878 -v kite-data:/home/kite/.kite -v "$PWD:/home/kite/work" ghcr.io/devmoos/kite
```

The container runs `kite serve` on port 7878 and prints its first API key once. Workspaces must be under `/home/kite`; mount your project at `/home/kite/work`. The dashboard's local-only actions (adding secrets, connections and webhooks) are refused from outside the container: run `docker exec -it <container> kite …` for those.

On Windows without make, run `.\scripts\build.ps1`, which produces `kite.exe`. The build is pure Go (no cgo), so cross-compiling needs no extra toolchains. Release builds also carry the icon, version information and manifest of `kite.exe` (`scripts/windows/resources.sh`, needs `llvm-windres`).

## Quick start

```bash
kite auth set deepseek            # paste your key; stored encrypted on this machine
cd my-project
kite init                         # optional: detects build/test commands, writes .kite/project.yaml and KITE.md
kite run "fix the failing test and run the test suite"
kite                              # interactive session (slash commands: /diff /undo /cost /mode /tools /memory)
kite serve                        # HTTP API + dashboard on http://127.0.0.1:7878
```

In the dashboard's composer, type `/` for commands: `/fast`, `/smart`, `/local` and the other modes, `/readonly`, `/ask`, `/edit`, `/full`, `/model`, `/project`, `/budget` and `/verify`. Type `@` to mention a file in the project. Press ↑ in an empty composer to recall earlier tasks; an unsent draft is kept. The options button opens mode, budget and verification settings.

Other providers: `kite auth set qwen|glm|kimi|openrouter`. Environment variables also work, for example `DEEPSEEK_API_KEY`, `KITE_DEEPSEEK_API_KEY`, `DASHSCOPE_API_KEY`, `ZAI_API_KEY`, `MOONSHOT_API_KEY` and `OPENROUTER_API_KEY`. Local models need no key: start Ollama or vLLM and use `--mode local`.

## Where your data lives

Everything is per user, on your machine. Nothing is sent anywhere except to the model providers you configure.

| OS | Directory |
|---|---|
| Linux | `~/.config/kite` (or `$XDG_CONFIG_HOME/kite`) |
| macOS | `~/Library/Application Support/kite` |
| Windows | `%AppData%\kite` |

Override it with `KITE_HOME`. The directory holds:
- `config.yaml`: providers, models, prices, tiers, policy and budget.
- `kite.db`: SQLite with sessions, messages, events, usage, the audit log, memory and API-key hashes.
- `secrets.enc`: provider and plugin keys, AES-256-GCM.
- `master.key`: 0600 on Unix, additionally DPAPI-wrapped on Windows.
- `plugins/`: MCP plugin manifests.

## Router modes

| Mode | What it does |
|---|---|
| `auto` (default) | Classifies the task. Questions go to the fast tier, coding to standard (Flash), complex or critical work to strong (Pro / Kimi), long research to long-context models. |
| `fast` | The cheapest, quickest model. |
| `smart` | Flash by default. Escalates to strong after repeated failures or for complex tasks. |
| `max` | The strongest available model. |
| `cheap` | The lowest tier with a hard budget. |
| `local` | Ollama / vLLM only. Nothing leaves the machine. |

Each tier is an ordered fallback chain:
- A provider that keeps failing trips a circuit breaker.
- A provider whose p95 time-to-first-token is too high is demoted.
- At 80% of the budget the router drops a tier.

Prices live in `config.yaml`. They are seeded from the providers' public pages, but **check them**: providers change prices often.

## Permissions

| Level | Reads | Edits in workspace | Commands | Network |
|---|---|---|---|---|
| `read-only` | ✓ | ✗ | ✗ | ✗ |
| `ask` | ✓ | ask | ask | ask |
| `workspace-write` (default) | ✓ | ✓ | allowlist runs, the rest asks | ask (off by default) |
| `full` | ✓ (also outside) | ✓ (also outside) | ✓ | ✓ |

Below `full`:
- Writes outside the workspace are refused (or asked in `ask`).
- Reads outside the workspace and anything touching protected paths (`.env`, keys, `.ssh`, cloud credentials) ask first.

No level lifts the command denylist: `sudo`, `rm -rf /`, `git push --force`, `mkfs`, `diskpart`, …. The HTTP API refuses `full` unless you raise `server.max_permission`. See [docs/SECURITY.md](docs/SECURITY.md).

## Secrets stay on your machine

Tokens live in an encrypted vault in `~/.kite` (optionally behind a passphrase). The model never sees one: it writes `{{secret:github_token}}`, you approve the secret for that host once, and Kite fills in the value at the moment of the request. Output is redacted, the use is logged by name, and no API route returns a value. Details: [docs/SECRETS.md](docs/SECRETS.md).

![A secret approval in the dashboard](docs/img/dashboard-secret-approval.png)

## Tools

43 built-in tools, each behind the policy gate. The full list with permission kinds is in [docs/TOOLS.md](docs/TOOLS.md).

- **Files:** read, write, `edit_file`, `multi_edit`, `apply_patch` (all files or none), `move_path`, `delete_path`, `glob`, `search`, `read_many`, `outline`, `json_query`.
- **Codebase:** `repo_map`, `find_symbol`, `sqlite_query`.
- **Commands:** shell, `run_tests` and `diagnostics` (detect the project's own commands), and `start_process` for dev servers that keep running.
- **Git:** status, diff, log, show, blame, `git_commit` (only the files named, never a push), `git_branch`.
- **Web:** `fetch`, `http_request`, `web_search`, `render_page` (through a local Chrome).
- **Method:** plan, `checkpoint` and `restore_checkpoint`, `calc`, memory, subagents, and `ask_user` when a decision is yours.

Calls of one step run together: everything that only reads at the same time, changes one by one in the order the model gave, also when a step mixes both.

**Connections.** `kite connect add github` gives the agent a service's API as tools, one per operation (`api__github__create_issue`), with the credentials added by Kite and never shown to the model. 70 services are built in, among them GitHub, GitLab, Slack, Discord, Gmail, Google Calendar and Drive, Notion, Linear, Jira, Stripe and Salesforce (`kite connect providers`), and a service of your own is one YAML file. The dashboard has a Connections page and the HTTP API has the same routes. Webhooks (`kite hook add`) let GitHub, Slack, Stripe or any service start a task, with the signature checked. Reading is allowed, anything that changes data asks you first. See [docs/CONNECTIONS.md](docs/CONNECTIONS.md).

**In your editor.** `kite mcp` makes Kite an MCP server. Claude Desktop, Claude Code (`claude mcp add kite -- kite mcp`), Cursor or VS Code can hand it a task, follow it and answer its approvals, under the same workspace and permission limits as the HTTP API. See [docs/MCP.md](docs/MCP.md).

**On a schedule.** `kite schedule add nightly --cron "0 2 * * 1-5" --task "update the dependencies and run the tests" --permission workspace-write` starts the task on that cron schedule while `kite serve` runs. A scheduled run gets at most `workspace-write` and $1 unless you set a budget, and it is skipped while the previous one is still going. The dashboard's Connections page lists the schedules with their next and last run. Routes: [docs/API.md](docs/API.md#schedules).

**From a chat.** A Telegram bot inside `kite serve` takes `/run web <task>` from the people you allow and runs it in a project you named in the config. You answer its approvals with buttons, and the result comes back as a message. Discord and Slack follow. See [docs/BOTS.md](docs/BOTS.md).

**Apps.** The catalog (`kite plugin catalog`) has 23 MCP servers, from GitHub, GitLab, Slack, Notion and Stripe to Postgres, MongoDB, Redis and Kubernetes. They start in the background, so a task never waits for them, and the dashboard can test, turn off or remove each one. With many apps, their tools are looked up on demand instead of filling the prompt.

![Apps in the dashboard](docs/img/dashboard-apps.png)

**Skills** are instructions the agent reads only when a task needs them: `.kite/skills/<name>/SKILL.md`. **Hooks** in `.kite/project.yaml` run your formatter after every edit and your linter before a task may finish.

![A task with its apps and a background command](docs/img/dashboard-running.png)

## Commands

```
kite                      interactive session in the current directory
kite run "<task>"         run a task to completion (--mode --permission --model --budget --yes --json --foresight --off-peak)
kite resume [id]          continue a session (with full history and memory)
kite sessions | show | diff | cost | audit
kite check <session>      re-verify a run against its invariants, offline, from the event log
kite eval <suite.yaml>    run a task suite: pass rate, cost per solved task, time
kite auth set|list|remove <provider>
kite models [--check]     models, prices, tiers, availability
kite plugin add github    MCP plugins: add | list | catalog | remove | permissions | tools | enable | disable
kite connect add github   service APIs as tools: providers | show | add | list | test | call | remove
kite secrets              local vault: set | list | remove | lock | unlock | passwd | export | import
kite skills               instructions loaded on demand: list | new <name> | show <name>
kite receipt <session>    signed summary of a run (--verify <file> [--pubkey <hex>], checkable on any machine)
kite security [path]      security review by the built-in SecurityBot (--mode triage|audit|diff|threat-model, --deep)
kite update               check for a newer release
kite serve                HTTP API + dashboard
kite keys create <name>   API keys for the HTTP API
kite init [--template]    nextjs | python-api | landing | data | go
kite memory | feedback    persistent project memory and lessons
kite doctor               check config, keys, shell, sandbox
```

## HTTP API and SDK

`kite serve` exposes the full runtime with:
- API keys (stored as hashes) and per-key rate limits;
- server-sent events and remote approvals;
- the dashboard at the root URL.

See [docs/API.md](docs/API.md). A Go client is in [`pkg/client`](pkg/client):

```go
c := client.New("http://127.0.0.1:7878", os.Getenv("KITE_API_KEY"))
s, _ := c.CreateSession(ctx, client.CreateSession{Workspace: "/path/to/repo", Task: "add input validation to the signup form"})
c.Stream(ctx, s.ID, 0, func(e client.Event) bool { fmt.Println(e.Type); return e.Type != "done" })
```

A TypeScript SDK (no dependencies, Node 18+ and browsers) is in [`sdk/typescript`](sdk/typescript).

## Packages

| Package | Where | Install |
|---|---|---|
| `kite` binaries | [GitHub Releases](https://github.com/devmoos/kite/releases) | see [Download](#download) |
| Container image | [ghcr.io/devmoos/kite](https://github.com/devmoos/kite/pkgs/container/kite) | `docker pull ghcr.io/devmoos/kite` |
| TypeScript SDK | [@devmoos/kite-sdk](https://github.com/devmoos/kite/pkgs/npm/kite-sdk) on GitHub Packages | see [sdk/typescript](sdk/typescript#install) |
| Go client | [`github.com/devmoos/kite/pkg/client`](https://pkg.go.dev/github.com/devmoos/kite/pkg/client) | `go get github.com/devmoos/kite@latest` |

Every tag `v*` publishes all of them; see [CHANGELOG.md](CHANGELOG.md) for what changed.

## Documentation

- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md): components and the life of a task
- [docs/SECURITY.md](docs/SECURITY.md): threat model and policy gate
- [docs/API.md](docs/API.md): HTTP API
- [docs/TOOLS.md](docs/TOOLS.md): every tool with its permission kind, plus skills, hooks and apps
- [docs/SECURITYBOT.md](docs/SECURITYBOT.md): the built-in security-review agent and `kite security`
- [docs/CONNECTIONS.md](docs/CONNECTIONS.md): connecting service APIs (tokens, OAuth), what the agent may do with them, writing a provider
- [docs/SECRETS.md](docs/SECRETS.md): the local vault and how tasks use a secret without the model seeing it
- [docs/AGENT-OS.md](docs/AGENT-OS.md): the "Agent OS" vision, item by item, and what is implemented

## Status

Kite is an early release (`0.2.0`). Known limits:
- OS-level isolation is on by default where the platform offers it: bubblewrap on Linux (Landlock where bubblewrap cannot start), `sandbox-exec` on macOS, a job object with a low-integrity token on Windows. `kite doctor` shows what is active. CI runs real commands under each of them.
- There is no team/Postgres mode yet: one user, SQLite.
- Model prices in the default config must be verified against the providers.

## Development

```bash
go test ./...          # unit + end-to-end tests (fake model provider, fake MCP server)
go test -race ./...
GOOS=windows go vet ./...
```

## Contributing

Work happens on short-lived branches merged into `main` through reviewed pull requests with green CI. [CONTRIBUTING.md](CONTRIBUTING.md) describes the branches, the review rules and how releases are made. Report security problems privately as described in [SECURITY.md](SECURITY.md). Everyone taking part follows the [code of conduct](CODE_OF_CONDUCT.md).

## License

Kite is licensed under the [Apache License 2.0](LICENSE). Copyright 2026 devMoos.

The app logos in the dashboard are trademarks of their owners; the icon files come from Simple Icons and SVG Logos (CC0) and LobeHub Icons (MIT).
