# Chat bots

A bot lets you start Kite tasks from a chat, answer their approvals with a button, and get the result as a message. The bot runs inside `kite serve`. There are three: **Telegram**, **Discord** and **Slack**. They share the configuration, the commands and the limits; only the setup at the service differs. None of them needs Kite to have a public address.

## Telegram

1. **Create the bot.** In Telegram, talk to [@BotFather](https://t.me/BotFather), send `/newbot` and copy the token it gives you.
2. **Store the token in Kite's vault.** It never goes in `config.yaml`:

   ```bash
   kite connect add telegram
   ```

3. **Configure the bot** in `config.yaml` (`kite config path` shows where it is):

   ```yaml
   bots:
     telegram:
       allowed: ["123456789"]        # Telegram user IDs the bot takes orders from
       workspaces:                   # the projects a chat can name
         web: /home/you/code/web
         api: /home/you/code/api
       permission: workspace-write   # read-only (default) or workspace-write
       budget_usd: 1                 # per run (default 1)
       notify_chat: "123456789"      # optional: also report runs started elsewhere
       channels: ["-1001234567890"]  # optional: the only groups/channels it listens and posts in
       dm_only: false                # optional: true ignores every group and channel
   ```

   On Discord, `guilds: ["<server id>"]` also limits the servers it listens in. Direct messages are not limited by `channels` or `guilds`. `notify_chat` gets nothing when it is not on `channels`.

   You don't know your user ID yet? Leave `allowed` with any value, start `kite serve`, and write to the bot in a direct message. It answers with your ID (in a channel it does not answer strangers at all).

4. **Start the server:** `kite serve`. The output shows `telegram bot: on (…)`, or the reason the bot stays off.

## Channels and direct messages

In a channel or group, the bot reacts only to what is meant for it: a command (`/run`, or `!run` on Discord and Slack), a message that mentions it, or a reply to one of its own messages. Everything else said there is ignored. Someone who is not in `allowed` gets no answer in a channel, so nobody else there learns who may use the bot or anyone's user ID. A plain message that continues a finished task or answers the task's question is taken only in a direct message or as a reply to the bot's message; a mention with plain text gets the help. An approval that uses a secret names it only by number (`use secret #1 for shell:curl`): everyone in the chat, and its history, would otherwise see the secret's name.

## Checking a bot

```bash
kite bot            # each configured bot: would it run, and with what limits
kite bot test       # the same, and asks the service whether it takes the tokens
kite bot test slack # one bot only
```

`kite bot test` sends no message to any chat. It exits with an error when a bot would stay off, and says why.

## Discord

1. **Create the bot.** In the [Developer Portal](https://discord.com/developers/applications) make an application, open its **Bot** page, press **Reset Token** and copy the token.
2. **Let it read messages.** On the same page switch on **Message Content Intent**. Without it Discord refuses the connection, and `kite serve` says so.
3. **Invite it.** Under **OAuth2 > URL Generator** tick the scope `bot` and the permissions *View Channels*, *Send Messages* and *Read Message History*, then open the address it gives you and pick your server.
4. **Store the token:** `kite connect add discord`.
5. **Configure** `bots.discord` exactly like `bots.telegram` above. `allowed` holds Discord user IDs (Settings > Advanced > Developer Mode, then right-click a person > *Copy User ID*; or write to the bot and it tells you yours). `notify_chat` is a channel ID.

Commands start with `!` on Discord, because `/` opens Discord's own command list: `!run web add a dark mode toggle`. Mentioning the bot first (`@Kite !status`) works too, and so do direct messages to the bot.

## Slack

Slack needs two tokens, because the bot connects in Socket Mode.

1. **Create the app** at [api.slack.com/apps](https://api.slack.com/apps) (*From scratch*).
2. **Socket Mode:** switch it on. Slack makes an app-level token with the scope `connections:write`; it starts with `xapp-`. Copy it.
3. **OAuth & Permissions > Bot Token Scopes:** `chat:write`, `channels:history`, `groups:history`, `im:history`.
4. **Event Subscriptions:** switch on, and under *Subscribe to bot events* add `message.channels`, `message.groups` and `message.im`.
5. **Interactivity & Shortcuts:** switch on (the buttons need it; with Socket Mode there is no address to fill in).
6. **Install the app** to the workspace and copy the *Bot User OAuth Token* (`xoxb-`). Invite the bot to a channel with `/invite @YourApp`, or allow direct messages under *App Home*.
7. **Store both tokens:**

   ```bash
   kite connect add slack                            # the xoxb- bot token
   kite connect add slack --name slack-app --no-test # the xapp- app-level token
   ```

8. **Configure** `bots.slack` like `bots.telegram` above. `allowed` holds Slack member IDs (a person's profile > ⋮ > *Copy member ID*; or write to the bot and it tells you yours). `notify_chat` is a channel ID. If the app-level token is stored under another name, give it as `app_connection`.

Commands start with `!` on Slack too: `!run web add a dark mode toggle`.

## In the chat

On Telegram a command starts with `/`, on Discord and Slack with `!`.

| Message | Does |
|---|---|
| `/run web add a dark mode toggle to the header` | Starts the task in the project named `web`. |
| `/projects` | Lists the project names. |
| `/status` | Shows the latest task from this chat: its state, cost and last message. `/status <session>` shows any session. |
| `/stop` | Stops the latest task from this chat. |
| `/sessions` | Lists recent sessions. |
| any other text | Answers the question a task asked. After a task has finished, it continues that task. |

When a task wants to do something the policy marks "ask", the bot posts it with **Allow / Always / Deny** buttons. A question from the agent comes with its options as buttons, or you can reply in text. When the task ends, the bot reports the state, the cost and the agent's last message.

## Security

- **Allowed users only.** The bot takes orders only from the user IDs in `allowed`. Messages from anyone else, including in a group, get a refusal, and their button presses do nothing. With an empty list the bot does not start.
- **Named projects only.** A chat can only name a project from `workspaces`, never a path. The project must also be inside `server.workspace_roots`.
- **Limited permission.** Runs get at most `workspace-write`; `full` is refused. Each run has a budget of $1 unless `budget_usd` says otherwise. Every action still goes through the policy, the approvals and the audit log, as with the dashboard.
- **The token stays in the vault.** It is read from the connection when the server starts and never appears in errors or logs. If the vault is locked, the bot stays off.
- **No surprise runs.** Messages sent while `kite serve` was stopped are skipped when it starts.
- **No public address.** Telegram is asked by long polling; Discord and Slack are reached over a connection Kite opens. Nothing connects to Kite.
- **Other bots are ignored,** and so are edited messages. On Discord and Slack nothing in a message the bot posts can mention people or be read as a link or formatting: on Slack `&`, `<` and `>` are sent escaped, so `<!channel>` arrives as text.
- **Proxy.** The Discord and Slack event streams use `HTTPS_PROXY` (and `NO_PROXY`) like the rest of Kite, through an HTTP CONNECT tunnel; user and password in the proxy address are sent as Basic auth. A frame from the service that is masked, which RFC 6455 forbids, closes the connection.

The chat is as trusted as the people in `allowed`. Anyone holding one of those accounts can run tasks in your projects within these limits.
