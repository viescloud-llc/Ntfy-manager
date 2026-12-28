# Tests

## Unit tests

```sh
go test ./...
```

They cover the rule engine, request parsing and rendering, sender visibility, topic names, and encryption. They need no database and no ntfy.

## End-to-end test

```sh
test/run-e2e.sh
```

The script builds the Docker image, starts it with a throwaway ntfy and PostgreSQL, and runs [e2e.py](e2e.py) against the real HTTP ports. It needs Docker, `curl` and Python 3, and it removes its containers when it ends. It prints one line per check and stops at the first failure.

What it checks:

- the first-run wizard, and that it cannot be used twice;
- a new user can subscribe straight away, cannot publish to ntfy directly, and cannot read other topics;
- an authorised publisher's message arrives on an open subscription; unauthorised, unauthenticated and malformed requests are refused; all of them are in the audit log;
- every publish format: headers, JSON, webhook GET, attachment upload, templates, sequence IDs;
- every sender visibility mode and every rule type;
- key expiry, rotation and disabling;
- reconcile repairs a removed grant, an extra grant and a deleted user, and leaves unmanaged users alone;
- adopting an existing ntfy user;
- revoking a grant or a token, and deleting a topic or a user, ends open subscriptions.

## Before upgrading ntfy

The manager depends on ntfy's undocumented admin API, so run the test against the new version first:

```sh
NTFY_VERSION=v2.40.0 test/run-e2e.sh
```

If every check passes, the new version is safe to pin. If one fails, the change needed is in [internal/ntfy/client.go](../internal/ntfy/client.go); that file is the only place that calls ntfy.

## Running the test against your own instances

`e2e.py` reads `ADMIN_URL`, `PUBLISH_URL`, `NTFY_URL`, `NTFY_INTERNAL_URL` (how the manager reaches ntfy, if different), `NTFY_ADMIN_USER` and `NTFY_ADMIN_PASS`. It expects a manager with an empty database and an ntfy that has only the admin user. It creates and deletes users and topics, so never point it at a server that is in use.
