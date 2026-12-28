# Progress

Last updated 2026-12-27. Version 1 is implemented and tested. Nothing has been committed to git yet;
the owner has not asked for a commit.

## Built

- Backend (Go):
  - `cmd/ntfy-manager`: `serve` (default), `rotate-secret`, `version`.
  - `internal/config`: environment settings (`APP_SECRET`, `DB_HOST`/`DB_PORT`/`DB_USER`/`DB_PASSWORD`/`DB_NAME`/`DB_SSLMODE` or a full `DATABASE_URL` that overrides them, `ADMIN_ADDR`, `PUBLISH_ADDR`, `TRUST_PROXY`, `MAX_BODY_MB`).
  - `internal/secret`: key derivation from `APP_SECRET`, AES-256-GCM, argon2id password hashes, random names and keys.
  - `internal/db`: pool and embedded SQL migrations (`migrations/0001_init.sql`).
  - `internal/ntfy`: the only ntfy client (admin API, tokens, publish forwarding).
  - `internal/manager`: ntfy connection settings, user/grant/topic operations with pending-then-apply, retry worker, reconciler, adoption.
  - `internal/publish`: ntfy-compatible publish endpoint, rule engine, sender visibility.
  - `internal/api`: admin API (setup wizard, sessions, CRUD, audit, reconcile) and static UI serving.
  - `internal/httpx`: client IP and JSON helpers.
- Frontend (`web/`, React + TypeScript + Vite, embedded through `web/embed.go`):
  setup wizard, login, dashboard, users, topics, publishers, rules, audit log, reconcile, settings.
- Deployment: `Dockerfile` (one image, about 31 MB), `docker-compose.yml` (manager, PostgreSQL, nightly backup), `.env.example`.
- Docs: `README.md`, `test/README.md`.

## Verified

- `go test ./...`: unit tests for rules, parsing, sender visibility, topic names, encryption.
- `test/run-e2e.sh`: builds the image and runs `test/e2e.py`, 187 checks against ntfy 2.39.0. All pass.
  This covers the four "done when" criteria from the brief.
- By hand: with ntfy stopped, publishing returns 502, changes stay pending, and the worker applies them when ntfy returns.
- By hand: a wrong `APP_SECRET` is detected and reported; `rotate-secret` re-encrypts settings and user tokens.
- By hand: `docker compose up` brings up all three services and the backup job writes a dump.
- In headless Chromium: wizard, create user/topic/publisher/rule, grants, token issue, sender override, audit, reconcile, sign in and out.

## How to run things

- Tests: see `test/README.md`. The e2e script uses ports 28080, 28090 and 28091 and removes its containers afterwards.
- Local dev used ntfy on 18080, PostgreSQL on 15432, manager on 18090 (admin) and 18091 (publish). Those containers were removed at the end of the session.
- The frontend build output (`web/dist`) is ignored by git except `.gitkeep`; the Dockerfile builds it.

## Things worth knowing next time

- Labels are tied to inputs through `Field` in `web/src/ui.tsx` (`htmlFor` plus a generated id). Keep using `Field` for single controls.
- Sign-out reloads the page on purpose; clearing the query cache alone left the app on a stale screen.
- A build of the frontend empties `web/dist`; `web/public/.gitkeep` is copied back so `go:embed` always has a folder.
- A shell command containing `rm` with a variable inside a heredoc is blocked by the harness safety check. Write such files with the file tool.

## Not done, by choice

- Not deployed to the owner's live server (`ntfy.viescloud.com`); the owner said to use it only when asked.
  It still needs `auth-default-access: deny-all`, a pinned image tag, and `base-url` set.
- The owner should rotate the ntfy admin password and token that were pasted into the chat.
- Possible later work the owner mentioned or that came up: a subscriber login, running more than one instance,
  metrics, and a default audit-log retention (it is "keep forever" unless set in Settings).

## CI and Kubernetes (added 2026-12-28)

- `.gitea/workflows/` and `k8s/k8s-config.yaml` were copied from the owner's Hearth repo and adapted.
  They call shared workflows in `Viescloud-llc/workflows`; placeholders like `{{ secrets.X }}` in the k8s file
  are replaced by the deploy workflow.
- Image `viescloud/ntfy-manager`, namespace `ntfy-manager`, one LoadBalancer service: port 80 = admin, 8081 = publish.
- Deployment uses one replica and the `Recreate` strategy because of the single-instance rule.
- Needs in Gitea: variable `NTFY_MANAGER_LOAD_BALANCER_IP`, secret `NTFY_MANAGER_APP_SECRET`; database `ntfy_manager` must exist.
- Never run against the cluster by me; only YAML-parsed.
