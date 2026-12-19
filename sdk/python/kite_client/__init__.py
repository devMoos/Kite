"""A client for the Kite HTTP API. Standard library only.

    from kite_client import Kite

    kite = Kite("http://127.0.0.1:7878", api_key="kite_...")
    session = kite.create_session(workspace="/home/me/project", task="fix the failing test")
    for event in kite.stream(session["id"]):
        if event["type"] == "approval_request":
            kite.approve(session["id"], event["data"]["id"])
        if event["type"] == "done":
            break

Answers are the JSON the server sends, as dicts and lists: see docs/API.md.
"""

from __future__ import annotations

import json
import urllib.error
import urllib.parse
import urllib.request
from typing import Any, Dict, Iterator, List, Optional, Tuple

__all__ = ["Kite", "KiteError"]
__version__ = "0.3.56"


class KiteError(Exception):
    """An answer from the server that is not a success."""

    def __init__(self, status: int, message: str, retry_after: Optional[float] = None, body: Any = None):
        super().__init__(message)
        self.status = status
        self.message = message
        #: Seconds to wait before trying again, from Retry-After (sent with 429).
        self.retry_after = retry_after
        #: The parsed body, when it was JSON.
        self.body = body

    def __str__(self) -> str:
        return "%d: %s" % (self.status, self.message)


def _seg(value: str) -> str:
    return urllib.parse.quote(str(value), safe="")


class Kite:
    """One Kite server.

    base_url: for example "http://127.0.0.1:7878".
    api_key:  a key made with ``kite keys create``; sent as a bearer token.
    timeout:  seconds for one request (not for stream()).
    """

    def __init__(self, base_url: str, api_key: Optional[str] = None, timeout: float = 60.0,
                 headers: Optional[Dict[str, str]] = None):
        self.base_url = base_url.rstrip("/")
        self.api_key = api_key
        self.timeout = timeout
        self.headers = dict(headers or {})

    # ---------- sessions ----------

    def health(self) -> Dict[str, Any]:
        """GET /api/health (no key needed)."""
        return self._request("GET", "/api/health")

    def list_sessions(self, limit: Optional[int] = None) -> List[Dict[str, Any]]:
        """GET /sessions: recent sessions, newest first."""
        return self._request("GET", "/sessions", query={"limit": limit})

    def sessions_page(self, limit: Optional[int] = None,
                      before: Optional[str] = None) -> Tuple[List[Dict[str, Any]], Optional[str]]:
        """GET /sessions, one page: (sessions, next). Pass next as before for the page after it;
        next is None after the last page."""
        return self._page("/sessions", limit, before)

    def iter_sessions(self, page_size: int = 100) -> Iterator[Dict[str, Any]]:
        """Every session the key may see, newest change first, fetched a page at a time."""
        before = None
        while True:
            items, before = self.sessions_page(page_size, before)
            for item in items:
                yield item
            if not before:
                return

    def get_session(self, session_id: str) -> Dict[str, Any]:
        """GET /sessions/{id}: {"session": ..., "busy": bool}."""
        return self._request("GET", "/sessions/%s" % _seg(session_id))

    def create_session(self, workspace: str, task: Optional[str] = None, idempotency_key: Optional[str] = None,
                       **options: Any) -> Dict[str, Any]:
        """POST /sessions: makes a session and starts task if given.

        options are the other fields of the request: mode, permission, model,
        budget_usd, no_verify, off_peak, invariants.

        With idempotency_key, a retry of the same call gets the session the
        first one made instead of starting a second run.
        """
        body = {"workspace": workspace}
        if task is not None:
            body["task"] = task
        body.update({k: v for k, v in options.items() if v is not None})
        extra = {"Idempotency-Key": idempotency_key} if idempotency_key else None
        return self._request("POST", "/sessions", body=body, headers=extra)

    def send_message(self, session_id: str, content: str) -> Dict[str, Any]:
        """POST /sessions/{id}/messages: a follow-up. KiteError 409 while a task runs."""
        return self._request("POST", "/sessions/%s/messages" % _seg(session_id), body={"content": content})

    def cancel(self, session_id: str) -> Dict[str, Any]:
        """POST /sessions/{id}/cancel."""
        return self._request("POST", "/sessions/%s/cancel" % _seg(session_id))

    def diff(self, session_id: str) -> Dict[str, Any]:
        """GET /sessions/{id}/diff: the latest set of changed files."""
        return self._request("GET", "/sessions/%s/diff" % _seg(session_id))

    # ---------- events ----------

    def events(self, session_id: str, after: Optional[int] = None) -> List[Dict[str, Any]]:
        """GET /sessions/{id}/events?format=json: stored events after a sequence number."""
        return self._request("GET", "/sessions/%s/events" % _seg(session_id), query={"format": "json", "after": after})

    def stream(self, session_id: str, after: int = 0, timeout: Optional[float] = None) -> Iterator[Dict[str, Any]]:
        """Follows a session's events (Server-Sent Events): stored ones after
        ``after`` first, then live ones. The server keeps the stream open:
        stop by leaving the loop. timeout is the longest silence to accept, in
        seconds (None: wait for as long as it takes).
        """
        req = urllib.request.Request(
            self._url("/sessions/%s/events" % _seg(session_id), {"after": after}),
            headers=self._headers({"Accept": "text/event-stream"}), method="GET")
        try:
            res = urllib.request.urlopen(req, timeout=timeout)
        except urllib.error.HTTPError as err:
            raise _error(err) from None
        with res:
            event, data = "", []
            for raw in res:
                line = raw.decode("utf-8", "replace").rstrip("\r\n")
                if line == "":
                    if data:
                        ev = _to_event(event, "\n".join(data))
                        if ev is not None:
                            seq = ev.get("seq")
                            if not isinstance(seq, int) or seq <= 0 or seq > after:
                                if isinstance(seq, int) and seq > 0:
                                    after = seq
                                yield ev
                    event, data = "", []
                elif line.startswith(":"):
                    continue  # a comment keeps the connection alive
                elif line.startswith("event:"):
                    event = line[6:].strip()
                elif line.startswith("data:"):
                    data.append(line[5:][1:] if line[5:].startswith(" ") else line[5:])

    # ---------- approvals ----------

    def list_approvals(self, session_id: str) -> List[Dict[str, Any]]:
        """GET /sessions/{id}/approvals: requests nobody has answered."""
        return self._request("GET", "/sessions/%s/approvals" % _seg(session_id))

    def approve(self, session_id: str, approval_id: str, decision: str = "allow") -> Dict[str, Any]:
        """Answers an approval request: "allow", "always" or "deny"."""
        return self._request("POST", "/sessions/%s/approvals/%s" % (_seg(session_id), _seg(approval_id)),
                             body={"decision": decision})

    def deny(self, session_id: str, approval_id: str) -> Dict[str, Any]:
        return self.approve(session_id, approval_id, "deny")

    def answer(self, session_id: str, approval_id: str, text: str) -> Dict[str, Any]:
        """Answers a question the agent asked with ask_user."""
        return self._request("POST", "/sessions/%s/approvals/%s" % (_seg(session_id), _seg(approval_id)),
                             body={"answer": text})

    # ---------- cost, audit, keys ----------

    def session_cost(self, session_id: str) -> Dict[str, Any]:
        """GET /sessions/{id}/cost."""
        return self._request("GET", "/sessions/%s/cost" % _seg(session_id))

    def cost(self, days: Optional[int] = None, mine: bool = False) -> Dict[str, Any]:
        """GET /cost: usage by model, provider, day and session; budgets; spend per key."""
        return self._request("GET", "/cost", query={"days": days, "mine": "1" if mine else None})

    def session_audit(self, session_id: str) -> List[Dict[str, Any]]:
        """GET /sessions/{id}/audit: every policy decision of a session."""
        return self._request("GET", "/sessions/%s/audit" % _seg(session_id))

    def audit(self) -> List[Dict[str, Any]]:
        """GET /audit: recent policy decisions across sessions."""
        return self._request("GET", "/audit")

    def audit_page(self, limit: Optional[int] = None,
                   before: Optional[str] = None) -> Tuple[List[Dict[str, Any]], Optional[str]]:
        """GET /audit, one page, newest first: (records, next), as sessions_page."""
        return self._page("/audit", limit, before)

    def receipt(self, session_id: str) -> Dict[str, Any]:
        """GET /sessions/{id}/receipt: the signed record of a run."""
        return self._request("GET", "/sessions/%s/receipt" % _seg(session_id))

    def metrics(self) -> str:
        """GET /metrics: the Prometheus text format. Needs a full key."""
        return self._request("GET", "/metrics", raw=True)

    def list_keys(self) -> List[Dict[str, Any]]:
        """GET /keys."""
        return self._request("GET", "/keys")

    def create_key(self, name: str, role: Optional[str] = None, tenant: Optional[str] = None) -> Dict[str, Any]:
        """POST /keys: {"key": ..., "token": "kite_..."}; the token is shown once.

        role is "admin" (the default), "operator" (works with sessions) or "viewer" (reads).
        """
        body = {"name": name}
        if role:
            body["role"] = role
        if tenant:  # a tenant of the server's config.yaml; it cannot be changed later
            body["tenant"] = tenant
        return self._request("POST", "/keys", body=body)

    def revoke_key(self, id_or_prefix: str) -> Dict[str, Any]:
        """POST /keys/{id}/revoke."""
        return self._request("POST", "/keys/%s/revoke" % _seg(id_or_prefix))

    def set_key_budget(self, id_or_prefix: str, usd_per_day: float) -> Dict[str, Any]:
        """POST /keys/{id}/budget: the most a key's runs may spend in a day; 0 removes the limit."""
        return self._request("POST", "/keys/%s/budget" % _seg(id_or_prefix), body={"budget_usd_daily": usd_per_day})

    # ---------- sign-in with a password ----------

    def sign_in(self, email: str, password: str) -> Dict[str, Any]:
        """POST /auth/password/login: {"token": "kses_...", "email": ..., "role": ..., "hours": ...}.

        For an account made with ``kite users add``. No key is needed. The
        token is used like an API key: Kite(url, api_key=answer["token"]).
        This client's own key is not changed. KiteError 401 for a wrong email
        or password, 429 after too many failed tries.
        """
        return self._request("POST", "/auth/password/login", body={"email": email, "password": password})

    def change_password(self, current: str, new: str) -> Dict[str, Any]:
        """POST /auth/password/change: a new password for the signed-in account.

        api_key must be the token of sign_in(). The account's other sign-ins end.
        """
        return self._request("POST", "/auth/password/change", body={"current": current, "new": new})

    def list_signins(self) -> List[Dict[str, Any]]:
        """GET /auth/signins: the devices the signed-in account is signed in on.

        api_key must be the token of sign_in(). Each entry has ``id``,
        ``device``, ``current`` (this token), ``created_at`` and ``expires_at``.
        """
        return self._request("GET", "/auth/signins")["signins"]

    def end_signin(self, signin_id: str) -> Dict[str, Any]:
        """DELETE /auth/signins/{id}: signs one of the account's devices out."""
        return self._request("DELETE", "/auth/signins/" + _seg(signin_id))

    # ---------- machines ----------

    def machine(self, session_id: str) -> Dict[str, Any]:
        """GET /sessions/{id}/machine: where the session's commands run.

        {"own": True, "name", "state": "running" | "asleep" | "none", ...} on a
        server with a machine per session, {"own": False, "isolation"} elsewhere.
        """
        return self._request("GET", "/sessions/%s/machine" % _seg(session_id))

    def machine_action(self, session_id: str, action: str) -> Dict[str, Any]:
        """POST /sessions/{id}/machine: action is "sleep", "wake" or "reset".

        Answers {"ok": True, "state": ...}. KiteError 409 while a task runs in
        the machine (sleep, reset) or when there is no machine.
        """
        return self._request("POST", "/sessions/%s/machine" % _seg(session_id), body={"action": action})

    def list_machines(self) -> Dict[str, Any]:
        """GET /machines: {"own", "memory", "machines": [...]}, every session's machine. Needs an admin key."""
        return self._request("GET", "/machines")

    # ---------- everything else ----------

    def request(self, method: str, path: str, query: Optional[Dict[str, Any]] = None, body: Any = None) -> Any:
        """Any other route of docs/API.md, for example request("GET", "/schedules")."""
        return self._request(method, path, query=query, body=body)

    # ---------- plumbing ----------

    def _url(self, path: str, query: Optional[Dict[str, Any]] = None) -> str:
        url = self.base_url + "/v1" + path
        pairs = [(k, str(v)) for k, v in (query or {}).items() if v is not None]
        if pairs:
            url += "?" + urllib.parse.urlencode(pairs)
        return url

    def _headers(self, extra: Optional[Dict[str, str]] = None) -> Dict[str, str]:
        out = dict(self.headers)
        out.update(extra or {})
        if self.api_key:
            out["Authorization"] = "Bearer " + self.api_key
        return out

    def _page(self, path: str, limit: Optional[int], before: Optional[str]) -> Tuple[List[Dict[str, Any]], Optional[str]]:
        seen: Dict[str, str] = {}
        items = self._request("GET", path, query={"limit": limit, "before": before}, answer_headers=seen)
        return items or [], seen.get("next-cursor") or None

    def _request(self, method: str, path: str, query: Optional[Dict[str, Any]] = None, body: Any = None,
                 headers: Optional[Dict[str, str]] = None, raw: bool = False,
                 answer_headers: Optional[Dict[str, str]] = None) -> Any:
        extra = {"Accept": "text/plain" if raw else "application/json"}
        extra.update(headers or {})
        data = None
        if body is not None:
            data = json.dumps(body).encode("utf-8")
            extra["Content-Type"] = "application/json"
        req = urllib.request.Request(self._url(path, query), data=data, headers=self._headers(extra), method=method)
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as res:
                text = res.read().decode("utf-8", "replace")
                status = res.status
                if answer_headers is not None:
                    answer_headers.update((k.lower(), v) for k, v in res.headers.items())
        except urllib.error.HTTPError as err:
            raise _error(err) from None
        if raw:
            return text
        if not text:
            return None
        try:
            return json.loads(text)
        except ValueError:
            raise KiteError(status, "invalid JSON in the answer to %s %s" % (method, path), body=text) from None


def _error(err: urllib.error.HTTPError) -> KiteError:
    try:
        text = err.read().decode("utf-8", "replace")
    except Exception:  # the body could not be read: the status has to do
        text = ""
    body, message = None, ""
    if text:
        try:
            body = json.loads(text)
            if isinstance(body, dict) and isinstance(body.get("error"), str):
                message = body["error"]
        except ValueError:
            message = text.strip()[:500]
    if not message:
        message = err.reason if isinstance(err.reason, str) and err.reason else "HTTP %d" % err.code
    retry_after = None
    value = err.headers.get("Retry-After") if err.headers else None
    if value:
        try:
            retry_after = float(value)
        except ValueError:
            retry_after = None
    return KiteError(err.code, message, retry_after=retry_after, body=body)


def _to_event(name: str, data: str) -> Optional[Dict[str, Any]]:
    try:
        value = json.loads(data)
    except ValueError:
        return None  # not a Kite event
    if not isinstance(value, dict):
        return None
    if not isinstance(value.get("type"), str):
        value["type"] = name
    return value
