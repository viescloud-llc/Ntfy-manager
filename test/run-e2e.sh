#!/usr/bin/env bash
# Builds the Docker image and runs the end-to-end test against it, with a throwaway ntfy and
# PostgreSQL. Nothing outside the containers and network it creates is touched.
#
#   test/run-e2e.sh                 # test against the pinned ntfy version
#   NTFY_VERSION=v2.40.0 test/run-e2e.sh   # try another ntfy version before upgrading
#   SKIP_BUILD=1 test/run-e2e.sh    # reuse an existing ntfy-manager:e2e image
set -euo pipefail
cd "$(dirname "$0")/.."

NTFY_VERSION="${NTFY_VERSION:-v2.39.0}"
PREFIX="nm-e2e"
NET="$PREFIX-net"
ADMIN_PORT="${ADMIN_PORT:-28090}"
PUBLISH_PORT="${PUBLISH_PORT:-28091}"
NTFY_PORT="${NTFY_PORT:-28080}"
# Deliberately full of characters that would break a hand-written connection URL.
DB_PASSWORD='e2e:p@ss/word?#'

cleanup() {
  docker rm -f "$PREFIX-manager" "$PREFIX-ntfy" "$PREFIX-pg" >/dev/null 2>&1 || true
  docker network rm "$NET" >/dev/null 2>&1 || true
}
trap cleanup EXIT
cleanup

if [ -z "${SKIP_BUILD:-}" ]; then
  echo "== building image"
  docker build -q -t ntfy-manager:e2e .
fi

echo "== starting ntfy $NTFY_VERSION and PostgreSQL"
docker network create "$NET" >/dev/null
docker run -d --name "$PREFIX-pg" --network "$NET" \
  -e POSTGRES_USER=ntfymgr -e POSTGRES_PASSWORD="$DB_PASSWORD" -e POSTGRES_DB=ntfymgr postgres:16-alpine \
  -c log_lock_waits=on -c deadlock_timeout=1s -c log_min_duration_statement=1000 >/dev/null
# The data directory is a tmpfs: ntfy needs it to exist, and the test needs it empty.
docker run -d --name "$PREFIX-ntfy" --network "$NET" -p "$NTFY_PORT:80" --tmpfs /var/lib/ntfy \
  -e NTFY_BASE_URL="http://localhost:$NTFY_PORT" \
  -e NTFY_AUTH_FILE=/var/lib/ntfy/user.db \
  -e NTFY_AUTH_DEFAULT_ACCESS=deny-all \
  -e NTFY_CACHE_FILE=/var/lib/ntfy/cache.db \
  -e NTFY_ATTACHMENT_CACHE_DIR=/var/lib/ntfy/attachments \
  -e NTFY_ENABLE_LOGIN=true \
  "binwiederhier/ntfy:$NTFY_VERSION" serve >/dev/null

wait_for() { # url
  for _ in $(seq 1 60); do
    if curl -fsS -o /dev/null "$1" 2>/dev/null; then return 0; fi
    sleep 1
  done
  echo "timed out waiting for $1" >&2
  return 1
}
wait_for "http://localhost:$NTFY_PORT/v1/health"
docker exec -e NTFY_PASSWORD=adminpass123 "$PREFIX-ntfy" ntfy user add --role=admin mgradmin

echo "== starting ntfy-manager"
docker run -d --name "$PREFIX-manager" --network "$NET" -p "$ADMIN_PORT:8080" -p "$PUBLISH_PORT:8081" \
  -e APP_SECRET=e2e-secret-e2e-secret-e2e-secret-e2e-secret \
  -e DB_HOST="$PREFIX-pg" -e DB_PASSWORD="$DB_PASSWORD" -e DB_SSLMODE=disable \
  ntfy-manager:e2e >/dev/null
if ! wait_for "http://localhost:$ADMIN_PORT/healthz"; then
  docker logs "$PREFIX-manager" >&2
  exit 1
fi

echo "== running the end-to-end test"
status=0
ADMIN_URL="http://localhost:$ADMIN_PORT" PUBLISH_URL="http://localhost:$PUBLISH_PORT" \
  NTFY_URL="http://localhost:$NTFY_PORT" NTFY_INTERNAL_URL="http://$PREFIX-ntfy:80" \
  python3 test/e2e.py || status=$?
# An audit entry that could not be written is a failure even when every request succeeded.
if docker logs "$PREFIX-manager" 2>&1 | grep -q "audit: could not record"; then
  echo "FAIL  the manager could not write an audit entry" >&2
  status=1
fi
if [ "$status" -ne 0 ]; then
  echo "== slow or blocked statements in PostgreSQL" >&2
  docker logs "$PREFIX-pg" 2>&1 | grep -E "duration:|still waiting|acquired|Process holding|DETAIL|CONTEXT|STATEMENT" | tail -30 >&2 || true
  echo "== manager log" >&2
  docker logs --tail 40 "$PREFIX-manager" >&2
fi
exit "$status"
