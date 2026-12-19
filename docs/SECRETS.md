# Secrets

Kite keeps tokens and passwords in a vault on your machine. They are used by apps (MCP plugins), by model providers, and by tasks that call an API. The design goal: a secret is useful to a task without ever being visible to the model, the logs, or anything off the machine.

## Where they are

| File (in `~/.kite`, or `KITE_HOME`) | Contents |
|---|---|
| `secrets.enc` | all secrets, AES-256-GCM |
| `master.key` | the vault key, mode `0600`. On Windows it is wrapped with DPAPI. With a passphrase it is wrapped again with a key derived by PBKDF2-SHA256 (600,000 rounds) |

Nothing is sent anywhere. There is no cloud copy and no sync.

## Commands

```bash
kite secrets set github_token     # asks for the value without echo
kite secrets list                 # names, use count, last use; never values
kite secrets remove github_token
kite secrets lock                 # add a passphrase
kite secrets passwd               # change it
kite secrets unlock               # remove it
kite secrets rotate               # new master key; everything is encrypted again under it
kite secrets export --out backup.kitevault   # encrypted with a passphrase you choose
kite secrets import backup.kitevault [--overwrite]
```

With a passphrase set, Kite asks for it when it starts in a terminal. A server without a terminal reads `KITE_PASSPHRASE`, or you unlock it on the dashboard's Secrets page; the opened key stays in that process's memory only.

**Rotating the key.** `kite secrets rotate` makes a new master key and writes the secrets, connections and webhook secrets again under it; a passphrase stays the same. Use it after the key file may have been copied (a backup that left the machine, a plugin you no longer trust). The old files are kept as `*.old` until the new ones are in place and removed after; if the machine stops in between, rename them back. A copy of the old key no longer opens the vault, but values an attacker already read stay known: change those at the service.

## How a task uses a secret

The model writes a placeholder, not a value:

```json
{"url": "https://api.github.com/user", "headers": {"Authorization": "Bearer {{secret:github_token}}"}}
```

1. The call goes through the normal policy gate with the placeholder still in it. That is what the event log, the audit log and the stored conversation contain.
2. The first time a run wants a secret for a target, you are asked: *use secret github_token for api.github.com?* The target is the host for `http_request`, and for `run_shell` the program and its subcommand that get the placeholder (`shell:gh api`): a yes for `gh api` does not cover a later `curl`. A command line Kite cannot read is its own target, word for word. Runs with nobody to ask are refused.
3. Only then is the value put in. `http_request` gets it in the request; `run_shell` gets it as an environment variable, so it is not in the command line.
4. Output passes a redactor that knows the value and its JSON, URL (also with every byte as `%XX`), hex (either case) and base64 forms (standard and URL alphabet, also inside a longer base64 text, at any of the three offsets), so an API that echoes the credential does not leak it back to the model.
5. The use is recorded by name: which run, which tool, which target.

Placeholders work in `http_request` and `run_shell` only. A secret goes over https only (plain http is allowed to localhost). Model provider keys cannot be referenced by tasks.

## What is blocked

- Writing or sending a vault value in the clear is refused, whatever the permission mode.
- Writing something shaped like a credential (`sk-…`, GitHub and Slack tokens, AWS keys, private keys) into a file asks first.
- The HTTP API has no route that returns a value. Adding, replacing, deleting and unlocking are accepted only from the machine itself.

## Limits

- A command you approve can do what it wants with a secret it receives. The approval names the target for that reason; read it.
- The redactor matches known encodings of the value. A tool that transforms it another way (a hash, a different encoding, twice encoded) is not caught, nor a value printed with something between its characters (spaces, newlines, one character per line).
- Provider keys given in the environment (`DEEPSEEK_API_KEY` and the like) are moved into memory when Kite starts and removed from its environment, so programs Kite starts do not inherit them; `kite app` hands them to the `kite serve` it starts. Commands an agent runs get an environment with credential-like variables removed; on Windows, the low-integrity helper gets the same scrubbed environment.
- On macOS and Linux the OS keychain is opt-in: `kite secrets keychain on` keeps the master key under a second key stored in the macOS Keychain (through `/usr/bin/security`) or the Secret Service keyring (through `secret-tool`); `kite secrets keychain off` undoes it. After that a copy of the Kite directory does not open the vault without that keychain, and a headless machine where the keyring is locked or not running cannot open it either: use the passphrase lock there. Remove a passphrase before turning the keychain on or off and set it again afterwards. On Windows the key is always bound to the account by DPAPI.
- Anyone who can run code as your user can read `master.key` unless a passphrase is set.
- Copies of the database from before an update (`kite.db.before-schema-N`, next to `kite.db`) hold API key records and sessions as they were then. They hold no vault values. Kite keeps the newest two; `kite db prune-backups --keep 0` removes them.
