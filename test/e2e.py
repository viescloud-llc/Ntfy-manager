#!/usr/bin/env python3
"""End-to-end test of ntfy-manager against a real ntfy server.

Needs a freshly started manager with an empty database, and an ntfy server running with
auth-default-access=deny-all that has an admin user. See test/README.md for how to start them.

Environment:
  ADMIN_URL    manager admin API      (default http://localhost:18090)
  PUBLISH_URL  manager publish port   (default http://localhost:18091)
  NTFY_URL     ntfy server            (default http://localhost:18080)
  NTFY_INTERNAL_URL  the address the manager uses for ntfy, if different (default NTFY_URL)
  NTFY_ADMIN_USER / NTFY_ADMIN_PASS   ntfy admin login (default mgradmin / adminpass123)
"""
import base64
import http.cookiejar
import json
import os
import sys
import threading
import time
import urllib.error
import urllib.request

ADMIN = os.environ.get("ADMIN_URL", "http://localhost:18090")
PUBLISH = os.environ.get("PUBLISH_URL", "http://localhost:18091")
NTFY = os.environ.get("NTFY_URL", "http://localhost:18080")
# How the manager itself reaches ntfy, when that differs from how this script does.
NTFY_INTERNAL = os.environ.get("NTFY_INTERNAL_URL", NTFY)
NTFY_USER = os.environ.get("NTFY_ADMIN_USER", "mgradmin")
NTFY_PASS = os.environ.get("NTFY_ADMIN_PASS", "adminpass123")

jar = http.cookiejar.CookieJar()
session = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))
plain = urllib.request.build_opener()
passed = 0


def call(opener, method, url, body=None, headers=None, raw=None):
    headers = dict(headers or {})
    data = raw
    if body is not None:
        data = json.dumps(body).encode()
        headers.setdefault("Content-Type", "application/json")
    req = urllib.request.Request(url, data=data, method=method, headers=headers)
    try:
        with opener.open(req, timeout=30) as resp:
            status, text = resp.status, resp.read().decode()
    except urllib.error.HTTPError as e:
        status, text = e.code, e.read().decode()
    try:
        return status, json.loads(text) if text else None
    except ValueError:
        return status, text


def api(method, path, body=None):
    return call(session, method, ADMIN + path, body, {"X-Requested-With": "e2e"})


def basic(user, password):
    return {"Authorization": "Basic " + base64.b64encode(f"{user}:{password}".encode()).decode()}


def bearer(token):
    return {"Authorization": "Bearer " + token}


def check(name, cond, info=""):
    global passed
    if not cond:
        print(f"FAIL  {name}  {info}")
        sys.exit(1)
    passed += 1
    print(f"ok    {name}")


def want(name, result, status):
    check(name, result[0] == status, f"expected HTTP {status}, got {result[0]}: {result[1]}")
    return result[1]


class Stream:
    """An open ntfy subscription, as the phone app would hold."""

    def __init__(self, topic, headers):
        self.events, self.closed, self.error = [], threading.Event(), None
        req = urllib.request.Request(f"{NTFY}/{topic}/json", headers=headers)
        self.resp = plain.open(req, timeout=60)
        threading.Thread(target=self._read, daemon=True).start()

    def _read(self):
        try:
            for line in self.resp:
                if line.strip():
                    self.events.append(json.loads(line))
        except Exception as e:  # noqa: BLE001
            self.error = e
        self.closed.set()

    def messages(self):
        return [e for e in self.events if e.get("event") == "message"]

    def wait_message(self, count, timeout=10):
        end = time.time() + timeout
        while time.time() < end and len(self.messages()) < count:
            time.sleep(0.1)
        return len(self.messages()) >= count


def audit(**params):
    query = "&".join(f"{k}={v}" for k, v in params.items())
    return api("GET", "/api/audit?" + query)[1]["entries"]


def main():
    # --- first-run wizard ---
    state = want("state before setup", call(session, "GET", ADMIN + "/api/state"), 200)
    check("setup is required on a fresh install", state["setup_required"] is True)
    want("API is closed before login", api("GET", "/api/users"), 401)
    want("setup rejects a weak password", api("POST", "/api/setup", {"username": "root", "password": "short"}), 400)
    want("changing requests need the CSRF header",
         call(session, "POST", ADMIN + "/api/setup", {"username": "root", "password": "correct horse battery"}), 403)
    want("setup creates the first admin", api("POST", "/api/setup", {"username": "root", "password": "correct horse battery"}), 200)
    want("setup cannot run twice", api("POST", "/api/setup", {"username": "evil", "password": "correct horse battery"}), 409)
    state = want("state after setup", api("GET", "/api/state"), 200)
    check("wizard logs the new admin in", state["authenticated"] and not state["ntfy_configured"])

    want("user creation needs the ntfy connection first", api("POST", "/api/users", {"name": "Early"}), 409)

    # --- ntfy connection ---
    conn = {"base_url": NTFY_INTERNAL, "public_url": NTFY, "admin": {"username": NTFY_USER, "password": "wrong"}, "publisher_mode": "auto"}
    rep = want("connection test runs", api("POST", "/api/settings/ntfy/test", conn), 200)
    check("connection test reports bad credentials", rep["ok"] is False and rep["errors"])
    conn["admin"]["password"] = NTFY_PASS
    rep = want("connection test with good credentials", api("POST", "/api/settings/ntfy/test", conn), 200)
    check("connection test passes", rep["ok"] and rep["default_access"] == "deny-all", rep)
    rep = want("connection is saved", api("PUT", "/api/settings/ntfy", conn), 200)
    check("connection saved ok", rep["ok"], rep)
    shown = want("connection settings readable", api("GET", "/api/settings/ntfy"), 200)
    check("public URL is what subscribers are shown", shown["settings"]["public_url"] == NTFY, shown["settings"])
    check("stored settings expose no secrets", "password" not in json.dumps(shown) and "token" not in json.dumps(shown["settings"]))

    # --- users, topics, grants ---
    made = want("create user", api("POST", "/api/users", {"name": "Alice Example"}), 200)
    alice, alice_pw = made["user"], made["password"]
    check("user is active and has a one-time password", alice["status"] == "active" and len(alice_pw) >= 20)
    topic = want("create topic", api("POST", "/api/topics", {"name": "Server Alerts"}), 200)
    other = want("create second topic", api("POST", "/api/topics", {"name": "Private Other"}), 200)
    check("topic name is generated and unguessable", topic["ntfy_name"].startswith("server-alerts-") and len(topic["ntfy_name"]) > 30)
    grant = want("grant read access", api("PUT", "/api/grants", {"user_id": alice["id"], "topic_id": topic["id"]}), 200)
    check("grant is active", grant["status"] == "active")

    auth = basic(alice["ntfy_username"], alice_pw)
    want("new user can read the granted topic (no ntfy restart)", call(plain, "GET", f"{NTFY}/{topic['ntfy_name']}/json?poll=1", headers=auth), 200)
    want("user cannot read another topic", call(plain, "GET", f"{NTFY}/{other['ntfy_name']}/json?poll=1", headers=auth), 403)
    want("user cannot publish directly to ntfy", call(plain, "POST", f"{NTFY}/{topic['ntfy_name']}", headers=auth, raw=b"bypass"), 403)
    want("anonymous cannot publish directly to ntfy", call(plain, "POST", f"{NTFY}/{topic['ntfy_name']}", raw=b"bypass"), 403)
    want("anonymous cannot read from ntfy", call(plain, "GET", f"{NTFY}/{topic['ntfy_name']}/json?poll=1"), 403)

    # --- access tokens ---
    issued = want("issue access token", api("POST", f"/api/users/{alice['id']}/tokens", {"label": "phone"}), 200)
    token = issued["token"]
    want("token can read the granted topic", call(plain, "GET", f"{NTFY}/{topic['ntfy_name']}/json?poll=1", headers=bearer(token)), 200)
    reset = want("reset password", api("POST", f"/api/users/{alice['id']}/reset-password"), 200)
    want("old password stops working", call(plain, "GET", f"{NTFY}/{topic['ntfy_name']}/json?poll=1", headers=auth), 401)
    auth = basic(alice["ntfy_username"], reset["password"])
    want("new password works", call(plain, "GET", f"{NTFY}/{topic['ntfy_name']}/json?poll=1", headers=auth), 200)

    # --- publishers ---
    made = want("create publisher", api("POST", "/api/publishers", {"name": "CI Bot"}), 200)
    pub, key = made["publisher"], made["key"]
    made = want("create second publisher", api("POST", "/api/publishers", {"name": "Stranger"}), 200)
    stranger_key = made["key"]
    listed = want("list publishers", api("GET", "/api/publishers"), 200)
    check("publisher keys are never returned again", key not in json.dumps(listed) and "key_hash" not in json.dumps(listed))
    want("allow publisher on topic", api("PUT", "/api/permissions", {"publisher_id": pub["id"], "topic_id": topic["id"]}), 200)

    stream = Stream(topic["ntfy_name"], bearer(token))
    time.sleep(0.5)
    target = f"{PUBLISH}/{topic['ntfy_name']}"
    sent = want("authorised publisher delivers", call(plain, "POST", target, headers={**bearer(key), "Title": "Deploy", "Priority": "high", "Tags": "rocket"}, raw=b"build 42 is live"), 200)
    check("ntfy accepted the message", sent["message"] == "build 42 is live" and sent["title"] == "Deploy" and sent["priority"] == 4)
    check("message reaches the open subscription", stream.wait_message(1) and stream.messages()[0]["message"] == "build 42 is live")

    want("publishing without a key is rejected", call(plain, "POST", target, raw=b"x"), 401)
    want("publishing with a wrong key is rejected", call(plain, "POST", target, headers=bearer(key[:-3] + "zzz"), raw=b"x"), 401)
    want("publisher without permission is rejected", call(plain, "POST", target, headers=bearer(stranger_key), raw=b"x"), 403)
    want("unknown topic looks the same as a forbidden one", call(plain, "POST", f"{PUBLISH}/does-not-exist", headers=bearer(key), raw=b"x"), 403)
    want("publisher cannot post to a topic it was not given", call(plain, "POST", f"{PUBLISH}/{other['ntfy_name']}", headers=bearer(key), raw=b"x"), 403)
    want("key as Basic password works (ntfy style)", call(plain, "POST", target, headers=basic("", key), raw=b"basic auth"), 200)

    log = audit(action="publish")
    check("delivered message is logged", any(e["result"] == "ok" and e["actor_name"] == "CI Bot" for e in log))
    check("rejected publish is logged", any(e["result"] == "rejected" and e["actor_name"] == "Stranger" for e in log))
    check("anonymous attempt is logged", any(e["result"] == "rejected" and e["actor_type"] == "anonymous" for e in log))
    check("message content is not stored by default", "build 42" not in json.dumps(log))

    # --- publish formats ---
    j = want("JSON publish", call(plain, "POST", PUBLISH + "/", headers=bearer(key), body={
        "topic": topic["ntfy_name"], "title": "Jsön title", "message": "line one\nline two", "tags": ["a", "b"], "priority": 2,
        "click": "https://example.com", "actions": [{"action": "view", "label": "Open", "url": "https://example.com"}]}), 200)
    check("JSON fields survive", j["title"] == "Jsön title" and j["message"] == "line one\nline two" and j["tags"] == ["a", "b"]
          and j["priority"] == 2 and j["click"] == "https://example.com" and j["actions"][0]["label"] == "Open", j)
    g = want("webhook-style GET publish", call(plain, "GET", f"{target}/publish?message=hook&title=Hook&auth=" +
             base64.urlsafe_b64encode(f"Bearer {key}".encode()).decode().rstrip("=")), 200)
    check("GET publish delivered", g["message"] == "hook" and g["title"] == "Hook")
    a = want("attachment upload", call(plain, "PUT", target, headers={**bearer(key), "Filename": "report.bin", "Message": "see file"}, raw=bytes(range(256)) * 20), 200)
    check("attachment stored with its message", a["attachment"]["name"] == "report.bin" and a["attachment"]["size"] == 5120 and a["message"] == "see file", a)
    t = want("templated publish", call(plain, "POST", target, headers={**bearer(key), "X-Template": "yes", "X-Title": "{{.app}} down", "X-Message": "code {{.code}}"}, raw=b'{"app":"api","code":503}'), 200)
    check("template rendered by ntfy", t["title"] == "api down" and t["message"] == "code 503", t)
    s1 = want("publish with sequence ID", call(plain, "POST", f"{target}/job1", headers=bearer(key), raw=b"step 1"), 200)
    check("sequence ID kept", s1.get("sequence_id") == "job1")
    d = want("delete by sequence ID", call(plain, "DELETE", f"{target}/job1", headers=bearer(key)), 200)
    check("delete event emitted", d["event"] == "message_delete")
    want("a sequence ID cannot alter the forwarded path", call(plain, "DELETE", f"{target}/..%2F..", headers=bearer(key)), 404)
    want("an invalid sequence ID is rejected", call(plain, "DELETE", f"{target}/bad.id!", headers=bearer(key)), 400)
    want("invalid priority is rejected clearly", call(plain, "POST", target, headers={**bearer(key), "Priority": "bogus"}, raw=b"x"), 400)

    # --- sender visibility ---
    want("set topic sender mode", api("PATCH", f"/api/topics/{topic['id']}", {"sender": {"mode": "title_prefix"}}), 200)
    v = want("publish with title prefix", call(plain, "POST", target, headers={**bearer(key), "Title": "Disk"}, raw=b"90% full"), 200)
    check("title shows the sender", v["title"] == "[CI Bot] Disk", v)
    v = want("publish without a title", call(plain, "POST", target, headers=bearer(key), raw=b"no title"), 200)
    check("topic name is used as the title", v["title"] == "[CI Bot] Server Alerts", v)
    want("override sender per publisher+topic", api("PUT", "/api/permissions", {"publisher_id": pub["id"], "topic_id": topic["id"],
         "sender": {"mode": "custom", "title": "{title} via {publisher}", "message": "{message}\n(sent by {publisher})", "tag": "from-{publisher}"}}), 200)
    v = want("publish with custom template", call(plain, "POST", target, headers={**bearer(key), "Title": "T"}, raw=b"body"), 200)
    check("custom template applied", v["title"] == "T via CI Bot" and v["message"] == "body\n(sent by CI Bot)" and "from-CI-Bot" in v["tags"], v)
    want("back to hidden", api("PUT", "/api/permissions", {"publisher_id": pub["id"], "topic_id": topic["id"], "sender": {"mode": "hidden"}}), 200)

    # --- rules ---
    def rule(name, rtype, config, **scope):
        return want(f"create rule: {name}", api("POST", "/api/rules", {"name": name, "type": rtype, "config": config, **scope}), 200)

    want("bad rule config is refused", api("POST", "/api/rules", {"name": "x", "type": "max_priority", "config": {"max": 9, "mode": "clamp"}}), 400)
    r1 = rule("clamp priority", "max_priority", {"max": 3, "mode": "clamp"}, topic_id=topic["id"])
    v = want("publish urgent", call(plain, "POST", target, headers={**bearer(key), "Priority": "urgent"}, raw=b"loud"), 200)
    check("priority clamped", v.get("priority", 3) == 3, v)
    want("switch rule to reject", api("PATCH", f"/api/rules/{r1['id']}", {"config": {"max": 3, "mode": "reject"}}), 200)
    v = want("urgent now rejected", call(plain, "POST", target, headers={**bearer(key), "Priority": "urgent"}, raw=b"loud"), 403)
    check("rejection names the rule", v["rule"] == "clamp priority")
    want("disable rule", api("PATCH", f"/api/rules/{r1['id']}", {"enabled": False}), 200)
    want("disabled rule no longer applies", call(plain, "POST", target, headers={**bearer(key), "Priority": "urgent"}, raw=b"loud"), 200)

    r2 = rule("no attachments or email", "features", {"deny": ["attachment_upload", "email", "click"], "mode": "strip"}, publisher_id=pub["id"])
    v = want("click is stripped", call(plain, "POST", target, headers={**bearer(key), "Click": "https://example.com"}, raw=b"x1"), 200)
    check("click removed", "click" not in v, v)
    want("upload cannot be stripped, so it is rejected", call(plain, "PUT", target, headers={**bearer(key), "Filename": "a.bin"}, raw=bytes(5000)), 403)
    want("delete rule", api("DELETE", f"/api/rules/{r2['id']}"), 200)

    r3 = rule("content filter", "content_filter", {"patterns": ["password\\s*[:=]"], "fields": ["title", "message"], "mode": "deny", "case_insensitive": True})
    want("forbidden content rejected", call(plain, "POST", target, headers=bearer(key), raw=b"PASSWORD: hunter2"), 403)
    want("delete rule", api("DELETE", f"/api/rules/{r3['id']}"), 200)

    r4 = rule("size", "size_limit", {"max_message_bytes": 10})
    want("oversized message rejected", call(plain, "POST", target, headers=bearer(key), raw=b"this is too long"), 413)
    want("delete rule", api("DELETE", f"/api/rules/{r4['id']}"), 200)

    r5 = rule("ip allowlist", "ip_allowlist", {"cidrs": ["203.0.113.0/24"]})
    want("foreign address rejected", call(plain, "POST", target, headers=bearer(key), raw=b"x2"), 403)
    want("delete rule", api("DELETE", f"/api/rules/{r5['id']}"), 200)

    r6 = rule("dedupe", "dedupe", {"window_seconds": 60})
    want("first copy delivered", call(plain, "POST", target, headers=bearer(key), raw=b"same message"), 200)
    want("duplicate suppressed", call(plain, "POST", target, headers=bearer(key), raw=b"same message"), 409)
    want("delete rule", api("DELETE", f"/api/rules/{r6['id']}"), 200)

    r7 = rule("closed window", "time_window", {"timezone": "UTC", "days": [], "start": "00:00", "end": "23:59", "mode": "deny"})
    if time.gmtime().tm_hour != 23 or time.gmtime().tm_min != 59:
        want("publishing blocked inside a deny window", call(plain, "POST", target, headers=bearer(key), raw=b"x3"), 403)
    want("delete rule", api("DELETE", f"/api/rules/{r7['id']}"), 200)

    delivered = sum(1 for e in audit(action="publish", limit=200) if e["action"] == "publish" and e["result"] == "ok" and e["actor_name"] == "CI Bot")
    r8 = rule("rate limit", "rate_limit", {"limit": delivered + 1, "window_seconds": 3600, "scope": "publisher"}, publisher_id=pub["id"])
    want("last message inside the limit", call(plain, "POST", target, headers=bearer(key), raw=b"within limit"), 200)
    want("rate limit reached", call(plain, "POST", target, headers=bearer(key), raw=b"over limit"), 429)
    want("delete rule", api("DELETE", f"/api/rules/{r8['id']}"), 200)

    # --- publisher lifecycle ---
    want("disable publisher", api("PATCH", f"/api/publishers/{pub['id']}", {"status": "disabled"}), 200)
    want("disabled publisher rejected", call(plain, "POST", target, headers=bearer(key), raw=b"x"), 401)
    want("expire publisher", api("PATCH", f"/api/publishers/{pub['id']}", {"status": "active", "expires_at": "2020-01-01T00:00:00Z"}), 200)
    want("expired key rejected", call(plain, "POST", target, headers=bearer(key), raw=b"x"), 401)
    want("clear expiry", api("PATCH", f"/api/publishers/{pub['id']}", {"expires_at": None}), 200)
    rotated = want("rotate key", api("POST", f"/api/publishers/{pub['id']}/rotate-key"), 200)
    want("old key rejected after rotation", call(plain, "POST", target, headers=bearer(key), raw=b"x"), 401)
    key = rotated["key"]
    want("new key works", call(plain, "POST", target, headers=bearer(key), raw=b"rotated"), 200)
    want("disable topic", api("PATCH", f"/api/topics/{topic['id']}", {"status": "disabled"}), 200)
    want("disabled topic rejects publishing", call(plain, "POST", target, headers=bearer(key), raw=b"x"), 403)
    want("enable topic", api("PATCH", f"/api/topics/{topic['id']}", {"status": "active"}), 200)
    want("admin test message", api("POST", f"/api/topics/{topic['id']}/test", {}), 200)

    # --- reconciliation ---
    def ntfy_admin(method, path, body):
        return call(plain, method, NTFY + path, body, basic(NTFY_USER, NTFY_PASS))

    want("tamper: remove the grant behind the manager's back", ntfy_admin("DELETE", "/v1/users/access", {"username": alice["ntfy_username"], "topic": topic["ntfy_name"]}), 200)
    want("tamper: add a grant the manager never made", ntfy_admin("PUT", "/v1/users/access", {"username": alice["ntfy_username"], "topic": other["ntfy_name"], "permission": "read-write"}), 200)
    want("tamper: create an unmanaged user", ntfy_admin("POST", "/v1/users", {"username": "legacy-bob", "password": "legacy-pass-123"}), 200)
    want("tamper: give it access", ntfy_admin("PUT", "/v1/users/access", {"username": "legacy-bob", "topic": "old-topic", "permission": "read-write"}), 200)
    run = want("run reconcile", api("POST", "/api/reconcile/run"), 200)
    kinds = {f["kind"]: f for f in run["findings"]}
    check("missing grant repaired", kinds.get("missing_grant", {}).get("repaired") is True, run["findings"])
    check("extra grant removed", kinds.get("extra_grant", {}).get("repaired") is True, run["findings"])
    check("unmanaged user only reported", kinds.get("unmanaged_user", {}).get("repaired") is False, run["findings"])
    want("grant works again after repair", call(plain, "GET", f"{NTFY}/{topic['ntfy_name']}/json?poll=1", headers=auth), 200)
    want("extra access is gone after repair", call(plain, "GET", f"{NTFY}/{other['ntfy_name']}/json?poll=1", headers=auth), 403)
    want("unmanaged user left untouched", call(plain, "GET", f"{NTFY}/old-topic/json?poll=1", headers=basic("legacy-bob", "legacy-pass-123")), 200)
    run = want("second reconcile", api("POST", "/api/reconcile/run"), 200)
    check("second run has nothing to repair", run["repaired"] == 0, run["findings"])

    unmanaged = want("list unmanaged users", api("GET", "/api/reconcile/unmanaged"), 200)
    check("unmanaged user listed", [u["username"] for u in unmanaged] == ["legacy-bob"], unmanaged)
    adopted = want("adopt unmanaged user", api("POST", "/api/reconcile/adopt", {"username": "legacy-bob", "name": "Bob"}), 200)
    check("adoption imported the topic", any("old-topic" in c for c in adopted["changes"]), adopted)
    want("adopted user can still read", call(plain, "GET", f"{NTFY}/old-topic/json?poll=1", headers=basic("legacy-bob", "legacy-pass-123")), 200)
    want("adopted user can no longer publish directly", call(plain, "POST", f"{NTFY}/old-topic", headers=basic("legacy-bob", "legacy-pass-123"), raw=b"x"), 403)
    want("token for adopted user needs a password reset first", api("POST", f"/api/users/{adopted['user']['id']}/tokens", {"label": "x"}), 400)

    want("tamper: delete a managed user in ntfy", ntfy_admin("DELETE", "/v1/users", {"username": alice["ntfy_username"]}), 200)
    run = want("reconcile after user loss", api("POST", "/api/reconcile/run"), 200)
    check("missing user queued for recreation", any(f["kind"] == "missing_user" and f["repaired"] for f in run["findings"]), run["findings"])
    for _ in range(40):
        u = api("GET", f"/api/users/{alice['id']}")[1]
        if u["user"]["status"] == "active" and all(g["status"] == "active" for g in u["grants"]):
            break
        time.sleep(0.5)
    check("user recreated and flagged for a password reset", u["user"]["status"] == "active" and u["user"]["needs_reset"], u["user"])
    check("old tokens were dropped from the record", u["tokens"] == [])
    reset = want("reset password after recreation", api("POST", f"/api/users/{alice['id']}/reset-password"), 200)
    auth = basic(alice["ntfy_username"], reset["password"])
    want("recreated user can read its topic again", call(plain, "GET", f"{NTFY}/{topic['ntfy_name']}/json?poll=1", headers=auth), 200)
    issued = want("issue a new token", api("POST", f"/api/users/{alice['id']}/tokens", {"label": "phone 2"}), 200)
    token = issued["token"]

    # --- revocation ends open subscriptions ---
    stream = Stream(topic["ntfy_name"], bearer(token))
    time.sleep(0.5)
    want("publish before revoke", call(plain, "POST", target, headers=bearer(key), raw=b"before revoke"), 200)
    check("subscriber receives it", stream.wait_message(1))
    want("revoke token", api("DELETE", f"/api/users/{alice['id']}/tokens/{issued['record']['id']}"), 200)
    want("revoked token is refused", call(plain, "GET", f"{NTFY}/{topic['ntfy_name']}/json?poll=1", headers=bearer(token)), 401)

    stream = Stream(topic["ntfy_name"], auth)
    time.sleep(0.5)
    want("revoke read access", api("DELETE", f"/api/grants/{alice['id']}/{topic['id']}"), 200)
    check("revoking ends the open subscription", stream.closed.wait(5))
    want("publish after revoke", call(plain, "POST", target, headers=bearer(key), raw=b"after revoke"), 200)
    time.sleep(0.5)
    check("revoked subscriber got nothing more", all(m["message"] != "after revoke" for m in stream.messages()))
    want("revoked user cannot reconnect", call(plain, "GET", f"{NTFY}/{topic['ntfy_name']}/json?poll=1", headers=auth), 403)

    # --- deletion ---
    want("grant again", api("PUT", "/api/grants", {"user_id": alice["id"], "topic_id": topic["id"]}), 200)
    stream = Stream(topic["ntfy_name"], auth)
    time.sleep(0.5)
    want("delete topic", api("DELETE", f"/api/topics/{topic['id']}"), 200)
    check("deleting a topic ends its subscriptions", stream.closed.wait(5))
    want("deleted topic rejects publishing", call(plain, "POST", target, headers=bearer(key), raw=b"x"), 403)
    want("delete user", api("DELETE", f"/api/users/{alice['id']}"), 200)
    want("deleted user cannot log in to ntfy", call(plain, "GET", f"{NTFY}/v1/account", headers=auth), 401)
    want("release adopted user without deleting it", api("DELETE", f"/api/users/{adopted['user']['id']}?keep_in_ntfy=true"), 200)
    want("released user still exists in ntfy", call(plain, "GET", f"{NTFY}/v1/account", headers=basic("legacy-bob", "legacy-pass-123")), 200)

    # --- admins and sessions ---
    want("wrong current password refused", api("POST", "/api/account/password", {"current_password": "nope", "new_password": "another long password"}), 400)
    want("create second admin", api("POST", "/api/admins", {"username": "second", "password": "second admin password"}), 200)
    log = audit(limit=200)
    actions = {e["action"] for e in log}
    for expected in ("setup.first_admin", "user.create", "grant.create", "grant.revoke", "topic.delete", "publisher.rotate_key",
                     "rule.create", "reconcile.repair", "user.adopt", "user.token.issue", "settings.ntfy"):
        check(f"audit log has {expected}", expected in actions, sorted(actions))
    want("logout", api("POST", "/api/logout"), 200)
    want("API is closed after logout", api("GET", "/api/users"), 401)
    want("wrong login refused", api("POST", "/api/login", {"username": "root", "password": "wrong password!"}), 401)
    want("login works", api("POST", "/api/login", {"username": "root", "password": "correct horse battery"}), 200)
    want("API open after login", api("GET", "/api/dashboard"), 200)

    print(f"\nall {passed} checks passed")


if __name__ == "__main__":
    main()
