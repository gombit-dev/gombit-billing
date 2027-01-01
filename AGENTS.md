# AGENTS.md

Gombit Billing is an MIT-licensed Go library for recurring subscriptions and
server-side entitlements. `gombit-billing-TDD.md` is the technical contract and
`docs/adr/` records the decisions made since. Read both before changing behaviour.

## Current state

BIL-00 to BIL-07 (TDD §10): the domain and `Service` with activation, checkout, the
Portal, entitlements, event processing, reconciliation, operator actions and the
background loop in `billing/`, the fake provider in `billingtest/`, the SQL store in
`store/gormstore/`, the Stripe adapter with its webhook in `provider/stripe/`, the Gombit
routes, lifecycle and commands in `integration/gombit/`, and an application in
`examples/gombit-saas/`, which is a module of its own. Nothing has run against a real
Stripe account yet. `docs/release.md` says what v0.1.0 still needs.

## Rules

- `billing/` imports the standard library only. `billing/imports_test.go` checks it.
- `store/gormstore/` imports GORM but no driver, and works the same on SQLite,
  PostgreSQL and MySQL. Read ADR-002 before changing it.
- `provider/stripe/` is the only package that imports stripe-go, and none of its types
  leave it. Read ADR-003 before changing it. Leave a fact that Stripe does not prove at
  its zero value, and return a lookup that may be incomplete as an error.
- If `Bindings.Verify` becomes stricter, raise `verificationVersion`.
- `billing/checkout.go`: read ADR-004 first. Look for what may exist before creating it
  again, never send an operation ID after its 23 hours, and mark an attempt `Unsent` only
  if it has created nothing for certain. Its tests are in
  `store/gormstore/checkout_test.go`, on real databases.
- `billing/sync.go`: read ADR-005 first. `Service.sync` is the only code that changes a
  subject's access. An event only says that something changed. An error keeps the stored
  access and schedules another attempt. Its tests are in `store/gormstore/sync_test.go`.
- The webhook stores an event or refuses it, and never asks Stripe. Do not return or log
  an error of stripe-go's webhook package: it can describe the signing secret.
- Claim the subject, then fetch, then apply. Never relax a unique constraint, and
  never turn a lost lease into success.
- A model change needs a migration (`scripts/migrations.sh diff <name>`).
- `integration/gombit/` is the only package that imports Gombit. Read ADR-006 before
  changing it. Its tests use the real framework stack.
- No operator action grants access or skips a check at Stripe. Each one is audited, except
  `ReconcileAll`, which changes nothing by itself.
- After changing a route or its types, generate the example's contract and client again
  (its README says how). After changing a model, also generate its migration.
- Gombit must not depend on this module. Do not touch `gombit-forge` or
  `gombit-cloud` from work here.
- If a state is uncertain, deny paid access and give a reason. A zero value must
  never grant anything.
- `docs/operations.md` is for people with a broken production. Think through what happens if
  they follow it literally. Tests run its SQL and its restore procedure.
- Never grant access from a browser redirect, a webhook payload or an invoice.
- No provider call inside a database transaction, and none during build or migration.
- Errors and logs never contain secrets, provider messages or request bodies.
- Stripe test mode only. Ordinary CI needs no credentials.
- Check provider facts against `docs/references/stripe.md` and its sources. Update
  that file and `docs/compatibility.md` when a pin changes.
- Write the failing test first. No sleeps in tests: use `billingtest.Clock`, and
  `testing/synctest` for `Service.Run`.

## Checks

`make check` runs the checks of CI, with one version of everything. It needs `golangci-lint`, `govulncheck`, Docker,
Atlas and Node.js. `make test` skips PostgreSQL, MySQL and stripe-mock: that is not enough for
a change to the store or the adapter. Use `make test-integration`, and `make test-example`
for the integration. `scripts/test-sandbox.sh` talks
to a real Stripe sandbox and needs a key. If it did not run, say so.
