#!/usr/bin/env bash
# Runs the tests against SQLite and throwaway PostgreSQL, MySQL and stripe-mock
# containers, then checks the migrations for drift if Atlas is installed. Arguments go
# to go test. Nothing here talks to Stripe.
#
# BILLING_TEST_POSTGRES_IMAGE and BILLING_TEST_MYSQL_IMAGE choose other versions.
set -euo pipefail
cd "$(dirname "$0")/.."

ids=()
cleanup() { ((${#ids[@]} == 0)) || docker rm -f "${ids[@]}" >/dev/null; }
trap cleanup EXIT

postgres="$(docker run -d --rm --tmpfs /pgdata -e PGDATA=/pgdata -p 127.0.0.1::5432 \
  -e POSTGRES_PASSWORD=billing "${BILLING_TEST_POSTGRES_IMAGE:-postgres:16-alpine}" -c fsync=off)"
ids+=("$postgres")
mysql="$(docker run -d --rm --tmpfs /var/lib/mysql -p 127.0.0.1::3306 \
  -e MYSQL_ROOT_PASSWORD=billing "${BILLING_TEST_MYSQL_IMAGE:-mysql:8.4}")"
ids+=("$mysql")
# v0.208.0. Update it together with stripe-go.
mock="$(docker run -d --rm -p 127.0.0.1::12111 \
  stripe/stripe-mock@sha256:ecaee43a151c7313ada1c02db1ef299da6b0d1cee8f0b9414a8ac1df980c5dbf)"
ids+=("$mock")

# Both images restart the server once. Only the final one listens on TCP.
wait_for() {
  for _ in $(seq 120); do
    if "$@" >/dev/null 2>&1; then return; fi
    sleep 0.5
  done
  echo "not ready after 60 s: $*" >&2
  return 1
}
wait_for docker exec "$postgres" createdb -h 127.0.0.1 -U postgres atlas
wait_for docker exec "$mysql" mysql -h 127.0.0.1 -pbilling -e 'CREATE DATABASE atlas'

mock_url="http://$(docker port "$mock" 12111)"
wait_for curl -sS -o /dev/null "$mock_url"

postgres_address="$(docker port "$postgres" 5432)"
mysql_address="$(docker port "$mysql" 3306)"
export BILLING_TEST_REQUIRE_ALL=1
export BILLING_TEST_POSTGRES_DSN="postgres://postgres:billing@$postgres_address/postgres?sslmode=disable"
export BILLING_TEST_MYSQL_DSN="root:billing@tcp($mysql_address)/mysql"
export BILLING_TEST_STRIPE_MOCK_URL="$mock_url"
go test "$@" ./...
(cd examples/gombit-saas && go test "$@" ./...)

if command -v atlas >/dev/null; then
  export ATLAS_POSTGRES_URL="postgres://postgres:billing@$postgres_address/atlas?search_path=public&sslmode=disable"
  export ATLAS_MYSQL_URL="mysql://root:billing@$mysql_address/atlas"
  scripts/migrations.sh check
else
  echo "atlas is not installed: migrations were NOT checked for drift" >&2
  [[ -z "${CI:-}" ]] # fatal in CI
fi
