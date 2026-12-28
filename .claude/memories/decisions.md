# Decisions

Agreed with the owner on 2026-12-27, before implementation started.

## Product

- ntfy-manager sits beside a self-hosted ntfy. It manages users and read access, and it is the only path for publishing.
- ntfy runs with `auth-default-access: deny-all`. Subscribers connect straight to ntfy with read-only credentials.
- Version 1 has an admin-only web frontend. A subscriber login may come later, so users are modelled separately from admins.
- The first visit to a fresh install shows a one-time wizard that creates the first admin, then asks for the ntfy connection.
- The ntfy URL and credentials are entered in the UI and stored encrypted in PostgreSQL, not in environment variables.
- `APP_SECRET` (environment variable, required) derives the encryption key and the session key.
- Existing ntfy users and topics are never touched unless the admin adopts or imports them.

## Stack

- Go backend, PostgreSQL through pgx, plain SQL migrations embedded in the binary.
- React + TypeScript + Vite frontend, embedded in the Go binary.
- One Dockerfile, one image, one process. Two ports: admin (UI and admin API) and publish.
- TLS is terminated by the owner's reverse proxy. The live server is behind Cloudflare.

## Features the owner asked for

- Subscriber credentials: both password and ntfy access tokens, shown once.
- Publish API: ntfy-compatible, addressed by the generated topic name, Bearer key.
- Every ntfy publish feature is passed through; rules can switch each one off.
- Sender visibility: hidden, tag, title prefix, title suffix, body footer, body header, custom template.
  Set globally, per topic, per publisher, or per publisher and topic; the most specific one wins.
- Rules: rate limit and quota, maximum priority, size limits, allowed features, time windows,
  content filters, IP allowlist, duplicate suppression. Key expiry is a publisher attribute.
- Reconciliation: repairs what the manager owns, only reports what it does not recognise. Can be set to report-only.

## Design choices made during implementation

- The manager keeps one ntfy access token per managed user (label `ntfy-manager`), encrypted with `APP_SECRET`.
  It uses that token to issue and revoke the user's other tokens without ever storing or changing the password.
  Adopted users have no such token until their password is reset once through the manager.
- Issued subscriber tokens are stored only as a SHA-256 hash plus a short hint.
- Publisher API keys look like `nmk_<id>_<secret>` and are stored as a SHA-256 hash.
- Rate limits are counted from the audit log, so they survive restarts.
- All ntfy calls live in `internal/ntfy`. Nothing else talks to ntfy.
- The manager is meant to run as a single instance; ntfy changes are serialised in-process.

## Owner's environment

- Live ntfy: `https://ntfy.viescloud.com`, Docker, image tag `latest` (should be pinned), behind Cloudflare.
- On 2026-12-27 it had one user (`admin`), no grants, and anonymous access set to read-only.
  That must become deny-all before the manager's guarantees hold.
- Topics already in use there: `test`, `Uptime-Kuma`, `affiliate-marketing-dev`, `v-service-dev`,
  `v-service-prod`, `vgame-server-prod`. They can be imported under their existing names.
- Development and tests use a local throwaway ntfy and PostgreSQL, never the live server, unless the owner says so.

## Publisher keys owned by users (2026-12-28)

- Owner asked for users to own several publisher keys, inheriting the owner's topics by default "unless admin set explicit".
- `publishers.owner_user_id` (nullable, ON DELETE CASCADE) and `publishers.topic_access` (`inherit` | `explicit`), migration `0002_publisher_owner.sql`.
- `inherit` = topics with an *active* read grant for the owner, plus any explicit permissions on the key (additive; they also carry sender overrides).
  `explicit` = only listed topics. Keys without an owner are always `explicit`. `all_topics` is unchanged and separate.
- Checked at publish time, so granting/revoking read access changes publish access at once. Keys of a user in `pending_delete` are refused.
- Deleting or releasing a user deletes their keys (cascade). The ntfy login itself stays read-only; the key is still a separate credential.
- Publish audit entries of owned keys carry `owner`, `owner_id`, and `access: inherited` in the detail.

## Public topics (2026-12-28)

- Owner asked for a button on a topic to enable public read and/or write.
- Public read = ntfy "everyone" read-only grant on that topic, synced like other ntfy changes (`topics.public_read`, `public_read_synced`, `public_read_error`; worker retries; reconciler repairs and no longer flags these grants).
- Public write = keyless publishing **through the manager's publish port** (`topics.public_write`), never an ntfy write grant, so rules, sender labels and the audit log still apply and "only the manager writes" holds. My interpretation; told the owner.
- Keyless senders: actor type `anonymous`, id/name `anonymous` (one shared rate-limit bucket), publisher-scoped rules do not apply, delete/clear not allowed, a wrong key is still 401.
- Migration `0003_public_topics.sql`.

## Direct write to ntfy (2026-12-28)

- Owner asked for a per-topic flag letting "all or a specific user" publish straight to ntfy, bypassing the manager, for flexibility.
- Specific user: `grants.can_write` → that grant is `read-write` in ntfy (set via `PATCH /api/grants/{user}/{topic}`).
- Topic-wide: `topics.direct_write` = `off` | `users` (every grant on the topic becomes read-write) | `everyone` (also an ntfy everyone write grant; combined with public read into read-only / write-only / read-write). "all" was ambiguous, so both readings are offered.
- A changed permission re-sends the grant through the usual pending_grant path; the anonymous part reuses `public_read_synced`. Reconciler compares against the wanted permission instead of always read-only.
- Direct messages are invisible to the manager: no rules, sender label or audit entry. This is a deliberate, owner-requested exception to "only the manager writes".
- Direct write needs a read grant (it is read-write); there is no write-only-for-a-user option.
- Migration `0004_direct_write.sql`.

## Message templates (2026-12-28)

- Owner asked for templates where a publisher sends minimal values; consulted first, then answered: support both own scripts and third-party webhooks, a per-topic flag to enforce templates, and both shared and per-topic templates.
- Rendered in the manager (`internal/publish/template.go`), not by ntfy, so rules and sender labels see the finished message. Table `templates`, migration `0005_templates.sql`; topics got `default_template_id` and `require_template`.
- Two syntaxes: `simple` (`{{name}}`, dotted paths) and `advanced` (Go text/template with a small safe function set, missing values print nothing). Limits: 16 KB per field source, 1 MB input, 64 KB per rendered field.
- Called ntfy-style: `?template=<name>` / `X-Template`. Values = query params, overridden by a JSON object body; text body becomes `message`. Template output overrides header/param values only where non-empty.
- Lookup: topic's own template by name, then shared. No name → topic default. `template=no|none` opts out. Unknown names and `template=yes` pass through to ntfy unless the topic requires templates (then 400).
- Errors (missing required value, render error) reject with 400; audit detail carries `template`, never the values.
- Preview endpoint `POST /api/templates/preview` renders unsaved templates for the editor.
- Not built (offered as later): starter templates for GitHub/Grafana/etc., version history, restricting templates per publisher.

## Browser checks

- Playwright scripts live in the session scratchpad and are lost between sessions; a throwaway stack needs ntfy too because the setup wizard requires a connection. Inputs are `width: 100%`, so side-by-side inputs in a `.row` need explicit flex styles.

## Editing tokens and keys; audit write hardening (2026-12-28)

- Owner asked to edit "the obvious values" of access tokens and publisher keys. Tokens: label and expiry via `PATCH /api/users/{id}/tokens/{token}` (ntfy `PATCH /v1/account/token` as the user; the token value is unchanged). Publisher keys already had an edit form on their own page; the user page now has Edit and Disable/Enable per key.
- While testing: about one e2e run in two lost an audit entry ("audit: could not record ... context deadline exceeded") after exactly 5 s. PostgreSQL logged no slow or blocked statement, so the wait was on the client side (getting a connection). Cause not proven; a 5 s stall in Docker's name lookup for a new pool connection is my best guess.
- Hardening: audit insert now waits 20 s and tries twice; pool keeps at least 4 connections open and allows 16. `test/run-e2e.sh` now fails a run if the manager logs a lost audit entry, and prints PostgreSQL's slow/blocked statements on failure.
- The e2e audit checks ask per action now, because a run writes more than 200 entries.
