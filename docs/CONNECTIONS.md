# Connections

A connection gives the agent a service's API as tools: one tool per operation, with its own argument schema. Kite adds the credentials to each request; the model never sees them.

```
kite connect providers            # what can be connected
kite connect show github          # its operations
kite connect add github           # asks for a token, tries it, saves it encrypted
kite connect                      # what is connected
kite connect test github
kite connect call github list_issues '{"owner":"cli","repo":"cli"}'
kite connect remove github
```

After `kite connect add github` the agent has tools named `api__github__list_issues`, `api__github__create_issue` and so on, plus `api__github__request` for anything the definition has no operation for.

## What the agent may do

| Call | Without asking |
|---|---|
| An operation that only reads (`GET`, a GraphQL query) | yes, when the network is enabled |
| An operation that changes data | no: you are asked, once or for the session |
| Any connection tool while `policy.network` is off | no: you are asked |
| Any change in read-only mode | refused |

Connection tools pass the same policy gate, audit log and receipts as every other tool.

## Dashboard and HTTP API

The dashboard has a Connections page (`kite serve`, then `#/connections`): the catalog with a search, a form per service (name, account values, token, further keys, or an OAuth client ID), what each service can do, a Test button and removal. A browser sign-in started there comes back to `http://127.0.0.1:<port>/oauth/callback` on the same server, so register that address as the redirect of your OAuth app.

The same over HTTP ([API.md](API.md#connections)): `GET /connections`, `GET /connections/providers/{name}`, `POST /connections`, `POST /connections/{name}/test`, `DELETE /connections/{name}`. No route returns a credential. Adding, testing and removing are accepted only from the machine Kite runs on, like secrets. The Go client (`pkg/client`) and the TypeScript SDK have methods for these routes.

Subagents get the connections too. One that only investigates gets the operations that read; a writer gets all of them, behind the same approval.

The page shows each service with its logo, from [svg-logos](https://github.com/gilbarbara/logos) (CC0) and [Simple Icons](https://simpleicons.org) (CC0). The logos are trademarks of their owners and only identify the service a connection reaches. Freshdesk, Freshservice, Klaviyo, Pipedrive and Cal.com have no usable mark there and show a letter.

## Composio

`kite connect add composio` takes a Composio project API key. Composio keeps the sign-ins to the apps you connected there; Kite reaches them through its API:

- `list_toolkits`, `get_toolkit`, `list_tools` and `get_tool` find a tool and the JSON schema of its arguments. They only read.
- `list_connected_accounts` shows which apps have an active account.
- `execute_tool` runs one tool. It can send, create, change or delete in the connected app, so it asks you first, once or for the session.

Kite sends the key only to `backend.composio.dev`. What a tool returns comes back through Composio, so it is subject to Composio's terms as well as the app's.

## Webhooks


A webhook lets a service start a task: a new GitHub issue, a Slack mention, a paid Stripe invoice.

```
kite hook add issues --kind github --workspace ~/code/app --on issues.opened \
  --task "Triage {{event}}: find the code it is about and suggest a fix."
kite hook                      # list, with the address to give the service
kite hook test issues          # sends a signed sample delivery to the running kite serve
kite hook remove issues
```

The service calls `POST /hooks/<name>` on `kite serve`. It must reach that address over the network: run the server on a reachable address or behind a tunnel of your choice. The dashboard's Connections page lists the hooks, adds them and shows each one's last delivery.

- **Signature.** `github` checks `X-Hub-Signature-256`; `slack` checks `X-Slack-Signature` with `X-Slack-Request-Timestamp` and answers Slack's URL check; `stripe` checks `Stripe-Signature`; `generic` checks `X-Kite-Signature: sha256=<HMAC-SHA256(secret, timestamp + "." + body)>` with `X-Kite-Timestamp`. A delivery without a valid signature is refused, the same way as one to a hook that does not exist. Without `--secret-env`, Kite makes the secret and shows it once; for Slack and Stripe give theirs.
- **Replays.** Slack, Stripe and generic signatures older than five minutes are refused. A delivery seen in the last 7 days starts nothing, whether it comes back under the same ID or a new one: Kite remembers the body with the signature it verified (not the header as sent, so respelling the hex does not make it new), in the database, so a restart does not forget it. GitHub signs no timestamp, which is why this matters there.
- **Limits.** At most 30 runs per hook an hour; bodies over 1 MB are refused; each run has a budget (`--budget`, 1 USD by default).
- **Permission.** A hook runs unattended, so `read-only` is the default and `workspace-write` the most it may have. Anything that would ask still asks: the run waits in the dashboard.
- **Payload.** The task gets the payload (first 16 KB) inside a `<webhook_payload>` block, with the instruction to treat it as data. `{{event}}` and `{{payload}}` in the task text are filled in; `--on` limits the events (`issues` covers `issues.opened`).
- The last delivery of each hook is kept in memory; the run itself, with a `hook` event naming the delivery, is stored like any other.

## Credentials

- Stored in the vault's own space (`connections.enc` in the Kite directory), encrypted with the vault's master key. A passphrase on the vault (`kite secrets lock`) covers connections too.
- Kept apart from secrets: a `{{secret:NAME}}` placeholder cannot reach a connection's token.
- Sent only to the provider's own host. A redirect to another host is refused, and a "next page" address that names another host is not followed.
- Removed from every answer and error before it is returned, in the agent, the CLI and the API, so a service that repeats a key does not show it. In a successful answer, values under eight characters are left alone.
- A service with more than one key (Datadog, Trello, Algolia) stores all of them in the connection: `kite connect add datadog --token-env DD_API_KEY --secret-env app_key=DD_APP_KEY`, or answer the prompts.
- A token given with `--token-env VAR` or typed at the prompt never appears in your shell history. Do not pass tokens as arguments.
- `kite secrets export` does not include connections. Connect again on the other machine.

## Signing in

**A token or key** (works for every provider):

```
kite connect add slack                       # asks for the token
kite connect add linear --token-env LINEAR_KEY
kite connect add jira --set site=acme --user me@example.com --token-env JIRA_TOKEN
```

**OAuth in the browser**, with an OAuth app you registered at the service:

```
kite connect add github --client-id Iv1.abc --client-secret-env GH_SECRET
```

Kite prints an address, you approve in a browser, and the browser is sent back to `http://127.0.0.1:8737/callback` (change the port with `--port`). That address must be registered as the redirect address of your OAuth app. Kite uses PKCE, checks the `state` value, and renews the token itself when the service issues a refresh token.

A service that only accepts an `https` redirect address: register any page you control, pass it as `--redirect https://...`, and paste the address the browser ends on.

**Client credentials** (machine-to-machine), where the provider defines it: `--client-id` and `--client-secret-env`.

Several accounts of one service: `kite connect add github --name work`. The tools are then `api__work__...`.

## Fewer model round trips

- Several tool calls in one reply run together. Calls that only read run at the same time (eight at once); calls that change something run alone, in the order the model gave. A reply with three reads, a write and two more reads runs the three reads together, then the write, then the two reads.
- A list operation takes `pages`: up to 20 pages are fetched and merged in one call.
- Answers are cut down to the fields the operation picks. `all_fields: true` returns everything.
- With many tools connected, their schemas are not sent on every request. The model finds what it needs with `find_tools` (one search can name everything the task needs) and only those are sent afterwards. The threshold is `plugins.defer_above` (default 25 app tools).

## Limits and retries

- `429`, and `502`/`503`/`504` on a read, are retried up to three times. `Retry-After` and GitHub-style reset headers are honoured up to 30 seconds; a longer wait is reported to the model instead of slept.
- A change that fails with a server error is not repeated: it may have happened.
- Answers over 8 MB are refused.

## What is not there

- No webhooks, no background sync, no hosted OAuth apps: Kite does not run a service, so you bring your own token or OAuth client.
- Built-in definitions were written from the services' public API references. They are checked for form by tests, and the engine is tested against a local stand-in, but most definitions have not been run against the live service. When an operation is wrong, `api__<name>__request` still reaches the API, and a corrected definition in your providers directory replaces the built-in one.
- Token renewal is serialised between Kite processes on one machine with a lock file. Two machines sharing one refresh token can still collide at services that allow it only once.
- A service that needs a request signature (AWS SigV4, OAuth 1) or a token minted per request cannot be described.

## Writing a provider

A provider is one YAML file. Put yours in `<kite dir>/providers/<name>.yaml` (`kite connect providers` prints the directory). A file with the name of a built-in provider replaces it. Unknown fields and inconsistent definitions are rejected when the file is loaded, with the reason.

```yaml
name: desk                       # lower-case; part of every tool name
title: Desk
docs: https://desk.example.com/api
base_url: https://{site}.desk.example.com/api/v2   # https only (http for localhost)
vars:                            # values that differ per account: --set site=acme
  - {name: site, description: "The part before .desk.example.com"}
auth:
  type: bearer                   # bearer | header | query | basic | path | none
                                 # path: the token is part of base_url, written {token}
  help: "Create a token under Settings, API."
  # name: X-Api-Key              # header or query parameter, for header and query
  # prefix: "Token "             # before the token; "Bearer " by default for bearer
  # also:                        # further secret values, sent with every request
  #   - {name: app_key, header: X-App-Key, help: "The application key."}
  #   - {name: api_key, query: key}
oauth:                           # optional: how to sign in through a browser
  authorize_url: https://desk.example.com/oauth/authorize
  token_url: https://desk.example.com/oauth/token
  scopes: [tickets.read, tickets.write]
  # grant: client_credentials   # instead of the browser
  # pkce: false                  # for servers that reject PKCE
  # client_auth: basic           # client ID and secret in a Basic header
  # scope_separator: ","
  # params: {access_type: offline}
  # token_path: authed_user.access_token
headers:
  Accept: application/json
# query: {api-version: "7.1"}   # sent with every request; an argument cannot replace it
encoding: json                   # json (default) or form
ok_field: ok                     # for APIs that answer 200 with {"ok": false}
error_field: error
test: /me                        # harmless GET that proves the credentials
pagination:
  type: cursor                   # link | cursor | offset | page
  cursor_path: meta.next         # where the next cursor is in the answer
  cursor_param: cursor           # the parameter that takes it
  # more_path: has_more          # boolean that is false on the last page
  # last_item: id                # instead of cursor_path: continue after the last item's id
  # offset_param: startAt, limit_param: maxResults    (offset)
  # page_param: page, limit_param: per_page           (page)
  # first_page: 0                # when page numbers start at 0
  # in: body                     # when the parameter goes in the body
operations:
  - name: list_tickets
    description: Open tickets, newest first.
    path: /tickets               # method defaults to GET
    paginate: true
    items: tickets               # where the list is; leave out when the answer is the list
    pick: [id, subject, status, requester.email]
    params:
      - {name: status, enum: [open, pending, solved]}
      - {name: per_page, type: integer, default: 50}
  - name: create_ticket
    description: Open a ticket.
    method: POST
    path: /tickets
    params:
      - {name: subject, required: true}
      - {name: body, as: comment.body}        # nested in the JSON body
      - {name: tags, type: array}
    # fixed: {type: incident}    # values sent always, not arguments
    # a parameter with as: "." is the whole body: {name: doc, in: body, as: ".", type: object}
  - name: delete_ticket
    description: Delete a ticket for good.
    method: DELETE
    path: /tickets/{id}
    destructive: true
    params:
      - {name: id, type: integer, required: true}
```

Rules worth knowing:

- A parameter goes where it fits: into the path when the path names it, otherwise the query for `GET`, `HEAD` and `DELETE`, otherwise the body. `in: query|body|header|path` overrides.
- A path value is escaped, slashes included (`group/project` becomes `group%2Fproject`). `slashes: true` keeps them, for a file path. `.` and `..` are refused.
- `as:` is the name on the wire. In a JSON body a dotted name builds nested objects.
- An operation is read-only when it is a `GET` or `HEAD`, or a GraphQL query. `read_only: true` marks a `POST` that only searches. `destructive: true` is shown to the user when asked.
- GraphQL: give the document in `graphql:` and the path of the endpoint; the parameters become its variables, and `errors` in the answer fail the call.
- `pick` paths go through lists: `labels.name` gives the names of all labels.
- With `cursor`, `offset` and `page` paging the paging parameter is added to list operations by itself. With `link` paging declare `page` yourself when the API has it.
- In a `{...}` mapping, quote any text that contains a comma or a colon.
