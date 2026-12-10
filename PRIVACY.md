# Privacy policy

Kite runs on your computer. It has no account, no telemetry and no servers of
its own, and the project collects nothing about you.

**What stays on your computer.** Your configuration, API keys, secrets,
sessions, task history, memory and cost records are kept in your user
profile (see [Where your data lives](README.md#where-your-data-lives)). Keys
and secrets are encrypted there.

**What leaves it, and only because you set it up:**

- The text of your tasks, and the files and command output the agent works
  with, go to the model providers you configure (for example DeepSeek,
  OpenAI, Anthropic or OpenRouter), under their own privacy policies. With
  `--mode local`, or a model on your own server, nothing leaves your network.
- Services you connect (GitHub, Slack, Telegram and others) receive the
  requests the agent makes with your approval.
- To tell you about a new version, Kite reads the public latest-release page
  of this repository on GitHub. No identifier is sent. `KITE_UPDATE_URL`
  changes the address.

**The dashboard** is served by Kite itself on `127.0.0.1` and loads nothing
from the internet.

Questions: open an issue at <https://github.com/devmoos/kite/issues>, or for
anything private use the contact in [SECURITY.md](SECURITY.md).
