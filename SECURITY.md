# Security policy

## Supported versions

| Version | Supported |
|---|---|
| the latest release | yes: security fixes are released as a new patch or minor version |
| older releases | no: upgrade to the latest (`kite update --install`, or your package manager) |

Kite is before 1.0: fixes are not backported. After 1.0 the latest minor release and the one before it will get security fixes.

## Reporting a vulnerability

Please **do not open a public issue** for a security problem.

Report it privately through GitHub: on the repository page open **Security → Report a vulnerability** ([direct link](https://github.com/devmoos/kite/security/advisories/new)). Include:

- what an attacker can do, and under which configuration (permission level, `kite serve` exposed or not, sandbox mode);
- the steps or a minimal proof of concept;
- the Kite version (`kite version`) and operating system.

Leave out real secrets: mask tokens and keys to at most four characters.

You will get an answer within 7 days. If you hear nothing by then, open a public issue that says only that a private report is waiting, with no details. For a coordinated disclosure, say in the report which date you plan to publish on; the default is 90 days after the report or the day a fix is released, whichever comes first. Once the problem is confirmed, a fix is prepared in a private advisory, released, and the advisory is published with credit to you unless you prefer otherwise.

## Scope

In scope: the policy gate, the sandbox, the vault and secret redaction, API keys and the HTTP API, webhooks, connections and OAuth, the dashboard, and the install scripts.

The threat model, what Kite protects against and its known limits are described in [docs/SECURITY.md](docs/SECURITY.md). Behaviour listed there as a known limit is not a vulnerability by itself, but a way around a protection it claims is.
