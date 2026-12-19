"""Tests against a small server that answers like Kite. Run: python -m unittest discover -s tests"""

import json
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from kite_client import Kite, KiteError


class Handler(BaseHTTPRequestHandler):
    seen = []
    made = {}

    def log_message(self, *args):  # keep the test output quiet
        pass

    def _send(self, status, body, ctype="application/json", headers=None):
        data = body if isinstance(body, bytes) else json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(data)))
        for k, v in (headers or {}).items():
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(data)

    def _body(self):
        n = int(self.headers.get("Content-Length") or 0)
        return json.loads(self.rfile.read(n)) if n else None

    def do_GET(self):
        Handler.seen.append(("GET", self.path, dict(self.headers), None))
        if self.path == "/v1/api/health":
            return self._send(200, {"ok": True, "version": "test"})
        if self.headers.get("Authorization") != "Bearer kite_test":
            return self._send(401, {"error": "missing or invalid API key"})
        if self.path == "/v1/sessions?limit=2":
            return self._send(200, [{"id": "newer"}], headers={"Next-Cursor": "c 1"})
        if self.path == "/v1/sessions?limit=2&before=c+1":
            return self._send(200, [{"id": "older"}])
        if self.path == "/v1/audit":
            return self._send(200, [{"id": 7}], headers={"Next-Cursor": "7"})
        if self.path == "/v1/audit?before=7":
            return self._send(200, [{"id": 6}])
        if self.path.startswith("/v1/sessions?"):
            return self._send(200, [{"id": "ses_1"}])
        if self.path == "/v1/sessions/ses%2Fodd":
            return self._send(200, {"session": {"id": "ses/odd"}, "busy": False})
        if self.path == "/v1/sessions/ses_1/events?format=json&after=3":
            return self._send(200, [{"seq": 4, "type": "done"}])
        if self.path == "/v1/sessions/ses_1/events?after=1":
            lines = (
                ": keep-alive\n\n"
                'event: assistant\ndata: {"seq": 1, "type": "assistant", "data": {"content": "old"}}\n\n'
                'event: assistant\ndata: {"seq": 2, "data": {"content": "hi"}}\n\n'
                "event: note\ndata: not json\n\n"
                'event: usage\ndata: {"type": "usage",\ndata:  "data": {"cost_usd": 0.5}}\n\n'
                'event: done\ndata: {"seq": 3, "type": "done"}\n\n'
            ).encode()
            return self._send(200, lines, ctype="text/event-stream")
        if self.path == "/v1/sessions/ses_1/machine":
            return self._send(200, {"own": True, "name": "kite-ses_1", "state": "running"})
        if self.path == "/v1/machines":
            return self._send(200, {"own": True, "memory": "2g", "machines": [{"session_id": "ses_1", "state": "running"}]})
        if self.path == "/v1/auth/signins":
            return self._send(200, {"signins": [{"id": "0123456789abcdef", "device": "Chrome on Windows", "current": True}]})
        if self.path == "/v1/metrics":
            return self._send(200, b"kite_runs_active 0\n", ctype="text/plain")
        if self.path == "/v1/slow":
            return self._send(429, {"error": "rate limit exceeded"}, headers={"Retry-After": "30"})
        if self.path == "/v1/broken":
            return self._send(200, b"<html>", ctype="text/html")
        if self.path == "/v1/plain-error":
            return self._send(502, b"bad gateway from a proxy", ctype="text/plain")
        return self._send(404, {"error": "no such route"})

    def do_POST(self):
        body = self._body()
        Handler.seen.append(("POST", self.path, dict(self.headers), body))
        if self.path == "/v1/auth/password/login":  # the one POST without a key
            if body != {"email": "ann@example.com", "password": "correct horse"}:
                return self._send(401, {"error": "wrong email or password"})
            return self._send(200, {"token": "kite_test", "email": body["email"], "hours": 168})
        if self.headers.get("Authorization") != "Bearer kite_test":
            return self._send(401, {"error": "missing or invalid API key"})
        if self.path == "/v1/sessions":
            key = self.headers.get("Idempotency-Key")
            if key and key in Handler.made:
                return self._send(201, Handler.made[key], headers={"Idempotent-Replay": "true"})
            sess = {"id": "ses_%d" % (len(Handler.made) + 1), "workspace": body["workspace"]}
            if key:
                Handler.made[key] = sess
            return self._send(201, sess)
        if self.path == "/v1/sessions/ses_1/approvals/apr_1":
            return self._send(200, {"ok": True, "got": body})
        if self.path == "/v1/keys/key_1/budget":
            return self._send(200, body)
        if self.path == "/v1/keys":
            return self._send(201, {"key": body, "token": "kite_secret"})
        if self.path == "/v1/auth/password/change":
            return self._send(200, {"ok": True, "got": body})
        if self.path == "/v1/sessions/ses_1/machine":
            if body == {"action": "reset"}:
                return self._send(409, {"error": "a task is running in this machine; cancel it first"})
            return self._send(200, {"ok": True, "state": "asleep", "got": body})
        if self.path == "/v1/sessions/ses_1/cancel":
            return self._send(200, b"", ctype="application/json")
        return self._send(404, {"error": "no such route"})


    def do_DELETE(self):
        Handler.seen.append(("DELETE", self.path, dict(self.headers), None))
        if self.headers.get("Authorization") != "Bearer kite_test":
            return self._send(401, {"error": "missing or invalid API key"})
        if self.path.startswith("/v1/auth/signins/"):
            return self._send(200, {"ok": True})
        return self._send(404, {"error": "no such route"})


class ClientTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=cls.server.serve_forever, daemon=True).start()
        cls.url = "http://127.0.0.1:%d" % cls.server.server_address[1]

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()

    def setUp(self):
        Handler.seen.clear()
        self.kite = Kite(self.url + "/", api_key="kite_test", headers={"X-Trace": "t1"})

    def test_health_needs_no_key(self):
        self.assertEqual(Kite(self.url).health()["ok"], True)

    def test_key_headers_and_query(self):
        self.assertEqual(self.kite.list_sessions(limit=5), [{"id": "ses_1"}])
        method, path, headers, _ = Handler.seen[-1]
        self.assertEqual(path, "/v1/sessions?limit=5")
        self.assertEqual(headers["Authorization"], "Bearer kite_test")
        self.assertEqual(headers["X-Trace"], "t1")
        self.assertEqual(self.kite.request("GET", "/sessions", {"limit": 1}), [{"id": "ses_1"}])

    def test_pages(self):
        items, nxt = self.kite.sessions_page(limit=2)
        self.assertEqual((items, nxt), ([{"id": "newer"}], "c 1"))
        self.assertEqual(self.kite.sessions_page(limit=2, before=nxt), ([{"id": "older"}], None))
        self.assertEqual([s["id"] for s in self.kite.iter_sessions(page_size=2)], ["newer", "older"])
        records, nxt = self.kite.audit_page()
        self.assertEqual(self.kite.audit_page(before=nxt), ([{"id": 6}], None))
        self.assertEqual(records, [{"id": 7}])

    def test_key_in_a_tenant(self):
        self.assertEqual(self.kite.create_key("ci")["key"], {"name": "ci"})
        made = self.kite.create_key("t", role="viewer", tenant="acme")
        self.assertEqual(made["key"], {"name": "t", "role": "viewer", "tenant": "acme"})

    def test_ids_are_escaped(self):
        self.assertEqual(self.kite.get_session("ses/odd")["session"]["id"], "ses/odd")

    def test_create_session_and_idempotency(self):
        first = self.kite.create_session("/w", task="do it", mode="cheap", model=None, idempotency_key="k1")
        _, _, headers, body = Handler.seen[-1]
        self.assertEqual(body, {"workspace": "/w", "task": "do it", "mode": "cheap"})
        self.assertEqual(headers["Idempotency-Key"], "k1")
        again = self.kite.create_session("/w", task="do it", mode="cheap", idempotency_key="k1")
        self.assertEqual(again["id"], first["id"])
        other = self.kite.create_session("/w")
        self.assertNotEqual(other["id"], first["id"])
        self.assertNotIn("Idempotency-Key", Handler.seen[-1][2])

    def test_approvals_and_budget(self):
        self.assertEqual(self.kite.approve("ses_1", "apr_1", "always")["got"], {"decision": "always"})
        self.assertEqual(self.kite.deny("ses_1", "apr_1")["got"], {"decision": "deny"})
        self.assertEqual(self.kite.answer("ses_1", "apr_1", "yes")["got"], {"answer": "yes"})
        self.assertEqual(self.kite.set_key_budget("key_1", 2.5), {"budget_usd_daily": 2.5})

    def test_sign_in_and_change_password(self):
        anon = Kite(self.url)
        with self.assertRaises(KiteError) as ctx:
            anon.sign_in("ann@example.com", "wrong")
        self.assertEqual((ctx.exception.status, ctx.exception.message), (401, "wrong email or password"))
        answer = anon.sign_in("ann@example.com", "correct horse")
        self.assertEqual(answer, {"token": "kite_test", "email": "ann@example.com", "hours": 168})
        _, path, headers, _ = Handler.seen[-1]
        self.assertEqual(path, "/v1/auth/password/login")
        self.assertNotIn("Authorization", headers)
        self.assertIsNone(anon.api_key)  # the token is the caller's to use
        signed_in = Kite(self.url, api_key=answer["token"])
        self.assertEqual(signed_in.change_password("correct horse", "battery staple")["got"],
                         {"current": "correct horse", "new": "battery staple"})
        self.assertEqual(Handler.seen[-1][1], "/v1/auth/password/change")
        with self.assertRaises(KiteError) as ctx:
            anon.change_password("a", "b")
        self.assertEqual(ctx.exception.status, 401)

    def test_signins(self):
        signed_in = Kite(self.url, api_key="kite_test")
        self.assertEqual(signed_in.list_signins()[0]["device"], "Chrome on Windows")
        self.assertEqual(Handler.seen[-1][:2], ("GET", "/v1/auth/signins"))
        self.assertEqual(signed_in.end_signin("01/23"), {"ok": True})
        self.assertEqual(Handler.seen[-1][:2], ("DELETE", "/v1/auth/signins/01%2F23"))

    def test_machines(self):
        self.assertEqual(self.kite.machine("ses_1")["state"], "running")
        self.assertEqual(Handler.seen[-1][:2], ("GET", "/v1/sessions/ses_1/machine"))
        done = self.kite.machine_action("ses_1", "sleep")
        self.assertEqual((done["state"], done["got"]), ("asleep", {"action": "sleep"}))
        self.assertEqual(Handler.seen[-1][:2], ("POST", "/v1/sessions/ses_1/machine"))
        with self.assertRaises(KiteError) as ctx:
            self.kite.machine_action("ses_1", "reset")
        self.assertEqual(ctx.exception.status, 409)
        self.assertEqual(self.kite.list_machines()["machines"], [{"session_id": "ses_1", "state": "running"}])
        self.assertEqual(Handler.seen[-1][:2], ("GET", "/v1/machines"))

    def test_empty_answer_and_text_answer(self):
        self.assertIsNone(self.kite.cancel("ses_1"))
        self.assertEqual(self.kite.metrics(), "kite_runs_active 0\n")

    def test_stored_events(self):
        self.assertEqual(self.kite.events("ses_1", after=3), [{"seq": 4, "type": "done"}])

    def test_stream(self):
        got = list(self.kite.stream("ses_1", after=1))
        # seq 1 was already seen, the line that is not JSON is skipped, the
        # event name fills a missing type, and data lines are joined
        self.assertEqual([e["type"] for e in got], ["assistant", "usage", "done"])
        self.assertEqual(got[0]["data"]["content"], "hi")
        self.assertEqual(got[1]["data"]["cost_usd"], 0.5)
        self.assertEqual(Handler.seen[-1][2]["Accept"], "text/event-stream")

    def test_errors(self):
        with self.assertRaises(KiteError) as ctx:
            Kite(self.url, api_key="wrong").list_sessions()
        self.assertEqual(ctx.exception.status, 401)
        self.assertEqual(ctx.exception.message, "missing or invalid API key")
        self.assertEqual(str(ctx.exception), "401: missing or invalid API key")
        with self.assertRaises(KiteError) as ctx:
            self.kite.request("GET", "/slow")
        self.assertEqual((ctx.exception.status, ctx.exception.retry_after), (429, 30.0))
        self.assertEqual(ctx.exception.body, {"error": "rate limit exceeded"})
        with self.assertRaises(KiteError) as ctx:
            self.kite.request("GET", "/plain-error")
        self.assertEqual((ctx.exception.status, ctx.exception.message), (502, "bad gateway from a proxy"))
        with self.assertRaises(KiteError) as ctx:
            self.kite.request("GET", "/broken")
        self.assertIn("invalid JSON", ctx.exception.message)
        with self.assertRaises(KiteError) as ctx:
            list(Kite(self.url, api_key="wrong").stream("ses_1", after=1))
        self.assertEqual(ctx.exception.status, 401)


if __name__ == "__main__":
    unittest.main()
