# kite-client

Python client for the Kite HTTP API (`kite serve`). Standard library only, Python 3.9 or newer.

See [docs/API.md](../../docs/API.md) for the endpoints. Answers are the JSON the server sends, as dicts and lists.

## Install

It is not on PyPI. Install it from the repository:

```bash
pip install "git+https://github.com/devmoos/kite#subdirectory=sdk/python"
```

## Usage

```python
from kite_client import Kite, KiteError

kite = Kite("http://127.0.0.1:7878", api_key="kite_...")

session = kite.create_session(
    workspace="/home/me/project",
    task="fix the failing test",
    permission="workspace-write",
    idempotency_key="nightly-2026-12-11",  # a retry gets the same session
)

for event in kite.stream(session["id"]):
    if event["type"] == "approval_request":
        kite.approve(session["id"], event["data"]["id"])  # or deny(), answer()
    if event["type"] == "done":
        break

print(kite.session_cost(session["id"]))
```

A failed call raises `KiteError` with `status`, `message`, `retry_after` (from `Retry-After`, sent with 429) and `body`.

Methods: `health`, `list_sessions`, `get_session`, `create_session`, `send_message`, `cancel`, `diff`, `events`, `stream`, `list_approvals`, `approve`, `deny`, `answer`, `session_cost`, `cost`, `session_audit`, `audit`, `receipt`, `metrics`, `list_keys`, `create_key`, `revoke_key`, `set_key_budget`, `sign_in`, `change_password`, `list_signins`, `end_signin`, `machine`, `machine_action`, `list_machines`. Every other route is reachable with `kite.request(method, path, query=None, body=None)`.

`stream()` does not reconnect by itself: when the connection drops, call it again with `after=` set to the last `seq` you saw.

## Tests

```bash
python -m unittest discover -s tests   # against a small server that answers like Kite
```
