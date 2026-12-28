# ntfy-manager

A companion service for a self-hosted [ntfy](https://ntfy.sh) server. It gives you an admin page for users and topic access, and it is the only way to publish messages, so you can apply your own publishing rules and see who sent what.

```text
Publish:    client --> ntfy-manager --> ntfy
Subscribe:  client <------------------- ntfy   (read-only login issued by the manager)
Manage:     admin  --> ntfy-manager --> ntfy
```

ntfy runs with all access denied by default. Subscribers get read-only logins for single topics, and only the manager's own account may write, so ntfy itself blocks any attempt to bypass the manager.

## What it does

- **Users:** create, list and delete subscribers; issue and reset passwords and access tokens. Credentials are shown once and never stored.
- **Topics:** create topics with long random names, or import existing ones; grant and revoke read access. Revoking ends an open subscription immediately.
- **Publishers:** API keys (stored hashed) with per-topic permission, expiry, rotation and an on/off switch. A key can belong to a user, who may own several; an owned key publishes to the topics its owner can read unless you switch it to a chosen list.
- **Publish API:** the same request format as ntfy, including JSON, attachments, actions, templates, scheduled delivery, e-mail and call forwarding, and notification updates.
- **Templates:** stored message shapes that publishers fill with a few values; shared or per topic, with an optional per-topic default and enforcement.
- **Rules:** rate limits and quotas, maximum priority, size limits, allowed features, time windows, content filters, IP allowlists and duplicate suppression. Each can apply to everything, a topic, a publisher, or one publisher on one topic.
- **Sender visibility:** show the publisher as a tag, in the title, in the message, through your own template, or not at all. Set it globally, per topic, per publisher, or per publisher and topic.
- **Audit log:** append-only record of every publish attempt and every change, with who, what, when, from where and the result. Message content is not recorded unless you switch that on.
- **Reconcile:** a scheduled comparison of the manager's records with ntfy. It repairs what the manager owns and only reports what it does not recognise.

## Requirements

- ntfy **2.39.0**. The manager uses ntfy's admin API, which is beta and undocumented, so pin the ntfy image to a version this project was tested with instead of `latest`. See "Upgrading ntfy" under [Operating it](#operating-it).
- PostgreSQL 14 or newer, with a database and login of its own for the manager.
- Docker.

## Set up

### 1. Prepare ntfy

In ntfy's `server.yml` (or the matching `NTFY_` environment variables):

```yaml
auth-file: "/var/lib/ntfy/user.db"
auth-default-access: "deny-all"   # required: nothing is readable or writable without a grant
enable-login: true
base-url: "https://ntfy.example.com"            # needed for attachments and iOS
attachment-cache-dir: "/var/cache/ntfy/attachments"   # only if you want attachments
behind-proxy: true                # if ntfy is behind a reverse proxy
```

Then create an admin account for the manager from the command line, not in the config file (accounts defined in the config file cannot be changed through the API):

```sh
docker exec -it <ntfy container> ntfy user add --role=admin ntfy-manager-admin
```

Leave ntfy's built-in SMTP server off. Mail sent to it would publish without passing through the manager.

### 2. Start the manager

```sh
cp .env.example .env      # set APP_SECRET and DB_PASSWORD
docker compose up -d --build
```

[docker-compose.yml](docker-compose.yml) starts the manager, its PostgreSQL and a nightly backup. To build only the image: `docker build -t ntfy-manager .`

| Variable | Required | Meaning |
| --- | --- | --- |
| `APP_SECRET` | yes | At least 32 characters. Encrypts the stored ntfy credentials and keys admin sessions. Generate with `openssl rand -base64 48`. |
| `DB_HOST` | yes | PostgreSQL host. The compose file defaults it to its own `postgres` service. |
| `DB_PASSWORD` | yes | Database password. No URL escaping is needed. |
| `DB_PORT` | no | Default `5432`. |
| `DB_USER` | no | Default `ntfymgr`. |
| `DB_NAME` | no | Default `ntfymgr`. |
| `DB_SSLMODE` | no | `disable`, `require`, `verify-full` and so on. Unset leaves the choice to the driver, which tries TLS first. The compose file sets `disable` for its bundled database. |
| `DATABASE_URL` | no | A full `postgres://user:password@host:5432/dbname` string. If set, it replaces all `DB_*` values. |
| `ADMIN_ADDR` | no | Listen address of the admin UI and API. Default `:8080`. |
| `PUBLISH_ADDR` | no | Listen address of the publish endpoint. Default `:8081`. |
| `TRUST_PROXY` | no | `true` to read the client address and HTTPS state from proxy headers. Default `false`. Only switch it on when both ports are reachable solely through your proxy. |
| `MAX_BODY_MB` | no | Largest publish request body. Default 20. |

### 3. Put it behind your reverse proxy

- **Publish port (8081):** expose over HTTPS, for example as `https://push.example.com`.
- **Admin port (8080):** keep on a private network or VPN. The compose file binds it to localhost.

### 4. Finish in the browser

Open the admin port. The first visitor is asked to create the administrator account; that page then closes for good, so do this before exposing the port to anyone else. Next, enter the ntfy URL and the admin login from step 1. The manager can create its own write-only publishing account, which is the recommended choice.

## Using it

**Give someone a subscription.** Create a user, create a topic, and grant the user read access. In the ntfy app the person adds the server and the username under *Settings → Manage users*, then subscribes to the topic name shown on the topic page.

**Publish.** Create a publisher, allow it on the topic, and use its key as the Bearer token. Requests look exactly like ntfy's, only the address and the credentials change:

```sh
curl -H "Authorization: Bearer nmk_..." \
     -H "Title: Deploy finished" -H "Priority: high" -H "Tags: rocket" \
     -d "Build 42 is live" \
     https://push.example.com/<ntfy topic name>
```

The key is also accepted as the password of HTTP Basic auth and in ntfy's `auth` query parameter, so tools with ntfy support, such as Uptime Kuma, work by pointing them at the publish URL.

| Request | Purpose |
| --- | --- |
| `POST` or `PUT /<topic>` | Publish; parameters as headers or query string, as in ntfy |
| `POST /` | Publish in ntfy's JSON format |
| `GET /<topic>/publish` | Publish through a webhook-style GET |
| `POST /<topic>/<sequence id>` | Publish or update a notification |
| `DELETE /<topic>/<sequence id>` | Delete a notification |
| `PUT /<topic>/<sequence id>/clear` | Mark a notification as read |

Answers are ntfy's own on success. A refused request gets a JSON error with the reason and, when a rule refused it, the rule's name. If ntfy cannot be reached the answer is `502`; a message is never reported as delivered unless ntfy accepted it.

**Let a user publish.** On the user's page, create a publisher key. By default it may publish to every topic the user can read, and follows along when you grant or revoke read access. Set the key to *Only topics I choose* to list its topics yourself. Deleting the user deletes their keys. The key is separate from the ntfy login, which stays read-only.

**Make a topic public.** A topic's page has a *Public access* card with two independent switches:

- *Public read* lets anyone who knows the topic name subscribe on ntfy without a login. Switching it off refuses new anonymous connections, but ntfy keeps anonymous subscriptions that are already open until they reconnect or ntfy restarts.
- *Public write* lets anyone who knows the topic name publish through ntfy-manager's publish address without an API key. Rules and the audit log still apply; nobody can ever publish to ntfy directly.

**Allow direct publishing to ntfy.** Normally everything is published through ntfy-manager. Where that does not fit, a topic can accept messages sent straight to the ntfy server:

- for one user: *Allow direct write* next to that user under the topic's Subscribers (or on the user's page);
- for every user with access to the topic, or for anyone with or without a login: *Direct write to ntfy* on the topic's page.

Messages sent this way never pass through ntfy-manager, so rules, sender labels and the audit log do not apply to them.

**Use message templates.** A template builds the notification from a few values, so a publisher only sends what changes. Create one on the Templates page, which shows a live preview against sample values, then name it when publishing:

```sh
curl -H "Authorization: Bearer nmk_..." \
     -d '{"service":"db-01","status":"down"}' \
     "https://<publish-address>/<topic>?template=service-alert"
```

- *Values* come from a JSON body, from query parameters (`&service=db-01`), or both; a plain text body is available as `message`. List a value on the template to make it required or give it a default.
- *Simple* syntax is `{{name}}` placeholders (`{{a.b}}` reaches into nested JSON). *Advanced* syntax is Go templates, as ntfy uses (`{{.name}}`, `{{if}}`, `{{range}}`, and the functions `upper`, `lower`, `title`, `trim`, `trunc`, `replace`, `contains`, `hasPrefix`, `hasSuffix`, `join`, `default`, `toJson`), which suits webhooks whose JSON you cannot change.
- A template is *shared* by every topic or belongs to *one topic*; a topic's own template wins over a shared one with the same name.
- A topic can have a *default template* (used when the publisher names none; `?template=no` sends a plain message instead) and can *only accept templates*, which refuses plain messages.
- Rules and the sender label apply to the finished message. A missing required value or a template error rejects the message; nothing is sent half-filled.
- A template name the manager does not know is passed on to ntfy, so ntfy's own templates (`template=yes`, `github`, ...) keep working unless the topic only accepts templates.

**Move an existing topic.** Create the topic with *Use an existing ntfy topic name* so subscribers keep their subscription, then switch whatever publishes to it over to a publisher key. Existing ntfy users can be taken over from the Reconcile page.

## How changes reach ntfy

PostgreSQL is the source of truth and ntfy holds the enforced copy. Each change is recorded as pending, applied to ntfy, then marked active. If ntfy is unreachable you get a clear error, the change stays pending, and a worker retries it every 30 seconds; every ntfy call involved is safe to repeat.

Access is revoked by deleting the grant or the user in ntfy. That is what closes open connections; a deny rule would leave them running.

Reconcile runs every 15 minutes by default:

| It finds | It does |
| --- | --- |
| A managed user missing in ntfy | Recreates it and flags it for a password reset |
| A grant missing or with the wrong permission | Restores it as read-only |
| Access on a managed user that the manager never granted | Removes it |
| ntfy's default access is not deny-all | Reports it as critical |
| Users the manager does not manage, other admins, anonymous grants | Reports them, changes nothing |

Report-only mode, the interval and audit-log retention are under Settings.

## Operating it

**Backups.** The compose file writes a compressed `pg_dump` to `./backups` every 24 hours and keeps 14 days. Copy that folder off the machine. To restore into an empty database:

```sh
gunzip -c backups/ntfymgr-<date>.sql.gz | docker compose exec -T postgres psql -U ntfymgr ntfymgr
```

Keep `APP_SECRET` with your backups. A restored database is of little use without it.

**Schema changes.** Migrations are versioned SQL files in [internal/db/migrations](internal/db/migrations), embedded in the binary and applied at start-up.

**Losing or changing `APP_SECRET`.** The app starts, says so on every page, and refuses to talk to ntfy until you enter the ntfy connection again. Nothing else is lost, but each user needs one password reset before new access tokens can be issued. To change the secret without that, stop the app and run:

```sh
docker compose run --rm -e NEW_APP_SECRET="<new secret>" ntfy-manager rotate-secret
```

Then put the new value in `.env` and start the app. Admins have to sign in again.

**Upgrading ntfy.** Every ntfy call is in [internal/ntfy/client.go](internal/ntfy/client.go). Before moving to a new ntfy version, run the end-to-end test against it as described in [test/README.md](test/README.md); if it passes, update the pinned version.

**Running more than one copy.** Not supported. Changes to ntfy are serialised inside the process and duplicate suppression is kept in memory.

## What is stored

| Data | Notes |
| --- | --- |
| Admins | Password as an argon2id hash |
| Users | Name and ntfy username. No passwords. One ntfy token per user for the manager's own use, encrypted |
| Issued access tokens | Label, hash and last four characters |
| Topics | Display name, ntfy name, owner, status |
| Read grants | Which user may subscribe to which topic, with its sync state |
| Publishers | Name, key hash, status, expiry, last use, optional owner |
| Publish permissions | Which publisher may post to which topic |
| Rules | Type, scope and configuration |
| Audit log | Append-only; a database trigger blocks changes |
| ntfy connection | URL in plain text; credentials encrypted with `APP_SECRET` |

The manager never reads or writes ntfy's own database.

## Development

```sh
go test ./...                         # unit tests
cd web && npm ci && npm run build     # build the UI into web/dist
go build -o bin/ntfy-manager ./cmd/ntfy-manager
```

For UI work, run the Go server and `npm run dev` in `web/`; set `API_URL` if the admin port is not `localhost:8080`. The full end-to-end test is described in [test/README.md](test/README.md).

| Path | Contents |
| --- | --- |
| [cmd/ntfy-manager](cmd/ntfy-manager) | Entry point; `serve`, `rotate-secret`, `version` |
| [internal/ntfy](internal/ntfy) | The only code that talks to ntfy |
| [internal/manager](internal/manager) | Users, grants, topics, retry worker, reconcile |
| [internal/publish](internal/publish) | Publish endpoint, rules, sender visibility |
| [internal/api](internal/api) | Admin API and UI serving |
| [internal/db](internal/db) | Connection and migrations |
| [web](web) | React frontend |

## Not included

Proxying subscriptions, a mobile app of its own, replacing ntfy's storage or delivery, and a login for subscribers.
