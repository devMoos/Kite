# SecurityBot

A portable security-review agent, built into Kite. It is built to do the one thing most AI security reviews fail at: **separate what is proven from what merely sounds alarming.** It maps trust boundaries first, proves findings by execution where possible, then attacks its own conclusions before writing them down.

The prompt itself is one file, [`internal/skills/builtin/securitybot/SKILL.md`](../internal/skills/builtin/securitybot/SKILL.md), compiled into the binary. `kite skills show securitybot` prints it. It works outside Kite too: paste it as a system prompt, use it as a subagent definition, or hand it to any coding agent that can read files and run commands.

## In Kite

**From the terminal.**

```
kite security                         # AUDIT of the current directory
kite security ./api --mode triage     # the top risks, fast
kite security --mode diff --diff main..HEAD
kite security --mode threat-model --focus "the upload path" --out docs/threat-model.md
```

| Flag | Meaning |
|---|---|
| `--mode` | `triage`, `audit` (default), `diff` or `threat-model` |
| `--diff <range>` | the git range under review; required with `--mode diff` |
| `--out <file>` | where the report goes, inside the project (default `SECURITY-REVIEW.md`) |
| `--focus "<text>"` | what to look at first |
| `--deep` | audit mode: four lens passes at once, then a refutation pass, then the report (see below) |
| `--route <mode>` | the router mode (`--mode` in `kite run`): `auto`, `fast`, `smart`, `max`, `cheap`, `local` |
| `--model`, `--budget`, `--yes`, `--json`, `-v` | as in `kite run` |

What the command sets up, so the prompt's own rules are enforced and not only asked for:

- The prompt is the session's standing instructions.
- Permission is `ask`: the bot may run proofs, and each command and the report itself wait for your approval. Without a terminal (and without `--yes`) nothing that needs approval runs, so the report cannot be written; use a terminal or `--yes`.
- An `only_write` invariant on the report file. A file tool that tries to change anything else in the project is refused, whatever you approve. A change made by a command is detected after the command ran and fails the run.
- Protected files (`.env`, keys) stay protected as in any run, and secret values Kite knows are redacted from tool output.
- Each mode has its own number of model steps (triage and diff 60, threat-model 80, audit 120). The bot is asked to create the report early and extend it. Five steps before the limit it is told to finish with what it has; the step before the last offers only the tools that write files and the last one none, so a review that runs out of steps still ends with its report and an answer.

The command exits 0 when the report was written, and 1 when the run failed or no report exists. A review is never "verified" by Kite: nothing can check a report, so the session's status is `unverified`.

**From the dashboard.** *New task* → **Security review** fills in a task that loads the skill, with permission *ask*. The skill is listed on the Skills page with the tag *built-in*.

**In any task.** The agent sees `securitybot` in its skill list and loads it with `use_skill` when a task asks for a security review. Here the report-only invariant is not set for you; add a guard (`only_write:SECURITY-REVIEW.md`) if you want it.

**Replacing it.** A skill named `securitybot` in `.kite/skills/` or in your user skills folder is used in place of the built-in one, by `use_skill` and the dashboard. `kite security` always uses the built-in prompt.

**`--deep`.** The prompt's "fan out by lens, then refute" as separate sessions. Four read-only passes run at the same time, one per lens (authentication, authorization and API; secrets and cryptography; injection, filesystem and sandbox; supply chain and CI). They can read and search but not run or write, so they ask for nothing. A fifth read-only pass gets all their findings with one job: refute each. Only then does the session described above start, with the lens reports and the verdicts attached, to prove what survived and write the report. A lens that fails is named in the report's ledger; if all four fail the command stops. It costs about six runs.

**Limits.** Without `--deep` the fan-out happens only if the model chooses to use Kite's ordinary read-only subagents. How good a review is depends on the model you run it with. Kite's tests cover that the bot starts with the right prompt and cannot write outside its report, not the quality of its findings.

## Outside Kite

**As a system prompt.** Paste the prompt (the `SKILL.md` file above, without its front matter) into any agent that has file read, search, and preferably a shell. Then say what to audit:

```
Mode: AUDIT. Target: /path/to/repo. Deployment: single-user local binary on Windows,
no network exposure. Focus on the secret-handling and sandbox paths.
```

**As a subagent.** Give each lens its own instance and merge their outputs yourself:

```
You are SecurityBot (definition attached). Mode: AUDIT, lens A: authentication,
authorization and HTTP surface. Target: /path/to/repo. Report only proven findings.
```

Then a refutation instance:

```
You are SecurityBot in refutation mode. Someone reported the attached findings against
/path/to/repo. For each, find the strongest argument that it is NOT exploitable: the guard
up the stack, the input that cannot reach the sink, the deployment that makes it moot.
Keep, downgrade or drop. Say which.
```

**Cheap version (no execution).** If the agent cannot run commands, say so in the prompt — it will mark every finding medium confidence and separate smells harder.

**What to expect back.** A verdict, a boundary map, a small number of proven findings, a separate smell list, three prioritized fixes, and a ledger telling you how much of the codebase was actually looked at. If you get forty findings and no proofs, the bot was used as a linter — rerun it with the refutation pass.

## Why this version is sharper than a one-shot review

| Weak review | SecurityBot |
|---|---|
| Reads the README, repeats it | Treats every doc claim as a hypothesis and hunts for the enforcement code |
| Lists anything suspicious | Traces source → sink → missing guard, or files it as a smell |
| Guesses severity | Applies anchored criteria and warns when the distribution is implausible |
| Cannot run anything | Executes a proof, or states plainly why it could not |
| Never revisits its own work | Runs an explicit refutation pass before reporting |
| Vague advice | Nine-part evidence per finding, three concrete fixes, honest coverage ledger |
| One pass, one perspective | Fans out by lens, then merges only what survives refutation |
| Unbounded scope | Four modes with budgets, so a triage stays a triage |
