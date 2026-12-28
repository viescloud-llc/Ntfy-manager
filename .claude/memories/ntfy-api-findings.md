# ntfy admin API findings

Verified by hand against `binwiederhier/ntfy` 2.39.0 on 2026-12-27. The admin API is beta and undocumented,
so re-check these after any ntfy upgrade.

## Admin endpoints (need an admin user, Basic or Bearer auth)

| Call | Body | Result |
|---|---|---|
| `GET /v1/users` | none | List of `{username, role, grants:[{topic, permission}]}`. The anonymous user is `*` with `default_access`. |
| `POST /v1/users` | `{username, password}` | 200. A second call returns 409, code 40901. |
| `PUT /v1/users` | `{username, password}` | 200. Changes the password. Existing tokens and open streams survive. |
| `DELETE /v1/users` | `{username}` | 200. A missing user returns 400, code 40031, "user does not exist". |
| `PUT /v1/users/access` | `{username, topic, permission}` | 200. Safe to repeat. A missing user returns 400, code 40031. |
| `DELETE /v1/users/access` | `{username, topic}` | 200. Safe to repeat. |

Permissions used: `read-only` for subscribers, `write-only` on topic `*` for the manager's publishing account.

## Tokens

- There is no admin endpoint that creates a token for another user.
- `POST /v1/account/token` with `{label, expires}` works when authenticated as the user, by password or by another token.
  `expires` is a Unix time; 0 means never. Leaving it out gives a token that expires in about three days.
- `GET /v1/account` as the user lists all of that user's tokens in full.
- `DELETE /v1/account/token` with header `X-Token: <token>` removes one.

## Revocation

- Deleting a grant closes that user's open streams on the topic within a second, for password and token logins.
- Deleting a user closes their streams as well.

## Publishing

- A user with `write-only` on `*` can publish everywhere and gets 403 on any read.
- Header values may be RFC 2047 encoded (`=?UTF-8?B?...?=`); ntfy decodes them.
- `X-Actions` accepts a JSON array as well as the short form.
- `X-Message` turns a literal `\n` into a line break. This is how a message travels when the body is an attachment.
- JSON publishing to `/` works, including `sequence_id`.
- Notification updates: `POST /<topic>/<sequence>` or header `X-Sequence-ID`; `DELETE /<topic>/<sequence>`;
  `PUT /<topic>/<sequence>/clear` or `/read`.
- Templates (`X-Template: yes` with a JSON body), `GET /<topic>/publish`, and `?up=1` all work.

## Other

- `GET /v1/health` and `GET /v1/config` are public. Neither exposes the ntfy version.
- One `PUT /v1/users` call hung for more than five seconds once and still took effect. Use generous timeouts and make retries safe.
- The container needs its data directory mounted, or it exits at start.

## Anonymous ("everyone") grants (probed 2026-12-28 on 2.39.0)

- `PUT /v1/users/access` with `username: "*"` and `permission: "read-only"` opens one topic to readers without a login; `DELETE` with the same body closes it. Both work with deny-all as default.
- Removing that grant does **not** close anonymous streams that are already open, and they keep receiving new messages. New anonymous connections get 403. (For user accounts ntfy does close streams.) Only a reconnect or an ntfy restart ends them.
