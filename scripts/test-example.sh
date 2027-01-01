#!/usr/bin/env bash
# Checks examples/gombit-saas as its users would: migrate, compare the migrations, the API
# contract and the TypeScript client, build one binary, and run it with and without Stripe
# settings. The settings are made up, and nothing here talks to Stripe.
#
# Needs Go, Node.js, Atlas, curl and openssl. Go and npm may download packages.
set -euo pipefail
cd "$(dirname "$0")/../examples/gombit-saas"

address="127.0.0.1:${BILLING_TEST_PORT:-18480}"
api="http://$address/api/v1"
work="$(mktemp -d)"
server=""
stop() {
  [[ -z "$server" ]] || { kill "$server" && wait "$server"; } || {
    echo "the server did not stop properly:" >&2
    cat "$work/server.log" >&2
    return 1
  }
  server=""
}
# The db commands add a module to go.mod that they need alone, and go mod tidy removes it.
cp go.mod go.sum "$work"
trap 'stop || true; cp "$work/go.mod" "$work/go.sum" .; rm -rf "$work"' EXIT

# Environment variables win over a developer's .env.
export GOMBIT_ENV=development GOMBIT_HTTP_ADDR="$address" GOMBIT_API_PREFIX=/api/v1 GOMBIT_LOG_LEVEL=info GOMBIT_LOG_SINK=stderr
export GOMBIT_DATABASE_DRIVER=sqlite GOMBIT_DATABASE_DSN="file:$work/app.db?_fk=1"
export GOMBIT_JWT_SECRET=dev-only-not-for-production GOMBIT_AUTH_MODE=cookie GOMBIT_COOKIE_SECURE=false
export BILLING_PROVIDER=none

step() { printf '\n== %s\n' "$*"; }
fail() {
  echo "FAILED: $*" >&2
  [[ ! -f "$work/server.log" ]] || tail -n 20 "$work/server.log" >&2
  exit 1
}

start() {
  "$work/server" >"$work/server.log" 2>&1 &
  server=$!
  for _ in $(seq 100); do
    if curl -sf -o /dev/null "http://$address/readyz"; then return; fi
    kill -0 "$server" 2>/dev/null || { server=""; fail "the server did not start"; }
    sleep 0.1
  done
  fail "the server is not ready after 10 s"
}

# status prints the HTTP status of a request, and keeps the body.
status() { curl -s -o "$work/body" -w '%{http_code}' "$@"; }
expect() { [[ "$1" == "$2" ]] || fail "$3: got $1 $(cat "$work/body"), want $2"; }

step "Migrations"
go build -o "$work/gombit" ./cmd/gombit
"$work/gombit" db migrate >/dev/null
"$work/gombit" db check

step "One binary with the frontend"
npm ci --prefix frontend --no-fund --no-audit
"$work/gombit" build --embed --out "$work/server"

step "Without Stripe"
start
expect "$(status "$api/billing/plans")" 200 "plans"
expect "$(status "http://$address/billing")" 200 "the billing page"
grep -q '<div id="root">' "$work/body" || fail "the billing page is not the application"
"$work/gombit" openapi generate --url "http://$address/openapi.json" --out "$work/openapi.json"
diff -u openapi.json "$work/openapi.json" || fail "openapi.json is not up to date: see README.md"
"$work/gombit" client check --url "http://$address/openapi.json"
"$work/gombit" billing doctor
stop

step "With made-up Stripe settings"
export BILLING_PROVIDER=stripe BILLING_MODE=test BILLING_PROVIDER_ACCOUNT_ID=acct_example BILLING_PUBLIC_BASE_URL="http://$address"
export BILLING_STRIPE_SECRET_KEY="sk_""test_abcdefghijklmnop" BILLING_STRIPE_PORTAL_CONFIGURATION_ID=bpc_example
export BILLING_STRIPE_WEBHOOK_SECRET="whsec_""examplesecretexamplesecret"
export BILLING_PRICE_PRO_MONTHLY_USD_V1=price_month BILLING_PRICE_PRO_ANNUAL_USD_V1=price_year
start
for _ in $(seq 50); do # written by the background work
  if grep -q "gombit billing activate" "$work/server.log"; then break; fi
  sleep 0.1
done
grep -q "gombit billing activate" "$work/server.log" || fail "no warning that nothing can be sold"
version="$(sed -n 's/^.*APIVersion .*string = "\(.*\)"$/\1/p' "$(go list -m -f '{{.Dir}}' github.com/stripe/stripe-go/v87)/api_version.go")"
[[ -n "$version" ]] || fail "the API version of stripe-go was not found"
event='{"id": "evt_example", "object": "event", "api_version": "'"$version"'", "type": "customer.subscription.updated",
 "livemode": false, "data": {"object": {"id": "sub_1", "object": "subscription", "customer": "cus_foreign", "metadata": {"a": "<b>"}}}}'
now="$(date +%s)"
signature="$(printf '%s.%s' "$now" "$event" | openssl dgst -sha256 -hmac "$BILLING_STRIPE_WEBHOOK_SECRET" | sed 's/^.*= *//')"
deliver() { status -X POST -H 'Content-Type: application/json' -H "Stripe-Signature: $1" --data-binary "$event" "$api/billing/webhook/stripe"; }
expect "$(deliver "t=$now,v1=$signature")" 200 "a signed event"
expect "$(deliver "t=$now,v1=${signature//[0-9]/a}")" 400 "an event with a wrong signature"
expect "$(status -X POST "$api/billing/checkout")" 403 "a checkout without a CSRF token"
"$work/gombit" billing events list | tee "$work/events"
grep -q evt_example "$work/events" || fail "the event was not stored"
if "$work/gombit" billing doctor; then fail "doctor says that sales are possible"; fi
stop
! grep -F -e "$BILLING_STRIPE_SECRET_KEY" -e "$BILLING_STRIPE_WEBHOOK_SECRET" "$work/server.log" || fail "a secret was logged"

step "OK"
