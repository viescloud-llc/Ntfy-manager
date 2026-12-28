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

    # --- publisher keys owned by a user ---
    carol = want("create key owner", api("POST", "/api/users", {"name": "Carol Owner"}), 200)["user"]
    t1 = want("create owner topic", api("POST", "/api/topics", {"name": "Carol One"}), 200)
    t2 = want("create unrelated topic", api("POST", "/api/topics", {"name": "Carol Two"}), 200)
    want("grant owner read access", api("PUT", "/api/grants", {"user_id": carol["id"], "topic_id": t1["id"]}), 200)
    want("inherit needs an owner", api("POST", "/api/publishers", {"name": "Nobody", "topic_access": "inherit"}), 400)
    want("unknown owner refused", api("POST", "/api/publishers", {"name": "Ghost", "owner_user_id": "00000000-0000-0000-0000-000000000000"}), 400)
    made = want("create owned key", api("POST", "/api/publishers", {"name": "Carol Laptop", "owner_user_id": carol["id"]}), 200)
    owned, owned_key = made["publisher"], made["key"]
    check("owned key follows its owner by default", owned["topic_access"] == "inherit" and owned["owner_name"] == carol["ntfy_username"], owned)
    made = want("create second owned key", api("POST", "/api/publishers", {"name": "Carol Script", "owner_user_id": carol["id"], "topic_access": "explicit"}), 200)
    strict, strict_key = made["publisher"], made["key"]
    detail = want("user detail lists its keys", api("GET", f"/api/users/{carol['id']}"), 200)
    check("user owns two keys", sorted(p["name"] for p in detail["publishers"]) == ["Carol Laptop", "Carol Script"], detail["publishers"])
    detail = want("key detail lists inherited topics", api("GET", f"/api/publishers/{owned['id']}"), 200)
    check("inherited topic is shown", [g["topic_id"] for g in detail["inherited"]] == [t1["id"]] and detail["publisher"]["topic_count"] == 1, detail)

    def send(k, t, text=b"owned"):
        return call(plain, "POST", f"{PUBLISH}/{t['ntfy_name']}", headers=bearer(k), raw=text)

    want("owned key publishes to the owner's topic", send(owned_key, t1), 200)
    want("owned key is refused elsewhere", send(owned_key, t2), 403)
    want("explicit key does not follow the owner", send(strict_key, t1), 403)
    want("allow explicit key on one topic", api("PUT", "/api/permissions", {"publisher_id": strict["id"], "topic_id": t2["id"]}), 200)
    want("explicit key publishes where listed", send(strict_key, t2), 200)
    want("extra topic on a following key", api("PUT", "/api/permissions", {"publisher_id": owned["id"], "topic_id": t2["id"]}), 200)
    want("following key also uses listed topics", send(owned_key, t2), 200)
    want("remove the extra topic", api("DELETE", f"/api/permissions/{owned['id']}/{t2['id']}"), 200)
    entry = next(e for e in audit(action="publish", limit=50) if e["actor_name"] == "Carol Laptop" and e["result"] == "ok" and e["target_id"] == t1["id"])
    check("publish is logged with the owner", entry["detail"].get("owner") == carol["ntfy_username"] and entry["detail"].get("access") == "inherited", entry)
    want("switch key to explicit", api("PATCH", f"/api/publishers/{owned['id']}", {"topic_access": "explicit"}), 200)
    want("explicit switch stops inherited access", send(owned_key, t1), 403)
    back = want("switch key back to inherit", api("PATCH", f"/api/publishers/{owned['id']}", {"topic_access": "inherit"}), 200)
    check("other edits keep the owner", back["owner_user_id"] == carol["id"] and
          want("rename key", api("PATCH", f"/api/publishers/{owned['id']}", {"description": "laptop"}), 200)["topic_access"] == "inherit")
    want("inherited access is back", send(owned_key, t1), 200)
    want("revoke owner's read access", api("DELETE", f"/api/grants/{carol['id']}/{t1['id']}"), 200)
    want("key loses the topic with its owner", send(owned_key, t1), 403)
    want("grant owner again", api("PUT", "/api/grants", {"user_id": carol["id"], "topic_id": t1["id"]}), 200)
    want("key regains the topic with its owner", send(owned_key, t1), 200)
    freed = want("remove the owner from a key", api("PATCH", f"/api/publishers/{strict['id']}", {"owner_user_id": None}), 200)
    check("key without owner is explicit", freed["owner_user_id"] is None and freed["topic_access"] == "explicit", freed)
    want("delete key owner", api("DELETE", f"/api/users/{carol['id']}"), 200)
    want("owned key is gone with its owner", api("GET", f"/api/publishers/{owned['id']}"), 404)
    want("deleted owner's key no longer works", send(owned_key, t1), 401)
    want("unowned key survives", api("GET", f"/api/publishers/{strict['id']}"), 200)

    # --- public topics ---
    pub_topic = want("create topic to open up", api("POST", "/api/topics", {"name": "Public Board"}), 200)
    pname = pub_topic["ntfy_name"]
    anon_read = lambda: call(plain, "GET", f"{NTFY}/{pname}/json?poll=1")
    keyless = lambda text=b"from anyone", t=pname: call(plain, "POST", f"{PUBLISH}/{t}", raw=text)
    want("topic is closed to anonymous readers", anon_read(), 403)
    want("topic is closed to keyless publishing", keyless(), 401)
    opened = want("enable public read", api("PATCH", f"/api/topics/{pub_topic['id']}", {"public_read": True}), 200)
    check("public read is recorded and confirmed", opened["public_read"] and opened["public_read_synced"] and not opened["public_write"], opened)
    want("anyone can now read the topic", anon_read(), 200)
    want("other topics stay closed", call(plain, "GET", f"{NTFY}/{t2['ntfy_name']}/json?poll=1"), 403)
    want("public read alone does not allow keyless publishing", keyless(), 401)
    want("nobody can publish to ntfy directly", call(plain, "POST", f"{NTFY}/{pname}", raw=b"direct"), 403)
    report = want("connection test with a public topic", api("POST", "/api/settings/ntfy/test", conn), 200)
    check("public topic is not reported as a problem", not any(pname in w for w in report.get("warnings") or []), report)
    run = want("reconcile with a public topic", api("POST", "/api/reconcile/run"), 200)
    check("reconcile accepts the public topic", not any(pname in f["subject"] for f in run["findings"]), run["findings"])
    want("tamper: remove anonymous access", ntfy_admin("DELETE", "/v1/users/access", {"username": "*", "topic": pname}), 200)
    want("anonymous access is gone", anon_read(), 403)
    run = want("reconcile after tampering", api("POST", "/api/reconcile/run"), 200)
    check("public read repaired", any(f["kind"] == "public_topic" and f["repaired"] for f in run["findings"]), run["findings"])
    want("anonymous access is back", anon_read(), 200)

    opened = want("enable public write", api("PATCH", f"/api/topics/{pub_topic['id']}", {"public_write": True}), 200)
    check("public write is recorded, public read kept", opened["public_write"] and opened["public_read"], opened)
    anon_stream = Stream(pname, {})
    time.sleep(0.5)
    want("anyone can publish without a key", keyless(), 200)
    check("anonymous subscriber receives it", anon_stream.wait_message(1))
    want("a wrong key is still refused", call(plain, "POST", f"{PUBLISH}/{pname}", headers=bearer("nmk_nope_nope"), raw=b"x"), 401)
    want("keyless delete is refused", call(plain, "DELETE", f"{PUBLISH}/{pname}/abc"), 401)
    want("keyless publishing elsewhere is refused", keyless(t=t2["ntfy_name"]), 401)
    entry = next(e for e in audit(action="publish", limit=50) if e["target_id"] == pub_topic["id"] and e["result"] == "ok")
    check("keyless publish is logged as anonymous", entry["actor_type"] == "anonymous" and entry["detail"].get("access") == "public", entry)
    limit = want("rate limit on the public topic", api("POST", "/api/rules", {"name": "public cap", "type": "rate_limit", "topic_id": pub_topic["id"],
                 "config": {"limit": 2, "window_seconds": 60, "scope": "topic"}}), 200)
    want("second keyless message passes", keyless(), 200)
    want("rules apply to keyless publishing", keyless(), 429)
    want("remove the cap", api("DELETE", f"/api/rules/{limit['id']}"), 200)

    want("disable public read", api("PATCH", f"/api/topics/{pub_topic['id']}", {"public_read": False}), 200)
    # ntfy 2.39.0 does not close an anonymous stream that is already open (it only does that for
    # user accounts), so only new connections are checked here.
    want("anonymous readers are refused again", anon_read(), 403)
    want("disable public write", api("PATCH", f"/api/topics/{pub_topic['id']}", {"public_write": False}), 200)
    want("keyless publishing is refused again", keyless(), 401)
    want("enable public read once more", api("PATCH", f"/api/topics/{pub_topic['id']}", {"public_read": True}), 200)
    want("delete the public topic", api("DELETE", f"/api/topics/{pub_topic['id']}"), 200)
    want("deleted topic is closed to everyone", anon_read(), 403)
    everyone = next(u for u in ntfy_admin("GET", "/v1/users", None)[1] if u["username"] == "*")
    check("no anonymous grant is left behind", not any(g["topic"] == pname for g in everyone.get("grants") or []), everyone)
    check("audit log has topic.public_read", any(e["action"] == "topic.public_read" for e in audit(limit=200)))

    # --- direct write to ntfy ---
    dw = want("create topic for direct write", api("POST", "/api/topics", {"name": "Direct Board"}), 200)
    dname = dw["ntfy_name"]
    dan = want("create direct writer", api("POST", "/api/users", {"name": "Dan Direct"}), 200)
    eve = want("create plain reader", api("POST", "/api/users", {"name": "Eve Reader"}), 200)
    dan_auth = basic(dan["user"]["ntfy_username"], dan["password"])
    eve_auth = basic(eve["user"]["ntfy_username"], eve["password"])
    for u in (dan, eve):
        want("grant read access", api("PUT", "/api/grants", {"user_id": u["user"]["id"], "topic_id": dw["id"]}), 200)
    direct = lambda headers=None, t=dname: call(plain, "POST", f"{NTFY}/{t}", headers=headers, raw=b"direct")
    want("a reader cannot publish on ntfy", direct(dan_auth), 403)
    g = want("allow one user to write directly", api("PATCH", f"/api/grants/{dan['user']['id']}/{dw['id']}", {"can_write": True}), 200)
    check("grant records direct write and is settled", g["can_write"] and g["status"] == "active", g)
    want("that user can publish on ntfy", direct(dan_auth), 200)
    want("that user can still read", call(plain, "GET", f"{NTFY}/{dname}/json?poll=1", headers=dan_auth), 200)
    want("that user cannot publish to other topics", direct(dan_auth, t2["ntfy_name"]), 403)
    want("other users still cannot publish", direct(eve_auth), 403)
    want("anonymous still cannot publish", direct(), 403)
    run = want("reconcile with a direct writer", api("POST", "/api/reconcile/run"), 200)
    check("reconcile leaves the direct writer alone", run["repaired"] == 0, run["findings"])
    want("tamper: downgrade the writer", ntfy_admin("PUT", "/v1/users/access", {"username": dan["user"]["ntfy_username"], "topic": dname, "permission": "read-only"}), 200)
    run = want("reconcile after downgrade", api("POST", "/api/reconcile/run"), 200)
    check("write permission repaired", any(f["kind"] == "wrong_permission" and f["repaired"] for f in run["findings"]), run["findings"])
    want("writer can publish again", direct(dan_auth), 200)
    want("take direct write away", api("PATCH", f"/api/grants/{dan['user']['id']}/{dw['id']}", {"can_write": False}), 200)
    want("writer is a reader again", direct(dan_auth), 403)
    want("and can still read", call(plain, "GET", f"{NTFY}/{dname}/json?poll=1", headers=dan_auth), 200)

    want("bad direct write mode refused", api("PATCH", f"/api/topics/{dw['id']}", {"direct_write": "sometimes"}), 400)
    t = want("direct write for all users of the topic", api("PATCH", f"/api/topics/{dw['id']}", {"direct_write": "users"}), 200)
    check("mode is recorded and settled", t["direct_write"] == "users" and t["public_read_synced"], t)
    want("every user of the topic can publish", direct(eve_auth), 200)
    want("so can the other one", direct(dan_auth), 200)
    want("anonymous cannot", direct(), 403)
    late = want("create a later user", api("POST", "/api/users", {"name": "Late Joiner"}), 200)
    late_auth = basic(late["user"]["ntfy_username"], late["password"])
    want("user without access cannot publish", direct(late_auth), 403)
    want("grant the later user", api("PUT", "/api/grants", {"user_id": late["user"]["id"], "topic_id": dw["id"]}), 200)
    want("a user granted later can publish too", direct(late_auth), 200)

    t = want("direct write for everyone", api("PATCH", f"/api/topics/{dw['id']}", {"direct_write": "everyone"}), 200)
    want("anonymous can publish on ntfy", direct(), 200)
    want("anonymous still cannot read", call(plain, "GET", f"{NTFY}/{dname}/json?poll=1"), 403)
    want("users can still publish", direct(eve_auth), 200)
    want("add public read on top", api("PATCH", f"/api/topics/{dw['id']}", {"public_read": True}), 200)
    want("anonymous can read and write", call(plain, "GET", f"{NTFY}/{dname}/json?poll=1"), 200)
    want("anonymous write kept", direct(), 200)
    run = want("reconcile with open topic", api("POST", "/api/reconcile/run"), 200)
    check("open topic needs no repair and no warning", run["repaired"] == 0 and not any(dname in f["subject"] for f in run["findings"]), run["findings"])
    want("direct write off again", api("PATCH", f"/api/topics/{dw['id']}", {"direct_write": "off"}), 200)
    want("anonymous can no longer publish", direct(), 403)
    want("users can no longer publish", direct(eve_auth), 403)
    want("public read survives", call(plain, "GET", f"{NTFY}/{dname}/json?poll=1"), 200)
    want("direct write for everyone once more", api("PATCH", f"/api/topics/{dw['id']}", {"direct_write": "everyone", "public_read": False}), 200)
    want("delete the open topic", api("DELETE", f"/api/topics/{dw['id']}"), 200)
    want("deleted topic takes no anonymous messages", direct(), 403)
    want("nor from its former users", direct(eve_auth), 403)
    acts = {e["action"] for e in audit(limit=200)}
    check("audit log has direct write changes", {"grant.direct_write", "topic.direct_write"} <= acts, sorted(acts))

    # --- message templates ---
    tt = want("create topic for templates", api("POST", "/api/topics", {"name": "Template Board"}), 200)
    made = want("create template publisher", api("POST", "/api/publishers", {"name": "Tpl Bot"}), 200)
    tkey = made["key"]
    want("allow template publisher", api("PUT", "/api/permissions", {"publisher_id": made["publisher"]["id"], "topic_id": tt["id"]}), 200)

    def last_message(topic=None):
        topic = topic or tt["ntfy_name"]
        req = urllib.request.Request(f"{NTFY}/{topic}/json?poll=1&since=all", headers=basic(NTFY_USER, NTFY_PASS))
        with plain.open(req, timeout=30) as resp:
            lines = [json.loads(line) for line in resp.read().decode().splitlines() if line.strip()]
        return [m for m in lines if m.get("event") == "message"][-1]

    def tsend(query="", body=None, headers=None, raw=None):
        data = raw if raw is not None else (json.dumps(body).encode() if body is not None else None)
        return call(plain, "POST", f"{PUBLISH}/{tt['ntfy_name']}{query}", headers={**bearer(tkey), **(headers or {})}, raw=data)

    simple = {"name": "service-alert", "syntax": "simple", "title": "{{service}} is {{status}}", "message": "{{details}}",
              "priority": "{{level}}", "tags": "bell, {{service}}",
              "variables": [{"name": "service", "required": True}, {"name": "status", "default": "unknown"},
                            {"name": "details", "default": "No details."}],
              "sample": {"service": "db-01", "status": "down"}}
    want("template name is checked", api("POST", "/api/templates", {**simple, "name": "Bad Name"}), 400)
    want("reserved template name refused", api("POST", "/api/templates", {**simple, "name": "yes"}), 400)
    want("broken advanced template refused", api("POST", "/api/templates", {"name": "broken", "syntax": "advanced", "title": "{{.x"}), 400)
    shared = want("create shared template", api("POST", "/api/templates", simple), 200)
    check("template is shared and enabled", shared["topic_id"] is None and shared["enabled"], shared)
    want("duplicate template name refused", api("POST", "/api/templates", simple), 400)
    pv = want("preview a template", api("POST", "/api/templates/preview", {"template": simple, "input": simple["sample"]}), 200)
    check("preview renders", pv["rendered"]["title"] == "db-01 is down" and pv["rendered"]["message"] == "No details.", pv)
    pv = want("preview with a missing value", api("POST", "/api/templates/preview", {"template": simple, "input": {}}), 200)
    check("preview reports the missing value", "service" in pv.get("error", ""), pv)

    want("publish with a template", tsend("?template=service-alert", {"service": "db", "status": "down", "details": "disk full", "level": "high"}), 200)
    got = last_message()
    check("template built the notification", got.get("title") == "db is down" and got["message"] == "disk full" and got.get("priority") == 4
          and got.get("tags") == ["bell", "db"], got)
    rejected = want("missing required value is refused", tsend("?template=service-alert", {"status": "down"}), 400)
    check("refusal names the value", "service" in rejected["error"], rejected)
    want("values as query parameters", tsend("?template=service-alert&service=web"), 200)
    got = last_message()
    check("defaults fill in the rest", got.get("title") == "web is unknown" and got["message"] == "No details.", got)
    want("template named in a header", tsend("", {"service": "mail", "status": "slow"}, {"X-Template": "service-alert"}), 200)
    check("header form works", last_message().get("title") == "mail is slow")
    want("template with the JSON publish format", call(plain, "POST", f"{PUBLISH}/?template=service-alert", headers=bearer(tkey),
         raw=json.dumps({"topic": tt["ntfy_name"], "service": "api", "status": "up"}).encode()), 200)
    check("JSON publish format works", last_message().get("title") == "api is up")
    entry = next(e for e in audit(action="publish", limit=20) if e["target_id"] == tt["id"] and e["result"] == "ok")
    check("audit entry names the template", entry["detail"].get("template") == "service-alert", entry)

    clamp = want("priority cap on the template topic", api("POST", "/api/rules", {"name": "tpl cap", "type": "max_priority", "topic_id": tt["id"],
                 "config": {"max": 3, "mode": "clamp"}}), 200)
    want("publish above the cap", tsend("?template=service-alert", {"service": "db", "level": "urgent"}), 200)
    check("rules apply to the rendered message", last_message().get("priority", 3) == 3, last_message())
    want("remove the cap", api("DELETE", f"/api/rules/{clamp['id']}"), 200)

    own = want("create a topic's own template", api("POST", "/api/templates", {**simple, "topic_id": tt["id"], "title": "TOPIC {{service}}"}), 200)
    want("publish with the same name", tsend("?template=service-alert", {"service": "db"}), 200)
    check("the topic's own template wins", last_message().get("title") == "TOPIC db")
    want("another topic cannot default to it", api("PATCH", f"/api/topics/{t2['id']}", {"default_template_id": own["id"]}), 400)

    advanced = want("create advanced template", api("POST", "/api/templates", {"name": "build", "syntax": "advanced",
                    "title": "{{.repo | upper}}{{if .failed}} FAILED{{end}}",
                    "message": "{{range .commits}}- {{.msg}}{{\"\\n\"}}{{end}}{{.missing}}",
                    "priority": "{{if .failed}}urgent{{end}}"}), 200)
    t = want("make it the topic's default", api("PATCH", f"/api/topics/{tt['id']}", {"default_template_id": advanced["id"]}), 200)
    check("default template recorded", t["default_template_id"] == advanced["id"] and not t["require_template"], t)
    want("publish values only", tsend("", {"repo": "app", "failed": True, "commits": [{"msg": "one"}, {"msg": "two"}]}), 200)
    got = last_message()
    check("default template applied", got.get("title") == "APP FAILED" and got["message"] == "- one\n- two" and got.get("priority") == 5, got)
    want("opt out of the default", tsend("?template=no", raw=b"plain text"), 200)
    check("plain message passes when not enforced", last_message()["message"] == "plain text")
    want("another template can still be named", tsend("?template=service-alert", {"service": "db"}), 200)
    check("named template beats the default", last_message().get("title") == "TOPIC db")

    t = want("enforce templates on the topic", api("PATCH", f"/api/topics/{tt['id']}", {"require_template": True}), 200)
    check("enforcement recorded", t["require_template"] and t["default_template_id"] == advanced["id"], t)
    want("opting out is refused", tsend("?template=no", raw=b"plain text"), 400)
    want("unknown template is refused", tsend("?template=nope", {"a": 1}), 400)
    want("ntfy's inline templating is refused", tsend("?template=yes&title={{.a}}", {"a": 1}), 400)
    want("the default still works", tsend("", {"repo": "lib"}), 200)
    check("enforced default applied", last_message().get("title") == "LIB")
    want("disable the default template", api("PUT", f"/api/templates/{advanced['id']}", {**advanced, "enabled": False}), 200)
    want("a disabled template is not used", tsend("", {"repo": "lib"}), 400)
    want("delete the default template", api("DELETE", f"/api/templates/{advanced['id']}"), 200)
    t = want("topic after template deletion", api("GET", f"/api/topics/{tt['id']}"), 200)["topic"]
    check("default is cleared with the template", t["default_template_id"] is None, t)
    want("stop enforcing", api("PATCH", f"/api/topics/{tt['id']}", {"require_template": False}), 200)
    want("plain messages work again", tsend("", raw=b"back to normal"), 200)
    check("plain message delivered", last_message()["message"] == "back to normal")
    listed = want("list templates", api("GET", "/api/templates"), 200)
    check("both remaining templates are listed", sorted(x["topic_id"] is None for x in listed) == [False, True], listed)
    acts = {e["action"] for e in audit(limit=200)}
    check("audit log has template changes", {"template.create", "template.update", "template.delete"} <= acts, sorted(acts))

    # --- editing tokens ---
    tok_user = want("create user for token edits", api("POST", "/api/users", {"name": "Token Tina"}), 200)
    tid = tok_user["user"]["id"]
    issued = want("issue token to edit", api("POST", f"/api/users/{tid}/tokens", {"label": "phone"}), 200)
    tok_auth = bearer(issued["token"])
    want("empty label refused", api("PATCH", f"/api/users/{tid}/tokens/{issued['record']['id']}", {"label": " "}), 400)
    want("past expiry refused", api("PATCH", f"/api/users/{tid}/tokens/{issued['record']['id']}", {"label": "x", "expires_at": "2020-01-01T00:00:00Z"}), 400)
    edited = want("edit token label and expiry", api("PATCH", f"/api/users/{tid}/tokens/{issued['record']['id']}",
                  {"label": "tablet", "expires_at": "2031-05-06T07:08:09Z"}), 200)
    check("record updated", edited["label"] == "tablet" and edited["expires_at"].startswith("2031-05-06"), edited)
    acct = want("edited token still works", call(plain, "GET", f"{NTFY}/v1/account", headers=tok_auth), 200)
    mine = next(t for t in acct["tokens"] if t["token"] == issued["token"])
    check("ntfy has the new label and expiry", mine["label"] == "tablet" and mine["expires"] == 1935817689, mine)
    edited = want("clear the expiry", api("PATCH", f"/api/users/{tid}/tokens/{issued['record']['id']}", {"label": "tablet", "expires_at": None}), 200)
    acct = want("token works after clearing", call(plain, "GET", f"{NTFY}/v1/account", headers=tok_auth), 200)
    mine = next(t for t in acct["tokens"] if t["token"] == issued["token"])
    check("expiry cleared in both places", edited["expires_at"] is None and not mine.get("expires"), mine)
    check("audit log has user.token.update", any(e["action"] == "user.token.update" for e in audit(limit=50)))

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
    # Asked for one action at a time: the run writes more entries than one page of the log holds.
    for expected in ("setup.first_admin", "user.create", "grant.create", "grant.revoke", "topic.delete", "publisher.rotate_key",
                     "rule.create", "reconcile.repair", "user.adopt", "user.token.issue", "settings.ntfy"):
        check(f"audit log has {expected}", len(audit(action=expected, limit=1)) == 1)
    want("logout", api("POST", "/api/logout"), 200)
    want("API is closed after logout", api("GET", "/api/users"), 401)
    want("wrong login refused", api("POST", "/api/login", {"username": "root", "password": "wrong password!"}), 401)
    want("login works", api("POST", "/api/login", {"username": "root", "password": "correct horse battery"}), 200)
    want("API open after login", api("GET", "/api/dashboard"), 200)

    print(f"\nall {passed} checks passed")


if __name__ == "__main__":
    main()
