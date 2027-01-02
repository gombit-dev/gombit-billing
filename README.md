# Gombit Billing

Recurring subscriptions and server-side entitlements for Go applications, with or
without [Gombit](https://github.com/gombit-dev/gombit). MIT licensed.

**Status: in development, and not ready for real customers.** Everything that v0.1 needs
exists: a strict catalog of plans and offers, a store for SQLite, PostgreSQL and MySQL,
Stripe checkout, Portal, webhooks and reconciliation, and the Gombit integration with
operator commands. But Stripe has been tested with scripted answers and stripe-mock only,
**not yet with a real account**. [What is missing for v0.1.0](docs/release.md#state-of-v010).

## With Gombit

[`examples/gombit-saas`](examples/gombit-saas) is a complete application with plans, a
limit, a paid feature, a billing page and tests. The composition is:

```go
b, err := gombit.Open(db.DB, gombit.Config{Catalog: catalog, App: "shop"}) // gombit-billing/integration/gombit
// ...
app, err := framework.New(framework.WithConfig(cfg), framework.WithDatabase(db), b.Option(cfg))
// ...
app.OnStop(func(context.Context) error { return db.Close() }) // before Mount
err = b.Mount(app, gombit.Options{Subject: gombit.ByUser})
```

`Subject` says whose billing a signed-in user works with. `ByUser` gives every user a plan
of their own. With teams, write the function yourself, and return `gombit.ErrForbidden` if
the user may not see (`ActionView`) or manage (`ActionManage`) the team's billing.

The settings come from the environment or `.env`:

| Variable | Value |
| --- | --- |
| `BILLING_PROVIDER` | `stripe`, or `none` to sell nothing; then no other is needed |
| `BILLING_MODE` | `test` or `live` |
| `BILLING_PROVIDER_ACCOUNT_ID` | the Stripe account, `acct_…` |
| `BILLING_PUBLIC_BASE_URL` | the application's address, such as `https://app.example` |
| `BILLING_STRIPE_SECRET_KEY` | secret |
| `BILLING_STRIPE_WEBHOOK_SECRET` | secret, `whsec_…` |
| `BILLING_STRIPE_WEBHOOK_PREVIOUS_SECRET` | only while the webhook secret is being rolled |
| `BILLING_STRIPE_PORTAL_CONFIGURATION_ID` | `bpc_…` |
| the `price_ref` of each offer | `price_…` |

It adds these routes under the API prefix, in Gombit's format and OpenAPI document:

| Route | For | |
| --- | --- | --- |
| `GET /billing/plans` | everyone | plans and prices |
| `GET /billing/status` | signed-in users | the current plan, what it allows, and how long it is paid |
| `POST /billing/checkout` | signed-in users | `{"offer", "request_key"}` → the payment page |
| `POST /billing/portal` | signed-in users | → the page to change or cancel |
| `POST /billing/webhook/stripe` | Stripe | signed events |

In your own handlers, check the plan and the owner:

```go
now, err := b.Entitlements(ctx, gombit.UserSubject(user))
if err == nil {
	err = now.RequireFeature("export")
}
if err != nil {
	return nil, gombit.Error(ctx, err) // 403 plan_required, or 503 if it is not known
}
```

To enforce a limit, use `b.EntitlementsTx` in the transaction that writes, after changing a
row that counts: see [the example](examples/gombit-saas/internal/project/handler.go).

Add the operator commands to your `cmd/gombit` with
`cli.AddCommand(root, gombit.Command(plans.Open))`, where `plans.Open` is your function
that calls `gombit.Open`. Then:

```sh
gombit billing activate          # after the first deployment, and after changing offers or keys
gombit billing doctor --online   # fails if something needs a look: run it regularly
gombit billing suspend-sales     # in an emergency: no new sales, in any version, until resume-sales
gombit billing --help
```

Here, `gombit` is your `cmd/gombit` and not the installed tool. Create the tables with its
`db makemigrations` and the models [listed below](#storage); without them, `/billing/status` answers 503. If the
application has an `AutoMigrate` function, add the models there too, as
[the example](examples/gombit-saas/internal/platform/database.go) does.

Read the [operations guide](docs/operations.md) before you sell anything, and
[security](docs/security.md) for what Billing leaves to you.

[ADR-006](docs/adr/006-gombit-integration.md) explains the details. The rest of this page
is about using Billing directly, which works without Gombit.

## The catalog

Plans say what a customer may do. Offers say what a plan costs. Price IDs stay out
of the catalog because they differ per environment.

```json
{
  "version": 1,
  "default_plan": "free",
  "plans": [
    {"key": "free", "label": "Free", "limits": {"projects": 3}},
    {"key": "pro", "label": "Pro", "features": ["export"], "limits": {"projects": 100}}
  ],
  "offers": [
    {"key": "pro-monthly-usd-v1", "plan": "pro", "amount_minor": 1900,
     "currency": "USD", "interval": "month", "price_ref": "BILLING_PRICE_PRO_MONTHLY"}
  ]
}
```

`billing.ParseCatalog` rejects anything it does not fully understand and reports
every problem at once. To change a price, add an offer with a new key and mark the
old one `"archived": true`; existing subscribers keep resolving to it.

## Entitlements

```go
entitlements, err := service.Entitlements(ctx, subject)
if err != nil {
	return err // not known right now: refuse, and do not treat it as the free plan
}
if err := entitlements.RequireFeature("export"); err != nil {
	return err // errors.Is(err, billing.ErrEntitlementDenied)
}
limit, granted := entitlements.Limit("projects")
```

It reads your database and never waits for Stripe. Ask again for every request, because
paid access ends on time by itself.

This answers what the plan allows. Whether the user may act on a given record is a
separate check that your application makes. A limit is a number to enforce in your
own transaction, not a counter that Billing keeps.

## Storage

`store/gormstore` keeps billing state in your application's own database through
GORM. It adds ten tables, all named `billing_…`, and never creates or changes them
itself: give `gormstore.Models()` to your Atlas setup, or name them to Gombit:

```sh
gombit db makemigrations billing \
  --model github.com/gombit-dev/gombit-billing/store/gormstore.Subject \
  --model github.com/gombit-dev/gombit-billing/store/gormstore.Customer \
  --model github.com/gombit-dev/gombit-billing/store/gormstore.Offer \
  --model github.com/gombit-dev/gombit-billing/store/gormstore.Subscription \
  --model github.com/gombit-dev/gombit-billing/store/gormstore.Access \
  --model github.com/gombit-dev/gombit-billing/store/gormstore.Operation \
  --model github.com/gombit-dev/gombit-billing/store/gormstore.InboxEvent \
  --model github.com/gombit-dev/gombit-billing/store/gormstore.AuditEntry \
  --model github.com/gombit-dev/gombit-billing/store/gormstore.Activation \
  --model github.com/gombit-dev/gombit-billing/store/gormstore.SalesChange
```

On SQLite, turn foreign keys on (`_foreign_keys=on`) and set a busy timeout. Times
are stored as microseconds since 1970 in UTC.

## Stripe

Create the products, prices and a Portal configuration in your Stripe account. Billing
only reads them.

```go
bindings, err := billing.NewBindings(namespace, catalog, []billing.OfferBinding{
	{Offer: "pro-monthly-usd-v1", PriceID: os.Getenv("BILLING_PRICE_PRO_MONTHLY")},
})
// ...
provider, err := stripe.New(stripe.Config{ // gombit-billing/provider/stripe
	Namespace:             namespace,
	SecretKey:             stripe.Secret(os.Getenv("BILLING_STRIPE_SECRET_KEY")),
	PortalConfigurationID: os.Getenv("BILLING_STRIPE_PORTAL_CONFIGURATION_ID"),
})
// ...
service, err := billing.New(billing.Config{
	Bindings: bindings, Provider: provider, Store: store,
	PortalReturnURL:    "https://app.example/billing",
	CheckoutSuccessURL: "https://app.example/billing/done",
	CheckoutCancelURL:  "https://app.example/plans",
})
```

Then activate the configuration as an operator, from a command or a job and not at
every start:

```go
err := service.Activate(ctx, "operator:42")
```

It compares the account, every price and the Portal settings with your catalog and
reports every difference. Until it succeeds, `service.Checkout` and
`service.Portal` return `billing.ErrNotActivated`. `service.SuspendSales` stops new sales for
every configuration at once. **Activate again after adding or archiving an
offer, or changing the Stripe key or the Portal configuration**; customers cannot subscribe or
open the Portal before that. Labels, features and limits can change freely. **The terms and the
price ID of an offer that was sold can never change**: add an offer with a new key
([how](docs/operations.md#change-a-price-a-key-or-a-secret)).

The Portal must let customers cancel at the end of the period. Switching plans,
if it is on, must be limited to prices in your catalog and invoice the difference at
once. [ADR-003](docs/adr/003-stripe-adapter-and-activation.md) has the full list.

With a restricted key, allow writing customers, Checkout sessions and Portal
sessions, and reading the account, prices, products, subscriptions, invoices, payment methods,
payment method configurations and Portal configurations.

### Checkout

```go
session, err := service.Checkout(ctx, billing.Purchase{
	Subject:    billing.SubjectRef{Kind: "user", ID: userID}, // from your session, never from the request
	Offer:      "pro-monthly-usd-v1",
	RequestKey: requestKey, // random, made when the page with the button is shown
})
if err != nil {
	return err
}
// redirect to session.URL
```

Check first that the user may manage this subject's billing: Billing does not know your
users. Repeating a request is safe and returns the same checkout. On
`billing.ErrUnavailable`, try again with the same request key. On
`billing.ErrCheckoutClosed`, use a new one. On `billing.ErrAlreadySubscribed`, send the
customer to the Portal. Coming back to the success page proves nothing about the payment.

[ADR-004](docs/adr/004-durable-checkout.md) explains the details.

### Webhook and background work

Create a webhook endpoint in the Stripe account with the Snapshot payload, the API version
`2026-12-16.endive` and the events that `stripe.EventTypes()` returns: `invoice.paid`,
`invoice.payment_failed`, and these of `checkout.session` (`completed`, `expired`,
`async_payment_succeeded`, `async_payment_failed`) and `customer.subscription`
(`created`, `updated`, `deleted`, `paused`, `resumed`).

```go
webhook, err := stripe.NewWebhook(stripe.WebhookConfig{
	Namespace:      namespace,
	Secret:         stripe.Secret(os.Getenv("BILLING_STRIPE_WEBHOOK_SECRET")),
	PreviousSecret: stripe.Secret(os.Getenv("BILLING_STRIPE_WEBHOOK_PREVIOUS_SECRET")), // only while rolling it
})
// ...
handler, err := webhook.Handler(service)
// ...
mux.Handle("/billing/webhook/stripe", handler)
```

The handler needs the body exactly as Stripe sent it. Exempt this one path from CSRF
protection, user authentication and anything that changes the body.

It only stores that something happened. `Run` does the rest, in any number of processes:

```go
ctx, stop := context.WithCancel(context.Background())
done := make(chan struct{})
go func() {
	defer close(done)
	service.Run(ctx, func(err error) { slog.Error("billing", "error", err) })
}()
// at shutdown, before closing the database:
stop()
<-done
```

It reads the customer's current state from Stripe after every event, a few times a day,
and right after a period ends, so a lost webhook only costs time. It also finishes
interrupted checkouts. Look at what it reports:

- `billing.ErrQuarantined` needs a person. `service.Operations` and
  `service.SubjectProblems` say why, and `service.Release` ends the quarantine of an
  operation.
- "given up" means that an event is dead. `service.RetryEvent` processes it again. With
  `unknown_customer`, the customer was not created by Billing, which is normal if the
  account has others.
- `service.Health` counts all of this, for a monitoring check.
- While Stripe cannot be reached, subscribers keep their access for up to 24 hours after
  the last answer.

A paid plan lasts for the period that a paid invoice covers. Stripe charges a renewal about an
hour after the period has ended, so a subscriber whose last period is paid keeps the plan for up
to three hours meanwhile (`renewal_pending`). Do not delete data when a plan ends.
[ADR-008](docs/adr/008-proof-of-payment.md) has the conditions, and [ADR-005](docs/adr/005-webhooks-and-reconciliation.md) explains the details.

## Documents

- [Operations](docs/operations.md): going live, monitoring, repairs, keys, backups, deleting users
- [Security](docs/security.md), and [how to report a problem](SECURITY.md)
- [Changelog](CHANGELOG.md) and [how to release](docs/release.md)
- [Design document](gombit-billing-TDD.md) and the decisions since:
  [ADR-001](docs/adr/001-v0.1-baseline.md), [ADR-002](docs/adr/002-sql-store.md),
  [ADR-003](docs/adr/003-stripe-adapter-and-activation.md),
  [ADR-004](docs/adr/004-durable-checkout.md),
  [ADR-005](docs/adr/005-webhooks-and-reconciliation.md),
  [ADR-006](docs/adr/006-gombit-integration.md), [ADR-007](docs/adr/007-operations.md),
  [ADR-008](docs/adr/008-proof-of-payment.md)
- [Compatibility and pinned versions](docs/compatibility.md)
- [Stripe facts and sources](docs/references/stripe.md)

## Development

`make check` runs the checks of CI. `make test` alone needs Go and a C compiler, which
the SQLite driver of the tests uses. `make test-integration` adds PostgreSQL, MySQL and stripe-mock in
throwaway Docker containers and compares the test migrations with the models, which
needs [Atlas](https://atlasgo.io). `make test-example` builds and runs the example, and
needs Atlas and Node.js. After changing a model, run
`scripts/migrations.sh diff <name>`.

Nothing of this talks to Stripe. `scripts/test-sandbox.sh` does: it runs the example with a
Stripe sandbox, from signing up to the end of the subscription, and then a renewal and a
failed payment. It needs the [Stripe CLI](https://docs.stripe.com/stripe-cli), jq, and the secret
key of a sandbox (`sk_test_…`) in the file `.env.sandbox`, which Git ignores:

```sh
BILLING_SANDBOX_STRIPE_KEY=sk_test_...
```

`--setup` creates the product, the prices and the Portal configuration in the sandbox the first
time. With `--interactive` you pay and cancel on Stripe's pages yourself:

```sh
scripts/test-sandbox.sh --setup
```
