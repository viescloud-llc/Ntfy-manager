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
