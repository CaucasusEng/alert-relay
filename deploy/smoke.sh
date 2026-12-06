#!/bin/sh
# deploy/smoke.sh - end-to-end smoke test of the container image through Compose
# (used by `make docker-smoke` and the `docker` CI job).
#
# Builds the image, creates a throwaway deploy/.env with freshly generated secrets,
# seeds a dev endpoint (DEV ONLY command, fake bot token) into the SQLite variant,
# starts it, waits for /readyz and POSTs the Alertmanager fixture: HTTP 202 expected.
# It tears everything down (containers, volumes, the generated .env) on exit and
# refuses to run if deploy/.env already exists, so it never overwrites real settings.
#
# Needs: docker with the compose plugin, curl. Run from the repository root.
set -eu

COMPOSE_FILE=${COMPOSE_FILE:-deploy/docker-compose.yml}
SERVICE=${SERVICE:-alert-relay-sqlite}
VERSION=${ALERT_RELAY_VERSION:-smoke}
PORT=${HTTP_PORT:-18080}
ADMIN_PORT_SMOKE=${ADMIN_PORT:-18081}
FIXTURE=${FIXTURE:-testdata/alertmanager/v4_firing.json}
ENV_FILE=$(dirname "$COMPOSE_FILE")/.env

if [ -e "$ENV_FILE" ]; then
  echo "smoke: $ENV_FILE exists; refusing to overwrite it (move it away first)" >&2
  exit 1
fi
[ -f "$FIXTURE" ] || { echo "smoke: fixture $FIXTURE not found (run from the repository root)" >&2; exit 1; }

export ALERT_RELAY_VERSION=$VERSION
export HTTP_PORT=$PORT
export ADMIN_PORT=$ADMIN_PORT_SMOKE
export ADMIN_PUBLIC_URL=http://localhost:$ADMIN_PORT_SMOKE
compose() { docker compose -f "$COMPOSE_FILE" "$@"; }

cleanup() {
  rc=$?
  if [ "$rc" -ne 0 ]; then compose logs --no-color --tail=100 "$SERVICE" >&2 || true; fi
  compose --profile sqlite --profile redis down -v --remove-orphans >/dev/null 2>&1 || true
  rm -f "$ENV_FILE"
  exit "$rc"
}
trap cleanup EXIT INT TERM

# Built with plain docker (not `compose build`) because Compose refuses to read the
# file until the required secrets exist, and those are generated with this image.
image=alert-relay:$VERSION
echo "smoke: building image $image"
docker build -f deploy/Dockerfile -t "$image" --build-arg "VERSION=$VERSION" .

hash=$(printf 'smoke-test-password\n' | docker run --rm -i "$image" hash-password)
key=$(docker run --rm "$image" gen-key)
{
  printf "ADMIN_PASSWORD_HASH='%s'\n" "$hash"
  printf 'CRYPTO_KEY_K1=%s\n' "$key"
  # Only the Postgres variant uses this; it is embedded in a DSN, so keep it
  # URL-safe (letters and digits only).
  printf 'POSTGRES_PASSWORD=%s\n' "$(printf '%s' "$key" | tr -dc 'a-zA-Z0-9' | cut -c1-32)"
  # Only the Redis variant uses this one; letters and digits keep it URL-safe.
  printf 'REDIS_PASSWORD=%s\n' "$(printf 'r%s' "$key" | tr -dc 'a-zA-Z0-9' | cut -c1-32)"
} >"$ENV_FILE"
chmod 600 "$ENV_FILE"

echo "smoke: seeding a dev endpoint (fake bot token)"
# The SQLite variant has no dependencies. Any other variant needs its database up:
# without --no-deps, compose run starts and waits for the depends_on services.
nodeps=--no-deps
[ "$SERVICE" = alert-relay-sqlite ] || nodeps=
seed=$(compose run --rm $nodeps -T -e ALERT_RELAY_ALLOW_DEV=1 -e ALERT_RELAY_DEV_BOT_TOKEN=123456789:AAH-smoke_test_fake_token_0123456789 \
  "$SERVICE" dev seed --chat-id 1 2>/dev/null)
secret=$(printf '%s\n' "$seed" | sed -n 's/^secret: *\([^ ]*\).*/\1/p')
url=$(printf '%s\n' "$seed" | sed -n 's/^url: *\([^ ]*\).*/\1/p')
path=/webhook/${url#*/webhook/}
[ -n "$secret" ] && [ "$path" != "/webhook/$url" ] || { echo "smoke: could not parse dev seed output" >&2; exit 1; }

echo "smoke: starting $SERVICE"
compose up -d "$SERVICE"
base=http://127.0.0.1:$PORT
i=0
until curl -fsS -o /dev/null "$base/readyz"; do
  i=$((i + 1))
  [ "$i" -le 60 ] || { echo "smoke: /readyz never became ready" >&2; exit 1; }
  sleep 1
done

echo "smoke: POST $path"
code=$(curl -sS -o /dev/null -w '%{http_code}' -X POST "$base$path" \
  -H "Authorization: Bearer $secret" -H 'Content-Type: application/json' \
  --data-binary "@$FIXTURE")
[ "$code" = 202 ] || { echo "smoke: expected 202, got $code" >&2; exit 1; }

echo "smoke: admin is on its own port only"
admin=http://127.0.0.1:$ADMIN_PORT_SMOKE
code=$(curl -sS -o /dev/null -w '%{http_code}' "$admin/login")
[ "$code" = 200 ] || { echo "smoke: admin /login on :$ADMIN_PORT_SMOKE expected 200, got $code" >&2; exit 1; }
code=$(curl -sS -o /dev/null -w '%{http_code}' "$base/login")
[ "$code" = 404 ] || { echo "smoke: /login on the webhook port expected 404, got $code" >&2; exit 1; }
code=$(curl -sS -o /dev/null -w '%{http_code}' "$base/api/v1/meta")
[ "$code" = 404 ] || { echo "smoke: /api/v1/meta on the webhook port expected 404, got $code" >&2; exit 1; }

echo "smoke: container health"
cid=$(compose ps -q "$SERVICE")
i=0
until [ "$(docker inspect -f '{{.State.Health.Status}}' "$cid")" = healthy ]; do
  i=$((i + 1))
  [ "$i" -le 40 ] || { echo "smoke: container never became healthy" >&2; exit 1; }
  sleep 2
done
echo "smoke: OK (readyz ready, webhook 202, admin only on its own port, healthcheck healthy)"
