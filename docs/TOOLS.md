# Tools

Everything the agent can do is a tool call, and every call passes the policy gate first. The **kind** decides what the gate asks:

| Kind | What the gate does |
|---|---|
| `read`, `meta` | Runs without asking. Protected paths (`.env`, keys) still ask |
| `write` | Refused in `read-only`, asks in `ask`, runs inside the workspace in `workspace-write` |
| `exec` | The command line is parsed: denied commands never run, allow-listed ones run in `workspace-write`, the rest ask |
| `network` | Off by default: each call asks, or you enable `policy.network` |
| `plugin` | A tool of an app. Only tools the manifest lists as read-only run without asking |

The denylist, invariants and protected paths apply in every mode. Exact rules: [SECURITY.md](SECURITY.md).

`read` and `meta` calls of one step run in parallel, and so do an app's read-only tools.

## Files

| Tool | Kind | What it does |
|---|---|---|
| `read_file` | read | Read a text file from the workspace. |
| `read_many` | read | Read several files in one call (up to 12). |
| `list_files` | read | List files and directories in the workspace (skips .git, node_modules, build output). |
| `glob` | read | Find files by a glob pattern relative to the workspace. |
| `search` | read | Search file contents in the workspace with a regular expression (RE2 syntax). |
| `outline` | read | List the functions, types and classes declared in a source file with their line numbers, without reading the bodies. |
| `json_query` | read | Read one value from a JSON or YAML file by path, e.g. |
| `write_file` | write | Create or overwrite a file in the workspace with the given content. |
| `edit_file` | write | Replace an exact string in a file. |
| `multi_edit` | write | Apply several exact replacements to one file in order, all or nothing. |
| `apply_patch` | write | Apply a unified diff that may touch several files (--- a/path, +++ b/path, @@ hunks; /dev/null creates or deletes). |
| `move_path` | write | Move or rename a file inside the workspace. |
| `delete_path` | write | Delete a file, or a directory with at most 200 files, inside the workspace. |

## Understanding a codebase

| Tool | Kind | What it does |
|---|---|---|
| `repo_map` | read | A compact map of the project: every source file with its size and its main functions and types. |
| `find_symbol` | read | Find where a function, type or class is defined and where it is used. |
| `sqlite_query` | read | Run a read-only SQL query on a SQLite database file in the workspace. |

## Commands

| Tool | Kind | What it does |
|---|---|---|
| `run_shell` | exec | Run a shell command in the workspace root (bash on Linux/macOS, PowerShell on Windows). |
| `run_command` | exec | Run one program with a list of arguments and no shell: no pipes, redirects or variables, so what is checked is exactly what runs. |
| `run_tests` | exec | Run the project's tests with the command its files imply (go test, npm test, pytest, cargo test, mvn test, gradle test, sbt test, dotnet test, ctest, make test). |
| `diagnostics` | exec | Run the project's static checks with the command its files imply (go vet, tsc --noEmit, cargo check, python compile check) and return what they report. |
| `verify` | meta | Run the project's verification commands (tests, lint, typecheck) and report the result. |
| `start_process` | exec | Start a long-running command in the background (a dev server, a file watcher) and return at once with a process id. |
| `process_output` | meta | The state and output of a background process started with start_process. |
| `stop_process` | meta | Stop a background process started with start_process and return its last output. |

## Git

| Tool | Kind | What it does |
|---|---|---|
| `git_status` | read | Show git status of the workspace. |
| `git_diff` | read | Show unstaged git changes in the workspace (optionally for one path). |
| `git_log` | read | Recent commits (hash, date, author, subject), optionally for one path. |
| `git_show` | read | One commit: message and diff, optionally limited to a path. |
| `git_blame` | read | Who last changed each line of a file, and in which commit. |
| `git_commit` | exec | Commit the listed files with a message. |
| `git_branch` | exec | Create a branch and switch to it, or switch to an existing one. |

## Web

| Tool | Kind | What it does |
|---|---|---|
| `fetch` | network | HTTP GET a URL and return its text (HTML is reduced to text). |
| `http_request` | network | Send an HTTP request (any method, headers, body) and return the status and body. |
| `web_search` | network | Search the web and get titles, URLs and snippets. |
| `render_page` | network | Open a URL in a headless browser on this machine, let its JavaScript run, and return the page's text. |

## Working method

| Tool | Kind | What it does |
|---|---|---|
| `update_plan` | meta | Create or update your step-by-step plan. |
| `checkpoint` | meta | Remember the current state of the files you have changed, under a name. |
| `restore_checkpoint` | write | Put the files back to how they were at a checkpoint. |
| `calc` | meta | Evaluate an arithmetic expression exactly. |
| `remember` | meta | Save a durable project memory for future sessions: a fact about the codebase, a decision, a known bug, a user preference, or a reusable skill (a procedure that worked). |
| `recall` | meta | Search project memory (facts, decisions, known bugs, preferences, skills, past runs). |
| `spawn_subagents` | meta | Run up to 4 independent read-only research subtasks in parallel, each in its own isolated context (e.g. |
| `ask_user` | meta | Ask the user one question when the task cannot continue without their decision (two readings of the request, a destructive choice). |
| `list_automations` | meta | List the schedules and webhooks that start tasks without the user. Offered in runs started through the server. |
| `create_schedule` | meta | Propose a schedule (cron, task) in this workspace. The user confirms each one; at most workspace-write. |
| `create_webhook` | meta | Propose a webhook in this workspace. The user confirms each one; the signing secret is not returned to the model. |

## Tools the runtime adds

| Tool | Kind | What it does |
|---|---|---|
| `use_skill` | meta | Loads a skill's full instructions. Always present: the built-in `securitybot` skill ships with Kite. |
| `find_tools` | meta | Searches app tools by what they do and makes the matches callable. Present when apps bring more than 25 tools. |
| `mcp__<app>__<tool>` | plugin | A tool of a connected app (MCP server). |

## Notes on some tools

- **`http_request`, `run_shell`** accept `{{secret:NAME}}`. The value is filled in after the gate and never reaches the model; see [SECRETS.md](SECRETS.md).
- **`web_search`** uses Brave or Tavily when `brave_api_key` or `tavily_api_key` is in the vault, otherwise DuckDuckGo's HTML page, which can change or rate-limit without notice. The key is used by Kite directly, without a per-use approval.
- **`render_page`** needs Chrome or Chromium on the machine. Kite does not install one.
- **`start_process`** commands keep running after the task, so a preview server can be opened. They stop 30 minutes after the session's last message, when you press Stop in the dashboard, or when Kite exits.
- **`git_commit`** commits only the files it is given and never pushes.
- **`checkpoint` / `restore_checkpoint`** cover files the agent changed in this run. The run's Undo still restores everything.
- **`sqlite_query`** opens the database read-only.

## Agents

Kite ships with named agents. Start a task with `@name` and the run works under that agent's brief: what the role is for, how it goes about it and what it must not do. It works the same in the dashboard, with `kite run "@reviewer look at the last commit"` and over the API. In the dashboard, type `@` at the start of the prompt or pick one on the home page.

| In the project | With other services, through Composio |
|---|---|
| `@superagent`, `@verifier`, `@researcher`, `@reviewer`, `@tester`, `@debugger`, `@refactor`, `@docs`, `@security`, `@perf`, `@deps`, `@migrate`, `@explain`, `@changelog`, `@api`, `@sql`, `@ci` | `@pr` (GitHub), `@issues` (GitHub, Linear, Jira), `@standup` (GitHub, Slack), `@inbox` (Gmail), `@calendar` (Google Calendar), `@notion`, `@sheets` (Google Sheets), `@crm` (HubSpot), `@support` (Intercom, Zendesk), `@slack` |

- An agent is a brief, not more rights: the permission, the approvals and the verification of the run stay as you set them.
- The agents on the right need a Composio connection in Kite (Integrations, a project API key) and the app connected in Composio. Without them the agent says what is missing and does the part that needs no service.
- They show a draft before they send, post or change anything in a service.
- `@` followed by anything else, such as a file name, is not an agent and the task is left as written.

## Skills

A skill is a folder with a `SKILL.md`: front matter with `name` and `description`, then instructions.

```
.kite/skills/release-notes/SKILL.md     in the project
~/.kite/skills/my-style/SKILL.md        for all your projects
```

The agent sees one line per skill and reads the rest with `use_skill` only when a task calls for it. A project skill hides a user skill of the same name, and either hides a built-in one.

**Built-in skills** ship inside the binary and are there in every project. There is one: `securitybot`, a security review with proven, prioritised findings ([docs/SECURITYBOT.md](SECURITYBOT.md)). `kite skills list | new <name> | show <name>`, or the Skills page of the dashboard.

## Hooks

Commands Kite runs for the agent, in `.kite/project.yaml`:

```yaml
hooks:
  after_write:
    - "gofmt -w {path}"      # after each file the agent changes; {path} is quoted for the shell
  before_done:
    - "make lint"            # with the verification commands, before a task may finish
```

A hook passes the policy gate like any command, so in a strict mode it can be refused; the agent is told. When an `after_write` hook fails, its output is added to the tool result and the agent can fix the file. Each hook has 60 seconds.

## Apps

`kite plugin catalog` lists 23 MCP servers; `kite plugin add <name>` or the Apps page connects one. Apps start in the background: a task begins at once and an app's tools appear when it is ready (the first step waits up to 2 seconds for quick ones). An app that does not answer within `plugins.start_timeout_sec` (20) is marked failed and the task goes on without it. An app that crashes mid-task is restarted and the call retried once.

An app can also be a server that already runs somewhere, reached over HTTP (the MCP "Streamable HTTP" transport) instead of started by Kite:

```bash
kite secrets set acme_token
kite plugin add acme --url https://mcp.example.com/mcp --header "Authorization=secret:acme_token" --permissions network,secrets:acme_token
```

The address must be `https`; plain `http` is accepted only for this machine. The headers go to that address only: a redirect is refused. When the server drops the session, Kite connects again at the next call (up to three times in a session, like a crashed app). OAuth sign-in to a remote server is not supported: the server has to accept a token in a header. Kite does not open the separate listening stream, so a server can ask Kite something only while it answers a call.

With many apps, only the built-in tools are sent to the model, plus `find_tools`. That keeps the prompt small; the threshold is `plugins.defer_above` (25 app tools).

The dashboard shows each catalog app with its service's logo, from [svg-logos](https://github.com/gilbarbara/logos) (CC0), [Simple Icons](https://simpleicons.org) (CC0) and [LobeHub Icons](https://github.com/lobehub/lobe-icons) (MIT). The logos are trademarks of their owners and only identify the service an app connects to. The MCP project's own reference servers (filesystem, fetch, memory, thinking, time) show the MCP logo; Context7 shows the logo of Upstash, which makes it.

## Connections

`kite connect add <provider>` turns a service's HTTP API into tools named `api__<connection>__<operation>`, one per operation, plus `api__<connection>__request` for anything else on that API. Their permission kind is `plugin`: an operation that only reads is allowed while the network is enabled, one that changes data asks. They count as app tools for `plugins.defer_above` and are found with `find_tools`. Details, the list of built-in providers and how to write one: [CONNECTIONS.md](CONNECTIONS.md).

## Several calls in one step

A reply may carry any number of tool calls. Reads, read-only app tools and stateless meta tools run at the same time, at most eight at once. Writes, commands, network requests and tools that change the run's own state (plan, memory, checkpoints, questions) run alone and in order. Results go back to the model in the order it asked.
