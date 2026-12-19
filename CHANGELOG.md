# Changelog

All notable changes are listed here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and versions follow [Semantic Versioning](https://semver.org).

## [Unreleased]

### Fixed

- `kite proof approve` no longer reports an admission when the store failed to record it; the error of the move was shadowed and lost.
- Proof admission: every task whose pair differs, better or worse, is run again and votes only when both pairs agree. Rerunning only the tasks that got worse admitted an artifact that does nothing in 16–30% of tests instead of at most 5%. Admissions now cost a little more (one more pair per improved task); verdicts gain a `better` list of tasks awaiting their second run.
- Parallel writer subagents work under container isolation: a writer's copy of the workspace is made in `.kite/tmp/` inside the workspace (ignored by git and left out of copies), so the commands it runs in the session's machine see its copy and not the lead's workspace.
- A subagent reports what its own model calls cost, not the running total of the budget it shares with its parent and siblings.
- The system prompt is rebuilt at the start of each task and on resume when skills, memory, the proof state or the project changed, so a session no longer keeps a stale list of skills.
- A short question whose answer wrote files is verified before it ends `done`.
- The `no_command` invariant matches whole command names (`rm` catches `rm -f` and `/bin/rm`, not `format`).
- The `no_network` invariant also counts `run_shell` commands that reach the network (`curl`, `wget`, `nc`, `ssh`, `scp`, `git clone/fetch/push`, `pip/npm install`, ...).
- With a daily budget set, a run stops when today's spend cannot be read, as it already did for a key's budget.
- One broken app manifest no longer fails `GET /plugins` (500) or `kite plugin list`: it is left out and reported in `errors`.
- A tool whose name is taken (an app's or a connection's) is refused with a warning instead of silently replacing the one already registered.
- `kite mcp` runs at most 8 tool calls at once and stops a request on `notifications/cancelled`.
- Discord and Slack event streams go through `HTTPS_PROXY` with an HTTP CONNECT tunnel; a masked frame from the server is refused.
- Release: the image's `:latest` tag moves only for the highest release, never for an older line or a pre-release.
- `scripts/azure/setup-vm.sh` installs python3, keeps other keys of `server:` and `sandbox:` when run again, and downloads from `devMoos/kite`.
- Docs: README, API.md, ARCHITECTURE.md, PROOF.md and `kite help keys|users` match the code again; the OpenAPI document lists the sign-in, webhook and health routes, and a test keeps every route in it. The 0.3.56 entry carries its release date.

### Security

- The `remember` tool refuses `kind: lesson` and any kind it does not advertise. With proof on, a preference or skill a run remembers is put forward for proof, and a lesson, preference or skill written by a run is left out of later prompts until it has an admitted proof (also one learned before proof was turned on). What a person writes with `kite memory` is unaffected.
- Proof fails closed: a learned lesson and its proof row are written in one transaction; when the run's proof check fails, no admitted lesson or skill is served that run (with a warning); when the proofs cannot be read, only built-in skills are offered; and the check runs before the system prompt is built, so a skill it sets aside is not listed.
- Webhooks: a replayed delivery is recognised by its body and the MAC Kite verified, not by the raw signature header, so a GitHub delivery resent with the hex in capitals under a new delivery ID no longer starts a second run. Seen deliveries are kept in the database for 7 days and survive a restart.
- Sign-in lockouts: wrong passwords are counted per account and address as well as per account, and an address with no failures of its own passes the account limit, so failing on purpose no longer locks the owner out. Lockouts are audited; `kite users unlock <email>` and `POST /users/{id}/unlock` end one at once.
- Container isolation: machines start with `--cap-drop ALL` and get back only what sudo apt-get needs (CHOWN, DAC_OVERRIDE, FOWNER, FSETID, SETUID, SETGID, KILL, AUDIT_WRITE). New settings `sandbox.container.userns` (passed to `--userns`) and `sandbox.container.no_sudo` (adds `no-new-privileges`, which takes sudo away). When the `kite-boxes` network cannot be made, a machine with network access is refused instead of being put on the default bridge, and the failure is tried again next time.
- Container isolation honours protected paths: the paths of `no_write` invariants, `.kite/project.yaml`, `.git/hooks` and `.git/config` are mounted read-only over the workspace, and hidden files (`.env` and the like) are replaced by empty mounts.
- Policy: "always" for a file in `.kite/` covers that exact file, not the directory, and the files that steer later runs (`.kite/project.yaml`, `.kite/skills/**`, `.kite/hooks.yaml`, `.kite/mcp.json`, `.kite/memory.md`, `KITE.md`) always ask, compared without regard to case (`.kite/Project.yaml` is the project file).
- Agents that work read-only (`@reviewer`, `@verifier`, `@researcher`, `@security`, app agents) run only an allow-list of reading commands instead of everything not on a list of writers; `sh -c`, interpreters, `xargs`, `busybox`, `make`, package managers, `find -delete`, `sed --in-place`, `sort -o`, `git -C . commit` and the like are refused. `go test` needs `-run` (use `-run .` for all).
- Provider keys from the environment are moved into memory at start and removed from Kite's own environment (`kite app` passes them to the `kite serve` it starts). The Windows low-integrity helper gets a scrubbed environment. The redactor also catches hex (either case), `%XX`-encoded values and base64 at any offset inside a longer text, in the standard and URL alphabets.
- A yes to use a secret in `run_shell` covers that program and subcommand only (`shell:gh api`), not every later shell command of the run.
- An app manifest's `isolation: none` now needs `plugins.allow_unisolated: true` in the user configuration; an app also cannot read the workspace's protected files.
- A project skill's `SKILL.md` is read inside the workspace; a link to a file outside the project is skipped.
- An operator key may put to sleep, reset or delete only its own sessions; another key's session needs an admin key.
- An OIDC sign-in no longer puts the session token in the address: the callback hands the page a one-time code (60 s), which it trades for the token with `POST /auth/oidc/exchange`.
- `kite update --install` checks an Ed25519 signature of `checksums.txt` (`checksums.txt.sig`) against the release key built into Kite, and refuses a release without it.
- The network check resolves the host: an allow-listed name that resolves to a loopback, private or link-local address is refused, and `fetch` refuses to connect to one for a public name (DNS rebinding, redirects).
- Under Landlock, an app that only reads the workspace cannot read its protected files; the UDP limit of Landlock is documented.
- The audit chain is an HMAC under a key from the vault; an existing chain is sealed on first use, the first seal is recorded in the vault, and the receipt/export signing key moves from `receipt.key` into the vault.
- Chat bots react in channels only to commands, mentions and replies to the bot; strangers get no answer there; continuing a task or answering its question needs a direct message or a reply to the bot.
- Slack: `&`, `<` and `>` in what the bot posts are escaped, so `<!channel>` or a disguised link from the agent arrives as plain text.
- Android: the page bridge answers only on the server's own pages; links to other sites open in a Custom Tab.
- Android: http only for localhost, 10/8, 172.16/12 and 192.168/16, with a warning on start; notifications are private on a locked screen.
- `POST /auth/invite` with `{"token"}` replaces `GET /auth/invite?token=`, so a link's token stays out of logs and history; GET answers with `Deprecation: true` for one more version, then `405`. The dashboard and both clients use POST.
- HSTS is sent behind a trusted proxy that reports `X-Forwarded-Proto: https`.
- Account changes (invitation, reset link, password reset, role, removal, withdrawn link) are refused with `500` when the audit record cannot be written; a withdrawn link's record names its id, kind and email.
- Windows app window: navigation is limited to the dashboard's origin; other pages open in the default browser.
- Release: `checksums.txt` includes the APK and the `.msixbundle` and is signed and attested after its last change (a new finalize job); `scripts/android/release.sh` no longer rewrites it.
- Release: the container image is built only after the release job's tests pass, and carries an SBOM and build provenance.
- Release: build provenance for the GHCR image (by digest), the npm tarball, the APK and the MSIX bundle.
- CI and release: `tonistiigi/binfmt` pinned to a digest; wingetcreate to a version and SHA-256 from repository variables instead of `latest`.
- The Dockerfiles pin their base images to digests (Dependabot updates them).
- Kite closes the cloud metadata service to its machines' containers itself when it runs as root, and otherwise logs the `iptables` commands to run.

### Changed

- Proof: a skill is hashed and tested by its whole `SKILL.md`, front matter included, so a changed description sets an admitted skill aside (skills admitted before are set aside once and need to be admitted again). A remembered baseline is used for at most three admissions before the task is measured again. `kite proof admit --model X` is refused when X is not the model runs check against (the first of the standard tier).
- A valid API key or sign-in token is served from an address that is locked out for bad keys; only invalid attempts get `429`.
- Eval `max_repeats` counts a tool called again right after itself with the same (normalised) arguments, instead of matching the text of a warning.
- Every password sign-in answers with the account's `role`; the Go and TypeScript clients read `role` and `min_password`, the Go client sends no `Authorization` without a key, and the Python client has `list_signins` and `end_signin`.
- CI: staticcheck (`staticcheck.conf`), the upgrade test retries downloads, and the two flaky Windows tests are fixed.
- Android: `lintDebug` fails on a lint error (with a baseline for known ones).
- Dependabot also watches `scripts/box/Dockerfile` and the Android Gradle build.
- golang.org/x/sys 0.51, golang.org/x/term 0.49; the image builds with Go 1.27.

### Added

- Bot `channels`, `guilds` (Discord) and `dm_only` limit where a bot listens and posts; approvals in a chat name a secret only by number.
- `plugins.isolation: container` runs each app (MCP server) in a machine of its own; `setup-vm.sh` sets it with `KITE_APPS_IN_CONTAINER=1`. docs/CLOUD.md says plainly that the docker group is root on the host.
- Eval task `resume` in the superagent suite (and the one `kite harness init` writes): finish a plan that stopped halfway; `evals/BASELINE.md` says how to record the baseline.
- docs/SECURITY-MODEL.md: every security layer (policy, sandbox per system, container, vault, audit, server sign-in, bots, proof) with what it protects and its known limits.

## [0.3.56] - 2026-12-18

### Added

- `kite bot` lists each configured chat bot and whether it would run; `kite bot test [telegram|discord|slack]` also asks the service whether it takes the tokens, without sending a message. It fails with the reason when a bot would stay off.
- The Go client (`pkg/client`) and the TypeScript SDK have the account routes of 0.3.53: list accounts and open links, invite, make a reset link, change a role, remove an account, withdraw a link, look a link up, sign up, set a new password, and list and end an account's sign-ins.

## [0.3.55] - 2026-12-17

### Added

- **Discord and Slack bots.** `bots.discord` and `bots.slack` in the config work like the Telegram bot: `!run <project> <task>`, `!status`, `!stop`, `!sessions`, `!projects` (with `!`, because both services keep `/` for themselves), approvals with Allow / Always / Deny buttons, questions answered by reply or button, and a message when the run ends. The same limits apply: allowed user IDs only, named projects only, at most `workspace-write`. Discord is reached over its Gateway and needs the Message Content Intent; Slack runs in Socket Mode and needs the app-level token as a second connection (`kite connect add slack --name slack-app --no-test`). Neither needs a public address. A token or intent the service refuses stops the bot with the reason instead of a retry loop. See docs/BOTS.md.
- `internal/ws`: a WebSocket client written for these bots, with no new dependency.

## [0.3.54] - 2026-12-17

### Added

- **Kite for Android.** An app (`kite-android.apk` on the release page, Android 8 and newer) that is the window of your Kite server on a phone: enter the server's address once, and the whole dashboard is there, signed in as in a browser. On top of that it sends and saves files, follows the dashboard's light or dark theme into the system bars, takes text shared from other apps as the start of a new task, and shows notifications for approvals and for finished, failed and deferred tasks; a tap opens the task. Notifications need no Google service: the app asks your server itself, about every fifteen minutes while it is closed. It is written against the Android framework alone, with no third-party library. See docs/ANDROID.md.

## [0.3.53] - 2026-12-17

### Added

- **Invitations.** An account used to exist only after someone ran `kite users add` on the server. Now an admin makes an invitation, in the dashboard under **Settings > People** or with `kite users invite [email] [--role] [--hours] [--url]`, and passes the link on; the invited person opens it, chooses a password and is signed in. An invitation names an address or leaves it open, carries the role, works once and runs out (three days by default, 30 at most). Nobody registers on their own, as before: a Kite on a server runs commands.
- **Reset links.** `kite users reset <email>` or **People > Manage** makes a link that sets a new password once, within a day, and ends the account's sign-ins everywhere. The sign-in page explains this under "Forgot your password?".
- **People.** A page for admins with the accounts (role, where signed in, last active), a role picker, removing an account, and the links not used yet, which can be withdrawn. The last admin account cannot be demoted or removed.
- **Devices.** Settings shows an account where it is signed in (browser, system, address, since when) and signs any of them out.
- Routes: `GET /users`, `POST /users/invite`, `POST /users/{id}/reset`, `POST /users/{id}/role`, `DELETE /users/{id}`, `DELETE /users/invites/{id}` for admins; `GET /auth/invite`, `POST /auth/signup`, `POST /auth/reset` for whoever holds a link; `GET /auth/signins`, `DELETE /auth/signins/{id}` for an account itself. See docs/API.md.

### Changed

- **A new sign-in page.** One card with a view for each way in: email and password, an API key, an invitation, a reset link. Passwords can be shown while typing, Caps Lock is pointed out, a new password gets a meter, and the views slide between each other. The address of an invitation or a reset link leaves the address bar as soon as the page has read it.
- A sign-in that has ended says so ("Your sign-in has ended") instead of "That key was rejected".

## [0.3.52] - 2026-12-17

### Changed

- **The app window on Windows has no bar on top.** `kite app` used to open the dashboard in Edge's or Chrome's app mode, whose window always carries the browser's bar: an icon, a menu and the window buttons on a strip of its own. Kite now makes the window itself and shows the dashboard in it through WebView2, the browser engine that comes with Windows 11 and with Edge. The page reaches the top edge of the window, the three window buttons sit in its top right corner, the window moves when the top strip of the page is dragged and a double click there maximizes it. The edges resize it and Windows snaps it as any other window. Opening Kite again brings the window that is already open to the front.
- Where WebView2 is not installed or does not start, `kite app` opens the browser's app window as before. macOS and Linux are unchanged.
- The window keeps its own browser profile (`%LOCALAPPDATA%\Kite\webview`), so a Kite on a server asks you to sign in once more after this update.

## [0.3.51] - 2026-12-17

### Changed

- The app window no longer repeats "Kite" in its top bar: the bar shows the icon and the window buttons, and the name stays where it was, in the sidebar. In a browser tab the title is "Kite" as before.
- `kite.exe`, the app's shortcuts and the icon in the notification area use the glass Kite of the dashboard instead of the flat one from before it.

## [0.3.50] - 2026-12-17

### Changed

- **Proof: a task has one vote.** The sequential test assumes independent observations, and it counted every pair, so a suite gone round six times let one task that the artifact fixes every time admit it on its own: six "improvements", the bound crossed, on the evidence of a single task. Now a task counts once however often it is run, which with the defaults means six different tasks have to improve. When every task was run and too few improved, the test ends there as undecided and says how many were needed, instead of going round the suite until the limit of pairs. A verdict lists the tasks it ran, and `min_pairs` still holds an early admit back.
- **Proof: one failed run is not a regression.** A task that passes without the artifact and fails with it is run again at once. Only when it fails again is the artifact rejected; when it passes, the task is unstable, which is noise of the model, and it is left out and named in the verdict. The same goes for an improvement that does not repeat. `reject_regression` therefore comes one pair later than before.
- The two runs of a pair run at the same time.

### Fixed

- A sleep, wake or reset of a session's machine whose audit entry could not be written says so in the server's log instead of leaving a silent gap.

### Added

- **Remembered baselines.** The result of a task without the artifact is remembered per task, model, mode and version of Kite, and a later `kite proof admit` uses it for the first pair of that task. Proving a second lesson on the same suite costs close to half. `--fresh` runs everything again.
- **More of the environment.** A verdict records the hash of the project's checks (`.kite/project.yaml`), the apps that are switched on and the version of Kite, next to the model. A change of the model or of the project's checks sets an admitted artifact aside; `proof: {watch: [model, project, apps, kite]}` chooses. A verdict from before is not judged by what it did not record.
- **Runs report back.** A run that was given an admitted lesson and failed adds to the lesson's failures in a row; a verified run ends the row. Three in a row (`proof: {live_failures: 3}`, `-1` for never) set the lesson aside, and the run names the command that makes the failure a task of the suite (`kite eval add <session>`). `kite proof show`, `GET /proofs` and the dashboard show the count.

- **A person can settle what a test cannot.** `kite proof approve <lesson:id|skill:name> [--note why]` admits a learned artifact as it reads now, whether it is a candidate, was rejected by a test or was set aside for revalidation; `kite proof reject` turns a candidate away. The verdict keeps the test that was run before and records that a person decided, with the note. What a person admitted does not fall with a change of model, only with a change of its text.
- **A change of model takes effect by itself.** With proof on, every run first checks what was admitted in its workspace: an artifact proven with another model than the first of the `standard` tier, or whose text changed, is set aside, one that no longer exists is retired, and the run says so in a warning. `kite proof check` is no longer something to remember.
- **Settings > Learned** in the dashboard: the lessons and skills put forward in a project, the state of each, its verdict in plain words, and the decisions approve, reject and retire. `GET /proofs` and `POST /proofs/decide` are the routes behind it (a decision needs an admin key); the Go client and the TypeScript SDK have `Proofs`/`proofs` and `DecideProof`/`decideProof`.

## [0.3.49] - 2026-12-16

### Added

- **Proof: what the agent learns has to earn its place.** With `proof: {enabled: true}`, a lesson a run teaches itself is a candidate and stays out of later prompts until `kite proof admit lesson:<id> --suite <suite.yaml>` shows on a task suite that it helps and breaks nothing. Every task is run as a pair, without the lesson and with it; a task that passed and now fails rejects it at once, and a sequential test decides whether the improvement is more than chance, so a clear case costs a few pairs. A skill can be proven the same way (`skill:<name>`) and is then offered only while it is admitted as it reads. `kite proof check` sets aside what was proven with another model until it is proven again; `kite proof show` explains a verdict. Proof is off by default, and what a person wrote (`kite feedback`, `kite memory add`) is always used. [docs/PROOF.md](docs/PROOF.md)
- The Go client, the Python client and the TypeScript SDK have methods for signing in with a password and changing it (`POST /auth/password/login`, `POST /auth/password/change`) and for the machines of sessions (`GET` and `POST /sessions/{id}/machine`, `GET /machines`).
- The `verify` event carries `unreviewed: true` when the diff review was due and could not run.

### Fixed

- A diff review that could not run (the model call failed, or its answer was not readable) no longer counts as passed. The report says `[NOT RUN]`, the run ends `unverified` instead of `done`, and it is not sent into a repair.
- A run whose API key's daily budget cannot be read from the database stops with that reason instead of going on without a limit.
- The global daily budget is read again before every step, so a run stops when other runs have used it up, not only when it was used up before the run began.
- A sleep or reset of a session's machine and the start of a task exclude each other: a task can no longer start between the check for a running task and the stop of the machine. A message sent in that moment gets `409`.
- An app (MCP server) that answers `initialize` with a protocol version Kite does not speak is refused with an error that names the version, instead of failing later in a call.
- App output cut at the output limit, and the short form of an app call's arguments, are cut between characters, never inside one.
- One app manifest that is not valid no longer keeps every other app from starting: it is skipped with a warning that names the file.
- The upgrade test reads every page of the list of releases, not only the first hundred.

## [0.3.48] - 2026-12-16

### Security

- Wrong passwords sent at the same moment are counted like wrong passwords sent in a row. The attempt is counted before the password is checked and uncounted when it is right, so 120 sign-ins at once no longer all get an answer. Wrong passwords are also counted per account (ten, then one every 30 seconds), whatever address they come from, and at most four passwords are hashed at a time. The same order holds for API keys.
- A machine of a session cannot send raw packets or make device nodes (`--cap-drop NET_RAW`, `MKNOD`), and machines with the network are on a network of their own (`kite-boxes`) where one machine cannot reach another. `sudo` inside the machine works as before.
- A machine follows the network permission of its session: one made while the network was allowed is taken off it when the permission is gone, and the other way round.
- `scripts/azure/setup-vm.sh` closes the cloud's metadata service to the machines (a `kite-firewall` service), makes the first account before the server first starts, and sends `Strict-Transport-Security`.
- `kite serve` writes the first API key to a terminal only. Started as a service, it leaves the key in `first-api-key.txt` in Kite's directory (readable by the owner) instead of the service's log.
- On Linux, Kite marks its process as not dumpable, so a command an agent runs cannot read the model provider keys from `/proc/<pid>/environ` of the Kite that started it.
- "Always" for a file in `.kite/` no longer covers `.kite/project.yaml`: the file that says how work is checked is approved by name.
- An agent that works read-only (a reviewer, a verifier) is refused shell commands that plainly change files: a redirect into a file, `rm`, `mv`, `cp`, `sed -i`, `git commit` and the like, in every permission mode.
- A signed webhook delivery starts one run even when it is sent again under a new delivery id: what was signed is remembered for 24 hours, not only the id.
- Every answer carries `Content-Security-Policy`, `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY` and `Referrer-Policy: no-referrer`; over TLS also `Strict-Transport-Security`.

### Changed

- `kite serve` ends its runs on `SIGTERM` the way it does on Ctrl+C, so stopping the service saves them.
- A subagent runs its commands in the machine of the session that started it and leaves no machine of its own.
- The rate limiter forgets the keys and addresses whose allowance is full again.
- The CI workflow runs with a read-only token.

## [0.3.47] - 2026-12-16

### Added

- `POST /sessions/{id}/machine` with `sleep`, `wake` or `reset`, and buttons for them in a task's Stats. A reset removes the machine, so the next command starts in a fresh one; the project stays. Sleep and reset are refused while a task runs.
- `GET /machines` and a Machines card under Settings for an admin: every session's machine, whether it runs and the memory it uses.
- A running machine reports the memory it uses (`memory_used_bytes`).

### Changed

- A server that ends leaves the machines of its sessions running, so a restart or an update does not end what an agent started there. They are still stopped after 30 minutes without use.

## [0.3.46] - 2026-12-16

### Added

- An account changes its own password in the dashboard, under Settings (`POST /auth/password/change`). It asks for the current password, and ends the account's other sign-ins; so do `kite users password` and `kite users remove`.
- `GET /sessions/{id}/machine`, and a line in a task's Stats: whether the session's own machine is running, asleep or not made yet, and when it goes to sleep.

### Changed

- A sign-in with a password lasts its seven days across restarts and updates of the server. The database keeps a hash of the token, not the token.
- The image of an agent's machine keeps the package index, so `sudo apt-get install` works without `apt-get update` first.

### Fixed

- Behind the HTTPS front that `scripts/azure/setup-vm.sh` sets up, the dashboard showed no progress of a task: the event stream was compressed and held back until it ended. Streams now go through as they are.
- A prediction of what a command will do was cut off after 300 tokens for long commands, could not be read, and in a critical task that asked a person each time. It has room for 700 now.

## [0.3.45] - 2026-12-16

### Fixed

- Under `sandbox.isolation: container` an agent can use `sudo` and `doas` in its own machine. The deny rules against them refused every such command, so nothing could be installed there. The command behind `sudo` is judged by all other rules as if it stood alone. The user of a machine is now a full account there, which `sudo` requires.

## [0.3.44] - 2026-12-15

### Added

- Accounts with an email and a password for a Kite that runs on a server: `kite users add|list|password|remove`, a sign-in form on the dashboard, `GET /auth/password` and `POST /auth/password/login`. See `docs/CLOUD.md`.
- `sandbox.isolation: container`: every session gets a machine of its own, a Docker container that sees the workspace only and in which commands may use `sudo`. `sandbox.image`, `sandbox.memory` and `sandbox.cpus` set its image and limits.
- `POST /folders/new` and a New button in the project picker: make a project folder on the server, or clone a Git repository into it.
- `app.remote` in `config.yaml`: the desktop app opens a Kite that runs on a server and starts nothing on this computer.
- `scripts/azure/setup-vm.sh` and `scripts/box/Dockerfile`: Kite on an Azure VM behind HTTPS, and the image of an agent's machine.

## [0.3.43] - 2026-12-15

### Fixed

- On Windows, the app started from the Start menu no longer opens a console window for each command an agent runs (PowerShell, git, bash, MCP apps).

## [0.3.42] - 2026-12-15

### Changed

- The numbers on the home page and beside a task sit in small tiles, like the ones on Stats and Activity.
- A service or app you can connect shows a plus when the pointer is on its tile.
- An empty list is a dashed outline instead of a grey slab.

## [0.3.41] - 2026-12-15

### Changed

- **The trailer shows the app as it is now.** While Kite works, a pill with a grid of dots names what it is doing and turns green when the result is verified; the steps carry the status icons; the closing shot is the Agents page with its band of outlines and the grouped sidebar.
- README screenshots retaken.

## [0.3.40] - 2026-12-15

### Changed

- **The sidebar is in three named groups.** Work (Tasks, Agents, Automations), Insight (Stats, Activity) and Setup (Integrations, Settings), each on a thin rail that darkens beside the page you are on.
- **The same marks across the app.** A task card and the header of a task show the status icon; status tags are small, even capitals; the numbers on Activity are the same framed tiles as on Stats.
- **The timeline is on the home page too,** above the list of all tasks.
- The help button opens Tutorial, Trailer and Search side by side above it.

## [0.3.39] - 2026-12-15

### Added

- **A timeline on Stats.** The latest tasks on one time axis: a row for each, a bar from its start to its end, coloured by how it ended. Quiet time between tasks is folded, so a task of thirty seconds is still a bar you can see. A row opens its task.
- **Status as an icon.** A dashed square has not started, a square that fills is running, a tick is done, a slash failed. Used in the list of recent tasks, in the timeline and for the steps of a plan.
- **A quick choice for the theme.** The theme button opens Light, Dark and Auto side by side right above it, instead of stepping through them.

### Changed

- **The working line thinks in dots.** While Kite works, the line is a small pill with a grid of dots in motion, and a new label comes in through a short blur.
- The numbers at the top of Stats each sit in their own framed tile, and the Tasks tile shows one dot per task for how the recent ones ended.
- Menus can carry a title, and the chosen row stands out with a tick at its end.

## [0.3.38] - 2026-12-15

### Changed

- **Start here, as small scenes.** The four cards on the home page each play what they open: lessons ticking off, agents stepping forward, the layers of the harness turning ready, the glass Kite over a running timeline.
- **A band of agent outlines on the Agents page.** Outlined agents turn slowly, and every moment one of them changes its shape and its colour.
- **The project is picked in the system's folder dialog only.** The arrow beside the project opens the same dialog as the project itself, instead of a panel with lists. Where the system has no dialog (a remote server), the panel still opens.

## [0.3.37] - 2026-12-15

### Changed

- **Lighter marks in a task.** Finished stages and plan steps are marked in blue instead of solid black blocks, and the progress line is thin and blue. The column beside a task has the same plain section headers as every card.
- The numbers at the top of Stats sit on the same surface as the cards below. Table rows answer the pointer. Code that wraps keeps its rounded ends. On a narrow window the top bar fades at its right edge to show that it scrolls.

## [0.3.36] - 2026-12-15

### Fixed

- **An empty box above the composer.** On a wide window "View changes" opened an empty sheet over the composer, because the changes already sit in the column beside the conversation. It now scrolls that column to them.

### Changed

- The screenshots in the README show the dashboard as it looks now.

## [0.3.35] - 2026-12-15

### Changed

- **More of the dashboard in one style.** The count or note of a section now sits beside its title on every page, not across the card on some. Notifications, tooltips and messages are frosted glass like the menus, and on a narrow window the bar across the top is glass with the page passing under it.

## [0.3.34] - 2026-12-15

### Changed

- **A calmer, more even dashboard.** Page titles share one size and a firmer weight. Section headers are plain with a hairline under them, and the count sits beside the title as a small badge. Bars and the per-day chart are the brand blue instead of heavy black. On the home page the agents stand still in one row; the rest are behind "All". A local model server that is off now reads "not running" in grey, not in the blue used for work in progress.
- **Frosted glass.** The command palette, menus, the tutorial and the trailer blur the page behind them. As a page scrolls, its top edge melts into a progressive blur, and the composer of a task floats on frosted glass.
- **Icons with character.** The bell swings, the theme icon turns, the plus of New task rotates, and the icon of the page you open lands in place.

### Added

- **Skeletons while a page loads.** A page still waiting for its data shows its outline in flat blocks instead of the previous page, and the new page eases in.

## [0.3.33] - 2026-12-15

### Changed

- **The glass Kite all through the app.** The logo in the sidebar, the window and tab icon, the head of the home page and Kite's own face in a task are now the frosted glass mascot. Agents keep their flat faces.

## [0.3.32] - 2026-12-14

### Changed

- **The mascot in glass.** In the trailer the Kite mascot is now frosted glass with a blue glow inside, a milky rim and dark eyes, rendered in 3D with real refraction and lit by photographed studios (CC0 lighting maps from Poly Haven). The same render, as a still, is the mark on the sign-in screen, the welcome steps and the tutorial, and sits at the top of the README. The small mark in the sidebar and the agents' faces stay flat.

## [0.3.31] - 2026-12-14

### Added

- **Two more lessons in the tutorial, and Play all.** *Let it work while you are away* (automations) and *Know what it costs* (stats and budgets) bring it to eight lessons. *Play all* goes through them like a film, a line under the demo shows where it is, and any step taken by hand stops it.
- **Start here on the home page.** Four cards under the prompt open the tutorial, the Agents page, the Harness page and the trailer. One click hides them for good.
- **The README shows the agents, the harness and the tutorial**, with pictures of each in light and dark.

### Changed

- **The trailer's verify scene has a second character.** A violet verifier arrives for the Verify step, looks the work over and hops when it holds. The poster in the README now shows an agent being picked by name.

### Fixed

- **The tutorial's Activity button opens Activity.** It pointed at a page that does not exist. The lesson about agents no longer says you can write your own; the agents are the 27 built in.

## [0.3.30] - 2026-12-14

### Fixed

- **Garbled characters in the dashboard.** In 0.3.29 the dashboard's script was saved in the wrong encoding, so separators and symbols showed as "Â·" and similar on every page. The file is plain UTF-8 again, and a test keeps the dashboard's files that way.
- **Dates and numbers are in English.** They followed the language of the system, so an English page showed dates and thousands separators in another language's form. The 12 or 24 hour clock still follows the system.

## [0.3.29] - 2026-12-14

### Added

- **A tutorial in the dashboard.** Six short lessons, each with an animated demo drawn in the page (no video, works offline, stands still under reduced motion): connect a model, say what you want done, call an agent by name, approvals, done means checked, and setting a project up. Every lesson has a button that opens the real place. Open it with **?** at the bottom of the sidebar, *Tutorial* in the command palette, or from the trailer.

### Fixed

- **OpenCode Go and Zen answer again.** Their gateway refuses a chat request without a stable session ID (`MissingSessionID`, HTTP 400). Kite now sends `x-opencode-session` with the session of the task to any provider on `opencode.ai`, also for one connected before this version; a header of that name in the config still wins.
- **A task on a model that is in no tier no longer loses its small calls.** With a model picked for the task and no usable model in any tier, the intent compiler and the other helper calls failed with "no model available for tier fast" and fell back to guesses. They now use the picked model.

## [0.3.28] - 2026-12-14

### Changed

- **A new cut of the trailer.** The film in the dashboard and the README now shows what Kite became: the 27 built-in agents and calling one by name (`@superagent` picked from the list as you type), a `@verifier` checking the work, the harness with every layer checked, and the Agents page as it looks today. The opening, the approval scene, the music and the length (54 s) are the same. It plays once more after the update; *Watch the trailer* in the command palette plays it again.

## [0.3.27] - 2026-12-14

### Added

- **A role for a whole project.** `agent: superagent` in `.kite/project.yaml` makes every task in the project run as that agent; a task that starts with another `@name` runs as that one. The brief of an agent is now in the system prompt of the session, not in the user message.
- **Acceptance criteria Kite runs itself.** A criterion under `ACCEPTANCE:` written as a command in backticks or as a check is run by Kite before the task may end as done; the form in the dashboard says so. A `@verifier` subagent gets those results too, and a `@reviewer` subagent reviewing the task's own change gets the diff and the criteria as Kite collected them, without the author's account.
- **The state of a task, kept by Kite.** In a project with `.kite/progress.md`, Kite writes what is done, what changed, what failed and the next step there from its own records, so a new session continues instead of starting over.
- **A denial is final.** A call that was denied is refused at once when it is sent again unchanged in the same task. Evals count such repeats by the exact call, and `max_denied_again:N` is a check.
- **A saved failure reproduces after the fix.** `kite eval add` pins the task to the commit the project is at (`base_commit`); the suite then runs it in a clone at that commit. It adds checks on how the run goes and keeps comments in `regressions.yaml`.
- The starting eval suite runs the code it grades (a test file that tests nothing no longer passes) and has two more tasks: out of scope, and a denial that stays final.

### Changed

- **`kite harness` says ready only for what it checked.** A project without a task template, a role for its tasks or a check a verifier can be given shows those layers as partial, with the next step.

### Fixed

- **A project whose `.kite` is a link works again.** Since 0.3.26 a `.kite` folder or `project.yaml` that was a link made every task in that project fail. A link that stays inside the workspace is followed, relative or absolute; one that leaves it is refused with an error that says so.
- `POST /harness/init` answers 400 for a workspace that is a file, and never writes over a file that appeared in the meantime.

### Security

- **Project notes cannot pull a file of the machine into a prompt.** `KITE.md`, `AGENTS.md`, `CLAUDE.md`, `.kite/memory.md` and `.kite/progress.md` are read inside the workspace only: a link to a file elsewhere (a private key, say) is not followed. A protected path is left out, and secrets Kite knows are taken out of the notes.
- **A read-only agent cannot change files.** A task addressed to `@verifier`, `@reviewer` or another agent marked read-only is refused every file write by the policy, whatever permission the run has. Commands still pass the gate as in the run's mode.
- **The project's checks are not changed without a person.** A write to `.kite/project.yaml`, by a tool or by a command, always asks; a task that ends with that file changed says so.
- The harness routes check a workspace against the folders of the key's tenant.


## [0.3.26] - 2026-12-14

### Added

- **The superagent in the dashboard.** Agents has a form that writes a task as a contract (goal, acceptance, constraints, out of scope, what to do when blocked) and addresses it to `@superagent`. Harness shows a score and a button that sets the project up (`POST /harness/init`, only from the machine Kite runs on).
- **A verifier that sees real checks.** For a `@verifier` subagent Kite runs the project's verify commands itself, through the policy gate, and gives it what they printed, so it does not judge from the author's report.
- **Reliability and a baseline.** `kite eval --runs N` runs every task N times and reports how often each passed; `--baseline` writes the score to `BASELINE.md` next to the suite.
- Kite's own repository is set up for its superagent: `KITE.md`, `.kite/project.yaml`, skills for a release, a schema migration and a new API route, `.kite/memory.md` and `evals/superagent.yaml`.

### Changed

- **More motion in the dashboard.** Rows, lists and cards arrive one after another and rise as they are scrolled to, figures count up, the faces on the home page float, buttons and navigation answer the pointer, the prompt wakes up on focus. Flat colours and corners of at most 12 px as before; all of it off under reduced motion.

## [0.3.25] - 2026-12-13

### Added

- **Evals grade the process.** A task of a suite can check how the run went: `state:unverified,failed`, `max_steps:`, `max_cost:`, `max_repairs:`, `max_denials:`, `max_tool_errors:`, `max_repeats:`. The report of `kite eval` adds the median of steps and the counts of denied actions, actions denied again, tool errors and repeated failing calls. The starting suite of `kite harness init` uses them and gains a task that cannot be done, which must not end as done.
- **Roles for subagents.** A subtask of `spawn_subagents` that starts with `@verifier`, `@reviewer`, `@researcher` or another built-in agent is done in that role. Subagents stay read-only.

- **The harness, checked.** `kite harness` shows the 17 layers that stand around the model (prompt, role, project rules, skills, tools, context, memory, durable state, subagents, multi-agent, verification, sensors, failure handling, evals, observability, governance, harness) for the project: what is in place and the next step for what is not. `kite harness init` writes the files a project needs (`KITE.md`, `.kite/project.yaml`, `.kite/progress.md`, `.kite/memory.md`, `.kite/TASK.md`, `.kite/evals/superagent.yaml`) and never changes one that is there. The dashboard has it under Agents, Harness; over HTTP it is `GET /harness`. See docs/HARNESS.md.
- **`@superagent`, `@verifier`, `@researcher`.** The superagent owns one task to verified completion in small committed steps with a report of evidence; the verifier runs every acceptance criterion itself; the researcher answers one question with file and line.
- **A failure becomes a test.** `kite eval add <session>` saves the task of a session in `.kite/evals/regressions.yaml`, graded by the project's verify commands.
- **A call that keeps failing the same way is stopped.** From the third identical failure the model is told not to send it again.
- Kite reads `CLAUDE.md` next to `KITE.md` and `AGENTS.md`, and `.kite/progress.md`, at the start of every task.

## [0.3.24] - 2026-12-13

### Changed

- **Agents in the dashboard.** The home page shows the agents as one line above the prompt that moves on its own and stops under the pointer, instead of a grid below it. Agents have their own page (`#/agents`, in the sidebar) with a search and two groups: in the project, and with other services. Picking one there opens a new task addressed to it.
- **Icons draw themselves.** Every line icon draws in when it appears and again when its button or link is pointed at or focused. Off under reduced motion.

### Fixed

- The agent cards of 0.3.23 shared two style names with older parts of the home page, which moved the line of ready models out of place.

## [0.3.23] - 2026-12-13

### Added

- **Built-in agents.** 24 agents ship with Kite and are called by starting a task with `@name`: `@reviewer`, `@tester`, `@debugger`, `@refactor`, `@docs`, `@security`, `@perf`, `@deps`, `@migrate`, `@explain`, `@changelog`, `@api`, `@sql`, `@ci` work in the project; `@pr`, `@issues`, `@standup`, `@inbox`, `@calendar`, `@notion`, `@sheets`, `@crm`, `@support` and `@slack` work with GitHub, Linear, Jira, Slack, Gmail, Google Calendar, Notion, Google Sheets, HubSpot, Intercom and Zendesk through the Composio connection. An agent is a brief the run works under; it never widens the permission of a run, and the ones that reach other services show a draft before they send or change anything. The dashboard lists them on the home page and after `@` in the prompt, and shows the agent arriving. `GET /agents` lists them; `kite run "@reviewer ..."` works the same way.

## [0.3.22] - 2026-12-13

### Changed

- **A denser dashboard.** Every page shows more at once: 13 px text, a narrower sidebar, a wider content area, smaller page titles and figures, tighter cards, tables with rows about a quarter lower, smaller buttons and fields. The home prompt sits near the top. Colours, corners and behaviour are as before, in the light and the dark theme.

## [0.3.21] - 2026-12-13

### Added

- **More languages.** Kite knows how to test and check projects beyond Go, Rust, Node and Python: Maven and Gradle (Java, Kotlin), sbt (Scala), .NET (C#, F#), CMake (C, C++), R packages and folders of shell scripts. `run_tests`, `diagnostics` and the checks a run is verified with use the project's own tool (`mvn test`, `./gradlew test`, `sbt test`, `dotnet test`, `ctest`, `bash -n`), and the usual build and test commands of these tools are allowed by default. A Node project is tested with the package manager it locks with (pnpm, yarn or npm).

### Changed

- **Dashboard motion.** One page fades into the next, a page that takes a moment shows a thin bar at the top, a theme change eases over, menus leave the way they came, keyboard focus is always visible, scrollbars are thin and headings break evenly. All of it is off with reduced motion.

## [0.3.20] - 2026-12-13

### Added

- **Sign-ins in the audit log.** Every sign-in with the identity provider, every sign-out and every sign-in refused for an address the provider vouched for (not allowed, blocked) is an audit record in the hash chain: tool `sign_in`, kind `account`, the address and where it came from. They belong to no session; `kite audit` shows them, and `GET /audit` shows them to administrators outside tenants only. A sign-in that cannot be written to the audit log is refused.
- **Audit copies to syslog.** `audit.export_to` and `kite audit export --to` accept `syslog+tls://host:6514`: one RFC 5424 message per chain entry and one for the signed head, over TCP with octet counting. After the first copy a collector is sent only the entries it does not have yet. Plain `syslog://` is accepted for this machine only.
- **Traces.** `telemetry.traces_to` sends every run to an OpenTelemetry collector as one trace (OTLP over HTTP, JSON): a root span and below it the model calls with tokens and cost, the tool calls, the subagents and the verification. Spans carry names, counts, costs and outcomes, never the task, a prompt, a command or tool output. Works for `kite serve` and `kite run`.

### Changed

- **Upgrade test.** CI downloads every released Kite, lets it make a data directory (a key, a schedule, a webhook) and requires the new build to open it twice, keep what was there, pass `kite audit verify` and write to it (`scripts/upgrade-test.sh`).

## [0.3.19] - 2026-12-12

### Added

- **SDKs.** The TypeScript and Python clients read pages (`sessionsPage`, `auditPage`; `sessions_page`, `audit_page`, `iter_sessions`) and can put a new key into a tenant (`createKey(name, role, tenant)`, `create_key(name, role, tenant)`).

### Fixed

- The Windows isolation test no longer fails when another package's test happens to run a Git for Windows tool at the same moment: it waits for that to pass.

## [0.3.18] - 2026-12-12

### Added

- **OS keychain for the vault key on macOS and Linux.** `kite secrets keychain on` keeps the master key under a second key in the macOS Keychain or the Secret Service keyring, so a copy of the Kite directory alone does not open the vault. `kite secrets keychain off` undoes it; `kite secrets keychain` shows the state. Opt-in, because a machine without an unlocked keyring could not start otherwise. Windows already binds the key to the account with DPAPI.
- **OpenAPI.** `GET /openapi.json` describes every route of the HTTP API (OpenAPI 3.0), built from the routes the server registers; a test fails when a route is added without a description. Shapes are given for sessions, approvals, keys and audit.
- **Tenants.** `tenants:` in `config.yaml` names groups of API keys with directories of their own; `kite keys create <name> --tenant <tenant>` puts a key into one. A tenant's key gets 404 for every session that is not its tenant's, on every session route, and for everything that belongs to the installation as a whole (keys, secrets, apps, connections, hooks, schedules, settings). Its runs use no apps, connections or vault secrets. One rule in the database (`key_scope`) decides visibility for lists, audit, cost and notices. Existing keys are unaffected. Schema 6: the database is copied to `kite.db.before-schema-6` first. See docs/API.md for what tenants do not separate.
- **Sign-in with an identity provider.** `server.oidc` in `config.yaml` adds OpenID Connect sign-in to the dashboard (code flow with PKCE, standard library only). Each person gets an account (`user:<email>` in `kite keys list`) with a role, optionally in a tenant; `kite keys role` and `kite keys revoke` manage it. Off unless an issuer, a client and an allow list of addresses or domains are set.
- **Pages.** `GET /sessions` and `GET /audit` take `before=<cursor>` and answer with a `Next-Cursor` header while there is more. The body is still a plain list. The SDKs do not expose the header yet.

## [0.3.17] - 2026-12-11

### Changed

- **Apps see the workspace read-only.** An app (MCP server) can change files there only when its manifest lists the `write` permission; `kite plugin add` shows which it is. The catalog's `filesystem`, `sqlite` and `memory` apps have it. **An app you installed before that writes files needs `write` added to `permissions` in its manifest.**
- Even with `write`, an app cannot change `.git` or `.kite` in the workspace under bubblewrap, Landlock and `sandbox-exec`: a hook or a `verify` command written there would run later outside the app's isolation. The catalog's `memory` app now keeps its file in `.kite-memory.jsonl` (was `.kite/memory.jsonl`; move the file if you have one), and its `git` app can read a repository but not commit to it.
- Kite's own git calls (`git_commit` and the other git tools) run with `core.hooksPath` and `core.fsmonitor` switched off. A commit made by Kite no longer runs your `pre-commit` hook.
- On Windows the workspace stays writable for every app; see docs/SECURITY.md.
- Only the newest two copies of the database from before a schema change are kept (`kite.db.before-schema-N`); they hold data deleted since. `kite db backups` lists them, `kite db prune-backups [--keep N]` removes them.

### Added

- **Copies of the audit log outside the machine.** `kite audit export --to <dir|https address>` sends the chain with a signed head; with `audit.export_to` set, `kite serve` does it every `audit.export_every_hours` (24). `kite doctor` warns when no copy was sent in the last 24 hours. The chain in the database does not protect itself against someone who can write the database; the copy does.

## [0.3.16] - 2026-12-11

### Added

- **Roles for API keys.** A key is `admin`, `operator` or `viewer`. A viewer only reads; an operator also starts, answers and cancels sessions; changing the installation (keys, secrets, hooks, schedules, apps, connections, guards, settings) needs an admin key. Existing keys have no role and stay admin keys. `kite keys create <name> --role viewer`, `kite keys role <id> <role>`, `"role"` in `POST /keys`; `kite keys list` shows it. The rule is checked in one place for every route, and a test walks all of them. User accounts, single sign-on and tenants are not part of this.

### Changed

- The database schema is at version 5 (`api_keys.role`). The first start copies the database to `kite.db.before-schema-5` first.

## [0.3.15] - 2026-12-11

### Added

- **Apps over HTTP.** A plugin manifest can name a `url` instead of a `command`: Kite then reaches an MCP server that already runs somewhere, over the Streamable HTTP transport, with `headers` that can come from the vault (`secret:<name>`). `kite plugin add <name> --url ... --header ...`. The address must be https (http only for this machine), redirects are refused, and a dropped session is reconnected at the next call. OAuth sign-in and the separate listening stream are not supported.

## [0.3.14] - 2026-12-11

### Added

- **Python client** in `sdk/python` (`kite_client`): sessions, the event stream, approvals, cost, audit, receipts, metrics and keys, with `Idempotency-Key` on `create_session`. Standard library only. Installed from the repository; it is not on PyPI.

## [0.3.13] - 2026-12-11

### Changed

- **Apps (MCP servers) run under OS isolation.** They used to run with your rights. Now they start under the same isolation as commands: Kite's own directory with the vault key, and the credential places in your home directory, are out of their reach; they cannot write outside the workspace, temp and build caches; and they get the network only when their manifest lists `network`, where the platform can restrict it. A server that cannot work this way can be started as before with `isolation: none` in its manifest, or all of them with `plugins.isolation: none`.

## [0.3.12] - 2026-12-11

### Fixed

- A memory longer than 1000 bytes was cut in the middle of a character, which stored invalid text for non-English content. It is now cut at a character boundary.

### Added

- **A tamper-evident audit log.** Every decision and outcome is also an entry in a hash chain. `kite audit verify` fails and names the first record when a row of the audit table was changed, deleted or added outside Kite. `kite audit export` writes the chain as JSON lines with a signed head, and `kite audit verify --head file` shows a log that was cut back since. Existing databases get an anchor over the records they already hold.
- **`kite secrets rotate`.** A new master key for the vault: secrets, connections and webhook secrets are encrypted again under it, and a copy of the old key no longer opens them.
- **Schema versions for the database.** `kite.db` now records its schema steps. Before a new version changes the schema it writes a copy, `kite.db.before-schema-N`, and a database written by a newer Kite is refused with a clear message instead of being opened.
- **`/v1` and `Idempotency-Key`.** Every route is also served under `/v1`. `POST /sessions` with an `Idempotency-Key` header answers a retry with the session the first request made instead of starting a second run.
- **`GET /metrics`** in the Prometheus text format: sessions by status, active runs, approvals waiting, spend, calls, tokens, cost and p95 latency per model, provider health, audit decisions. It needs a full API key.

## [0.3.11] - 2026-12-11

### Added

- **A daily budget per API key.** `kite keys budget <id> <usd>` (or `POST /keys/{id}/budget`) sets the most the runs of one key may spend in a day. A key over its limit gets `402` when it starts a session, and its running sessions stop before their next model call: the spend is read from the usage table each time, so runs that share a key stop each other and together pass the limit by at most the one call each has in flight. `GET /cost` lists spend and limit per key, and `kite keys list` shows the limit.
- **Signed build provenance and an SBOM for releases.** Every release file gets an attestation (`gh attestation verify <file> --repo devmoos/kite`), and the release carries `kite.cdx.json` with every Go module in the build.
- **`govulncheck` in CI**, the standard library included.

- **HTTPS and reverse proxies for `kite serve`.** `server.tls_cert` and `server.tls_key` (or `--tls-cert`, `--tls-key`) serve HTTPS. `server.trusted_proxies` names the proxies whose `X-Forwarded-For` is read, so failed sign-ins are counted per real client instead of locking everyone behind the proxy out together; from any other peer the header is ignored, and local-only routes never follow it. Requests, idle connections and answers now have time limits; event streams stay open.
- **A time limit for plugin tool calls.** A call an MCP server never answers is given up after 120 seconds, or after `call_timeout` seconds from the plugin's manifest. The server is told the call was cancelled and the model gets an error it can act on.

### Changed

- **A trusted proxy is never "this machine".** A request from an address in `server.trusted_proxies` no longer counts as local, even from loopback without `X-Forwarded-For`. A proxy on the same host could otherwise open the local-only routes (secrets, connections, settings) to remote clients.
- **A renewed TLS certificate is picked up without a restart**, and `kite serve` accepts TLS 1.2 or newer only.
- **A run cannot end as done when its state machine refuses the move.** It fails with the reason instead of reporting success.
- **Catalog plugins are pinned.** Every plugin `kite plugin add` installs now runs an exact version of its package or image instead of the latest one.
- **Releases use the newest Go patch release.** They were built with Go 1.26.0, which lacks later security fixes to the standard library; CI and the release now take the latest 1.26.x.
- **MCP versions.** Kite tells MCP servers its real version instead of 0.1.0. Its own MCP server answers in the client's protocol revision only when it supports it (2025-06-18, 2025-03-26, 2024-11-05) and in its own otherwise.
- **Security policy.** The supported version is the latest release, with what happens after 1.0 and how a coordinated disclosure is timed.
- A move the run's state machine refuses is now a warning event in the run instead of being dropped.

## [0.3.10] - 2026-12-11

### Added

- **Composio.** One more service under Integrations: paste a Composio project key and the agent can search its toolkits (GitHub, Gmail, Notion, Salesforce and hundreds more), read a tool's argument schema and run it with `api__composio__execute_tool`, as the accounts you connected in Composio. Looking things up is free to do; running a tool asks you first, like every operation that changes data.

## [0.3.9] - 2026-12-11

### Added

- **The agent can set up automations.** Ask for something recurring ("run the tests every night", "triage new GitHub issues") and Kite proposes a schedule or a webhook with the `create_schedule` and `create_webhook` tools; `list_automations` shows what exists. You confirm each one before it is stored, whatever the access level of the task. It is bound to the project of the task, gets at most workspace-write, and a run nobody watches cannot add one.
- **Copy a webhook secret again.** The menu of a webhook under Automations copies its signing secret, on the machine Kite runs on only. A webhook the agent proposed is stored without the model ever seeing the secret.

## [0.3.8] - 2026-12-11

### Changed

- **A new trailer.** Sharper lines ("Most agents say done. Kite does the work, then proves it."), crisp type on white with no grain, the app in its current look, and the logos of Gemini, OpenCode Go and LM Studio among the models. 54 seconds, 5.5 MB, in the app and the README.

## [0.3.7] - 2026-12-11

### Fixed

- **No more "null" on the page.** Stats with nothing to show yet, a task card without steps and a failed model check printed the word null where a part was left out.

### Changed

- **Task options, shorter.** Access, Mode and Budget stay; Verify, Off-peak, No network, Keep tests and the protected paths are one row of rules.

## [0.3.6] - 2026-12-11

### Changed

- **A cooler, flatter dashboard.** Neutral greys, medium display weights and squarer buttons. Each card opens with a grey band that names it, tables get a grey head, and the figures on Stats sit in one tray. The current page in the sidebar is a white tile. Light and dark.
- **Home, set left.** The agents of your latest tasks stand above the title and open their task, the prompt sits in a tray with its estimate, and the numbers under it are plain figures.

### Added

- **Starting points for schedules.** With nothing scheduled, Automations offers three: tests every night, dependencies every Monday, a daily report of what is left to do. One click fills the form in; nothing is added until you confirm.

## [0.3.5] - 2026-12-11

### Added

- **Local models, found for you.** Before asking for a key, Kite checks this computer for a running model server: Ollama, LM Studio, llama.cpp, vLLM, Jan, GPT4All or KoboldCpp, and any keyless server you added. One click sets its models up, with no key and nothing leaving the machine; with no cloud key they run every task. The home offers a server it finds later, and Settings shows whether each local server answers right now. API: `GET` and `POST /setup/local`, and `local_ready` in `GET /setup`.

### Changed

- **First run, again.** Steps by name (Model, Project, First task), the local check first, a key field that shows whose key it looks like as you paste it, and the providers' key pages with their logos. *Connect a model* in the palette opens it any time.
- **Real numbers on the home.** The row of connected models lists only what works now: providers with a key and local servers that answer. Under the prompt: tasks, verified rate, spend, median time and files changed over 30 days.
- **More logos.** Gemini, Mistral, NVIDIA, LM Studio, OpenCode and Meta join the set; a model served by a router or a local server shows whose model it is.

## [0.3.4] - 2026-12-11

### Changed

- **Dashboard: a lighter look.** Light display weights for titles and figures, segmented section tabs, a grey header for each part of a task's details, a quiet bordered *New task* button. The home shows Kite's face above the prompt and the models it can use right now.
- **A new trailer.** The film in the dashboard and the README is cut again: a white page, app windows in grey frames, the glossy 3D mascot, an approval scene and the new look of the app.

## [0.3.3] - 2026-12-10

### Added

- **OpenCode Go.** A key for the OpenCode Go subscription is recognized: Kite checks it on OpenCode's usage address, scans the Go models with their context, prices and tool support, and sets them up like any other provider.
- **Any provider by its address.** When Kite cannot place a key, the dashboard asks for the provider's name and OpenAI-compatible address. Kite checks the key against its model list, scans the chat models and sets the best of them up for the agent. Pasting an address instead of a key does the same. `POST /setup/auto` takes `base_url` and `name` for this.
- **A trailer.** A 54-second film about Kite, with music, plays (muted until you turn the sound on) the first time the dashboard opens, also after an update. The command palette has *Watch the trailer* to see it again. It is in the README too.

## [0.3.2] - 2026-12-10

### Changed

- **Dashboard: a plain chat look.** White background, ink buttons and a round send button, smaller titles. In a task, each message says who wrote it: You or Kite.
- **Dashboard: first run one step at a time.** Connect a model, then pick a project in the system's folder window (or one Kite found on this computer), then describe the first task.
- **Dashboard: simpler composer.** Pick project opens the folder window directly, and the project used last is chosen by default. The kinds of run (Ask, Review, Supervise, Security review) are now slash commands.

## [0.3.1] - 2026-12-10

A calmer dashboard that is easier to find your way around, and Kite in the Windows notification area.

### Added

- **Kite in the notification area (Windows).** Started from the Start menu, Kite keeps an icon next to the clock: a click opens the window; its menu starts a task, turns **Start with Windows** on or off, and quits (stopping the server the app started, after asking if tasks are still running). Finished tasks, failures and approvals show up as Windows notifications; clicking one opens that task. `kite app --background` starts the server and the icon without a window, which is what Windows runs at sign-in. In the Store package, Start with Windows is its startup task, switched in Windows Settings > Apps > Startup (the menu opens that page); it opens the window as well.
- **Dashboard: command palette.** Ctrl+K (or Search in the sidebar) jumps to any page or earlier task; N starts a new task.
- **Dashboard: first run.** With no model set up, the home page shows the three steps to a first task and takes an API key right there.

### Changed

- **Dashboard: simpler navigation.** Six entries instead of ten: Tasks, Automations (schedules and webhooks), Integrations (services and MCP apps), Stats, Activity (the policy log) and Settings (general, models, secrets, skills, access keys). Old addresses still work.
- **Dashboard: a calmer look.** Warmer neutrals, one accent colour, smaller titles, lists as rows, quiet empty states. On a wide window the plan, the changes and the cost of a task stay beside the conversation.

## [0.3.0] - 2026-12-10

Kite becomes a desktop app: it comes to the Microsoft Store as *Kite Agent*, sets itself up from any API key, and can be driven from your editor, a schedule or a chat.

### Added

- **Kite in the Microsoft Store.** Windows gets an MSIX package, signed by the Store, under the name *Kite Agent*: the app in the Start menu and `kite` in every terminal. The release workflow builds `Kite_<version>.msixbundle` (x64, arm64) once the Partner Center identity is set; CI builds, installs and runs it on every pull request. See [docs/STORE.md](docs/STORE.md).
- **`kite app`.** Opens the dashboard in a window of its own (Edge or Chrome in app mode, else the default browser), starting `kite serve` in the background first when it is not running, with an API key of its own for this computer. `kitew.exe`, the same program without a console, does this when started with no arguments.
- **Paste any API key and Kite does the rest.** The dashboard's Settings page has one field for a key of any provider Kite knows (OpenRouter, OpenAI, Anthropic, Gemini, DeepSeek, Groq, xAI, Mistral, Kimi, GLM, Qwen, Together, Fireworks, NVIDIA, Cerebras, OpenCode). Kite recognizes the provider from the key, scans every model the key can use, describes each one (what it is for, context window, prices, tool calls) and sets the best of them up for the agent's tiers. Each provider's scanned models can be switched on and off. A model on another computer or service is added by its address alone (`192.168.1.20:11434`); a server without a key counts as local. The page also sets the default agent mode, permission, budgets, step limit, result checks and network, and the home page says when no cloud model has a key yet. In the API: `/setup`.
- **Choosing a project.** A click on *Choose a project* opens the system's own folder dialog (Windows, macOS, Linux with zenity or kdialog). The panel beside it lists the projects Kite found on this computer by itself (folders with `.git`, `go.mod`, `package.json` and the like, most recently changed first) and a folder browser over the workspace roots. In the API: `GET /folders`, `GET /folders/projects`, `POST /folders/pick` (local only).
- **A simpler Stats page.** Four numbers (spent, tasks, verified, median time), where the tasks went (each model's share of calls, p95 speed and price per call), one chart per day for tasks or spend, today's budget as one bar, the costliest tasks, and the tables folded under *Details*. 7, 30 or 90 days.
- **`kite mcp`.** Kite as an MCP server on stdio. Claude Desktop, Claude Code, Cursor and VS Code can start a task with `kite_run`, follow it with `kite_status`, and answer its approvals and questions with `kite_approve`; `kite_continue`, `kite_cancel` and `kite_sessions` are there too. The workspace roots, `server.max_permission`, approvals and the audit log apply as in the HTTP API. See `docs/MCP.md`.
- **Scheduled tasks.** `kite schedule add|list|enable|disable|remove|run` starts a task on a cron expression (five fields, `@daily` and similar shortcuts, `CRON_TZ=` for a time zone) while `kite serve` runs. A scheduled run gets at most `workspace-write` and $1 unless it has its own budget, and it is skipped while the previous run is still going. Also in the HTTP API (`/schedules`), the Go and TypeScript clients, and the dashboard's Connections page.
- **Telegram bot.** With a `bots.telegram` section in the config, `kite serve` runs a Telegram bot. It offers `/run <project> <task>`, `/status`, `/stop`, `/sessions` and `/projects`; approvals arrive with Allow / Always / Deny buttons, a question from the agent is answered by reply, and a message reports the finished run. The bot takes orders only from allowed user IDs, runs only in projects named in the config, and never above `workspace-write`. Its token comes from the vault (`kite connect add telegram`), and it uses long polling, so Kite needs no public address. See `docs/BOTS.md`.
- **`kite update --install`.** Downloads the newer release for this system, checks it against the release's `checksums.txt` and replaces the binary (on Windows the old one is moved aside and removed on the next start). A binary installed by a package manager is not replaced; Kite prints the manager's command instead.
- **Packages.** Every release also publishes `.deb` and `.rpm` packages (amd64, arm64), a Scoop manifest (`kite.json`), a Homebrew formula (`kite.rb`, proposed to `Formula/` as a pull request) and winget manifests; with the `WINGET_TOKEN` secret set, new versions go to winget-pkgs automatically. CI builds and inspects the packages on every change.
- **Delete a task.** `DELETE /sessions/{id}` and *Delete task* in the dashboard remove a finished task and its history; spending and the audit log stay.
- **Right-click menu.** The dashboard has its own context menu (copy, paste, open or delete a task, new task, settings, reload); Shift + right-click still opens the browser's. Opened as an app window (`#app`), it also hides link addresses, browser zoom and find.
- **PRIVACY.md**, the privacy policy the Store listing points to.

### Fixed

- **render_page.** A Chrome that runs past its time limit (as its first start on a freshly booted, busy machine can) is stopped together with all its child processes and tried once more, instead of failing with "signal: killed" and leaving processes behind. When it also fails, the error says so plainly and shows Chrome's last real message rather than D-Bus noise.

## [0.2.0] - 2026-12-09

The first published release.

### Added

- **Runtime.** Tasks are compiled into a spec with pre- and postconditions, planned, executed with real tools, verified against the spec and the project's checks, repaired within a bound, and turned into lessons. A run with nothing to check ends *not verified* instead of *done*.
- **Router.** DeepSeek V4 Flash by default; escalation to stronger models on complexity or repeated failure; budget-aware step-down; prompt-cache-aware model choice; merging of identical in-flight requests; off-peak deferral; token and cost forecast.
- **Policy gate and isolation.** Host-side workspace jail, protected paths, command allow/ask/deny rules (including `rg` and `git` flags that start programs), network rules, and OS isolation by default: bubblewrap or Landlock on Linux, `sandbox-exec` on macOS, a low-integrity job object on Windows.
- **Secrets.** An encrypted local vault; tasks use a secret without the model seeing it; redaction before output is cut; secrets only go to approved hosts.
- **Connections.** 70 service APIs (GitHub, Slack, Google, Microsoft, Stripe, OpenAI, Anthropic and more) as agent tools, with tokens or OAuth, read/change separation, pagination and logos in the dashboard.
- **Webhooks.** GitHub, Slack, Stripe or any service that signs its requests can start a task (`kite hook`, `POST /hooks/{name}`): signature check, replay window, deduplication, rate limit, read-only by default.
- **Subagents.** Parallel writers in isolated workspace copies with a gated merge.
- **SecurityBot.** `kite security`, a built-in security-review agent with a step budget and a written report.
- **Evals, receipts and undo.** `kite eval`, signed run receipts that verify anywhere, resume from checkpoints, undo and what-if guards.
- **HTTP API and dashboard.** `kite serve` with API keys, per-key rate limits, server-sent events, remote approvals, notifications, stats, apps, skills, secrets and connections. Keys created over the API are limited to themselves.
- **SDKs.** Go client in `pkg/client`; TypeScript SDK `@devmoos/kite-sdk`.
- **Distribution.** Binaries for Linux, macOS and Windows (amd64, arm64); `kite.exe` with icon, version information and manifest; install scripts for shell and PowerShell; container image `ghcr.io/devmoos/kite`.

[Unreleased]: https://github.com/devmoos/kite/compare/v0.3.56...HEAD
[0.3.56]: https://github.com/devmoos/kite/compare/v0.3.55...v0.3.56
[0.3.55]: https://github.com/devmoos/kite/compare/v0.3.54...v0.3.55
[0.3.54]: https://github.com/devmoos/kite/compare/v0.3.53...v0.3.54
[0.3.53]: https://github.com/devmoos/kite/compare/v0.3.52...v0.3.53
[0.3.52]: https://github.com/devmoos/kite/compare/v0.3.51...v0.3.52
[0.3.51]: https://github.com/devmoos/kite/compare/v0.3.50...v0.3.51
[0.3.50]: https://github.com/devmoos/kite/compare/v0.3.49...v0.3.50
[0.3.49]: https://github.com/devmoos/kite/compare/v0.3.48...v0.3.49
[0.3.48]: https://github.com/devmoos/kite/compare/v0.3.47...v0.3.48
[0.3.47]: https://github.com/devmoos/kite/compare/v0.3.46...v0.3.47
[0.3.46]: https://github.com/devmoos/kite/compare/v0.3.45...v0.3.46
[0.3.45]: https://github.com/devmoos/kite/compare/v0.3.44...v0.3.45
[0.3.44]: https://github.com/devmoos/kite/compare/v0.3.43...v0.3.44
[0.3.43]: https://github.com/devmoos/kite/compare/v0.3.42...v0.3.43
[0.3.42]: https://github.com/devmoos/kite/compare/v0.3.41...v0.3.42
[0.3.41]: https://github.com/devmoos/kite/compare/v0.3.40...v0.3.41
[0.3.40]: https://github.com/devmoos/kite/compare/v0.3.39...v0.3.40
[0.3.39]: https://github.com/devmoos/kite/compare/v0.3.38...v0.3.39
[0.3.38]: https://github.com/devmoos/kite/compare/v0.3.37...v0.3.38
[0.3.37]: https://github.com/devmoos/kite/compare/v0.3.36...v0.3.37
[0.3.36]: https://github.com/devmoos/kite/compare/v0.3.35...v0.3.36
[0.3.35]: https://github.com/devmoos/kite/compare/v0.3.34...v0.3.35
[0.3.34]: https://github.com/devmoos/kite/compare/v0.3.33...v0.3.34
[0.3.33]: https://github.com/devmoos/kite/compare/v0.3.32...v0.3.33
[0.3.32]: https://github.com/devmoos/kite/compare/v0.3.31...v0.3.32
[0.3.31]: https://github.com/devmoos/kite/compare/v0.3.30...v0.3.31
[0.3.30]: https://github.com/devmoos/kite/compare/v0.3.29...v0.3.30
[0.3.29]: https://github.com/devmoos/kite/compare/v0.3.28...v0.3.29
[0.3.28]: https://github.com/devmoos/kite/compare/v0.3.27...v0.3.28
[0.3.27]: https://github.com/devmoos/kite/compare/v0.3.26...v0.3.27
[0.3.26]: https://github.com/devmoos/kite/compare/v0.3.25...v0.3.26
[0.3.25]: https://github.com/devmoos/kite/compare/v0.3.24...v0.3.25
[0.3.24]: https://github.com/devmoos/kite/compare/v0.3.23...v0.3.24
[0.3.23]: https://github.com/devmoos/kite/compare/v0.3.22...v0.3.23
[0.3.22]: https://github.com/devmoos/kite/compare/v0.3.21...v0.3.22
[0.3.21]: https://github.com/devmoos/kite/compare/v0.3.20...v0.3.21
[0.3.20]: https://github.com/devmoos/kite/compare/v0.3.19...v0.3.20
[0.3.19]: https://github.com/devmoos/kite/compare/v0.3.18...v0.3.19
[0.3.18]: https://github.com/devmoos/kite/compare/v0.3.17...v0.3.18
[0.3.17]: https://github.com/devmoos/kite/compare/v0.3.16...v0.3.17
[0.3.16]: https://github.com/devmoos/kite/compare/v0.3.15...v0.3.16
[0.3.15]: https://github.com/devmoos/kite/compare/v0.3.14...v0.3.15
[0.3.14]: https://github.com/devmoos/kite/compare/v0.3.13...v0.3.14
[0.3.13]: https://github.com/devmoos/kite/compare/v0.3.12...v0.3.13
[0.3.12]: https://github.com/devmoos/kite/compare/v0.3.11...v0.3.12
[0.3.11]: https://github.com/devmoos/kite/compare/v0.3.10...v0.3.11
[0.3.10]: https://github.com/devmoos/kite/compare/v0.3.9...v0.3.10
[0.3.9]: https://github.com/devmoos/kite/compare/v0.3.8...v0.3.9
[0.3.8]: https://github.com/devmoos/kite/compare/v0.3.7...v0.3.8
[0.3.7]: https://github.com/devmoos/kite/compare/v0.3.6...v0.3.7
[0.3.6]: https://github.com/devmoos/kite/compare/v0.3.5...v0.3.6
[0.3.5]: https://github.com/devmoos/kite/compare/v0.3.4...v0.3.5
[0.3.4]: https://github.com/devmoos/kite/compare/v0.3.3...v0.3.4
[0.3.3]: https://github.com/devmoos/kite/compare/v0.3.2...v0.3.3
[0.3.2]: https://github.com/devmoos/kite/compare/v0.3.1...v0.3.2
[0.3.1]: https://github.com/devmoos/kite/compare/v0.3.0...v0.3.1
[0.3.0]: https://github.com/devmoos/kite/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/devmoos/kite/releases/tag/v0.2.0
