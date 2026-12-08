# Security model

Kite assumes **the model is not trusted**. It may be wrong, manipulated by prompt injection in a file or web page, or simply overeager. So no permission decision is delegated to the model. Every tool call is turned into a structured `Action` and decided by a host-side policy engine in `internal/policy` before anything runs.

## What the policy gate enforces

**Workspace jail.**
- Paths are resolved against the workspace root.
- Symlinks are resolved on the longest existing prefix, so `link → /etc` is caught even for files that don't exist yet.
- Below `full`, writes outside the workspace are denied (asked in `ask` mode) and reads outside it ask first.
- Direct writes into `.git/` are denied; git commands are used instead.
- `full` lifts the jail. It is meant for trusted, throwaway environments.
- Kite refuses to use `/` or your home directory as a workspace.

**Protected paths.** By default these are:
- `.env` and `.env.*`, `*.pem`, `*.key`, `*.p12`, `*.pfx`, `id_rsa*`, `id_ed25519*`;
- `.ssh/*` and `.aws/*`;
- `.npmrc`, `.pypirc`, `.netrc`, `.git-credentials`, `*.kdbx` and `secrets.*`.

Reading or writing a protected path asks first in every mode except `full`.

The same holds for tools that do not name the file themselves. `search`, `repo_map` and `find_symbol` skip protected files while walking the tree (`search` lists what it skipped) and never follow symbolic links. `git_diff` and `git_show` replace the patch of a protected file with one line saying it was hidden, unless that file was asked for by name, which the gate then decides. A shell command whose argument or redirect names a protected file, a glob that matches one, or anything inside `.git` asks first.

Limit: a shell command that reads the whole tree without naming the file (`grep -r KEY .`) is not caught by this rule. Values Kite knows as secrets are still redacted from its output, and OS isolation (see below) is what keeps files outside the workspace out of reach.

**Commands.** The command line is tokenised by a shell parser that understands quotes, pipes, `&&`, `;`, redirects and subshells. Each segment is checked on its own:
- **deny** rules match in any argument order and through flag clusters (`rm -fr /` and `rm -r -f /` are both caught). No level overrides them: `sudo`, `su`, `rm -rf /` and `~`, `mkfs`, `dd if=`, `shutdown`, fork bombs, `git push --force`, `diskpart`, `reg delete`, `bcdedit` and others.
- **allow** rules are prefixes (`go test`, `npm test`, `pytest`, `git status`, …) that run without asking in `workspace-write`.
- Commands that run scripts written in the project (`make`, `cmake`, `npm run`, `pnpm run`, `yarn run`, `gradle`, `mvn`) ask, because the model can edit such a script first. Set `policy.allow_build_scripts: true` to let them run. `go run` asks too.
- A word that holds a shell variable (`$HOME/f`, `${DIR}`, `%APPDATA%`) asks: Kite does not expand variables, so it cannot tell which file is meant. `find` asks when it carries `-exec`, `-execdir`, `-ok`, `-delete` or `-fprint`.
- **ask** rules are commands like `rm`, `mv`, `git reset`, `docker` and interpreters (`python`, `node`, `bash`, `powershell`).
- **network** rules are commands that reach the network (`curl`, `git push`, `npm install`, `pip install`, `Invoke-WebRequest`, …). They need network permission.
- Commands that are on no list ask first.
- Constructs that hide what runs are treated as unknown and ask: `$(…)`, backticks, `<(…)`, `eval`, `exec`, `source`, `xargs` and `iex`.
- Paths in arguments and redirects that point outside the workspace ask.
- In `full` mode only the deny rules (and the dangerous-`rm` check) apply; everything else runs and is logged.

**Network.** `fetch` and network commands are off by default in `workspace-write`. Each one asks, or you enable `policy.network` in the config.

**Plugins (MCP).**
- Plugin tools are `plugin` actions. A tool counts as read-only only if the manifest lists it in `readonly_tools`. The server's own `readOnlyHint` is not trusted.
- Network access and secrets are declared in the manifest (`permissions: [network, secrets:github_token]`). The secrets are injected as environment variables only for that plugin.

**Approvals and grants.**
- "Always allow" lasts for the session and covers only what was approved. A command is covered part by part (program and its first word), so approving `pytest` does not approve `pytest ; sh -c id`. A command with a variable, a path outside the workspace, a protected file or network use is covered only as exactly the same text. A write is covered for its directory; a protected file or a file outside the workspace only as that one file.
- A grant can only turn *ask* into *allow*. It can never override *deny*.
- Without a TTY and without `--yes`, `ask` becomes deny.
- Subagents are read-only and can never ask.

**World model.** Before a risky action, Kite can ask a model to predict its outcome. A confident prediction of a high-risk, irreversible outcome turns *allow* into *ask*. Predictions only ever tighten the decision.

**Audit.** Every decision is written to the `audit` table, then updated with the outcome. That includes allowed calls, who decided (policy, user, grant or API) and why. View it with `kite audit` or the dashboard's Permissions page.

## Execution

- Commands run with a timeout (300 s by default). Output is capped, keeping the head and tail.
- On Unix the whole process group is killed on cancel. On Windows Kite runs `taskkill /T /F`.
- The child environment is scrubbed. Variables that look like secrets (`*KEY*`, `*TOKEN*`, `*SECRET*`, `*PASSWORD*`, `AWS_*`, `KITE_*`, …) are removed, `KITE_AGENT=1` is set, and git prompts are disabled.
- Every secret in the vault is redacted from tool output, events and the audit log before it reaches the model, the UI or disk.
- **Optional OS isolation (Linux).** With `sandbox.isolation: bwrap`, commands run under bubblewrap. The root filesystem is read-only, the workspace is writable, and the network namespace is unshared unless network is allowed.

## Secrets at rest

- Provider and plugin keys live in `secrets.enc`, encrypted with AES-256-GCM using a random 32-byte master key.
- On Unix the master key is a 0600 file in a 0700 directory. On Windows it is additionally wrapped with DPAPI, so another Windows user cannot decrypt it.
- `kite auth set` reads keys with hidden input. Keys never appear in `config.yaml`.
- HTTP API keys are stored only as SHA-256 hashes.

## HTTP API

- The server binds to `127.0.0.1` by default. Binding elsewhere prints a warning: put it behind TLS and a reverse proxy.
- Every endpoint except `/api/health` and the static dashboard needs `Authorization: Bearer <key>`.
- Rate limits are applied per key.
- `server.max_permission` (default `workspace-write`) caps what API clients may request. `full` is refused unless you raise it.
- Approvals for API sessions are answered through `POST /sessions/{id}/approvals/{aid}`. An unanswered approval is denied after 15 minutes.

## Untrusted inputs

- `.kite/project.yaml` (verify commands, instructions) and `KITE.md` / `AGENTS.md` come from the repository, so they are untrusted. They cannot change permissions. Their verify commands still pass the policy gate.
- Plugin manifests are installed only by you, through the CLI.
- Model output is untrusted everywhere. The dashboard inserts all text with `textContent`.

## Known limits

- On Windows and macOS there is no OS-level sandbox yet. The policy gate is the boundary, and an allowed interpreter (`python script.py`) can do anything the script does. That is why interpreters are on the ask list.
- The shell parser is conservative but it is not a full POSIX or PowerShell parser. Anything it cannot understand is escalated to ask, never allowed.
- Prompt injection can still make the model *propose* harmful actions. Kite's job is to make sure those proposals are visible, gated and logged.

Report security issues privately to the repository owner.

## The HTTP API

- A session is visible only to the API key that created it; other keys get `404`. Sessions started from the CLI have no owner and are visible to every key on that machine.
- API clients can only open workspaces inside `server.workspace_roots` (default: the home directory of the user running the server).
- Requests without a valid key are rate-limited per client address before any key is looked up.
- A secret is used only if its use was written to the audit log. If that write fails, the call is refused. Other failed writes to the store (audit outcome, checkpoint, usage, session status) appear as `warning` events instead of being dropped.
