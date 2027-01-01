#!/usr/bin/env bash
# Runs the example application with the real Stripe, in a sandbox: sign up, pay, switch,
# cancel, restart, and lose the plan, with the events that Stripe signs. Then it tests
# renewals with Stripe's test clock.
#
#   scripts/test-sandbox.sh                 pays and cancels with API calls
#   scripts/test-sandbox.sh --interactive   you pay and cancel on Stripe's pages
#   --setup   first creates the example's product, prices and Portal configuration in the
#             sandbox, unless they exist
#
# It needs Go, jq, curl, the Stripe CLI and the key of a sandbox, sk_test_..., in
# BILLING_SANDBOX_STRIPE_KEY or in the file .env.sandbox, which Git ignores. It refuses live
# keys. It leaves test customers in the sandbox.
set -euo pipefail
cd "$(dirname "$0")/.."

setup="" interactive=""
for argument in "$@"; do
  case "$argument" in
  --setup) setup=1 ;;
  --interactive) interactive=1 ;;
  *)
    sed -n '2,15s/^# \{0,1\}//p' "$0" >&2
    exit 2
    ;;
  esac
done

if [[ -z "${BILLING_SANDBOX_STRIPE_KEY:-}" && -f .env.sandbox ]]; then
  BILLING_SANDBOX_STRIPE_KEY="$(sed -n 's/^BILLING_SANDBOX_STRIPE_KEY=//p' .env.sandbox | tr -d "\"' \r")"
fi
case "${BILLING_SANDBOX_STRIPE_KEY:-}" in
sk_test_* | rk_test_*) export BILLING_SANDBOX_STRIPE_KEY ;;
"")
  echo "BILLING_SANDBOX_STRIPE_KEY is not set: nothing was tested against Stripe" >&2
  exit 1
  ;;
*)
  echo "BILLING_SANDBOX_STRIPE_KEY is not a test key: refusing to run" >&2
  exit 1
  ;;
esac

api="${BILLING_SANDBOX_API_URL:-https://api.stripe.com}"
version="$(sed -n 's/^.*APIVersion .*string = "\(.*\)"$/\1/p' "$(go list -m -f '{{.Dir}}' github.com/stripe/stripe-go/v87)/api_version.go")"
# The key goes through a file descriptor, because everyone can see the arguments of a process.
stripe_api() { # method path [curl options]
  local method="$1" path="$2" answer
  shift 2
  answer="$(curl -sS -X "$method" -K <(printf 'user = "%s:"\n' "$BILLING_SANDBOX_STRIPE_KEY") -H "Stripe-Version: $version" "$api$path" "$@")"
  if jq -e '.error' <<<"$answer" >/dev/null; then
    echo "$method $path: $(jq -r '.error.message' <<<"$answer")" >&2
    return 1
  fi
  printf '%s' "$answer"
}

find_price() { stripe_api GET "/v1/prices?active=true&lookup_keys[]=gombit_billing_example_$1" -g | jq -r '.data[0] | select(.) | .id + " " + .product'; }
find_portal() {
  stripe_api GET "/v1/billing_portal/configurations?active=true&limit=100" |
    jq -r 'first(.data[] | select(.metadata.gombit_billing_example == "1") | .id)'
}
create_price() { # interval amount product
  stripe_api POST /v1/prices -d currency=usd -d "unit_amount=$2" -d "recurring[interval]=$1" -d "product=$3" \
    -d "lookup_key=gombit_billing_example_$1" | jq -r .id
}

BILLING_SANDBOX_STRIPE_ACCOUNT="$(stripe_api GET /v1/account | jq -r .id)"
read -r month product <<<"$(find_price month)" || true
read -r year _ <<<"$(find_price year)" || true
portal="$(find_portal)"
if [[ -n "$setup" ]]; then
  [[ -n "$product" ]] || product="$(stripe_api POST /v1/products -d 'name=Gombit Billing example: Pro' | jq -r .id)"
  [[ -n "$month" ]] || month="$(create_price month 1900 "$product")"
  [[ -n "$year" ]] || year="$(create_price year 19000 "$product")"
  [[ -n "$portal" ]] || portal="$(stripe_api POST /v1/billing_portal/configurations \
    -d 'metadata[gombit_billing_example]=1' \
    -d 'features[invoice_history][enabled]=true' \
    -d 'features[subscription_cancel][enabled]=true' -d 'features[subscription_cancel][mode]=at_period_end' \
    -d 'features[subscription_update][enabled]=true' -d 'features[subscription_update][default_allowed_updates][0]=price' \
    -d 'features[subscription_update][proration_behavior]=always_invoice' \
    -d "features[subscription_update][products][0][product]=$product" \
    -d "features[subscription_update][products][0][prices][0]=$month" \
    -d "features[subscription_update][products][0][prices][1]=$year" | jq -r .id)"
fi
if [[ -z "$month" || -z "$year" || -z "$portal" ]]; then
  echo "the sandbox $BILLING_SANDBOX_STRIPE_ACCOUNT has no example prices or Portal: run $0 --setup" >&2
  exit 1
fi
export BILLING_SANDBOX_STRIPE_ACCOUNT BILLING_SANDBOX_STRIPE_PORTAL="$portal"
export BILLING_SANDBOX_STRIPE_PRICE="$month" BILLING_SANDBOX_STRIPE_PRICE_ANNUAL="$year"
export BILLING_SANDBOX_INTERACTIVE="$interactive"
echo "sandbox $BILLING_SANDBOX_STRIPE_ACCOUNT, API $version, prices $month and $year, Portal $portal"

[[ -z "${SETUP_ONLY:-}" ]] || exit 0
go test ./provider/stripe -run '^TestSandbox$' -count=1 -v
cd examples/gombit-saas
go test ./internal/server -run '^TestSandbox' -count=1 -v -timeout 60m
