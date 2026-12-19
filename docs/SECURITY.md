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

**Agents that work read-only** (`@reviewer`, `@verifier`, `@researcher`, `@security` and the app agents) run only commands that read, whatever the permission of the run: `ls cat head tail grep rg find wc sort jq sed awk pwd echo stat file diff tree du`, `git status|log|diff|show|blame` and `go vet`, `go test -run …`, with the flags that would write or run something refused (`find -delete/-exec`, `sed -i` and its `w`/`e` commands, `awk -i inplace`, `system()` or redirects in an awk program, `sort -o`, `rg --pre`, `git --output`, `go test -o/-c/-coverprofile`). Everything else, including `sh -c`, interpreters, `xargs`, `busybox`, `make`, package managers and other test runners, is refused: a list of what writes can never be complete. A redirect into a file, variables set for the command and a program named by a path outside `/bin`, `/usr/bin` and `/usr/local/bin` are refused too.

The same holds for tools that do not name the file themselves. `search`, `repo_map` and `find_symbol` skip protected files while walking the tree (`search` lists what it skipped) and never follow symbolic links. `git_diff` and `git_show` replace the patch of a protected file with one line saying it was hidden, unless that file was asked for by name, which the gate then decides. A shell command whose argument or redirect names a protected file, a glob that matches one, or anything inside `.git` asks first.

A shell command can also come across a protected file without naming it (`grep -r KEY .`). Under bubblewrap and `sandbox-exec` it cannot read the file at all: the workspace's protected files are hidden from every command, except the ones a command names (you are asked about those, as for any protected path) and in sessions with `full` permission. A command that fails while files were hidden is told which ones, so a test suite that loads `.env` does not fail without a reason. Where the file cannot be hidden (no isolation, Landlock, Windows), what it holds is hidden from output instead: at the start of a run and before every command, values that look like secrets (and lines of key material) are added to the redactor and come out as `[REDACTED]` wherever they appear, in tool output, events and everything the model sees; every other assignment (`PIN=4471`, `DEBUG=true`, `"port": "8080"`) is hidden where the value appears next to its name, so the same text elsewhere stays readable. Limits of the second way: a short or ordinary value printed without its name (`cut -d= -f2 .env`) is not hidden; files over 4 MB are not read (a `warning` event says so) and at most 200 protected files and 4000 named values are tracked.

**Invariants and commands.** A file tool's write is checked against the run's invariants before it happens. A command's text does not say which files it will touch, so Kite compares the tree before and after it. A change to a file that a `no_write` or `only_write` invariant forbids is **put back**, and the agent is told (`command_reverted` event). Small text files come back from the in-memory snapshot; a guarded file that is binary or larger than 1 MB is copied aside before the command (up to 2 GB per run, reused while the file stays the same, removed when the run ends) and comes back from the copy, with its permissions. Under bubblewrap and `sandbox-exec`, paths a `no_write` invariant names outright are mounted read-only, so the write fails in the command itself. What is left: guarded files beyond the 2 GB cannot be put back, and the run then fails its trajectory check; what a command does outside the workspace's files (the network, other directories) is not undone, which is what OS isolation is for.

**Commands.** The command line is tokenised by a shell parser that understands quotes, pipes, `&&`, `;`, redirects and subshells. Each segment is checked on its own:
- **deny** rules match in any argument order and through flag clusters (`rm -fr /` and `rm -r -f /` are both caught). No level overrides them: `sudo`, `su`, `rm -rf /` and `~`, `mkfs`, `dd if=`, `shutdown`, fork bombs, `git push --force`, `diskpart`, `reg delete`, `bcdedit` and others.
- **allow** rules are prefixes (`go test`, `npm test`, `pytest`, `git status`, …) that run without asking in `workspace-write`.
- Commands that run scripts written in the project (`make`, `cmake`, `npm run`, `pnpm run`, `yarn run`, `gradle`, `mvn`) ask, because the model can edit such a script first. Set `policy.allow_build_scripts: true` to let them run. `go run` asks too.
- A word that holds a shell variable (`$HOME/f`, `${DIR}`, `%APPDATA%`) asks: Kite does not expand variables, so it cannot tell which file is meant. `find` asks when it carries `-exec`, `-execdir`, `-ok`, `-delete` or `-fprint`. So do `rg --pre` and `--hostname-bin`, and git with `-c`, `--config-env`, `--exec-path`, `--ext-diff` or `--output`: flags that make a reading command start a program or write a file.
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
- Code given on a command line (`sh -c …`, `python -c …`, `node -e …`, and the same for `env`, `xargs`, `ssh`, `docker` and other programs that run what they are handed) is approved as that exact line. Approving one `sh -c` does not approve the next.
- With `policy.network: true`, requests to the internet are allowed; a target on this machine or its local network (`localhost`, loopback, private and link-local addresses such as the cloud metadata service at `169.254.169.254`, names ending in `.local` or `.internal`, single-label names) is still asked about, unless it is on `policy.network_allow`. The check reads the URL: a public name that resolves to a local address is not caught.
- A grant can only turn *ask* into *allow*. It can never override *deny*.
- Without a TTY and without `--yes`, `ask` becomes deny.
- Subagents are read-only and can never ask.

**World model.** Before a risky action, Kite can ask a model to predict its outcome. A confident prediction of a high-risk, irreversible outcome turns *allow* into *ask*. Predictions only ever tighten the decision.

**Audit.** Every decision is written to the `audit` table, then updated with the outcome. Each decision and each outcome is also an entry in a hash chain (`audit_chain`), where every entry carries the hash of the one before. `kite audit verify` checks the table against the chain and names the first record that was changed, deleted or added behind Kite's back. A database from before the chain gets one digest over the records it already had. The chain alone cannot show a log whose newest part was cut off: `kite audit export --out file` writes the chain as JSON lines with a head signed by this installation's receipt key, and `kite audit verify --head file` later checks that the log still contains that head. The protection is that copy, not the chain: the chain is an unkeyed hash, so someone who can write `kite.db` can rewrite the records and the chain together and `kite audit verify` still passes; only a head that was exported before and kept where they cannot write shows the change. So make the copies automatic. `kite audit export --to <place>` sends the whole chain with a signed head to a directory (a new file each time; mount a share or a bucket there) or to an https address (one POST of JSON lines), or to a syslog collector: `syslog+tls://host:6514` gets one RFC 5424 message per chain entry and one for the head (TCP, octet counting, facility 13), and after the first copy only the entries it was not sent before. Plain `syslog://` is accepted for this machine only, and TCP syslog has no answer from the collector, so "sent" means written without an error. With `audit.export_to` in the configuration, `kite serve` does it every `audit.export_every_hours` (24); `audit.export_headers` can carry a token from the vault (`Authorization: secret:archive_token`). `kite doctor` warns when the log has records and no copy was sent in the last 24 hours, or the last attempt failed. Choose a destination that does not let the sender overwrite or delete (object lock, an append-only collector): Kite cannot check that. Someone who can write `kite.db` and read `receipt.key` can also sign a new head, so this is evidence against edits to the database, not against a takeover of the whole account. That includes allowed calls, who decided (policy, user, grant or API) and why. View it with `kite audit` or the dashboard's Permissions page.

## Execution

- Commands run with a timeout (300 s by default). Output is capped, keeping the head and tail.
- On Unix the whole process group is killed on cancel. On Windows Kite runs `taskkill /T /F`.
- The child environment is scrubbed. Variables that look like secrets (`*KEY*`, `*TOKEN*`, `*SECRET*`, `*PASSWORD*`, `AWS_*`, `KITE_*`, …) are removed, `KITE_AGENT=1` is set, and git prompts are disabled.
- Every secret in the vault is redacted from tool output, events and the audit log before it reaches the model, the UI or disk.
- **OS isolation.** The gate decides *whether* a command runs. OS isolation decides *what a running command can reach*, whatever its text says. It is the layer that still holds when the gate misreads a command line. `sandbox.isolation` is `auto` by default:

  | Platform | `auto` uses | What it enforces |
  |---|---|---|
  | Linux | bubblewrap, if installed and usable | filesystem read-only outside the workspace, `/tmp` and build caches; `~/.ssh`, `~/.aws`, `~/.gnupg`, `~/.kube`, `~/.docker`, `~/.config/gcloud`, `~/.netrc`, `~/.npmrc`, Kite's own data and similar are replaced by empty mounts; the workspace's protected files are hidden; no network unless the policy allows it |
  | Linux without usable bubblewrap | Landlock (kernel 5.13 or later) | writes only in the workspace, temp and build caches; the same credential places cannot be read; TCP is refused unless the policy allows the network (kernel 6.7 or later; UDP is not restricted). It cannot make a path inside the workspace read-only or hide a file inside it; forbidden changes are put back and protected values are hidden from output instead. Listing the home directory itself fails, files in it stay readable; if Kite's own directory lies inside a writable tree (`KITE_HOME` under `/tmp`), new entries cannot be created at the top of that tree |
  | macOS | `sandbox-exec` | writes only in the workspace, temp and build caches; the same credential places and the workspace's protected files cannot be read; no network unless allowed |
  | Windows | `strict`: a job object and a low-integrity token | every process a command starts ends with it; commands write only in the workspace, their own temp directory and existing build caches; the credential places are labelled unreadable for them. The network is not restricted |

  Landlock needs neither root nor user namespaces, so it is what `auto` uses on Ubuntu 23.10 and later, where AppArmor stops bubblewrap. `kite doctor` then says how an administrator allows bubblewrap (an AppArmor profile for `/usr/bin/bwrap` with `userns,`).

  `strict` works with Windows integrity labels and leaves them on disk: the workspace and existing build caches (`go-build`, npm, pip, Yarn, pnpm under `AppData`) are labelled low integrity, which lets low-integrity processes write them; `~/.ssh` and the other credential places get a no-read-up label, which keeps low-integrity processes from reading them. Labels do not change who may access a file and nothing changes for programs you start yourself. `icacls <path> /setintegritylevel M` puts a path back. If the token or the workspace label cannot be set, `auto` falls back to the job object alone (`job`) and the first task says so. The same happens when the Unix tools that come with Git for Windows cannot start at low integrity: they share a kernel object between all their processes, and when one already runs at a higher level (Kite started from Git Bash) a low-integrity one dies at start. Kite checks this once when it starts; a Git Bash window opened later can still make `sed`, `grep` or `printf` from Git fail inside commands, and `sandbox.isolation: job` is the way out then.

  When `auto` finds nothing usable, commands run without OS isolation, the first task of the process says so in a `warning` event, and `kite doctor` reports it. `none` switches isolation off. A mode asked for by name (`bwrap`, `landlock`, `seatbelt`, `job`, `strict`) that cannot work is an error instead of a silent fallback. `sandbox.writable` adds directories commands may write. The git tools and `run_command` run under the same isolation as `run_shell`.
- **`run_command`** runs one program with a list of arguments and no shell. Nothing is expanded, redirected or chained, so the gate judges exactly what runs. `run_shell` remains for when shell syntax is needed.

## Secrets at rest

- Provider and plugin keys live in `secrets.enc`, encrypted with AES-256-GCM using a random 32-byte master key.
- On Unix the master key is a 0600 file in a 0700 directory. On Windows it is additionally wrapped with DPAPI, so another Windows user cannot decrypt it.
- Connection tokens (`kite connect`) live in `connections.enc`, a separate store under the same master key and passphrase. A secret's name cannot address them. They are sent only to the provider's own host: redirects and "next page" addresses that name another host are not followed. The dashboard and API can add, test and remove connections only from the machine itself and never return a credential; the OAuth callback route needs no API key but accepts only a loopback request with the state of a sign-in started on that server. See [CONNECTIONS.md](CONNECTIONS.md).
- `kite auth set` reads keys with hidden input. Keys never appear in `config.yaml`.
- HTTP API keys are stored only as SHA-256 hashes.

## HTTP API

- The server binds to `127.0.0.1` by default. Binding elsewhere prints a warning.
- **TLS.** `server.tls_cert` and `server.tls_key` (PEM files, or `kite serve --tls-cert --tls-key`) make the server speak HTTPS itself, TLS 1.2 or newer. The files are read again when they change, so a renewed certificate needs no restart. Otherwise put a TLS proxy in front of it.
- **Reverse proxies.** Name the proxy in `server.trusted_proxies` (addresses or CIDR ranges). Only a request that arrives from one of them has its `X-Forwarded-For` read, from the right, past further trusted proxies, so the limit on failed sign-ins counts each real client. From any other peer the header is ignored. Routes that work on this machine only look at the connection itself and never at the header, so a forwarded request is never local. A peer named in `server.trusted_proxies` is never local either, even on loopback and without the header: with a proxy on the same host, change secrets, connections and settings on the machine itself, not through the proxy.
- **Timeouts.** A request must arrive within a minute, an idle connection is closed after two, and an answer other than an event stream must be sent within five.
- Every endpoint except `/api/health` and the static dashboard needs `Authorization: Bearer <key>`.
- Rate limits are applied per key.
- `server.max_permission` (default `workspace-write`) caps what API clients may request. `full` is refused unless you raise it.
- Approvals for API sessions are answered through `POST /sessions/{id}/approvals/{aid}`. An unanswered approval is denied after 15 minutes.

## The database across versions

- `kite.db` records which schema steps it has (`schema_migrations`). A new Kite adds the steps it is missing; before it does, it writes a copy of the database beside it, `kite.db.before-schema-N`. To go back after a bad update, stop Kite, put that copy in place of `kite.db` and install the older version. A copy keeps everything the database held then, including sessions, audit records and keys you deleted later. Kite keeps the newest two and removes older ones at the next schema change; `kite db backups` lists them and `kite db prune-backups --keep 0` removes them all. Do that when you delete data for good.
- A database that a newer Kite has written is refused with a message that says so, untouched. Versions up to 0.3.11 do not know about this and would open a newer database as before.

## Releases and what they are built from

- **Build provenance.** Every file of a release has a signed statement that it was built by this repository's release workflow from the tagged commit. Check a download with `gh attestation verify <file> --repo devmoos/kite`. The install scripts check the SHA-256 from the release's `checksums.txt`. `kite update --install` first checks `checksums.txt.sig`, an Ed25519 signature of `checksums.txt` made with the release key (the secret `KITE_RELEASE_SIGNING_KEY`, see `scripts/sign-checksums.sh`), against the public key built into the binary; a release without the signature, a signature of another key, or a build without a key installs nothing. Then it checks the SHA-256.
- **SBOM.** Each release carries `kite.cdx.json`: every Go module in the build and its version, in CycloneDX format.
- **Go.** Releases are built with the newest patch release of the Go line in use, and CI runs `govulncheck` on every change, the standard library included.
- **Plugins from the catalog** run an exact version of their package (`npx pkg@1.2.3`, `uvx pkg@1.2.3`, a tagged image), not whatever the registry serves that day. To move one, edit `args` in its manifest.

## Untrusted inputs

- `.kite/project.yaml` (verify commands, instructions) and `KITE.md` / `AGENTS.md` come from the repository, so they are untrusted. They cannot change permissions. Their verify commands still pass the policy gate.
- Files that steer every later run (`.kite/project.yaml`, `.kite/skills/**`, `.kite/hooks.yaml`, `.kite/mcp.json`, `.kite/memory.md`, `KITE.md`) are changed by the agent only after a person agrees, through a tool or a shell command, whatever the mode; the names are compared without regard to case. "Always" for a file in `.kite` covers that one file only, never its neighbours. A project skill is read inside the workspace: a `SKILL.md` that is a link to a file outside the project is skipped.
- Plugin manifests are installed only by you, through the CLI.
- Model output is untrusted everywhere. The dashboard inserts all text with `textContent`.

## Known limits

- Where OS isolation is not active (a Linux kernel without Landlock and no bubblewrap, `sandbox.isolation: none` or `job`), the policy gate is the only boundary for files. An allowed interpreter (`python script.py`) can then do anything the script does, which is why interpreters are on the ask list.
- The isolation code is exercised in CI on all three systems: tests start real commands under bubblewrap, Landlock, `sandbox-exec` and the Windows job object with a low-integrity token, and check that a write outside the workspace fails, hidden credentials cannot be read, read-only paths stay unchanged (bubblewrap, `sandbox-exec`) and the network is closed unless allowed (not on Windows). The agent's own tests run under the runner's isolation too, and on Linux once more with bubblewrap taken away, under Landlock. That is a runner, not your machine: `kite doctor` reports what is active for you. The AppArmor restriction of Ubuntu 23.10 and later itself is not reproduced in CI; the fallback is tested by removing bubblewrap.
- On Windows a path that starts at the drive root without naming the drive (`/tmp/out`, `\Windows\x`) is treated as outside the workspace. A single `/name` among a command's arguments is read as a switch, not a path.
- The shell parser is conservative but it is not a full POSIX or PowerShell parser. Anything it cannot understand is escalated to ask, never allowed.
- `POST /hooks/{name}` needs no API key: a service cannot send one. It starts a run only with a valid HMAC signature made with the hook's secret, compared in constant time, within five minutes of signing (Slack, Stripe, generic), once per delivery (by ID and by the body with its verified MAC, remembered in the database for 7 days), and at most 30 times an hour; an unknown hook and a wrong signature get the same answer, and refused deliveries count toward the per-address lockout. A hook's run has at most `workspace-write` permission and a budget, and the payload reaches the model fenced as data. Whoever holds a hook's secret can start that task; keep it like a password.
- An app (MCP server) is a program you install. It runs under the same OS isolation as commands (`sandbox.isolation`), with the scrubbed environment and the secrets its manifest names: it cannot read Kite's own directory (the vault key, the database) or the credential places in your home directory, sees the workspace read-only unless its manifest lists `write`, cannot write outside the workspace, temp and build caches, and has the network only if its manifest lists `network`, where the isolation can restrict it (see the table above; on Windows the network is not restricted). The limits of each mechanism are the same as for commands. `plugins.isolation: none` in the configuration runs apps with your rights as before. A manifest's own `isolation: none` is honoured only when your configuration (`~/.kite/config.yaml`) also says `plugins.allow_unisolated: true`; otherwise the app does not start, so an installed manifest cannot switch off its own isolation. Use either only for a server you trust that cannot work inside the isolation. The places an app cannot read are Kite's directory and the workspace's protected files.
- Even with `write`, an app cannot change `.git` or `.kite` in the workspace: a git hook or `core.fsmonitor` program, or a `verify` command in `.kite/project.yaml`, would run later outside the app's isolation. Kite's own git calls also run with hooks and fsmonitor switched off, so a commit made by Kite does not run your `pre-commit` hook. Limits: under bubblewrap, a `.git` or `.kite` that does not exist yet can be created by an app with `write`; under Landlock, an app with `write` can change what is inside the existing top-level entries of the workspace but cannot create new ones at its top; on Windows the workspace stays writable for every app, because the integrity label that lets commands write there is on the directory itself.
- An app with a `url` in its manifest is a server somewhere else, not a process on this machine, so there is nothing for the OS isolation to confine. It receives the tool arguments the model sends and the headers its manifest names, over TLS (plain HTTP only to this machine), and what it does with them is up to its operator. Its tools go through the same approval gate as every other app.
- This is tested in CI with a test server under bubblewrap, Landlock and `sandbox-exec`, and on Windows for starting only. It has not been tried with every server in the catalog: one that keeps state outside the workspace and the known caches will fail to start, and the error names the manifest setting.
- A connected service is as trustworthy as its answers: text that comes back from an API is untrusted input to the model like a fetched page. Reads through a connection are allowed without asking, so a connection can be used to read whatever its token can read; give tokens the narrowest scopes that do the job.
- **Windows does not cut commands or apps off the network.** `no_network` and an app without network permission are enforced there by the policy gate only. Tried on Windows 11 in December 2026, without administrator rights: a process started with an AppContainer (lowbox) token that has no network capability could not resolve names, connect by address or reach a server on the same machine, so the mechanism works. It is not shipped because the same token cannot read anything the container was not granted: `git` failed in the workspace (it could not stat the parent directories), PowerShell failed to start under a bare lowbox token, and tools and caches that live in the user profile (Python, npm, the Go build cache) could not be read. Making it usable means changing the access lists of the workspace, its parent directories and every toolchain directory, which is a larger change than a switch. Windows Firewall and WFP rules would also work and need administrator rights.
- Prompt injection can still make the model *propose* harmful actions. Kite's job is to make sure those proposals are visible, gated and logged.

Report security issues privately to the repository owner.

## The HTTP API

- A session is visible only to the API key that created it; other keys get `404`. Sessions started from the CLI have no owner and are visible to every key on that machine.
- API clients can only open workspaces inside `server.workspace_roots` (default: the home directory of the user running the server).
- Requests without a valid key are rate-limited per client address before any key is looked up.
- A secret is used only if its use was written to the audit log. If that write fails, the call is refused. Other failed writes to the store (audit outcome, checkpoint, usage, session status) appear as `warning` events instead of being dropped.
