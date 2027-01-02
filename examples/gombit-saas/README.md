# Example: a small SaaS with a free and a paid plan

Users sign up and keep a list of projects. Free allows three. Pro allows 100 and adds a CSV
export. It was generated with `gombit new` (v0.12.0) and is a module of its own, so that
its dependencies stay out of Gombit Billing. It uses the checkout that it is in; your own
application uses a released version instead of the `replace` line in `go.mod`.

## Run it without Stripe

You need Go with a C compiler (for SQLite), Node.js and [Atlas](https://atlasgo.io).

```sh
cp .env.example .env               # sells nothing: BILLING_PROVIDER=none
go run ./cmd/gombit db migrate
npm install --prefix frontend
go run ./cmd/gombit dev            # http://127.0.0.1:5173
```

Create an account. The fourth project is refused.

## Sell Pro in a Stripe sandbox

Use a [sandbox](https://docs.stripe.com/sandboxes) and its test keys only.

1. Create a product with two prices: USD 19 per month and USD 190 per year.
2. Create a Portal configuration in which customers can cancel at the end of the period,
   and copy its ID (`bpc_…`).
3. Forward the events to your machine with the [Stripe CLI](https://docs.stripe.com/stripe-cli),
   and copy the secret that it prints (`whsec_…`):
   `stripe listen --latest --forward-to 127.0.0.1:8080/api/v1/billing/webhook/stripe`.
   Billing refuses events of another API version than its own, so this only works while
   `2026-12-16.endive` is Stripe's latest. Otherwise, create a webhook endpoint with that
   version for a public address of your machine.
4. Fill in the `BILLING_…` lines of `.env` and set `BILLING_PROVIDER=stripe`.
5. `go run ./cmd/gombit billing activate` compares all of it with Stripe. Fix what it
   reports. Then start the application again.

Pay with the card `4242 4242 4242 4242`. The plan changes a few seconds after the payment.
`go run ./cmd/gombit billing doctor` says what is wrong if it does not.

These steps follow Stripe's documentation. Nobody has done them with this version yet.
`scripts/test-sandbox.sh --setup` in the repository's root does the same by itself: it creates
the prices and the Portal configuration, and runs a subscription from the beginning to the end.

## Where to look

- [`internal/plans`](internal/plans): the catalog, and the names of what it grants.
- [`internal/server`](internal/server/server.go): the composition, and why the order of the
  stop hooks matters.
- [`internal/project/handler.go`](internal/project/handler.go): the limit, in one
  transaction that holds under concurrent requests, and the export, which checks the owner
  **and** the plan. After a downgrade everything stays, but nothing can be added.
- [`frontend/src/pages/BillingPage.tsx`](frontend/src/pages/BillingPage.tsx): what to do
  with each answer, and why it asks again after a payment.
- [`internal/server/life_test.go`](internal/server/life_test.go): the whole life of a
  subscription over HTTP, with a fake Stripe or a real sandbox.

## Change it

After changing a model, or updating Gombit Billing, write a migration. Billing's models are
listed in [`internal/platform`](internal/platform/database.go), and a test checks that none
is missing:

```sh
go run ./cmd/gombit db makemigrations <name>
go mod tidy                      # removes a module that the db commands add for themselves
```

The migrations in this example are for SQLite. For another database, set
`GOMBIT_DATABASE_DRIVER`, and generate them again in an empty directory.

After changing a route, and with the application running:

```sh
go run ./cmd/gombit openapi generate
go run ./cmd/gombit client generate
```

`make test-example` in the repository's root checks all of it.
