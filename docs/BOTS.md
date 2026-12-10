# Chat bots

A bot lets you start Kite tasks from a chat, answer their approvals with a button, and get the result as a message. The bot runs inside `kite serve`. This version supports **Telegram**; Discord and Slack follow.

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
   ```

   You don't know your user ID yet? Leave `allowed` with any value, start `kite serve`, and write to the bot. It answers with your ID.

4. **Start the server:** `kite serve`. The output shows `telegram bot: on (…)`, or the reason the bot stays off.

### In the chat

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
- **No public address.** The bot uses long polling, so Kite needs no public address.

The chat is as trusted as the people in `allowed`. Anyone holding one of those Telegram accounts can run tasks in your projects within these limits.
